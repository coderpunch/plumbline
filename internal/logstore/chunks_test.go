package logstore

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
)

func decodeRows(t *testing.T, data []byte) string {
	t.Helper()
	dec, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	raw, err := dec.DecodeAll(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestChunkWriterCuts checks the cut rules of Spec 5.11.1: whole lines,
// chunks of at most the byte limit, one zstd frame for each chunk, seq in
// order from NextSeq, and the times of the first and the last line.
func TestChunkWriterCuts(t *testing.T) {
	w, err := NewChunkWriter(ChunkWriterConfig{JobID: uuid.New(), Attempt: 2, NextSeq: 5, MaxChunkBytes: 32})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	lines := []string{`{"msg":"one"}`, `{"msg":"two"}`, `{"msg":"three"}`, `{"msg":"four"}`}
	for i, l := range lines {
		w.WriteLine(t0.Add(time.Duration(i)*time.Second), []byte(l))
	}
	c, ok := w.Flush()
	if !ok || c.Attempt != 2 || len(c.Rows) != 2 {
		t.Fatalf("flush: %v %+v", ok, c)
	}
	var all strings.Builder
	for i, r := range c.Rows {
		raw := decodeRows(t, r.Data)
		if r.Seq != 5+i || r.RawBytes != len(raw) || r.RawBytes > 32 || r.LineCount != strings.Count(raw, "\n") ||
			!strings.HasSuffix(raw, "\n") {
			t.Errorf("row %d: %+v %q", i, r, raw)
		}
		all.WriteString(raw)
	}
	if all.String() != strings.Join(lines, "\n")+"\n" {
		t.Errorf("lines %q", all.String())
	}
	if !c.Rows[0].FirstTime.Equal(t0) || !c.Rows[1].LastTime.Equal(t0.Add(3*time.Second)) {
		t.Errorf("times %v %v", c.Rows[0].FirstTime, c.Rows[1].LastTime)
	}
	if _, ok := w.Flush(); ok {
		t.Error("second flush has rows")
	}
	w.WriteLine(t0, []byte("x"))
	if c, _ := w.Flush(); c.Rows[0].Seq != 7 {
		t.Errorf("seq after flush %d", c.Rows[0].Seq)
	}
}

// TestChunkWriterRedacts checks the byte replace of the job secrets before
// a chunk is stored (Spec 5.11.1, ADR-023, TM-35).
func TestChunkWriterRedacts(t *testing.T) {
	w, _ := NewChunkWriter(ChunkWriterConfig{JobID: uuid.New(), Attempt: 1,
		Secrets: [][]byte{[]byte("ghs_jobtoken123"), []byte("valkey-pass"), nil}})
	w.WriteLine(time.Now(), []byte(`{"msg":"token ghs_jobtoken123 and valkey-pass and ghs_jobtoken123"}`))
	c, _ := w.Flush()
	got := decodeRows(t, c.Rows[0].Data)
	if strings.Contains(got, "ghs_jobtoken123") || strings.Contains(got, "valkey-pass") ||
		strings.Count(got, Redacted) != 3 {
		t.Errorf("not redacted: %q", got)
	}
}

// TestRedactOverlap checks Spec 11.3.2 rule 10 and Spec 5.11.1: each value
// of the redact list is replaced with **redacted**, also when one value is
// a part of another value or two values overlap. The order of the list
// (jobconfig.redactList: tokens, then the secrets in key order) must not
// leave a part of a longer value in clear text.
func TestRedactOverlap(t *testing.T) {
	short, long := "tok-12345678", "tok-12345678-second-part-secret"
	cases := []struct {
		name    string
		secrets []string
		in      string
		want    string
	}{
		{"short first", []string{short, long}, "a " + long + " b " + short, "a **redacted** b **redacted**"},
		{"long first", []string{long, short}, "a " + long + " b " + short, "a **redacted** b **redacted**"},
		{"overlap", []string{"abcdefgh12", "12ijklmnop"}, "x abcdefgh12ijklmnop y", "x **redacted** y"},
		{"adjacent", []string{"abcdefgh", "ijklmnop"}, "abcdefghijklmnop", "**redacted****redacted**"},
		{"repeat", []string{"secret08", ""}, "secret08secret08 secret08", "**redacted****redacted** **redacted**"},
		{"none", []string{"secret08"}, "nothing here", "nothing here"},
	}
	for _, c := range cases {
		var secrets [][]byte
		for _, v := range c.secrets {
			secrets = append(secrets, []byte(v))
		}
		if got := string(Redact([]byte(c.in), secrets)); got != c.want {
			t.Errorf("%s: Redact = %q, want %q", c.name, got, c.want)
		}
		w, _ := NewChunkWriter(ChunkWriterConfig{JobID: uuid.New(), Attempt: 1, Secrets: secrets})
		w.WriteLine(time.Now(), []byte(c.in))
		ch, _ := w.Flush()
		if got := decodeRows(t, ch.Rows[0].Data); got != c.want+"\n" {
			t.Errorf("%s: chunk %q, want %q", c.name, got, c.want)
		}
	}
}

// TestChunkWriterLongLineAndResume checks the cut of a line above the line
// limit (Spec 5.11.1) and the drop of the lines that a new leader already
// stored (lines not later than After).
func TestChunkWriterLongLineAndResume(t *testing.T) {
	after := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	w, _ := NewChunkWriter(ChunkWriterConfig{JobID: uuid.New(), Attempt: 1, After: after, MaxLineBytes: 10, RawPending: true})
	w.WriteLine(after.Add(-time.Second), []byte("old"))
	w.WriteLine(after, []byte("same"))
	w.WriteLine(after.Add(time.Millisecond), bytes.Repeat([]byte("a"), 25))
	c, ok := w.Flush()
	if !ok || len(c.Rows) != 1 {
		t.Fatalf("%v %+v", ok, c)
	}
	if got := decodeRows(t, c.Rows[0].Data); got != strings.Repeat("a", 10)+"\n" || !c.Rows[0].RawPending {
		t.Errorf("%q %+v", got, c.Rows[0])
	}
}

// TestChunkWriterDue checks the age rule: a chunk is due after the age
// limit (Spec 5.11.1, 1 s initial).
func TestChunkWriterDue(t *testing.T) {
	w, _ := NewChunkWriter(ChunkWriterConfig{JobID: uuid.New(), Attempt: 1})
	t0 := time.Now()
	if w.Due(t0) {
		t.Error("empty writer is due")
	}
	w.WriteLine(t0, []byte("x"))
	if w.Due(t0.Add(500*time.Millisecond)) || !w.Due(t0.Add(time.Second)) {
		t.Error("age rule")
	}
	if _, err := NewChunkWriter(ChunkWriterConfig{Attempt: 0}); err == nil {
		t.Error("attempt 0 accepted")
	}
}
