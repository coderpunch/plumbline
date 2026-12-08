package ingest

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/metrics"
)

// TestDecodeLimits checks the strict decoder of Spec 7.6 step 2: a depth
// of 64 levels, unknown fields kept for the caller to ignore, each string
// cut at 64 KiB on a UTF-8 boundary, no data after the value.
func TestDecodeLimits(t *testing.T) {
	ok := strings.Repeat("[", 64) + strings.Repeat("]", 64)
	if _, err := Decode([]byte(ok)); err != nil {
		t.Errorf("depth 64: %v", err)
	}
	deep := strings.Repeat("[", 65) + strings.Repeat("]", 65)
	if _, err := Decode([]byte(deep)); !errors.Is(err, errTooDeep) {
		t.Errorf("depth 65: %v", err)
	}
	long := strings.Repeat("é", MaxStringBytes) // 2 bytes each
	v, err := Decode([]byte(`{"a":"` + long + `","b":1}`))
	if err != nil {
		t.Fatal(err)
	}
	obj := v.(Object)
	s, _ := obj.String("a")
	if len(s) > MaxStringBytes || len(s) < MaxStringBytes-1 || !strings.HasPrefix(long, s) {
		t.Errorf("cut to %d bytes", len(s))
	}
	if b, _ := obj.Get("b"); b.(json.Number) != "1" {
		t.Errorf("b %v", b)
	}
	if _, err := Decode([]byte(`{} {}`)); err == nil {
		t.Error("trailing data accepted")
	}
	if _, err := Decode([]byte(`{"a":`)); err == nil {
		t.Error("truncated JSON accepted")
	}
}

// TestRedact is UT-13 (the pattern redaction of artifact errors): the
// patterns of the artifact error redaction of Spec 7.6 (EE-079).
func TestRedact(t *testing.T) {
	cases := map[string]string{
		"fetch https://user:secret@registry.example.com/x": "fetch https://**redacted**@registry.example.com/x",
		"git clone https://x-access-token:abc@github.com":  "git clone https://**redacted**@github.com",
		"Authorization: Bearer abc.def":                    "Authorization: **redacted**",
		`"authorization":"token xyz"`:                      `"authorization":"**redacted**"`,
		"//registry/:_authToken=npm_secret more":           "//registry/:_authToken=**redacted** more",
		"password=hunter2&user=x":                          "password=**redacted**&user=x",
		"url?token=abc123":                                 "url?token=**redacted**",
		"key ghp_ABCdef123 and ghs_x1":                     "key **redacted** and **redacted**",
		"github_pat_11ABC_def":                             "**redacted**",
		"gho_a ghu_b ghr_c":                                "**redacted** **redacted** **redacted**",
		"nothing secret here":                              "nothing secret here",
	}
	for in, want := range cases {
		if got := Redact(in); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
}

const sampleLog = `{"name":"renovate","level":30,"msg":"Repository started","repository":"coderpunch/ing"}
{"name":"renovate","level":20,"msg":"HTTP statistics","urls":{},"hosts":{"api.github.com":{"count":12,"reqAvgMs":10},"Registry.NPMjs.org":{"count":3},"BAD_HOST!":{"count":1},"x.org":{"count":-1},"y.org":{"count":"7"}},"requests":15}
{"name":"renovate","level":20,"msg":"HTTP cache statistics","https://api.github.com":{"/repos/a":{"hit":2,"miss":1},"/repos/b":{"hit":1}},"logContext":"x"}
{"name":"renovate","level":20,"msg":"Datasource cache statistics","npm":{"https://registry.npmjs.org":{"hit":5,"miss":2,"set":2,"skip":0}},"repository":"coderpunch/ing"}
{"name":"renovate","level":30,"msg":"PR created","pr":1}
{"name":"renovate","level":30,"msg":"PR created","pr":2}
{"name":"renovate","level":30,"msg":"Issue created"}
{"name":"renovate","level":20,"msg":"Comment added"}
{"name":"renovate","level":20,"msg":"PR created: not this one"}
{"name":"renovate","level":40,"msg":"artifactErrors","branch":"renovate/lodash","artifactErrors":[{"lockFile":"package-lock.json","fileName":"package-lock.json","stderr":"npm ERR! https://user:secret@registry.example.com token=abc ghp_ABCDEF123"}]}
not json but has PR created
{"name":"renovate","level":30,"msg":"Repository finished","status":"activated","result":"done","durationMs":12345,"exitCode":0}
`

// TestScanLog checks the lines that the ingest reads from the debug log
// (Spec 7.6 "Inputs", Spec 6.10) and the limits of the HTTP statistics.
func TestScanLog(t *testing.T) {
	f, err := scanLog(strings.NewReader(sampleLog), false)
	if err != nil {
		t.Fatal(err)
	}
	if f.finished == nil || f.finished.status != "activated" || f.finished.result != "done" {
		t.Errorf("finished %+v", f.finished)
	}
	want := []hostCount{{"api.github.com", 12}, {"registry.npmjs.org", 3}}
	if len(f.httpRequests) != 2 || f.httpRequests[0] != want[0] || f.httpRequests[1] != want[1] {
		t.Errorf("http requests %+v", f.httpRequests)
	}
	if len(f.revalidated) != 1 || f.revalidated[0] != (hostCount{"api.github.com", 3}) {
		t.Errorf("revalidated %+v", f.revalidated)
	}
	if len(f.datasource) != 3 || f.datasource[0] != (dsCount{"npm", "registry.npmjs.org", "hit", 5}) {
		t.Errorf("datasource %+v", f.datasource)
	}
	if f.contentCreated != 4 {
		t.Errorf("content created %d", f.contentCreated)
	}
	errs := f.artifactErrors["renovate/lodash"]
	if len(errs) != 1 || errs[0].FileName != "package-lock.json" ||
		errs[0].Stderr != "npm ERR! https://**redacted**@registry.example.com token=**redacted** **redacted**" {
		t.Errorf("artifact errors %+v", errs)
	}
	if len(f.warnings) < 3 {
		t.Errorf("warnings %v", f.warnings)
	}

	only, err := scanLog(strings.NewReader(sampleLog), true)
	if err != nil {
		t.Fatal(err)
	}
	if only.finished == nil || only.httpRequests != nil || only.contentCreated != 0 || len(only.errorBranches) != 0 {
		t.Errorf("stdout scan reads more than Repository finished: %+v", only)
	}
}

// TestArtifactErrorCutUserinfo checks Spec 7.6 "Artifact errors (EE-079)":
// artifact_errors is redacted and at most 64 KiB for each stderr. The
// decoder of step 2 cuts each string at 64 KiB before the redaction, so a
// cut inside the user information of a URL leaves no closing @; no byte of
// the password may stay in the stored value.
func TestArtifactErrorCutUserinfo(t *testing.T) {
	const password = "secretpassword"
	tail := " https://user:" + password + "@example.com/repo.git"
	for keep := 1; keep < len(" https://user:"+password+"@"); keep++ {
		// The cut of step 2 falls after keep bytes of tail.
		head := strings.Repeat("a", MaxStringBytes-keep)
		value := head + tail
		line := fmt.Sprintf(`{"msg":"artifactErrors","branch":"b","artifactErrors":[{"fileName":%q,"stderr":%q}]}`,
			value, value) + "\n"
		f, err := scanLog(strings.NewReader(line), false)
		if err != nil {
			t.Fatal(err)
		}
		errs := f.artifactErrors["b"]
		if len(errs) != 1 {
			t.Fatalf("keep %d: artifact errors %d", keep, len(errs))
		}
		for name, got := range map[string]string{"fileName": errs[0].FileName, "stderr": errs[0].Stderr} {
			if len(got) > MaxStringBytes {
				t.Errorf("keep %d: %s has %d bytes, above 64 KiB", keep, name, len(got))
			}
			if !strings.HasPrefix(got, head) {
				t.Errorf("keep %d: %s lost the text before the URL", keep, name)
			}
			rest := got[len(head):]
			for i := 1; i <= len(password); i++ {
				if strings.Contains(rest, "user:"+password[:i]) || strings.Contains(rest, ":"+password[:i]) {
					t.Errorf("keep %d: %s holds %d bytes of the password: %q", keep, name, i, rest)
					break
				}
			}
			if strings.Contains(rest, "user") {
				t.Errorf("keep %d: %s holds the user name: %q", keep, name, rest)
			}
		}
	}
	// A string below the cut keeps an unterminated URL as it is: it was not cut.
	f, err := scanLog(strings.NewReader(`{"msg":"artifactErrors","branch":"b","artifactErrors":[{"fileName":"f","stderr":"see https://example.com"}]}`+"\n"), false)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.artifactErrors["b"][0].Stderr; got != "see https://example.com" {
		t.Errorf("short stderr %q", got)
	}
}

// TestArtifactErrorNUL checks Spec 7.6 "Artifact errors (EE-079)" and
// "Ingest steps" (ST-14): PostgreSQL refuses U+0000 in jsonb, so a NUL in
// fileName or stderr becomes U+FFFD in the redacted value, and a line whose
// branch holds a NUL is dropped with a warning; the write of
// job_result.artifact_errors cannot fail on it.
func TestArtifactErrorNUL(t *testing.T) {
	f, err := scanLog(strings.NewReader(`{"msg":"artifactErrors","branch":"b","artifactErrors":[{"fileName":"f\u0000","stderr":"a\u0000b"}]}
{"msg":"artifactErrors","branch":"b\u0000","artifactErrors":[{"fileName":"g","stderr":"c"}]}
`), false)
	if err != nil {
		t.Fatal(err)
	}
	errs := f.artifactErrors["b"]
	if len(errs) != 1 || errs[0].FileName != "f\uFFFD" || errs[0].Stderr != "a\uFFFDb" {
		t.Errorf("artifact errors %+v", errs)
	}
	if len(f.errorBranches) != 1 || len(f.artifactErrors) != 1 {
		t.Errorf("branches %q", f.errorBranches)
	}
	if !slices.ContainsFunc(f.warnings, func(w string) bool { return strings.Contains(w, "branch") }) {
		t.Errorf("no warning for the branch with U+0000: %v", f.warnings)
	}
}

// TestScanLogHostLimit checks the bound of 200 hosts (Spec 6.10) and the
// skip of a line above the line limit.
func TestScanLogHostLimit(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"msg":"HTTP statistics","hosts":{`)
	for i := range 250 {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`"h` + strings.Repeat("x", i%5) + uuid.NewString()[:8] + `.example":{"count":1}`)
	}
	b.WriteString("}}\n")
	b.WriteString(`{"msg":"PR created","x":"` + strings.Repeat("a", maxLineBytes) + `"}` + "\n")
	b.WriteString(`{"msg":"PR created"}` + "\n")
	f, err := scanLog(strings.NewReader(b.String()), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.httpRequests) != MaxHosts || f.contentCreated != 1 {
		t.Errorf("hosts %d, content %d", len(f.httpRequests), f.contentCreated)
	}
}

// TestCheck checks the column checks of Spec 7.6 "Job result (I-08)": a
// value that fails its check becomes NULL.
func TestCheck(t *testing.T) {
	g := New(Options{Log: slog.New(slog.DiscardHandler)})
	num := func(s string) any { return json.Number(s) }
	cases := []struct {
		name     string
		finished *finishedLine
		report   Object
		status   string // "" is NULL
		result   string
		duration int64 // -1 is NULL
	}{
		{"line wins", &finishedLine{"onboarding", "done", num("10")}, Object{{"status", "activated"}}, "onboarding", "done", 10},
		{"report status", nil, Object{{"status", "disabled"}}, "disabled", "", -1},
		{"bad status", &finishedLine{"weird", "done", num("1")}, nil, "", "done", 1},
		{"bad result", &finishedLine{"activated", "Done!", num("1")}, nil, "activated", "", 1},
		{"long result", &finishedLine{"activated", strings.Repeat("a", 41), nil}, nil, "activated", "", -1},
		{"duration range", &finishedLine{"activated", "done", num("86400001")}, nil, "activated", "done", -1},
		{"duration float", &finishedLine{"activated", "done", num("1.5")}, nil, "activated", "done", -1},
		{"duration negative", &finishedLine{"activated", "done", num("-1")}, nil, "activated", "done", -1},
		{"result number", &finishedLine{"activated", num("1"), nil}, nil, "activated", "", -1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &logFacts{finished: c.finished, artifactErrors: map[string][]artifactError{}}
			res := g.check(Input{Report: c.report, DebugLog: true}, f, g.o.Log)
			str := func(p *string) string {
				if p == nil {
					return ""
				}
				return *p
			}
			d := int64(-1)
			if res.durationMS != nil {
				d = *res.durationMS
			}
			if str(res.cliStatus) != c.status || str(res.cliResult) != c.result || d != c.duration {
				t.Errorf("status %q result %q duration %d", str(res.cliStatus), str(res.cliResult), d)
			}
			if res.reportPresent != (c.report != nil) || res.contentCreated == nil || string(res.httpRequests) != "{}" {
				t.Errorf("%+v", res)
			}
		})
	}
	res := g.check(Input{}, &logFacts{}, g.o.Log)
	if res.contentCreated != nil || res.artifactErrors != nil {
		t.Error("without a debug log content_created must be NULL")
	}
}

// TestLabelCap checks the bound of distinct host values of each process
// (Spec 6.10: 100; the others count as other) behind the allowlist (Spec
// 10.4.1).
func TestLabelCap(t *testing.T) {
	c := newLabelCap(2, []string{"a", "b", "c"})
	if c.label("a") != "a" || c.label("b") != "b" || c.label("c") != "other" || c.label("a") != "a" ||
		c.label("d") != "other" {
		t.Error("label cap")
	}
}

// TestLabelAllowlist checks Spec 10.4.1: a host or registry_host label has
// only the hosts of the depot-http allowlist, api.github.com and github.com;
// a datasource label has only the datasource names of the pinned CLI. All
// other values become other, so a job cannot add label values, also not by
// filling the cap of Spec 6.10 first.
func TestLabelAllowlist(t *testing.T) {
	reg := prometheus.NewRegistry()
	m, err := metrics.NewAPI(reg, metrics.APISets{})
	if err != nil {
		t.Fatal(err)
	}
	g := New(Options{Metrics: m, Log: slog.New(slog.DiscardHandler),
		DepotHosts:  []config.DepotHost{{Host: "registry.npmjs.org"}, {Host: "nodejs.org"}},
		Datasources: []string{"npm", "github-tags"}})
	// A forged log first: 200 made-up hosts and 100 made-up datasources.
	forged := &logFacts{}
	for i := range MaxHosts {
		h := fmt.Sprintf("h%d.attacker.example", i)
		forged.httpRequests = append(forged.httpRequests, hostCount{host: h, count: 1})
		forged.revalidated = append(forged.revalidated, hostCount{host: h, count: 1})
	}
	for i := range maxLabelValues {
		forged.datasource = append(forged.datasource,
			dsCount{datasource: fmt.Sprintf("ds%d", i), registryHost: fmt.Sprintf("r%d.attacker.example", i), action: "hit", count: 1})
	}
	g.count(forged)
	g.count(&logFacts{
		httpRequests: []hostCount{{"api.github.com", 5}, {"github.com", 2}, {"registry.npmjs.org", 3}},
		revalidated:  []hostCount{{"api.github.com", 4}},
		datasource:   []dsCount{{"npm", "registry.npmjs.org", "hit", 7}, {"github-tags", "api.github.com", "miss", 1}},
	})
	got := map[string][]string{}
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		for _, mt := range mf.GetMetric() {
			var parts []string
			for _, l := range mt.GetLabel() {
				parts = append(parts, l.GetName()+"="+l.GetValue())
			}
			got[mf.GetName()] = append(got[mf.GetName()], strings.Join(parts, ",")+fmt.Sprintf(" %v", mt.GetCounter().GetValue()))
		}
	}
	want := map[string][]string{
		"plumbline_job_upstream_requests_total": {"host=api.github.com 5", "host=github.com 2", "host=other 200", "host=registry.npmjs.org 3"},
		"plumbline_job_http_revalidated_total":  {"host=api.github.com 4", "host=other 200"},
		"plumbline_job_datasource_cache_total": {
			"action=hit,datasource=npm,registry_host=registry.npmjs.org 7",
			"action=hit,datasource=other,registry_host=other 100",
			"action=miss,datasource=github-tags,registry_host=api.github.com 1"},
	}
	for name, w := range want {
		if strings.Join(got[name], "; ") != strings.Join(w, "; ") {
			t.Errorf("%s:\n got %v\nwant %v", name, got[name], w)
		}
	}
}

// retained runs fn and gives the growth of the live heap after fn and a
// garbage collection: the memory of what fn returns and keeps.
func retained(fn func() any) int64 {
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	v := fn()
	runtime.GC()
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(v)
	return int64(after.HeapAlloc) - int64(before.HeapAlloc)
}

// logScanLive bounds the live memory of the scan of a debug log (Spec 7.6
// step 2, Spec 10.2.3): the values of one decoded line (at most
// DecodeMaxMemory), the buffer of the line (a capacity of at most
// maxLineBytes, appendLine), and the kept facts (MaxArtifactErrorBytes and
// the other limits).
const logScanLive = DecodeMaxMemory + maxLineBytes + MaxArtifactErrorBytes

// logScanPeak bounds the peak growth of the heap that heapUse measures for
// the scan of a debug log: logScanLive and the garbage that the test GC
// leaves. heapUse reads HeapAlloc, which also counts garbage. With
// heapUseGOGC, the heap grows by 20 % of the live heap before a GC cycle
// starts, and under CPU load the concurrent mark of the cycle ends later,
// so the heap grows more (F1: with -race and 12 busy loops on 4 CPUs, a
// peak of up to 103 MiB for about 72 MiB of live values). The test allows
// 2 times heapUseGOGC as the measurement allowance.
const logScanPeak = logScanLive + logScanLive*2*heapUseGOGC/100

// scanPeak scans log with heapUse and gives the peak growth of the live
// heap.
func scanPeak(t *testing.T, log string) int64 {
	t.Helper()
	var err error
	peak, _ := heapUse(func() { _, err = scanLog(strings.NewReader(log), false) })
	if err != nil {
		t.Fatal(err)
	}
	return peak
}

// TestScanLogFactLimits checks the limits of the facts that the ingest
// keeps from all lines of a hostile debug log (Spec 7.6 step 2, ST-14): each
// line decodes in its own memory limit, and the kept artifact errors
// (MaxArtifactErrorBytes), datasource entries (maxDatasourceCounts) and
// warnings (maxLogWarnings) have limits of their own. Before the limits, 6
// lines of 1000000 empty artifact errors (a log of 17 MiB) kept 175 to 198
// MiB after the scan. The test measures the memory that the facts keep and
// the peak of the heap during the scan (logScanPeak).
func TestScanLogFactLimits(t *testing.T) {
	var b strings.Builder
	empties := strings.Repeat("{},", 1_000_000-1) + "{}"
	for i := range 6 {
		fmt.Fprintf(&b, `{"msg":"artifactErrors","branch":"b%d","artifactErrors":[%s]}`+"\n", i, empties)
	}
	log := b.String()
	if peak := scanPeak(t, log); peak > logScanPeak {
		t.Errorf("the scan of a log of %d MiB grows the heap by %d MiB, above %d MiB", len(log)>>20, peak>>20, logScanPeak>>20)
	} else {
		t.Logf("peak heap growth %d MiB", peak>>20)
	}
	var f *logFacts
	kept := retained(func() any {
		var err error
		f, err = scanLog(strings.NewReader(log), false)
		if err != nil {
			t.Fatal(err)
		}
		return f
	})
	runtime.KeepAlive(log)
	t.Logf("a log of %d MiB keeps %d MiB", len(log)>>20, kept>>20)
	if kept > 16<<20 {
		t.Errorf("the facts of a log of %d MiB keep %d MiB", len(log)>>20, kept>>20)
	}
	if f.errorBytes > MaxArtifactErrorBytes || f.errorBytes < MaxArtifactErrorBytes-64 {
		t.Errorf("artifact errors count %d bytes", f.errorBytes)
	}
	if !slices.ContainsFunc(f.warnings, func(w string) bool { return strings.Contains(w, "more than 4 MiB of artifact errors") }) {
		t.Errorf("no warning for the limit of the artifact errors: %v", f.warnings)
	}
	m := make(map[string][]artifactError, len(f.errorBranches))
	for _, br := range f.errorBranches {
		m[br] = f.artifactErrors[br]
	}
	if text, _ := json.Marshal(m); len(text) > MaxArtifactErrorBytes {
		t.Errorf("artifact_errors has %d bytes as JSON", len(text))
	}

	// A later line of a branch replaces its items, and their bytes.
	f, err := scanLog(strings.NewReader(`{"msg":"artifactErrors","branch":"b","artifactErrors":[{"stderr":"one"},{"stderr":"two"}]}
{"msg":"artifactErrors","branch":"b","artifactErrors":[{"stderr":"three"}]}
`), false)
	if err != nil {
		t.Fatal(err)
	}
	if want := artifactErrorBytes("b") + artifactErrorBytes(artifactError{Stderr: "three"}); f.errorBytes != want ||
		len(f.artifactErrors["b"]) != 1 {
		t.Errorf("artifact errors %+v count %d bytes, want %d", f.artifactErrors["b"], f.errorBytes, want)
	}

	// The redaction makes a text of U+0000 3 times longer (U+FFFD); the
	// facts keep a copy of the cut text only, so they keep about the bytes
	// that they count (MEM-ARTIFACT-REDACT-BACKING). Before, each cut text
	// kept the whole longer text: 11.82 MiB for 3.94 MiB counted.
	b.Reset()
	nuls := `{"stderr":"` + strings.Repeat(`\u0000`, 64<<10) + `"}`
	for i := range 40 {
		fmt.Fprintf(&b, `{"msg":"artifactErrors","branch":"n%d","artifactErrors":[%s,%s,%s,%s]}`+"\n", i, nuls, nuls, nuls, nuls)
	}
	log = b.String()
	kept = retained(func() any {
		var err error
		f, err = scanLog(strings.NewReader(log), false)
		if err != nil {
			t.Fatal(err)
		}
		return f
	})
	runtime.KeepAlive(log)
	t.Logf("artifact errors of U+0000 count %d KiB and keep %d KiB", f.errorBytes>>10, kept>>10)
	if f.errorBytes < MaxArtifactErrorBytes-(256<<10) || f.errorBytes > MaxArtifactErrorBytes {
		t.Errorf("artifact errors of U+0000 count %d bytes", f.errorBytes)
	}
	if bound := int64(MaxArtifactErrorBytes + 1<<20); kept > bound {
		t.Errorf("artifact errors of U+0000 count %d KiB and keep %d KiB, above %d KiB", f.errorBytes>>10, kept>>10, bound>>10)
	}
}

// TestScanLogFinishedLimit checks what the facts keep of the line
// "Repository finished" (Spec 7.6 step 2, MEM-FINISHED-RETAINED): only a
// string or a number of at most 20 bytes for each field. The facts are live
// to the end of the ingest; before, they kept the decoded values of the
// line: 43.8 MiB for a status of 1040000 strings and a durationMs of 4 Mi
// digits. Another value still fails its check, with a warning and NULL.
func TestScanLogFinishedLimit(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"msg":"Repository finished","result":{"a":[`)
	for i := range 10_000 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"r%d"`, i)
	}
	b.WriteString(`]},"status":[`)
	for i := range 1_040_000 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"x%d"`, i)
	}
	b.WriteString(`],"durationMs":1` + strings.Repeat("0", 4<<20) + "}\n")
	log := b.String()
	if peak := scanPeak(t, log); peak > logScanPeak {
		t.Errorf("the scan of a line of %d MiB grows the heap by %d MiB, above %d MiB", len(log)>>20, peak>>20, logScanPeak>>20)
	} else {
		t.Logf("peak heap growth %d MiB", peak>>20)
	}
	var f *logFacts
	kept := retained(func() any {
		var err error
		f, err = scanLog(strings.NewReader(log), false)
		if err != nil {
			t.Fatal(err)
		}
		return f
	})
	runtime.KeepAlive(log)
	t.Logf("a line of %d MiB keeps %d KiB", len(log)>>20, kept>>10)
	if kept > 1<<20 {
		t.Errorf("the facts of a line of %d MiB keep %d KiB", len(log)>>20, kept>>10)
	}
	if f.finished == nil || f.finished.status != (invalidValue{}) || f.finished.result != (invalidValue{}) ||
		f.finished.durationMs != (invalidValue{}) {
		if f.finished == nil {
			t.Fatalf("no finished line, warnings %v", f.warnings)
		}
		t.Fatalf("finished %T %T %T", f.finished.status, f.finished.result, f.finished.durationMs)
	}
	var logs strings.Builder
	g := New(Options{Log: slog.New(slog.NewTextHandler(&logs, nil))})
	res := g.check(Input{}, f, g.o.Log)
	if res.cliStatus != nil || res.cliResult != nil || res.durationMS != nil {
		t.Errorf("status %v, result %v, duration %v", res.cliStatus, res.cliResult, res.durationMS)
	}
	for _, w := range []string{"the CLI status fails its check", "the result of Repository finished fails its check",
		"durationMs fails its check"} {
		if !strings.Contains(logs.String(), w) {
			t.Errorf("no warning %q: %s", w, logs.String())
		}
	}

	// Strings and short numbers stay as they are, null is absent.
	f, err := scanLog(strings.NewReader(`{"msg":"Repository finished","status":null,"result":"done","durationMs":-9223372036854775808}`), false)
	if err != nil {
		t.Fatal(err)
	}
	if f.finished.status != nil || f.finished.result != "done" || f.finished.durationMs != json.Number("-9223372036854775808") {
		t.Errorf("finished %+v", f.finished)
	}
}

// TestScanLogDatasourceLimit checks the entries of Datasource cache
// statistics (Spec 7.6 step 2, ST-14): the counts of one datasource,
// registry host and action add up over the lines, and the entries stop at
// maxDatasourceCounts with a warning. Before the limit, each line added an
// entry for each registry: 8 lines of 200000 registries kept 389 MiB. The
// test measures the memory that the facts keep and the peak of the heap
// during the scan (logScanPeak).
func TestScanLogDatasourceLimit(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"msg":"Datasource cache statistics","npm":{"https://registry.npmjs.org/":{"hit":2,"miss":1}}}` + "\n")
	b.WriteString(`{"msg":"Datasource cache statistics","npm":{"https://registry.npmjs.org/a":{"hit":3}}}` + "\n")
	for range 4 {
		b.WriteString(`{"msg":"Datasource cache statistics","npm":{`)
		for i := range 50000 {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `"https://r%d.example.com/%s":{"hit":1,"miss":1,"set":1,"skip":1}`, i, strings.Repeat("p", 200))
		}
		b.WriteString("}}\n")
	}
	log := b.String()
	if peak := scanPeak(t, log); peak > logScanPeak {
		t.Errorf("the scan of a log of %d MiB grows the heap by %d MiB, above %d MiB", len(log)>>20, peak>>20, logScanPeak>>20)
	} else {
		t.Logf("peak heap growth %d MiB", peak>>20)
	}
	var f *logFacts
	kept := retained(func() any {
		var err error
		f, err = scanLog(strings.NewReader(log), false)
		if err != nil {
			t.Fatal(err)
		}
		return f
	})
	runtime.KeepAlive(log)
	t.Logf("a log of %d MiB keeps %d KiB", len(log)>>20, kept>>10)
	if kept > 4<<20 {
		t.Errorf("the facts of a log of %d MiB keep %d MiB", len(log)>>20, kept>>20)
	}
	if len(f.datasource) != maxDatasourceCounts {
		t.Errorf("%d datasource entries", len(f.datasource))
	}
	if f.datasource[0] != (dsCount{"npm", "registry.npmjs.org", "hit", 5}) ||
		f.datasource[1] != (dsCount{"npm", "registry.npmjs.org", "miss", 1}) {
		t.Errorf("datasource %+v", f.datasource[:2])
	}
	if !slices.ContainsFunc(f.warnings, func(w string) bool { return strings.Contains(w, "more than 1000 entries") }) {
		t.Errorf("no warning for the limit of the datasource entries: %v", f.warnings)
	}
}

// TestScanLogHTTPCacheLimit checks the hosts of HTTP cache statistics
// (Spec 7.6 step 2, MEM-3): a line near the decode limit with 170000
// origins keeps the first MaxHosts hosts, the counts of a host add up, and
// the peak of the heap stays in logScanPeak. The scan adds counts only for
// the first MaxHosts hosts; before, it made a sum and a copy of each host
// of the line, about 14 MiB more than the decoded line at the peak.
func TestScanLogHTTPCacheLimit(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"msg":"HTTP cache statistics"`)
	for i := range 170_000 {
		fmt.Fprintf(&b, `,"https://h%d.example.com":{"/a":{"hit":1}}`, i)
	}
	b.WriteString(`,"https://h0.example.com:8443":{"/b":{"hit":2}}}` + "\n")
	log := b.String()
	peak := scanPeak(t, log)
	t.Logf("a line of %d MiB: peak heap growth %d MiB", len(log)>>20, peak>>20)
	if peak > logScanPeak {
		t.Errorf("the scan grows the heap by %d MiB, above %d MiB", peak>>20, logScanPeak>>20)
	}
	f, err := scanLog(strings.NewReader(log), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.revalidated) != MaxHosts || f.revalidated[0] != (hostCount{host: "h0.example.com", count: 3}) ||
		f.revalidated[MaxHosts-1].host != fmt.Sprintf("h%d.example.com", MaxHosts-1) {
		t.Errorf("%d hosts, first %+v, last %+v", len(f.revalidated), f.revalidated[0], f.revalidated[len(f.revalidated)-1])
	}
}

// TestScanLogWarningLimit checks the bound of the warnings of the log scan
// (Spec 7.6 step 2): maxLogWarnings warnings, then one that counts the
// rest. Before the bound, each short line that does not decode kept a
// warning.
func TestScanLogWarningLimit(t *testing.T) {
	f, err := scanLog(strings.NewReader(strings.Repeat("PR created\n", 5000)), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.warnings) != maxLogWarnings+1 || f.warnings[maxLogWarnings] != "4900 more warnings of the log are not shown" {
		t.Errorf("%d warnings, the last %q", len(f.warnings), f.warnings[len(f.warnings)-1])
	}
}
