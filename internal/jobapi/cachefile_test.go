package jobapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
)

// checkCacheFileByMap is the check with encoding/json. It copies each key
// and each value, so it only serves as the reference of checkCacheFile.
func checkCacheFileByMap(data []byte, fullName string) error {
	if len(bytes.TrimSpace(data)) == 0 {
		return invalidBody{msg: "the repository cache is empty"}
	}
	d := json.NewDecoder(bytes.NewReader(data))
	var rec map[string]json.RawMessage
	if err := d.Decode(&rec); err != nil || rec == nil {
		return invalidBody{msg: "the repository cache is not a JSON object"}
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return invalidBody{msg: "the repository cache has data after the JSON object"}
	}
	if _, err := strconv.ParseInt(string(bytes.TrimSpace(rec["revision"])), 10, 64); err != nil {
		return invalidBody{msg: "revision is not an integer"}
	}
	for _, name := range []string{"repository", "payload", "fingerprint", "hash"} {
		var v string
		raw, ok := rec[name]
		switch {
		case !ok:
			return invalidBody{msg: name + " is absent"}
		case json.Unmarshal(raw, &v) != nil || string(raw) == "null":
			return invalidBody{msg: name + " is not a string"}
		case name == "repository" && !strings.EqualFold(v, fullName):
			return invalidBody{msg: "repository is not the repository of the job"}
		case name == "payload" && v == "":
			return invalidBody{msg: "payload is empty"}
		}
	}
	return nil
}

// TestCheckCacheFileAsEncodingJSON checks that checkCacheFile gives the
// answer of encoding/json (Spec 7.5 check 6) for files that are near to a
// correct one: other spellings of a name or a value, more members before
// and after, white space, and a cut or changed byte.
func TestCheckCacheFileAsEncodingJSON(t *testing.T) {
	const repo = "coderpunch/k-s"
	r := rand.New(rand.NewPCG(7, 5))
	pick := func(s ...string) string { return s[r.IntN(len(s))] }
	names := []string{`"revision"`, `"repository"`, `"fingerprint"`, `"payload"`, `"hash"`}
	good := []string{`13`, `"` + repo + `"`, `"f"`, `"p"`, `"h"`}
	member := func(i int) string {
		name, value := names[i], good[i]
		if r.IntN(4) == 0 {
			name = pick(strings.ToUpper(name), `"\u0070ayload"`, `"\u0072\u0065\u0076\u0069\u0073\u0069\u006f\u006e"`,
				`"ha\u0073h"`, `"ha\/sh"`, `"payload\u0000"`, `"payload "`, `"\ud800"`, `"\u0048ash"`, `""`,
				`"`+strings.Repeat("a", 80)+`\u0061"`, "\"\xff\"")
		}
		if r.IntN(4) == 0 {
			value = pick(`""`, `null`, `true`, `-7`, `-0`, `1.0`, `1e2`, `9223372036854775807`, `9223372036854775808`,
				`-9223372036854775808`, `100000000000000000000000`, `"13"`, `[{"hash":"x"},[]]`, `{"payload":"}\"]"}`,
				`"CODERPUNCH/\u212a-\u017f"`, "\"coderpunch/\u212a-\u017f\"", `"\u0063oderpunch\/k-s"`, `"coderpunch/k-s\u0000"`,
				`"`+strings.Repeat(`\u0063`, 60)+`"`, "\"\xff\"", `"\\"`, `"\""`, `{}`, `[]`, `"\ud83d\ude00"`)
		}
		sp := func() string { return pick("", "", "", " ", "\n\t", "\r") }
		return sp() + name + sp() + ":" + sp() + value + sp()
	}
	results := map[string]int{}
	for range 60_000 {
		var m []string
		for _, i := range r.Perm(len(names)) {
			if r.IntN(12) > 0 {
				m = append(m, member(i))
			}
		}
		for range r.IntN(3) {
			m = append(m, member(r.IntN(len(names))))
		}
		file := []byte(pick("", "", " ", "\ufeff", "\u00a0", "[") + "{" + strings.Join(m, ",") + pick("}", "}", "}", "} \n", "}{}", "},", "", "}\u00a0", ",}"))
		if r.IntN(6) == 0 {
			i := r.IntN(len(file))
			file[i] = pick("\"", "\\", "{", "}", "[", "]", ",", ":", "0", "\x00", " ")[0]
		}
		if r.IntN(12) == 0 {
			file = file[:r.IntN(len(file)+1)]
		}
		got, want := fmt.Sprint(checkCacheFile(file, repo)), fmt.Sprint(checkCacheFileByMap(file, repo))
		if got != want {
			t.Fatalf("%q: %s, want %s", file, got, want)
		}
		results[got]++
	}
	if len(results) != 15 || results["<nil>"] < 500 {
		t.Errorf("the files give only %d results: %v", len(results), results)
	}
}

// hostileCache is a repository cache file of a given size. end makes it a
// JSON object ("}"), or not.
type hostileCache struct {
	name string
	end  string
	fill func(b []byte, n int) []byte // adds members to b, at most n bytes in all
}

func (c hostileCache) file(repo string, n int) []byte {
	b := make([]byte, 0, n)
	b = fmt.Appendf(b, `{"revision":13,"repository":%q,"fingerprint":"f","payload":"p","hash":"h"`, repo)
	b = c.fill(b, n-len(c.end))
	b = append(b, bytes.Repeat([]byte(" "), n-len(b)-len(c.end))...)
	return append(b, c.end...)
}

// repeated adds part as often as it fits.
func repeated(part string) func([]byte, int) []byte {
	return func(b []byte, n int) []byte {
		return append(b, bytes.Repeat([]byte(part), (n-len(b))/len(part))...)
	}
}

// longText adds one member: text is its key or its value.
func longText(before string, text func(n int) []byte, after string) func([]byte, int) []byte {
	return func(b []byte, n int) []byte {
		b = append(b, before...)
		return append(append(b, text(n-len(b)-len(after))...), after...)
	}
}

func many(c string) func(int) []byte {
	return func(n int) []byte { return bytes.Repeat([]byte(c), n/len(c)) }
}

// noise returns n random bytes that a JSON string can hold as they are:
// zstd stores them almost without a saving.
func noise(n int) []byte {
	r := rand.New(rand.NewPCG(uint64(n), 1))
	b := make([]byte, n)
	for i := range b {
		for b[i] < 0x20 || b[i] == '"' || b[i] == '\\' {
			b[i] = byte(r.Uint32())
		}
	}
	return b
}

// words returns n bytes that zstd stores as they are too, but that the
// compression of PostgreSQL makes about 30 % smaller: words of 4 bytes, and
// 7 of 10 are equal to one of the last 899 words.
func words(n int) []byte {
	r := rand.New(rand.NewPCG(uint64(n), 2))
	b := noise(n)
	for i := 4; i+4 <= n; i += 4 {
		if r.IntN(10) < 7 {
			copy(b[i:i+4], b[i-4*(1+r.IntN(min(i/4, 899))):])
		}
	}
	return b
}

// hostileCaches has a file for each path of the check. The first four are
// also the worst files of the steps after it: a file that zstd cannot
// compress, one that it can, and two that the check refuses.
var hostileCaches = []hostileCache{
	{"random payload", "}", longText(`,"payload":"`, noise, `"`)},
	{"different members", "}", func(b []byte, n int) []byte {
		for i := 0; len(b) < n-16; i++ {
			b = fmt.Appendf(b, `,"_%x":0`, i)
		}
		return b
	}},
	{"no end", "x", repeated(`,"abcd":1`)},
	{"data after the object", "} 1", repeated(`,"abcd":1`)},
	{"equal members", "}", repeated(`,"abcd":1`)},
	{"escaped members", "}", repeated(`,"\u0061":1`)},
	{"one key", "}", longText(`,"`, many("\xff"), `":1`)},
	{"deep lists", "}", repeated(`,"x":` + strings.Repeat("[", 9000) + strings.Repeat("]", 9000))},
	{"long revision", "}", longText(`,"revision":1`, many("0"), "")},
	{"long repository", "}", longText(`,"repository":"`, many("a"), `"`)},
}

// valid reports whether the job API takes the file.
func (c hostileCache) valid() bool {
	return c.end == "}" && c.name != "long revision" && c.name != "long repository"
}

// TestCheckCacheFileMemory checks Spec 7.5: the check of a repository cache
// file makes no copy that grows with the file. TestCacheUploadMemory has
// files of the largest size.
func TestCheckCacheFileMemory(t *testing.T) {
	if !logstoretest.ExactHeap(t) {
		return
	}
	const size = 4 << 20
	for _, c := range hostileCaches {
		data := c.file("coderpunch/hostile", size)
		start := allocated()
		err := checkCacheFile(data, "coderpunch/hostile")
		total := allocated() - start
		peak := logstoretest.PeakHeap(func() { _ = checkCacheFile(data, "coderpunch/hostile") })
		runtime.KeepAlive(data)
		t.Logf("%s: %d bytes, %v, peak %d KiB, allocated %d KiB", c.name, len(data), err, peak>>10, total>>10)
		if (err == nil) != c.valid() || len(data) != size {
			t.Errorf("%s: %d bytes, %v", c.name, len(data), err)
		}
		if peak > 256<<10 {
			t.Errorf("%s: the check holds %d KiB", c.name, peak>>10)
		}
		// PeakHeap can miss a copy that lives for a short time. Only the
		// check of escaped names makes copies, one small copy at a time.
		if total > 1<<20 && c.name != "escaped members" {
			t.Errorf("%s: the check allocates %d KiB", c.name, total>>10)
		}
	}
}
