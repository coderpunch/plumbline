package cluster

// The reader of the job logs of the h3x tests (debugLog and jobLog) with its
// test on fixed data. This file has no build tag, so the reader is tested in
// each `go test ./...` without h3xinfra (as et13_parse_test.go).

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
)

// logMaxDefault is the initial limits.uploads.logMaxBytes (Spec 9.2): the
// cap of PUT /job/v1/log (Spec 7.5), so a stored debug log has at most this
// many decoded bytes (Spec 3.5.4 rule 5).
const logMaxDefault = "128Mi"

// errLogTooLarge is the error of readJobLog for a body above its cap.
var errLogTooLarge = errors.New("the log is larger than the cap of the reader")

// logMaxBytes is the cap of a job log read: v is the
// limits.uploads.logMaxBytes of the deployment, a quantity of Spec 9.2 or a
// number of bytes; "" is the initial 128Mi.
func logMaxBytes(v string) (int64, error) {
	if v == "" {
		v = logMaxDefault
	}
	n := config.Quantity(v).Bytes()
	if n <= 0 {
		return 0, fmt.Errorf("%q is not a size of 1 byte or more, for example 128Mi or 134217728", v)
	}
	return n, nil
}

// jobLogRead is a job log that readJobLog read.
type jobLogRead struct {
	Lines   []map[string]any // the lines that are JSON objects, in log order
	Bytes   int64            // the bytes of the body
	Skipped int              // the lines before the last line that are no JSON object
	CutLast bool             // the last line is no JSON object, as the cut line of a run that stopped while it wrote
}

// readJobLog reads the body of GET /system/v1/jobs/logs/{jobId}, the debug
// log as JSON Lines (Spec 7.3.4), in full and line by line, with no limit
// for one line. A body of more than maxBytes is an error (errLogTooLarge),
// never a cut: the late lines of a log, such as "PR created", are the ones
// that a cut loses. A read error is an error too. Blank lines are ignored;
// the caller decides on the lines that are no JSON object (Skipped,
// CutLast).
func readJobLog(r io.Reader, maxBytes int64) (jobLogRead, error) {
	var out jobLogRead
	br := bufio.NewReaderSize(io.LimitReader(r, maxBytes+1), 1<<20)
	bad := 0
	for {
		line, err := br.ReadBytes('\n')
		out.Bytes += int64(len(line))
		if out.Bytes > maxBytes {
			return out, fmt.Errorf("%w: more than %d bytes", errLogTooLarge, maxBytes)
		}
		if text := bytes.TrimSpace(line); len(text) > 0 {
			var m map[string]any
			if json.Unmarshal(text, &m) == nil && m != nil {
				out.Lines = append(out.Lines, m)
				out.CutLast = false
			} else {
				bad++
				out.CutLast = true
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, fmt.Errorf("reading the log after %d bytes: %w", out.Bytes, err)
		}
	}
	out.Skipped = bad
	if out.CutLast {
		out.Skipped--
	}
	return out, nil
}

// TestJobLogRead checks the job log reader of the h3x tests on fixed
// bodies. Spec 7.5 and Spec 9.2: PUT /job/v1/log takes a debug log of up to
// limits.uploads.logMaxBytes (128Mi, initial), and GET
// /system/v1/jobs/logs/{jobId} returns it as JSON Lines (Spec 7.3.4). The
// CLI writes the "PR created" lines late in the log, so a reader that keeps
// only a part of the body loses them without an error (MT-11, ET-13 and
// SP-11 read them). It needs no h3xinfra.
func TestJobLogRead(t *testing.T) {
	const capBytes = 128 << 20
	// A log above 8 MiB, the cap at which doHTTP (helpers_test.go) cuts a
	// body without an error, with the two "PR created" lines of one pull
	// request at its end.
	var big bytes.Buffer
	filler := `{"level":20,"msg":"packageFiles with updates","pad":"` + strings.Repeat("x", 1000) + `"}` + "\n"
	n := 0
	for big.Len() < 9<<20 {
		big.WriteString(filler)
		n++
	}
	big.WriteString(`{"level":20,"msg":"PR created","branch":"renovate/npm-lodash-vulnerability","pr":12,"draft":false}` + "\n")
	big.WriteString(`{"level":30,"msg":"PR created","pr":12,"prTitle":"Update dependency lodash to v4.17.21 [SECURITY]"}` + "\n")
	got, err := readJobLog(bytes.NewReader(big.Bytes()), capBytes)
	if err != nil {
		t.Fatalf("a log of %d bytes: %v", big.Len(), err)
	}
	if len(got.Lines) != n+2 || got.Bytes != int64(big.Len()) || got.Skipped != 0 || got.CutLast {
		t.Fatalf("a log of %d bytes: %d lines (want %d), %d bytes, %d skipped, cut last %v", big.Len(), len(got.Lines), n+2, got.Bytes, got.Skipped, got.CutLast)
	}
	want := createdPR{Number: 12, Title: "Update dependency lodash to v4.17.21 [SECURITY]", Ref: "renovate/npm-lodash-vulnerability"}
	if prs := parseRemediateLog(got.Lines).PRs; len(prs) != 1 || prs[0] != want {
		t.Errorf("the pull request at the end of a log of %d bytes: %+v, want %+v", big.Len(), prs, want)
	}

	long := `{"msg":"long","v":"` + strings.Repeat("y", 2<<20) + `"}`
	for _, c := range []struct {
		name    string
		body    string
		max     int64
		lines   int
		skipped int
		cutLast bool
		fails   string // a part of the error; "" for none
	}{
		{"a body of the cap is read", `{"a":1}` + "\n", 8, 1, 0, false, ""},
		{"a body above the cap stops the read", `{"a":1}` + "\n", 7, 0, 0, false, "more than 7 bytes"},
		{"a cut last line of a stopped job", `{"a":1}` + "\n" + `{"msg":"PR crea`, capBytes, 1, 0, true, ""},
		{"a last line that is no JSON object", `{"a":1}` + "\n" + `[1,2]` + "\n", capBytes, 1, 0, true, ""},
		{"a line that is no JSON object before the last one", `{"a":1}` + "\nnot json\n" + `{"b":2}`, capBytes, 2, 1, false, ""},
		{"blank lines and CRLF", "\n" + `{"a":1}` + "\r\n\n" + `{"b":2}` + "\r\n", capBytes, 2, 0, false, ""},
		{"a line above the 1 MiB scanner buffer", long + "\n" + `{"b":2}` + "\n", capBytes, 2, 0, false, ""},
		{"an empty log", "", capBytes, 0, 0, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := readJobLog(strings.NewReader(c.body), c.max)
			switch {
			case c.fails == "" && err != nil:
				t.Fatalf("error %v", err)
			case c.fails != "":
				if err == nil || !strings.Contains(err.Error(), c.fails) {
					t.Fatalf("error %v, want one with %q", err, c.fails)
				}
				return
			}
			if len(got.Lines) != c.lines || got.Skipped != c.skipped || got.CutLast != c.cutLast || got.Bytes != int64(len(c.body)) {
				t.Errorf("%d lines, %d skipped, cut last %v, %d bytes; want %d, %d, %v, %d",
					len(got.Lines), got.Skipped, got.CutLast, got.Bytes, c.lines, c.skipped, c.cutLast, len(c.body))
			}
		})
	}

	// A broken stream is an error, not a short log.
	broken := io.MultiReader(strings.NewReader(`{"a":1}`+"\n"), errReader{io.ErrUnexpectedEOF})
	if _, err := readJobLog(broken, capBytes); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a broken stream: %v, want %v", err, io.ErrUnexpectedEOF)
	}

	// H3X_LOG_MAX_BYTES: the logMaxBytes of the deployment as a quantity of
	// Spec 9.2 or a number of bytes; the default is the initial 128Mi.
	for _, c := range []struct {
		v    string
		want int64
		err  bool
	}{
		{"", 128 << 20, false},
		{"256Mi", 256 << 20, false},
		{"134217728", 134217728, false},
		{"0", 0, true},
		{"-1", 0, true},
		{"lots", 0, true},
	} {
		got, err := logMaxBytes(c.v)
		if got != c.want || (err != nil) != c.err {
			t.Errorf("logMaxBytes(%q) = %d %v, want %d (error %v)", c.v, got, err, c.want, c.err)
		}
	}
}

// errReader is a reader that fails with err.
type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }
