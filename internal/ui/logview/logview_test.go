package logview

import (
	"bytes"
	"fmt"
	"html/template"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

// Spec 8.6: the level selector has trace, debug, info, warn, error and
// fatal (bunyan 10 to 60), default trace; the cursor is a line number.
func TestParse(t *testing.T) {
	if got := LevelNames(); !slices.Equal(got, []string{"trace", "debug", "info", "warn", "error", "fatal"}) {
		t.Fatalf("levels %v", got)
	}
	for _, tc := range []struct {
		in   string
		want Level
		ok   bool
	}{{"", 10, true}, {"trace", 10, true}, {"debug", 20, true}, {"info", 30, true}, {"warn", 40, true},
		{"error", 50, true}, {"fatal", 60, true}, {"INFO", 0, false}, {"30", 0, false}} {
		if l, ok := ParseLevel(tc.in); l != tc.want || ok != tc.ok {
			t.Errorf("ParseLevel(%q) = %d %v", tc.in, l, ok)
		}
	}
	for _, tc := range []struct {
		in   string
		want int64
		ok   bool
	}{{"", 0, true}, {"0", 0, true}, {"5000", 5000, true}, {"-1", 0, false}, {"+1", 0, false}, {"01", 0, false},
		{"x", 0, false}, {"99999999999999999999", 0, false}} {
		if n, ok := ParseCursor(tc.in); n != tc.want || ok != tc.ok {
			t.Errorf("ParseCursor(%q) = %d %v", tc.in, n, ok)
		}
	}
}

// Spec 8.6: the level filter runs on the server; a line that is not JSON
// or has no level is always shown; the line number counts each line.
func TestLevelFilter(t *testing.T) {
	log := strings.Join([]string{
		`{"level":10,"msg":"trace"}`,
		`{"level":20,"msg":"debug"}`,
		`not json`,
		`{"level":30,"msg":"info"}`,
		`{"msg":"no level"}`,
		`{"level":"warn","msg":"string level"}`,
		`{"level":40,"msg":"warn"}`,
		`{"level":50,"msg":"error"}`,
		`{"level":60,"msg":"fatal"}`,
		`[1,2]`,
		``,
	}, "\n") + "\n"
	for _, tc := range []struct {
		level string
		want  []int64
	}{
		{"trace", []int64{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10}},
		{"debug", []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}},
		{"info", []int64{2, 3, 4, 5, 6, 7, 8, 9, 10}},
		{"error", []int64{2, 4, 5, 7, 8, 9, 10}},
		{"fatal", []int64{2, 4, 5, 8, 9, 10}},
	} {
		lv, _ := ParseLevel(tc.level)
		p, err := Read(strings.NewReader(log), 0, lv)
		if err != nil {
			t.Fatal(err)
		}
		var got []int64
		for _, l := range p.Lines {
			got = append(got, l.Number)
		}
		if !slices.Equal(got, tc.want) || p.More || p.Next != 11 {
			t.Errorf("%s: lines %v next %d more %v, want %v", tc.level, got, p.Next, p.More, tc.want)
		}
	}
	p, _ := Read(strings.NewReader(log), 0, 10)
	if l := p.Lines[3]; !l.JSON || !l.HasLevel || l.Level != 30 || l.LevelName != "info" || l.Msg != "info" {
		t.Errorf("info line %+v", l)
	}
	if l := p.Lines[2]; l.JSON || l.Text != "not json" || l.HasLevel {
		t.Errorf("plain line %+v", l)
	}
	if l := p.Lines[9]; l.JSON || l.Text != "[1,2]" {
		t.Errorf("array line %+v", l)
	}
}

// Spec 8.6: a page holds 5000 shown lines after the filter; the next link
// has the line number of the next line; the pages together have each
// shown line once.
func TestPages(t *testing.T) {
	var b strings.Builder
	for i := range 12001 {
		fmt.Fprintf(&b, `{"level":%d,"msg":"line %d"}`+"\n", 10+10*(i%3), i) // levels 10, 20, 30
	}
	log := b.String()
	var all []int64
	cursor, pages := int64(0), 0
	for {
		p, err := Read(strings.NewReader(log), cursor, 20)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		if len(p.Lines) > PageLines || (p.More && len(p.Lines) != PageLines) {
			t.Fatalf("page %d has %d lines, more %v", pages, len(p.Lines), p.More)
		}
		for _, l := range p.Lines {
			all = append(all, l.Number)
		}
		if !p.More {
			break
		}
		if p.Next <= cursor {
			t.Fatalf("cursor %d does not advance", p.Next)
		}
		cursor = p.Next
	}
	if pages != 2 || len(all) != 8000 || all[0] != 1 || all[len(all)-1] != 11999 {
		t.Fatalf("%d pages, %d lines, first %d last %d", pages, len(all), all[0], all[len(all)-1])
	}
	for i := 1; i < len(all); i++ {
		if all[i] <= all[i-1] || all[i]%3 == 0 {
			t.Fatalf("line %d after %d", all[i], all[i-1])
		}
	}
	// A cursor after the end: an empty last page.
	if p, err := Read(strings.NewReader(log), 99999, 10); err != nil || len(p.Lines) != 0 || p.More {
		t.Fatalf("after the end: %+v %v", p, err)
	}
	// One byte at a time, without a last line feed.
	p, err := Read(iotest.OneByteReader(strings.NewReader("a\n{\"level\":30}")), 0, 10)
	if err != nil || len(p.Lines) != 2 || p.Lines[1].Level != 30 || p.Next != 2 {
		t.Fatalf("one byte reader: %+v %v", p, err)
	}
}

// Spec 5.11.1 and the bounds of the view: a line longer than 1 MiB is cut
// and shown as text; the next line is read whole. A page ends early at
// PageBytes of text.
func TestLongLines(t *testing.T) {
	long := `{"level":30,"msg":"` + strings.Repeat("x", MaxLineBytes) + `"}`
	p, err := Read(strings.NewReader(long+"\n"+`{"level":30,"msg":"after"}`+"\n"), 0, 10)
	if err != nil || len(p.Lines) != 2 {
		t.Fatalf("%v %v", p, err)
	}
	if l := p.Lines[0]; !l.Cut || l.JSON || len(l.Text) != MaxLineBytes {
		t.Errorf("long line: cut %v json %v len %d", l.Cut, l.JSON, len(l.Text))
	}
	if l := p.Lines[1]; l.Cut || l.Msg != "after" || l.Number != 1 {
		t.Errorf("line after: %+v", l)
	}
	big := strings.Repeat(strings.Repeat("y", MaxLineBytes-1)+"\n", 20)
	p, err = Read(strings.NewReader(big), 0, 10)
	if err != nil || !p.More || len(p.Lines) != PageBytes/(MaxLineBytes-1) || p.Next != int64(len(p.Lines)) {
		t.Fatalf("byte bound: %d lines, next %d, more %v, %v", len(p.Lines), p.Next, p.More, err)
	}
}

// Spec 8.6 Finished job: "The viewer cuts a line longer than 1 MiB" (and
// Spec 5.11.1: the controller cuts a stdout line at exactly 1 MiB). The
// line feed does not count: a line of exactly MaxLineBytes is not cut and a
// JSON line of that size gets its JSON view; one byte more is cut. The
// line feed of the cut line still ends it.
func TestLineOfExactlyMaxBytes(t *testing.T) {
	pad := MaxLineBytes - len(`{"level":40,"msg":""}`)
	exact := `{"level":40,"msg":"` + strings.Repeat("x", pad) + `"}`
	plain := strings.Repeat("y", MaxLineBytes)
	for _, tc := range []struct {
		name, line     string
		cut, json, eof bool
		textLen        int
	}{
		{"JSON line of MaxLineBytes", exact, false, true, false, MaxLineBytes},
		{"JSON line of MaxLineBytes, no final line feed", exact, false, true, true, MaxLineBytes},
		{"text line of MaxLineBytes", plain, false, false, false, MaxLineBytes},
		{"text line of MaxLineBytes+1", plain + "z", true, false, false, MaxLineBytes},
		{"text line of MaxLineBytes+1, no final line feed", plain + "z", true, false, true, MaxLineBytes},
	} {
		in := tc.line + "\n" + `{"level":30,"msg":"after"}` + "\n"
		if tc.eof {
			in = tc.line
		}
		p, err := Read(strings.NewReader(in), 0, 10)
		if err != nil || len(p.Lines) == 0 {
			t.Fatalf("%s: %+v %v", tc.name, p, err)
		}
		l := p.Lines[0]
		if l.Cut != tc.cut || l.JSON != tc.json || len(l.Text) != tc.textLen {
			t.Errorf("%s: cut %v json %v len %d, want %v %v %d", tc.name, l.Cut, l.JSON, len(l.Text), tc.cut, tc.json, tc.textLen)
		}
		if tc.json && (!l.HasLevel || l.Level != 40) {
			t.Errorf("%s: level %v %d", tc.name, l.HasLevel, l.Level)
		}
		if !tc.eof && (len(p.Lines) != 2 || p.Lines[1].Msg != "after" || p.Lines[1].Number != 1) {
			t.Errorf("%s: the next line %+v", tc.name, p.Lines[1:])
		}
	}
}

// Spec 8.6: the viewer highlights the extended JSON context of each line:
// the members other than the bunyan members, indented, as tokens with a
// kind for the CSS class. Hostile text stays text.
func TestContextTokens(t *testing.T) {
	line := `{"name":"renovate","hostname":"h","pid":1,"level":20,"logContext":"j","repository":"a/b",` +
		`"msg":"<script>x</script>","time":"2026-11-28T10:12:05.002Z","v":0,"config":{"n":-1.5e3,"ok":true,"none":null,"s":"q\"x"}}`
	p, err := Read(strings.NewReader(line), 0, 10)
	if err != nil || len(p.Lines) != 1 {
		t.Fatal(err)
	}
	l := p.Lines[0]
	if l.Msg != "<script>x</script>" || l.Time != "2026-11-28T10:12:05.002Z" || l.LevelName != "debug" {
		t.Fatalf("%+v", l)
	}
	var text strings.Builder
	kinds := map[string][]string{}
	for _, tok := range l.Context {
		text.WriteString(tok.Text)
		kinds[tok.Kind] = append(kinds[tok.Kind], tok.Text)
	}
	want := "{\n  \"logContext\": \"j\",\n  \"repository\": \"a/b\",\n  \"config\": {\n    \"n\": -1.5e3,\n" +
		"    \"ok\": true,\n    \"none\": null,\n    \"s\": \"q\\\"x\"\n  }\n}"
	if text.String() != want {
		t.Fatalf("context\n%s\nwant\n%s", text.String(), want)
	}
	if !slices.Equal(kinds["key"], []string{`"logContext"`, `"repository"`, `"config"`, `"n"`, `"ok"`, `"none"`, `"s"`}) ||
		!slices.Equal(kinds["string"], []string{`"j"`, `"a/b"`, `"q\"x"`}) || !slices.Equal(kinds["number"], []string{"-1.5e3"}) ||
		!slices.Equal(kinds["literal"], []string{"true", "null"}) {
		t.Fatalf("kinds %v", kinds)
	}
	// Only bunyan members: no context.
	p, _ = Read(strings.NewReader(`{"level":30,"msg":"m","time":"t","name":"renovate"}`), 0, 10)
	if p.Lines[0].Context != nil {
		t.Fatalf("context %v", p.Lines[0].Context)
	}
}

// renderedContext is the size of the context of the lines of p as the job
// page renders it: one <span class="tok-<kind>"> for each token, with the
// escaping of html/template (the markup of templates/job_log.html).
func renderedContext(t *testing.T, p *Page) (size, tokens int) {
	t.Helper()
	tpl := template.Must(template.New("ctx").Parse(`{{range .}}<span class="tok-{{.Kind}}">{{.Text}}</span>{{end}}`))
	for _, l := range p.Lines {
		var b bytes.Buffer
		if err := tpl.Execute(&b, l.Context); err != nil {
			t.Fatal(err)
		}
		size += b.Len()
		tokens += len(l.Context)
	}
	return size, tokens
}

// numberLine is a debug line whose context is an array of n short numbers:
// the most tokens for each byte of text.
func numberLine(n int) string {
	return `{"level":20,"msg":"packageFiles with updates","a":[` + strings.TrimSuffix(strings.Repeat("1,", n), ",") + "]}"
}

// Spec 8.6 "A page also ends when its shown lines hold 16 MiB" and the
// design choice of PageBytes (a page fits the memory of a replica): the
// bound counts the page as the job page holds and renders it, the line
// text and the highlighted context with its markup, not only the text. A
// page of token-dense JSON lines (arrays of short numbers) ends when the
// rendered context reaches PageBytes, and its next link goes on at the
// next line.
func TestPageBytesCountsContext(t *testing.T) {
	line := numberLine(50_000) // about 100 KiB of text, 100 000 tokens
	in := strings.Repeat(line+"\n", 200)
	p, err := Read(strings.NewReader(in), 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if !p.More || p.Next != int64(len(p.Lines)) || len(p.Lines) == 0 {
		t.Fatalf("%d lines, next %d, more %v", len(p.Lines), p.Next, p.More)
	}
	size, tokens := renderedContext(t, p)
	text := 0
	for _, l := range p.Lines {
		text += len(l.Text)
	}
	if text+size > PageBytes {
		t.Errorf("page holds %d bytes of text and %d bytes of rendered context (%d tokens), bound %d", text, size, tokens, PageBytes)
	}
	sum := 0
	for _, l := range p.Lines {
		sum += l.Size()
	}
	if sum > PageBytes || sum < text+size {
		t.Errorf("Size sum %d: want at least the rendered %d and at most %d", sum, text+size, PageBytes)
	}
	// The next page starts at the next line.
	p2, err := Read(strings.NewReader(in), p.Next, 10)
	if err != nil || len(p2.Lines) == 0 || p2.Lines[0].Number != p.Next {
		t.Fatalf("next page: %v %v", p2, err)
	}
}

// The design choice of PageBytes: a line whose highlighted context alone
// would pass the page bound shows its context as one plain token (the same
// text, indented), so one line cannot fill the memory of a replica either.
func TestHugeContextPlain(t *testing.T) {
	line := numberLine(500_000) // about 1 MiB of text, 1 000 000 tokens
	p, err := Read(strings.NewReader(line+"\n"+`{"level":30,"msg":"after"}`+"\n"), 0, 10)
	if err != nil || len(p.Lines) == 0 {
		t.Fatalf("%v %v", p, err)
	}
	l := p.Lines[0]
	if !l.JSON || len(l.Context) != 1 || l.Context[0].Kind != "plain" {
		t.Fatalf("json %v, %d tokens", l.JSON, len(l.Context))
	}
	if !strings.HasPrefix(l.Context[0].Text, "{\n  \"a\": [\n    1,\n    1,") {
		t.Errorf("plain context %.40q", l.Context[0].Text)
	}
	if l.Size() > PageBytes {
		t.Errorf("size %d", l.Size())
	}
	// A small context keeps its tokens.
	p, _ = Read(strings.NewReader(numberLine(3)), 0, 10)
	if len(p.Lines[0].Context) < 4 {
		t.Errorf("small context: %v", p.Lines[0].Context)
	}
}
