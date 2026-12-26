package ingest

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"
	"unsafe"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"

	"github.com/coderpunch/plumbline/internal/ingest/pullreq"
)

// brotliEnvelope builds the CLI envelope of the repository fullName around
// the Brotli of payload (renovate/lib/util/compress.ts:L8-L32). The payload
// comes from parts written in order, so a large payload is never one buffer.
func brotliEnvelope(t testing.TB, fullName string, parts ...func(w func(string))) []byte {
	t.Helper()
	var z bytes.Buffer
	bw := brotli.NewWriterLevel(&z, 5)
	write := func(s string) {
		if _, err := bw.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range parts {
		p(write)
	}
	if err := bw.Close(); err != nil {
		t.Fatal(err)
	}
	env, err := json.Marshal(map[string]any{"revision": 13, "repository": fullName, "fingerprint": "f",
		"payload": base64.StdEncoding.EncodeToString(z.Bytes()), "hash": "h"})
	if err != nil {
		t.Fatal(err)
	}
	return env
}

// lit writes s; rep writes s n times.
func lit(s string) func(func(string)) { return func(w func(string)) { w(s) } }
func rep(s string, n int) func(func(string)) {
	return func(w func(string)) {
		chunk := strings.Repeat(s, max(1, (1<<20)/len(s)))
		per := len(chunk) / len(s)
		for ; n >= per; n -= per {
			w(chunk)
		}
		w(strings.Repeat(s, n))
	}
}

// TestCacheBrotliBomb is the ST-14 case of a hostile repository cache (Spec
// 7.6 "Inputs" and steps 1-2, Spec 11.5.3 TM-14, Spec 7.5 "Upload rules":
// the memory of a plumbline-api replica is bounded): an envelope of a few KB
// whose payload is 12 MiB of JSON decodes with a bounded allocation, because
// the ingest keeps only the members that steps 5 and 6 read (the decode of
// the whole tree allocated more than 1 GiB for each of them). The payloads
// are a long list of numbers, a long list of empty lists, one long string,
// and a long list of objects inside the members that the ingest reads.
func TestCacheBrotliBomb(t *testing.T) {
	const n = 4 << 20 // 12 MiB of "[],", 8 MiB of "0,"
	cases := []struct {
		name  string
		parts []func(func(string))
	}{
		{"numbers", []func(func(string)){lit(`{"x":[`), rep("0,", n), lit(`0]}`)}},
		{"empty lists", []func(func(string)){lit(`{"x":[`), rep("[],", n), lit(`[]]}`)}},
		{"long string", []func(func(string)){lit(`{"configFileName":"`), rep("a", 3*n), lit(`"}`)}},
		{"branches", []func(func(string)){lit(`{"branches":[`), rep(`{"automerge":false},`, n/8), lit(`{}],"scan":{"main":{"packageFiles":{"npm":[`),
			rep("[],", n/2), lit(`[]]}}}}`)}},
		// The keys of scan after the cap of ScanKeys, until one has package
		// files (ScanBase), and branch names that fail the branch check:
		// each key allocates only its string (16 bytes with -race, which
		// turns the tiny allocator off).
		{"scan keys", []func(func(string)){lit(`{"scan":{`), rep(`".x":{"packageFiles":{},"a":[]},`, n/32), lit(`"main":{"packageFiles":{"x":1}}}}`)}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := brotliEnvelope(t, fixtureRepo, c.parts...)
			if len(env) > 1<<20 {
				t.Fatalf("the envelope has %d bytes", len(env))
			}
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			cache, err := DecodeEnvelope(env, fixtureRepo)
			runtime.ReadMemStats(&after)
			if err != nil {
				t.Fatalf("a valid payload does not decode: %v", err)
			}
			got := after.TotalAlloc - before.TotalAlloc
			t.Logf("the decode allocates %d KiB", got>>10)
			if got > 8<<20 {
				t.Errorf("the decode allocates %d MiB for an envelope of %d bytes", got>>20, len(env))
			}
			runtime.KeepAlive(cache)
		})
	}
}

// cacheView is what steps 5 and 6 read of a decoded repository cache.
type cacheView struct {
	HasScan           bool
	ScanKeys          []string
	ScanBase          string
	ScanBaseFound     bool
	ScanValid         string
	AutomergeOK       bool
	Automerge         []string
	HasConfigFileName bool
	ConfigFileName    any
	PRs               []cachePR
	PRFailed          int
}

func viewOf(c *Cache) cacheView {
	return cacheView{c.HasScan, c.ScanKeys, c.ScanBase, c.ScanBaseFound, c.ScanValid, c.AutomergeOK, c.Automerge,
		c.HasConfigFileName, c.ConfigFileName, c.pullRequests, c.prFailed}
}

// refView reads payload with the whole-tree decoder (Decode) and the rules
// of Spec 7.6 as Object.Get reads them: the first member of a name counts,
// a value of the wrong type counts as absent. It is the reference of the
// streaming decode.
func refView(payload []byte) (cacheView, error) {
	v, err := Decode(payload)
	if err != nil {
		return cacheView{}, err
	}
	o, ok := v.(Object)
	if !ok {
		return cacheView{}, errors.New("not an object")
	}
	var w cacheView
	if scan, ok := o.Object("scan"); ok {
		w.HasScan, w.ScanKeys = true, []string{}
		for _, m := range scan {
			if len(w.ScanKeys) <= MaxBaseBranches {
				key := m.Key
				if !pullreq.ValidBranch(key) {
					key = ""
				}
				w.ScanKeys = append(w.ScanKeys, key)
			}
			if w.ScanValid == "" && pullreq.ValidBranch(m.Key) {
				w.ScanValid = m.Key
			}
			bo, _ := m.Value.(Object)
			if pf, _ := bo.Object("packageFiles"); len(pf) > 0 && !w.ScanBaseFound {
				w.ScanBase, w.ScanBaseFound = m.Key, true
			}
		}
	}
	w.AutomergeOK, w.Automerge = true, []string{}
	if bv, present := o.Get("branches"); present {
		list, isList := bv.([]any)
		seen := map[string]bool{}
		if !isList {
			w.AutomergeOK, w.Automerge = false, nil
		}
		for _, e := range list {
			eo, isObj := e.(Object)
			if !isObj {
				continue
			}
			if am, _ := eo.Get("automerge"); am != true {
				continue
			}
			name, _ := eo.String("branchName")
			if !pullreq.ValidBranch(name) || len(w.Automerge) == MaxAutomerge && !seen[name] {
				w.AutomergeOK, w.Automerge = false, nil
				break
			}
			if !seen[name] {
				seen[name] = true
				w.Automerge = append(w.Automerge, name)
			}
		}
	}
	if cv, present := o.Get("configFileName"); present {
		w.HasConfigFileName = true
		switch cv.(type) {
		case Object:
			cv = Object{}
		case []any:
			cv = []any{}
		case json.Number:
			// The streaming decode cuts a number like a string; a cut
			// number fails every check as the whole one does.
			cv = json.Number(cut(string(cv.(json.Number))))
		}
		w.ConfigFileName = cv
	}
	plat, _ := o.Object("platform")
	gh, _ := plat.Object("github")
	prc, _ := gh.Object("pullRequestsCache")
	items, _ := prc.Object("items")
	for _, m := range items {
		io, ok := m.Value.(Object)
		if !ok {
			continue
		}
		nv, _ := io.Get("number")
		n, okN := number(nv, 1, pullreq.MaxNumber)
		title, _ := io.String("title")
		br, _ := io.String("sourceBranch")
		state, _ := io.String("state")
		if !okN || !pullreq.ValidTitle(title) || !pullreq.ValidBranch(br) || !pullreq.ValidState(state) {
			w.PRFailed++
			continue
		}
		p := cachePR{number: n, title: pullreq.CutTitle(title), branch: br, state: state}
		if s, ok := io.String("createdAt"); ok {
			p.created, _ = time.Parse(time.RFC3339, s)
		}
		if s, ok := io.String("updated_at"); ok {
			p.updated, _ = time.Parse(time.RFC3339, s)
		}
		w.PRs = append(w.PRs, p)
	}
	slices.SortStableFunc(w.PRs, func(a, b cachePR) int { return int(a.number - b.number) })
	w.PRs = slices.CompactFunc(w.PRs, func(a, b cachePR) bool { return a.number == b.number })
	if over := len(w.PRs) - MaxCachePullRequests; over > 0 {
		w.PRs = w.PRs[over:]
	}
	return w, nil
}

// automergeEntries gives n entries of branches with automerge, each with a
// comma after it.
func automergeEntries(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, `{"automerge":true,"branchName":"renovate/%d"},`, i)
	}
	return b.String()
}

// cacheCorpus are payloads for the reference test: duplicated names, values
// of the wrong type, escapes, invalid UTF-8, surrogates, numbers, the depth
// limit and broken JSON.
var cacheCorpus = []string{
	`{}`,
	`[]`,
	`"x"`,
	` {"scan":{}} `,
	`{"scan":{"a":{"packageFiles":{}},"b":{"packageFiles":{"npm":[]}},"c":{"packageFiles":{"x":1}}}}`,
	`{"scan":[],"scan":{"a":{}}}`,
	`{"scan":{"a":{"packageFiles":[1]},"b":{"packageFiles":{},"packageFiles":{"x":1}},"c":7,"a":{"packageFiles":{"y":null}}}}`,
	`{"scan":{"m\u00e4in":{"packageFiles":{"k":0}}, "\ud83d\ude00":{}, "\ud800x":{}, "\udc00\ud800":{}}}`,
	// The base branch of the report and the first valid key after the cap
	// of the keys, and in it.
	`{"scan":{` + strings.Repeat(`"k":{"packageFiles":{}},`, MaxBaseBranches+5) + `"late":{"packageFiles":{"npm":[]}},"later":{"packageFiles":{"x":1}}}}`,
	`{"scan":{"first":{"packageFiles":{"npm":[]}},` + strings.Repeat(`"k":{"packageFiles":{"x":1}},`, MaxBaseBranches+5) + `"z":{}}}`,
	`{"scan":{` + strings.Repeat(`"a..b":{},`, MaxBaseBranches+5) + `"late":{},"later":{}}}`,
	`{"scan":{"a..b":{},"":{},".x":{},"ok":{}}}`,
	// The key "" with package files is the base branch of the report.
	`{"scan":{"":{"packageFiles":{"npm":[{}]}},"main":{"packageFiles":{"x":1}}}}`,
	`{"scan":{"":{"packageFiles":{}},"main":{"packageFiles":{"x":1}},"":{"packageFiles":{"y":1}}}}`,
	`{"branches":{}}`,
	`{"branches":null}`,
	`{"branches":[1,"x",null,[],{"automerge":true,"branchName":"renovate/a"},{"automerge":"true","branchName":"renovate/b"},
	  {"branchName":"renovate/c","automerge":true,"automerge":false},{"automerge":false,"automerge":true,"branchName":"renovate/d"},
	  {"automerge":true,"branchName":"renovate/a"},{"automerge":true,"branchName":7,"branchName":"renovate/e"}]}`,
	`{"branches":[{"automerge":true,"branchName":"bad..name"},{"automerge":true,"branchName":"renovate/x"}]}`,
	`{"branches":[{"automerge":true}]}`,
	// The cap of the automerge branches: the list fits, also with a second
	// entry of a branch; one more branch fails the check.
	`{"branches":[` + automergeEntries(MaxAutomerge) + `{"automerge":true,"branchName":"renovate/0"}]}`,
	`{"branches":[` + automergeEntries(MaxAutomerge+1) + `{"automerge":true,"branchName":"renovate/0"}]}`,
	`{"branches":[],"branches":7}`,
	`{"configFileName":"renovate.json"}`,
	`{"configFileName":null}`,
	`{"configFileName":{"a":[1,2]}}`,
	`{"configFileName":[{"a":1}]}`,
	`{"configFileName":-1.5e+10}`,
	`{"configFileName":0}`,
	`{"configFileName":true,"configFileName":"x"}`,
	`{"configFileName":"a\"b\\c\/d\b\f\n\r\t\u0041\u00e9\u4e2d"}`,
	"{\"configFileName\":\"bad \xff utf8 \xe2\x82 end \xe2\x82\xac\"}",
	`{"configFileName":"\ud83d\ude00 \ud83d \ude00 \ud83d\u0041 \udbff\udfff"}`,
	`{"configFileName":"x\u12"}`,
	`{"configFileName":"x\q"}`,
	"{\"configFileName\":\"tab\there\"}",
	`{"configFileName":01}`,
	`{"configFileName":1.}`,
	`{"configFileName":1e}`,
	`{"configFileName":-}`,
	`{"configFileName":tru}`,
	`{"configFileName":nul}`,
	`{"configFileName":1x}`,
	`{"a":1,}`,
	`{"a" 1}`,
	`{"a":1}}`,
	`{"a":1} x`,
	`{"a":[1,]}`,
	`{"a":[1 2]}`,
	`{a:1}`,
	`{"a":1`,
	`{"a":"x`,
	`{"platform":{"github":{"pullRequestsCache":{"items":{
	  "1":{"number":1,"title":"T1","sourceBranch":"renovate/a","state":"open","createdAt":"2026-01-01T00:00:00Z","updated_at":"bad"},
	  "2":{"number":"2","title":"T2","sourceBranch":"renovate/b","state":"open"},
	  "3":{"number":3,"title":"","sourceBranch":"renovate/c","state":"open"},
	  "4":{"number":4,"title":"T4","sourceBranch":"renovate/d","state":"draft"},
	  "5":{"number":5.0,"title":"T5","sourceBranch":"renovate/e","state":"open"},
	  "6":[],
	  "1":{"number":1,"title":"T1 again","sourceBranch":"renovate/a","state":"closed"},
	  "7":{"number":7,"number":8,"title":["x"],"title":"T7","sourceBranch":"renovate/g","state":"merged","updated_at":"2026-02-01T00:00:00Z"},
	  "9":{"number":2147483648,"title":"T9","sourceBranch":"renovate/i","state":"open"},
	  "0":{"number":0,"title":"T0","sourceBranch":"renovate/j","state":"open"}}}}}}`,
	`{"platform":{"github":{"pullRequestsCache":{"items":{"1":{"number":1,"title":"` + strings.Repeat("ü", pullreq.MaxTitleChars) + `","sourceBranch":"b","state":"open"},
	  "2":{"number":2,"title":"` + strings.Repeat("ü", pullreq.MaxTitleChars+1) + `","sourceBranch":"b","state":"open"}}}}}}`,
	`{"platform":{"github":7,"github":{"pullRequestsCache":{"items":{"1":{"number":1,"title":"T","sourceBranch":"b","state":"open"}}}}}}`,
	`{"platform":{"github":{"pullRequestsCache":{"items":[]}}}}`,
	`{"platform":[],"platform":{"github":{"pullRequestsCache":{"items":{"1":{"number":1,"title":"T","sourceBranch":"b","state":"open"}}}}}}`,
	strings.Repeat("[", MaxDepth) + strings.Repeat("]", MaxDepth),
	`{"x":` + strings.Repeat("[", MaxDepth-1) + strings.Repeat("]", MaxDepth-1) + `}`,
	`{"x":` + strings.Repeat("[", MaxDepth) + strings.Repeat("]", MaxDepth) + `}`,
	`{"x":` + strings.Repeat(`{"a":`, MaxDepth) + `1` + strings.Repeat("}", MaxDepth) + `}`,
	`{"configFileName":"` + strings.Repeat("a", MaxStringBytes-1) + `€x"}`,
	`{"configFileName":"` + strings.Repeat("a", MaxStringBytes+10) + `"}`,
	`{"configFileName":` + strings.Repeat("1", MaxStringBytes+10) + `}`,
	`{"scan":{"` + strings.Repeat("k", MaxStringBytes+3) + `":{}}}`,
}

// TestCacheDecodeReference checks the streaming decode of the repository
// cache (Spec 7.6 steps 1 and 2, "Pull requests", "Repository report")
// against the whole-tree decoder: the same payloads fail, and the others
// give the same values for steps 5 and 6.
func TestCacheDecodeReference(t *testing.T) {
	corpus := append(slices.Clone(cacheCorpus), string(readFixture(t, "repo-cache-payload.json")))
	for i, p := range corpus {
		t.Run(fmt.Sprint(i), func(t *testing.T) { checkReference(t, []byte(p)) })
	}
}

// FuzzCacheDecode is the fuzz form of TestCacheDecodeReference.
func FuzzCacheDecode(f *testing.F) {
	for _, p := range cacheCorpus {
		f.Add([]byte(p))
	}
	f.Fuzz(func(t *testing.T, p []byte) { checkReference(t, p) })
}

func checkReference(t *testing.T, payload []byte) {
	t.Helper()
	want, werr := refView(payload)
	c, err := decodeCachePayload(bytes.NewReader(payload), CachePayloadMaxBytes)
	if (err != nil) != (werr != nil) {
		t.Fatalf("error %v, reference error %v", err, werr)
	}
	if err != nil {
		return
	}
	if got := viewOf(c); !reflect.DeepEqual(got, want) {
		t.Errorf("payload %.200q\n got %+v\nwant %+v", payload, got, want)
	}
}

// TestCachePayloadLimit is the limit of Spec 7.6 step 1 on the decoded JSON
// of the repository cache: a payload of the limit decodes, one byte more
// fails, also inside a long string or before trailing white space.
func TestCachePayloadLimit(t *testing.T) {
	if CachePayloadMaxBytes != 256<<20 {
		t.Fatalf("the limit is %d bytes, Spec 7.6 step 1 gives 256 MiB", CachePayloadMaxBytes)
	}
	const limit = 1000
	for _, c := range []struct {
		name    string
		payload string
		tooBig  bool
	}{
		{"at the limit", `{"x":"` + strings.Repeat("a", limit-8) + `"}`, false},
		{"one byte more", `{"x":"` + strings.Repeat("a", limit-7) + `"}`, true},
		{"white space after the object", `{}` + strings.Repeat(" ", limit-1), true},
		{"open string", `{"x":"` + strings.Repeat("a", 3*limit), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := decodeCachePayload(strings.NewReader(c.payload), limit)
			if got := errors.Is(err, errCacheTooLarge); got != c.tooBig {
				t.Errorf("too large %v (%v), want %v", got, err, c.tooBig)
			}
			if !c.tooBig && err != nil {
				t.Errorf("error %v", err)
			}
		})
	}
}

// TestDecodeEnvelopeErrors: each failure of the cache input of Spec 7.6
// step 1 is an error of DecodeEnvelope (the ingest then warns and continues
// without the cache): another repository, no payload, Base64, Brotli, JSON
// that is not an object or not valid.
func TestDecodeEnvelopeErrors(t *testing.T) {
	env := func(repo, payload string) []byte {
		b, _ := json.Marshal(map[string]string{"repository": repo, "payload": payload})
		return b
	}
	for _, c := range []struct {
		name string
		env  []byte
		want string
	}{
		{"other repository", brotliEnvelope(t, "coderpunch/other", lit(`{}`)), "not the job repository"},
		{"no payload", env(fixtureRepo, ""), "no payload"},
		{"not Base64", env(fixtureRepo, "!!!!"), "not Base64"},
		{"not Brotli", env(fixtureRepo, base64.StdEncoding.EncodeToString([]byte("plain text, not brotli"))), "not Brotli"},
		{"not an object", brotliEnvelope(t, fixtureRepo, lit(`[1]`)), "not a JSON object"},
		{"broken JSON", brotliEnvelope(t, fixtureRepo, lit(`{"a":}`)), "does not decode"},
		{"data after", brotliEnvelope(t, fixtureRepo, lit(`{} {}`)), "does not decode"},
		{"too deep", brotliEnvelope(t, fixtureRepo, lit(`{"a":`+strings.Repeat("[", MaxDepth)+strings.Repeat("]", MaxDepth)+`}`)), "does not decode"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := DecodeEnvelope(c.env, fixtureRepo)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want %q", err, c.want)
			}
		})
	}
}

// TestCacheEnvelopeLimit checks that a stored copy with an envelope of more
// than 256 MiB is refused without a buffer of this size (Spec 7.6 step 2:
// the decode first counts the bytes of the envelope). The copy has 8 KiB:
// a zstd frame (RFC 8878) of 2048 blocks of 128 KiB of one byte, and a last
// block of 1 byte.
func TestCacheEnvelopeLimit(t *testing.T) {
	const block, blocks = 128 << 10, 256 << 20 / (128 << 10)
	stored := []byte{0x28, 0xb5, 0x2f, 0xfd, 0, 10 << 3} // no content size, a window of 1 MiB
	for i := range blocks + 1 {
		h := block<<3 | 1<<1 // the size, a block of the type RLE
		if i == blocks {
			h = 1<<3 | 1<<1 | 1 // the last block
		}
		stored = append(stored, byte(h), byte(h>>8), byte(h>>16), ' ')
	}
	var err error
	alloc := measure(func() { _, err = DecodeCache(stored, fixtureRepo) })
	if err == nil || !strings.Contains(err.Error(), "the envelope is above the limit") {
		t.Errorf("error %v", err)
	}
	if alloc > 16<<20 {
		t.Errorf("the decode allocates %d MiB for a copy of %d bytes", alloc>>20, len(stored))
	}
}

// TestCacheScanKeyMemory checks that the decode keeps no text of a scan key
// that fails the branch check (Spec 7.6 step 2, ADR-040): the list then
// fails its check for each text of the key. Before, 101 keys of 64 KiB took
// 6 MiB until the end of the ingest.
func TestCacheScanKeyMemory(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"scan":{`)
	for i := range 2 * MaxBaseBranches {
		fmt.Fprintf(&b, `"%d%s":{},`, i, strings.Repeat("k", MaxStringBytes))
	}
	b.WriteString(`"main":{}}}`)
	payload := b.String()
	var c *Cache
	kept := retained(func() any {
		var err error
		if c, err = decodeCachePayload(strings.NewReader(payload), CachePayloadMaxBytes); err != nil {
			t.Fatal(err)
		}
		return c
	})
	runtime.KeepAlive(payload)
	if !c.HasScan || len(c.ScanKeys) != MaxBaseBranches+1 || slices.ContainsFunc(c.ScanKeys, func(k string) bool { return k != "" }) || c.ScanValid != "main" {
		t.Errorf("scan %v, %d keys, first valid %q", c.HasScan, len(c.ScanKeys), c.ScanValid)
	}
	if kept > 256<<10 {
		t.Errorf("the decode keeps %d KiB for the keys of scan", kept>>10)
	}
}

// TestCachePullRequestLimit is the count limit of the bot pull requests of
// the repository cache (design choice M3 R3, Spec 7.6 "Pull requests"):
// above MaxCachePullRequests, the items with the highest numbers stay, one
// per number (the first in document order), with a warning.
func TestCachePullRequestLimit(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"platform":{"github":{"pullRequestsCache":{"items":{`)
	total := 5*MaxCachePullRequests + 7
	for i := 1; i <= total; i++ {
		fmt.Fprintf(&b, `"%d":{"number":%d,"title":"T%d","sourceBranch":"renovate/b%d","state":"open"},`, i, i, i, i)
	}
	// A second item of the highest number: the first one stays.
	fmt.Fprintf(&b, `"x":{"number":%d,"title":"again","sourceBranch":"renovate/again","state":"closed"},`, total)
	b.WriteString(`"bad":{"number":0,"title":"T","sourceBranch":"renovate/z","state":"open"}}}}}}`)
	c, err := decodeCachePayload(strings.NewReader(b.String()), CachePayloadMaxBytes)
	if err != nil {
		t.Fatal(err)
	}
	// The decode compacts the list at two times the limit, also when the
	// titles and the names are short.
	if n := cap(c.pullRequests); n > 3*MaxCachePullRequests {
		t.Errorf("the decode holds a list for %d pull requests", n)
	}
	var warnings []string
	prs := cachePullRequests(c, func(m string) { warnings = append(warnings, m) })
	if len(prs) != MaxCachePullRequests || prs[0].number != int64(total-MaxCachePullRequests+1) || prs[len(prs)-1].number != int64(total) {
		t.Fatalf("kept %d items from %d to %d", len(prs), prs[0].number, prs[len(prs)-1].number)
	}
	if last := prs[len(prs)-1]; last.title != fmt.Sprintf("T%d", total) {
		t.Errorf("the second item of a number wins: %+v", last)
	}
	want := []string{"a pull request of the repository cache fails its check; ignored (1 items)",
		fmt.Sprintf("the repository cache has %d pull requests above the limit of %d; those with the lowest numbers are ignored",
			total-MaxCachePullRequests, MaxCachePullRequests)}
	if !reflect.DeepEqual(warnings, want) {
		t.Errorf("warnings %q", warnings)
	}
}

// TestCachePullRequestMemory checks the memory of the bot pull requests of
// the repository cache (Spec 7.6 step 2): items with the longest valid
// title (1024 characters of 4 bytes) and branch name. The decode keeps the
// first 256 characters of a title (ADR-040) and compacts the kept items
// after cachePRCompactBytes of new titles and branches, so it holds at most
// MaxCachePullRequests such items and 4 MiB more, and it keeps at most about
// 14 MiB. With the whole titles, it kept 42 MiB.
func TestCachePullRequestMemory(t *testing.T) {
	title := strings.Repeat("\U0001F600", 1024)
	branch := "renovate/" + strings.Repeat("b", 240)
	if !pullreq.ValidTitle(title) || !pullreq.ValidBranch(branch) {
		t.Fatal("the title or the branch is not valid")
	}
	// Below two times the limit: only the bytes start a compaction.
	const total = 2*MaxCachePullRequests - 1
	env := brotliEnvelope(t, fixtureRepo, lit(`{"platform":{"github":{"pullRequestsCache":{"items":{`), func(w func(string)) {
		for i := 1; i <= total; i++ {
			if i > 1 {
				w(",")
			}
			w(fmt.Sprintf(`"%d":{"number":%d,"title":"%s","sourceBranch":"%s","state":"open"}`, i, i, title, branch))
		}
	}, lit(`}}}}}`))
	var c *Cache
	var err error
	before := heapAlloc()
	peak := liveHeap(func() { c, err = DecodeEnvelope(env, fixtureRepo) })
	if err != nil {
		t.Fatal(err)
	}
	kept := heapAlloc() - before
	// The list never held all items: a compaction comes after each 3300
	// new ones (4 MiB of titles of 1 KiB and of branches), so its capacity
	// is about 13700.
	if n := cap(c.pullRequests); n >= total {
		t.Errorf("the decode holds a list for %d items", n)
	}
	prs := cachePullRequests(c, func(string) {})
	if len(prs) != MaxCachePullRequests || prs[0].number != total-MaxCachePullRequests+1 {
		t.Fatalf("kept %d items from %d", len(prs), prs[0].number)
	}
	if prs[0].title != strings.Repeat("\U0001F600", 256) {
		t.Errorf("a kept title has %d bytes", len(prs[0].title))
	}
	// The kept items: MaxCachePullRequests titles of 1 KiB and branches of
	// 256 bytes, and the array of up to 2 times MaxCachePullRequests items,
	// about 14 MiB.
	keptBytes := int64(MaxCachePullRequests*(1<<10+256) + 2*MaxCachePullRequests*int(unsafe.Sizeof(cachePR{})))
	t.Logf("live heap growth %d MiB, %d MiB kept after the decode, %d MiB for the kept items", peak>>20, kept>>20,
		keptBytes>>20)
	// The peak: the kept items, 4 MiB of new items, the Brotli decoder (a
	// window of 4 MiB in this payload), and the margin of liveHeap.
	if bound := keptBytes + 4<<20 + 12<<20; peak > bound {
		t.Errorf("the decode grows the heap by %d MiB, above %d MiB", peak>>20, bound>>20)
	}
	if kept > keptBytes+1<<20 {
		t.Errorf("the decode keeps %d MiB", kept>>20)
	}
	runtime.KeepAlive(c)
}

// cacheEnvelope is the local repository cache file of the CLI
// (renovate/lib/util/cache/repository/impl/base.ts:L80-L101) as
// encoding/json reads it: the reference of envelopeFields.
type cacheEnvelope struct {
	Repository *string `json:"repository"`
	Payload    *string `json:"payload"`
}

// TestEnvelopeFields checks that the envelope decode reads repository and
// payload as encoding/json reads them into cacheEnvelope (Spec 7.6 step 1,
// MEM-2): the case of a key, the last member of a field, null, escapes in
// the keys and in the strings, nested values with quotes and brackets, and
// the errors of the syntax and of the types.
func TestEnvelopeFields(t *testing.T) {
	for _, text := range []string{
		`{"repository":"a/b","payload":"QUJD"}`,
		` { "Repository" : "a/b" , "PAYLOAD" : "QU\/JD" , "x" : [ {"payload":"no"} , "]}\"" ] } `,
		`{"payload":"x","payload":"y","repository":null}`,
		`{"payload":"x","payload":null,"repository":"r","repository":"s"}`,
		`{"x":{"a":[1,2,{"b":"}"}]},"repository":"😀\ud83d","payload":"\\\"\/\b\f\n\r\té"}`,
		`{"payload":"\udc00x\ud800A"}`,
		`{"repoſitory":"a/b"}`,
		`null`,
		`{}`,
		`[1]`,
		`"s"`,
		`{"payload":1}`,
		`{"repository":{"a":1}}`,
		`{"payload":true,"payload":"x"}`,
		`{"payload":"x"`,
		`{"payload":"x"} {}`,
		``,
	} {
		var want cacheEnvelope
		wantErr := json.Unmarshal([]byte(text), &want)
		repo, payload, err := envelopeFields([]byte(text))
		if (err != nil) != (wantErr != nil) {
			t.Errorf("%s: error %v, encoding/json %v", text, err, wantErr)
			continue
		}
		if err != nil {
			continue
		}
		str := func(raw []byte) *string {
			if raw == nil {
				return nil
			}
			b, err := io.ReadAll(&jsonStringReader{s: raw})
			if err != nil {
				t.Fatal(err)
			}
			s := string(b)
			return &s
		}
		for name, c := range map[string][2]*string{"repository": {str(repo), want.Repository}, "payload": {str(payload), want.Payload}} {
			got, w := c[0], c[1]
			if (got == nil) != (w == nil) || got != nil && *got != *w {
				t.Errorf("%s: %s %v, encoding/json %v", text, name, got, w)
			}
		}
	}
}

// TestJSONStringReader checks the stream of a JSON string against
// encoding/json: each escape, surrogate pairs and lone surrogates, with
// reads of one byte.
func TestJSONStringReader(t *testing.T) {
	var all strings.Builder
	for i := range 128 {
		all.WriteRune(rune(i))
	}
	all.WriteString("é€😀 ")
	quoted, err := json.Marshal(all.String())
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{string(quoted), `"é😀\ud83dA\ude00\/\\\""`, `""`, `"\ud83d"`, `"\ud83d\n"`} {
		var want string
		if err := json.Unmarshal([]byte(q), &want); err != nil {
			t.Fatal(err)
		}
		raw := []byte(q[1 : len(q)-1])
		for _, r := range []io.Reader{&jsonStringReader{s: raw}, iotest.OneByteReader(&jsonStringReader{s: raw})} {
			got, err := io.ReadAll(r)
			if err != nil || string(got) != want {
				t.Errorf("%s: %q (%v), want %q", q, got, err, want)
			}
		}
	}
}

// TestCacheEnvelopeMemory checks the memory of the decode of a stored
// repository cache copy (Spec 7.6 step 2, MEM-2): the decode holds the
// stored copy and the envelope, and no copy of the Base64 text, also when
// the text has a JSON escape. Before, encoding/json made two copies of an
// escaped payload while the envelope was live (3 times the envelope), and
// io.ReadAll held two buffers of the envelope while it grew.
func TestCacheEnvelopeMemory(t *testing.T) {
	const size = 32 << 20 // depot.state.maxBytes (initial)
	var b bytes.Buffer
	b.WriteString(`{"repository":"` + fixtureRepo + `","payload":"\/`)
	b.Write(bytes.Repeat([]byte("A"), size))
	b.WriteString(`"}`)
	envelope := b.Bytes()
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	stored := enc.EncodeAll(envelope, nil)
	enc.Close()
	var derr error
	peak, _ := heapUse(func() { _, derr = DecodeEnvelope(envelope, fixtureRepo) })
	t.Logf("DecodeEnvelope of %d MiB: peak heap growth %d MiB", len(envelope)>>20, peak>>20)
	if derr == nil || !strings.Contains(derr.Error(), "not Brotli") {
		t.Fatalf("error %v", derr)
	}
	if peak > 8<<20 {
		t.Errorf("the decode of the envelope grows the heap by %d MiB", peak>>20)
	}
	envelope = nil
	b = bytes.Buffer{}
	// A key or a value of invalid UTF-8 (ADR-040): encoding/json writes
	// U+FFFD (3 bytes) for each byte of a key, also for a struct without
	// fields. Before, a key of 32 MiB took 277 MiB.
	for name, member := range map[string]string{"key": `"%s":0`, "value": `"x":"%s"`} {
		ff := strings.Replace(`{"repository":"`+fixtureRepo+`",`+member+`,"payload":"AAAA"}`, "%s", strings.Repeat("\xff", size), 1)
		data := []byte(ff)
		live := liveHeap(func() { _, derr = DecodeEnvelope(data, fixtureRepo) })
		t.Logf("DecodeEnvelope with a %s of invalid UTF-8: live heap growth %d KiB", name, live>>10)
		if derr == nil || !strings.Contains(derr.Error(), "the payload does not decode") && !strings.Contains(derr.Error(), "not Brotli") {
			t.Fatalf("error %v", derr)
		}
		if live > 1<<20 {
			t.Errorf("the decode of an envelope with a %s of invalid UTF-8 grows the heap by %d MiB", name, live>>20)
		}
	}
	peak, _ = heapUse(func() { _, derr = DecodeCache(stored, fixtureRepo) })
	t.Logf("DecodeCache of %d KiB: peak heap growth %d MiB", len(stored)>>10, peak>>20)
	if derr == nil || !strings.Contains(derr.Error(), "not Brotli") {
		t.Fatalf("error %v", derr)
	}
	// The envelope, and the buffers of the zstd decoder.
	if bound := int64(size + 16<<20); peak > bound {
		t.Errorf("the decode of the stored copy grows the heap by %d MiB, above %d MiB", peak>>20, bound>>20)
	}
	runtime.KeepAlive(stored)
}
