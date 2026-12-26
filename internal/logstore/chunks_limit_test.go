package logstore

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/events"
)

// TestChunkWriterLimit (Spec 5.11.1): the writer of an attempt takes the lines
// until their text reaches MaxBytes, and adds one marker line. It counts the
// lines after that. The stored text is the same when the leader changes after
// any of the lines, and for each size of the chunks.
func TestChunkWriterLimit(t *testing.T) {
	const lines, limit = 30, 1000
	t0 := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	job := uuid.New()
	// Lines of 40 to 69 bytes with the line end; line 18 reaches the limit.
	var want strings.Builder
	text := func(i int) string {
		return fmt.Sprintf(`{"level":30,"i":%2d,"msg":"%s"}`, i, strings.Repeat("x", 11+i))
	}
	taken := 0
	for ; want.Len() < limit; taken++ {
		want.WriteString(text(taken) + "\n")
	}
	const marker = `{"name":"plumbline","level":40,"logContext":"%s","msg":"Plumbline stores no more of the stdout of this attempt, ` +
		`because it has reached limits.uploads.logMaxBytes (1000 bytes).","time":"2026-12-26T10:00:%02d.000Z"}` + "\n"
	fmt.Fprintf(&want, marker, job, taken-1)

	for _, chunk := range []int{64, 300, DefaultChunkBytes} {
		for change := 0; change <= lines; change++ {
			var stored strings.Builder
			var last time.Time
			var raw int64
			next, dropped := 0, int64(0)
			for _, from := range []int{0, change} {
				w, err := NewChunkWriter(ChunkWriterConfig{JobID: job, Attempt: 1, NextSeq: next, After: last,
					MaxBytes: limit, StoredBytes: raw, MaxChunkBytes: chunk})
				if err != nil {
					t.Fatal(err)
				}
				to := lines
				if from == 0 && change > 0 {
					to = change
				}
				for i := range to { // a new leader gets the last lines again
					w.WriteLine(t0.Add(time.Duration(i)*time.Second), []byte(text(i)))
				}
				held := w.Held()
				c, _ := w.Flush()
				for _, r := range c.Rows {
					b := decodeRows(t, r.Data)
					if r.RawBytes != len(b) || r.LineCount != strings.Count(b, "\n") {
						t.Fatalf("chunk size %d, change after %d: a row with %d bytes and %d lines has the text %q", chunk, change, r.RawBytes, r.LineCount, b)
					}
					// A store can end between two rows. A new leader then has
					// StoredBytes at the limit, and it writes no marker.
					if strings.HasPrefix(b, `{"name":"plumbline"`) {
						t.Fatalf("chunk size %d, change after %d: the marker is not in the row of the last line", chunk, change)
					}
					stored.WriteString(b)
					held -= len(b)
					next, last, raw = r.Seq+1, r.LastTime, raw+int64(r.RawBytes)
				}
				if held != 0 || w.Held() != 0 {
					t.Fatalf("chunk size %d, change after %d: Held is wrong by %d, and %d after the flush", chunk, change, held, w.Held())
				}
				dropped = w.Dropped()
				if change == 0 {
					break
				}
			}
			if stored.String() != want.String() {
				t.Fatalf("chunk size %d, change after %d: the stored text is\n%s\nwant\n%s", chunk, change, stored.String(), want.String())
			}
			// The lines up to the marker are older than After.
			if dropped != int64(lines-taken) {
				t.Errorf("chunk size %d, change after %d: %d lines dropped, want %d", chunk, change, dropped, lines-taken)
			}
		}
	}
	// The raw event stream takes the marker, with the job ID as a key.
	line := want.String()[strings.LastIndex(strings.TrimSpace(want.String()), "\n")+1:]
	if _, ok := events.PrepareRawLine([]byte(line), "acme"); !ok || !json.Valid([]byte(line)) {
		t.Errorf("the marker %q is not a line of the raw stream", line)
	}
	if key := events.RawKey([]byte(line), []string{"logContext"}); string(key) != job.String() {
		t.Errorf("the marker has the key %q, want the job ID", key)
	}
}
