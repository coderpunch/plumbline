package jobapi

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/logstore"
)

// TestSpoolRewind checks the second pass of the s3 write rule of Spec
// 3.5.4: the reader of the spool is a logstore.Rewinder, and each Rewind
// returns the spooled bytes from the first byte, also after the first pass
// read all of them, without a second copy of the data.
func TestSpoolRewind(t *testing.T) {
	body := []byte(strings.Repeat(`{"level":20,"msg":"line"}`+"\n", 50000))
	sp, err := spoolBody(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	r, err := sp.reader()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	rw, ok := r.(logstore.Rewinder)
	if !ok {
		t.Fatalf("the spool reader %T is not a logstore.Rewinder", r)
	}
	first, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(first, body) {
		t.Fatalf("pass 1: %d bytes, %v", len(first), err)
	}
	before := len(sp.data.c)
	for pass := 2; pass <= 3; pass++ {
		again, err := rw.Rewind()
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(again)
		if err != nil || !bytes.Equal(got, body) {
			t.Fatalf("pass %d: %d bytes, %v", pass, len(got), err)
		}
	}
	if len(sp.data.c) != before {
		t.Errorf("the spool grew from %d to %d chunks", before, len(sp.data.c))
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
}
