package github

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/platform"
)

// maxBody is the largest body that the webhook accepts (Spec 4.5.1 step 1).
const maxBody = 25 << 20

// fill returns a body of at most maxBody bytes with as many units as fit.
func fill(before, unit, after string) []byte {
	b := make([]byte, 0, maxBody)
	b = append(append(b, before...), unit...)
	for len(b)+1+len(unit)+len(after) <= maxBody {
		b = append(append(b, ','), unit...)
	}
	return append(b, after...)
}

// long returns a body of maxBody bytes with one long run of c.
func long(before, c, after string) []byte {
	return []byte(before + strings.Repeat(c, (maxBody-len(before)-len(after))/len(c)) + after)
}

// parseCost parses body and gives the MiB that the event holds, and the MiB
// that Parse allocated in total. The second is an upper bound for what Parse
// held at one time.
func parseCost(event string, body []byte) (e platform.Event, err error, kept, total float64) {
	var before, after, held runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	e, err = Mapper{}.Parse(platform.Delivery{ID: "d", Event: event}, body)
	runtime.ReadMemStats(&after)
	runtime.GC()
	runtime.ReadMemStats(&held)
	runtime.KeepAlive(e)
	runtime.KeepAlive(body)
	mib := func(a, b uint64) float64 { return float64(int64(a-b)) / (1 << 20) }
	return e, err, mib(held.HeapAlloc, before.HeapAlloc), mib(after.TotalAlloc, before.TotalAlloc)
}

// TestHostilePayload: a payload of 25 MiB costs little more than its body,
// also when each byte of it is a value (Spec 4.5.3 "Limits of a payload").
// A push above a limit starts a run, and no other payload does.
func TestHostilePayload(t *testing.T) {
	const push = `{"ref":"refs/heads/main","after":"abc",` + repoMember + `,"commits":[`
	for _, tc := range []struct {
		name, event string
		body        []byte
		wantErr     string // "" for a push above a limit
	}{
		{"file names", EventPush, fill(push+`{"added":[`, `"a"`, `]}]}`), ""},
		{"commits", EventPush, fill(push, `{}`, `]}`), ""},
		{"commits that are no objects", EventPush, fill(push, `1`, `]}`), ""},
		{"file lists", EventPush, fill(push+`{`, `"added":["a"]`, `}]}`), ""},
		{"one file name", EventPush, long(push+`{"added":["`, `a`, `"]}]}`), ""},
		{"one file name that is not UTF-8", EventPush, long(push+`{"added":["`, "\xff", `"]}]}`), ""},
		{"branches", EventStatus, fill(`{"branches":[`, `{}`, `]}`), "list of the branches"},
		{"one branch", EventStatus, long(`{"branches":[{"name":"`, `a`, `"}]}`), "list of the branches"},
		{"action", EventIssues, long(`{"action":"`, `a`, `"}`), "more than 2097152 bytes"},
		{"number", EventIssues, long(`{"action":1`, `1`, `}`), "more than 2097152 bytes"},
		{"title", EventPullRequest, long(`{"pull_request":{"title":"`, `a`, `"}}`), "more than 2097152 bytes"},
		{"many texts below the limit", EventIssues, []byte(`{"action":"` + strings.Repeat("a", 1<<20) + `","issue":{"body":"` + strings.Repeat("a", 1<<20) + `"}}`), "more than 2097152 bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, err, kept, total := parseCost(tc.event, tc.body)
			t.Logf("%.1f MiB kept, %.1f MiB allocated", kept, total)
			if kept > 1 || total > 64 {
				t.Errorf("%.1f MiB kept and %.1f MiB allocated, want at most 1 and 64", kept, total)
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || len(err.Error()) > 256 {
					t.Errorf("error %.300v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || e.Push == nil || !e.Push.FilesDropped || !reflect.DeepEqual(e.Push.Commits, []platform.Commit{{}}) {
				t.Fatalf("error %v, push %+.300v", err, e.Push)
			}
			if got := mapEvent(e, knownView(), testBot, cfgWith("")); got[0].Rule != RulePushFailOpen {
				t.Errorf("the map gives %+v, want a run", got)
			}
		})
	}
}

// TestUnneededMember: a long text that the event does not need costs nothing
// and changes nothing, in each object of a payload (Spec 4.5.3 "Limits of a
// payload"). The users of GitHub choose many of them. The message of a commit
// has no limit in git, and a check suite has it.
func TestUnneededMember(t *testing.T) {
	const user = `{"login":"acme-user","id":9}`
	const common = `{"action":"a","sender":` + user + `,"installation":{"id":101,"account":` + user + `},"repository":{"id":5001,` +
		`"full_name":"acme/app","default_branch":"main","owner":` + user + `},`
	unneeded := `{"message":"` + strings.Repeat("m", maxMemberBytes) + `","nested":{"body":["b"]},`
	for event, rest := range map[string]string{
		EventCheckSuite:       `"check_suite":{"head_branch":"b","conclusion":"success","head_commit":{"author":` + user + `}}}`,
		EventPush:             `"ref":"r","after":"c","deleted":true,"commits":[{"added":["f"]},{"removed":[]}]}`,
		EventIssues:           `"issue":{"number":3,"user":` + user + `,"body":"b"},"changes":{"body":{"from":"a"}}}`,
		EventRepository:       `"changes":{"default_branch":{"from":"master"}}}`,
		EventStatus:           `"state":"success","branches":[{"name":"b","commit":{"sha":"c"}},{"name":"d"}]}`,
		EventSecurityAdvisory: `"security_advisory":{"severity":"high"}}`,
		EventPullRequest: `"pull_request":{"number":7,"user":` + user + `,"head":{"ref":"renovate/x","repo":{"id":1}},"state":"closed","merged":true,` +
			`"merge_commit_sha":"c","body":"new","title":"t","html_url":"u","created_at":"2026-11-28T10:21:44Z","updated_at":"2026-11-28T10:21:44Z",` +
			`"merged_at":"2026-11-28T10:21:44Z"},"changes":{"body":{"from":"old"},"title":{"from":"t"}},"label":{"name":"l"}}`,
	} {
		want, err := Mapper{}.Parse(platform.Delivery{ID: "d", Event: event}, []byte(common+rest))
		if err != nil {
			t.Fatal(err)
		}
		body := common + strings.ReplaceAll(rest, "{", unneeded)
		if event == EventRepository { // the common objects, for one event
			body = strings.ReplaceAll(common+rest, "{", unneeded)
		}
		got, err, _, total := parseCost(event, []byte(body))
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: error %v, event %+v\nwant %+v", event, err, got, want)
		}
		if total > 1 {
			t.Errorf("%s: %.1f MiB allocated, want at most 1", event, total)
		}
	}
}

// TestRepeatedMember: a payload that has a member many times costs little more
// than its body, and the last value counts (Spec 4.5.3 "Limits of a payload").
func TestRepeatedMember(t *testing.T) {
	for name, body := range map[string][]byte{
		"an object":            fill(`{`, `"sender":{"login":"a"}`, `,"sender":{"login":"z"}}`),
		"a value in an object": fill(`{"sender":{`, `"login":"a"`, `,"login":"z"}}`),
	} {
		e, err, _, total := parseCost(EventIssues, body)
		if err != nil || e.Sender.Login != "z" {
			t.Errorf("%s: error %v, sender %.100q, want z", name, err, e.Sender.Login)
		}
		if total > 1 {
			t.Errorf("%s: %.1f MiB allocated, want at most 1", name, total)
		}
	}
}

const repoMember = `"repository":{"id":5001,"full_name":"acme/app","default_branch":"main","owner":{"login":"acme"}}`

// TestPushLimits: a push at a limit keeps all its names, and one more drops
// them (Spec 4.5.3 "Limits of a payload"). It also shows the most that an
// event can hold.
func TestPushLimits(t *testing.T) {
	const maxNames, maxText, maxCommits = 100_000, 4 << 20, 2048
	push := func(commits, lists, names int, name string) []byte {
		list := `["` + strings.Repeat(name+`","`, names-1) + name + `"]`
		return []byte(`{"commits":[{"added":` + list + strings.Repeat(`,"removed":["x"]`, lists) + `}` + strings.Repeat(`,{"added":[]}`, commits-1) + `]}`)
	}
	// 40 characters for each name: with the quotes 4,200,000 bytes, more than 4 MiB.
	name := strings.Repeat("n", 40)
	for _, tc := range []struct {
		name string
		body []byte
		want int // the number of the names; 0 for dropped
	}{
		{"100,000 names", push(1, 0, maxNames, name[:37]), maxNames},
		{"100,001 names", push(1, 1, maxNames, name[:37]), 0},
		{"4 MiB of names", push(1, 0, 4, strings.Repeat("n", maxText/4-2)), 4},
		{"4 MiB of names and one", push(1, 1, 4, strings.Repeat("n", maxText/4-2)), 0},
		{"4 MiB that are not UTF-8", push(1, 0, 1, strings.Repeat("\xff", maxText-2)), 1},
		{"2,048 commits", push(maxCommits, 0, 1, name), 1},
		{"2,049 commits", push(maxCommits+1, 0, 1, name), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, err, kept, total := parseCost(EventPush, tc.body)
			t.Logf("%.1f MiB kept, %.1f MiB allocated", kept, total)
			if err != nil {
				t.Fatal(err)
			}
			got := 0
			for _, c := range e.Push.Commits {
				got += len(c.Added) + len(c.Removed)
			}
			if got != tc.want || e.Push.FilesDropped != (tc.want == 0) {
				t.Errorf("%d names, dropped %v, want %d", got, e.Push.FilesDropped, tc.want)
			}
			if kept > 10 {
				t.Errorf("the event holds %.1f MiB, want at most 10", kept)
			}
		})
	}
}

// TestStatusLimit: a status has at most 100 branches (Spec 4.5.3 "Limits of a
// payload").
func TestStatusLimit(t *testing.T) {
	for _, n := range []int{100, 101} {
		body := `{"branches":[` + strings.Repeat(`{"name":"b"},`, n-1) + `{"name":"b"}]}`
		e, err := Mapper{}.Parse(platform.Delivery{Event: EventStatus}, []byte(body))
		if ok := err == nil && len(e.Status.Branches) == n; ok != (n == 100) {
			t.Errorf("%d branches: error %v", n, err)
		}
	}
}

// TestLargestEdit: the edit of the longest text that GitHub allows, 65,536
// characters with 12 bytes of JSON each, is below the limit of the other
// members (Spec 4.5.3 "Limits of a payload").
func TestLargestEdit(t *testing.T) {
	text := strings.Repeat(`\ud801\udc00`, 65_536)
	want := strings.Repeat("\U00010400", 65_536)
	for event, member := range map[string]string{EventPullRequest: "pull_request", EventIssues: "issue"} {
		body := `{"action":"edited","` + member + `":{"number":1,"body":"` + text + `"},"changes":{"body":{"from":"` + text + `"}},` + repoMember + `}`
		e, err := Mapper{}.Parse(platform.Delivery{Event: event}, []byte(body))
		if err != nil {
			t.Errorf("%s: %v", event, err)
			continue
		}
		var now, from string
		if event == EventIssues {
			now, from = e.Issue.Body, *e.Issue.BodyFrom
		} else {
			now, from = e.PullRequest.Body, *e.PullRequest.BodyFrom
		}
		if now != want || from != want {
			t.Errorf("%s: the texts have %d and %d bytes, want %d", event, len(now), len(from), len(want))
		}
	}
}

// TestPayloadErrorHidesValue: the error of a wrong type names the member and
// has no part of the value, which a user of GitHub can choose.
func TestPayloadErrorHidesValue(t *testing.T) {
	_, err := Mapper{}.Parse(platform.Delivery{Event: strings.Repeat("e", 1000)},
		[]byte(`{"pull_request":{"number":7,"head":{"ref":`+strings.Repeat("123456789", 1000)+`}}}`))
	want := "github: reading the " + strings.Repeat("e", 64) + " payload: the member pull_request has a wrong type (head.ref)"
	if err == nil || err.Error() != want {
		t.Errorf("error %.300v, want %s", err, want)
	}
}

// FuzzPayload compares the walk over a payload with encoding/json: items for
// each value, and pushCommits for a list of commits.
func FuzzPayload(f *testing.F) {
	for _, s := range []string{
		`{}`, `[]`, ` { } `, "\t[\r\n]", `[1]`, `[-1.5e+3 , true,false,null,"" ]`, `{"a":1}`, `{ "a" : 1 , "b" : [ ] }`,
		`{"a":"}","b":"]\"","c":"\\","\"d":{"e":[[],{}]}}`, `{"a":1,"a":{"b":2}}`, `[[["x"]],[{"y":"\u005d"}]]`, `"text"`, `12`, `null`,
		`[{"added":["a","b\u0041\n"],"modified":[],"removed":null},{"id":"x"},{}]`,
		`[{"added":["a"],"added":["b"]},{"removed":[null]},null]`, `[{"added":["\ud800","` + "\xff\xfe" + `é"]}]`,
		`[{"message":"\"added\":[\"x\"]","added":["y"]}]`, `[{"added":[1]}]`, `[{"added":{"a":["x"]}}]`, `[["added",["x"]]]`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, text []byte) {
		if !json.Valid(text) {
			return
		}
		text = bytes.Trim(text, " \t\r\n")
		checkItems(t, text)

		var want []map[string]json.RawMessage
		if json.Unmarshal(text, &want) != nil {
			return // not a list of objects
		}
		commits, ok := pushCommits(text)
		if !ok {
			var lists []map[string][]*string
			if json.Unmarshal(text, &lists) == nil {
				t.Fatalf("%q: the lists are dropped", text)
			}
			return
		}
		if len(commits) != len(want) {
			t.Fatalf("%q: %d commits, want %d", text, len(commits), len(want))
		}
		for i, c := range commits {
			has := false
			for name, got := range map[string][]string{"added": c.Added, "modified": c.Modified, "removed": c.Removed} {
				var list []string
				isList := bytes.HasPrefix(want[i][name], []byte("["))
				if isList {
					if err := json.Unmarshal(bytes.ToValidUTF8(want[i][name], []byte("?")), &list); err != nil {
						t.Fatalf("%q: %s: %v", text, name, err)
					}
				}
				if !slices.Equal(got, list) {
					t.Errorf("%q: %s of commit %d is %q, want %q", text, name, i, got, list)
				}
				has = has || isList
			}
			if c.HasFileLists != has {
				t.Errorf("%q: HasFileLists of commit %d is %v", text, i, c.HasFileLists)
			}
		}
	})
}

// checkItems compares items with encoding/json for text and each value in it.
func checkItems(t *testing.T, text []byte) {
	t.Helper()
	var object map[string]json.RawMessage
	var list []json.RawMessage
	switch text[0] {
	case '{':
		if err := json.Unmarshal(text, &object); err != nil {
			t.Fatal(err)
		}
	case '[':
		if err := json.Unmarshal(text, &list); err != nil {
			t.Fatal(err)
		}
	}
	var values []json.RawMessage
	members := map[string]json.RawMessage{}
	for name, value := range items(text) {
		values = append(values, value)
		if text[0] == '{' {
			var s string
			if err := json.Unmarshal([]byte(`"`+string(name)+`"`), &s); err != nil {
				t.Fatalf("%q: the name %q: %v", text, name, err)
			}
			members[s] = value
		}
		checkItems(t, value)
	}
	equal := func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }
	if text[0] == '{' && len(object) > 0 && !reflect.DeepEqual(members, object) || text[0] != '{' && !slices.EqualFunc(values, list, equal) {
		t.Fatalf("%q: items gives %q", text, values)
	}
}

// TestFileMatcher: the sets of fileMatcher give the result of the pattern
// rule of Spec 4.5.3 for each name.
func TestFileMatcher(t *testing.T) {
	paths := []string{"web/deps.txt", "[odd]", "a*b"}
	patterns := []string{
		"exact.lock", "dir/exact.lock", "*", "*.x", "x.*", "a*b*c", "a*a", "dir/*", "dir/*/z.lock", "*/z", "?.y", "q?", "[ab]*.l", `\*x`,
		`e\*`, "[", "a[", "", "tail/", "/", ".",
	}
	names := []string{"", ".", "/", "a", "aa", "aba", "abc", "a.x", ".x", "x.", "x.x", "ab", "axbxc", "c/a/b/c", "*x", "e*", "e*/x", "b1.l", "x/b1.l", "z", "x/z", "x/y/z",
		"dir/a/z.lock", "dir/a/b/z.lock", "dir/z.lock", "tail/", "tail", "x/", "[", "a[", "[odd]", "a*b", "q1", "é.y", "\xff.y", "web/deps.txt", "x/web/deps.txt"}
	for _, p := range slices.Concat(patterns, PackageFilePatterns) {
		for _, r := range []string{"", "1", "a.b", "a/b"} {
			name := strings.ReplaceAll(p, "*", r)
			names = append(names, name, "sub/"+name, name+"~", "~"+name, strings.ToUpper(name))
		}
	}
	rule := func(p, name string) bool {
		if !strings.Contains(p, "/") {
			name = path.Base(name)
		}
		ok, err := path.Match(p, name)
		return err == nil && ok
	}
	for _, p := range slices.Concat(patterns, PackageFilePatterns) {
		m := newFileMatcher(paths, []string{p})
		for _, name := range names {
			if got, want := m.match(name), slices.Contains(paths, name) || rule(p, name); got != want {
				t.Errorf("pattern %q, name %q: %v, want %v", p, name, got, want)
			}
		}
	}
	all := newFileMatcher(paths, patterns[:2], PackageFilePatterns)
	for _, name := range names {
		want := slices.Contains(paths, name) || slices.ContainsFunc(slices.Concat(patterns[:2], PackageFilePatterns), func(p string) bool { return rule(p, name) })
		if got := all.match(name); got != want {
			t.Errorf("name %q: %v, want %v", name, got, want)
		}
	}
}

// TestPushMatchTime: the largest push against the largest report needs less
// than 1 s of the CPU (Spec 4.5.3 "Limits of a payload"). No name matches,
// so the map reads each of them.
func TestPushMatchTime(t *testing.T) {
	view := knownView()
	for i := range 10_000 { // the maximum of ingest
		view.PackageFiles = append(view.PackageFiles, fmt.Sprintf("services/%028d", i))
	}
	push := pushEvent("refs/heads/main", "human")
	for i := range maxPushNames {
		c := &push.Push.Commits[0]
		c.Modified = append(c.Modified, fmt.Sprintf("services/%027dx", i))
	}
	cfg := cfgWith(platform.PushTriggerPackageFiles)
	for i := range 50 {
		cfg.PushExtraPatterns = append(cfg.PushExtraPatterns, fmt.Sprintf("services/*/%d.lock", i), fmt.Sprintf("*.extra%d", i))
	}
	var rule string
	used := cpuTime(t, func() { rule = mapEvent(push, view, testBot, cfg)[0].Rule })
	t.Logf("%v", used)
	if rule != RulePushOtherPaths {
		t.Fatalf("rule %s", rule)
	}
	if used > time.Second {
		t.Errorf("the match took %v of the CPU, want at most 1 s", used)
	}
}

// cpuTime is the time that f uses the CPU. The load of the machine does not
// change it much.
func cpuTime(t *testing.T, f func()) time.Duration {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	now := func() time.Duration {
		var u syscall.Rusage
		const thread = 1 // RUSAGE_THREAD of Linux
		if err := syscall.Getrusage(thread, &u); err != nil {
			t.Skipf("no CPU time of a thread: %v", err)
		}
		return time.Duration(u.Utime.Nano() + u.Stime.Nano())
	}
	start := now()
	f()
	return now() - start
}
