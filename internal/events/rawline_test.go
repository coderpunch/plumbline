package events

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
)

// UT-15 (Spec 7.9 "Streams", "Run rules of the publisher"): only JSON
// objects with a numeric level of 30 or higher pass; org is set or
// replaced, and the other bytes stay.
func TestPrepareRawLine(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string // "" refused
	}{
		{"info line gets org", `{"name":"renovate","level":30,"msg":"done"}`, `{"name":"renovate","level":30,"msg":"done","org":"coderpunch"}`},
		{"error level", `{"level":50,"msg":"x"}`, `{"level":50,"msg":"x","org":"coderpunch"}`},
		{"float level", `{"level":30.5}`, `{"level":30.5,"org":"coderpunch"}`},
		{"org replaced", `{"org":"evil","level":40,"msg":"m"}`, `{"org":"coderpunch","level":40,"msg":"m"}`},
		{"escaped org key replaced", `{"o\u0072g":{"a":1},"level":40}`, `{"o\u0072g":"coderpunch","level":40}`},
		// Spec 7.9 "Streams" (M5 review m5s4 raw-batch-oom): the first org
		// keeps its place, each further org goes with the comma before it.
		{"a second org is removed", `{"org":"a","level":30,"org":"b"}`, `{"org":"coderpunch","level":30}`},
		{"a run of orgs is removed", `{"level":30,"org":1,"org":[2], "o\u0072g" : {"x":3},"msg":"m","org":4 }`, `{"level":30,"org":"coderpunch","msg":"m" }`},
		{"spaces before a removed org stay", `{"level":30 ,"org":1 , "org":2}`, `{"level":30 ,"org":"coderpunch" }`},
		{"nested org stays", `{"level":30,"ctx":{"org":"inner"}}`, `{"level":30,"ctx":{"org":"inner"},"org":"coderpunch"}`},
		{"spaces kept", `{ "level" : 30 , "msg" : "a  b" }`, `{ "level" : 30 , "msg" : "a  b","org":"coderpunch"}`},
		{"trailing newline removed", "{\"level\":30}\r\n", `{"level":30,"org":"coderpunch"}`},
		{"debug refused", `{"level":20,"msg":"x"}`, ""},
		// FR-EVT-005, Spec 7.9: the bound is 30; just below it is refused.
		{"level 29 refused", `{"level":29}`, ""},
		{"level 29.9 refused", `{"level":29.9}`, ""},
		{"level 30.0 passes", `{"level":30.0}`, `{"level":30.0,"org":"coderpunch"}`},
		{"no level refused", `{"msg":"x"}`, ""},
		{"string level refused", `{"level":"30"}`, ""},
		{"not JSON refused", `WARN: plain text`, ""},
		{"cut line refused", `{"level":30,"msg":"abc`, ""},
		{"array refused", `[1,2]`, ""},
		{"trailing data refused", `{"level":30} {"level":30}`, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := PrepareRawLine([]byte(c.in), "coderpunch")
			if c.want == "" {
				if ok {
					t.Fatalf("passed: %s", got)
				}
				return
			}
			if !ok || string(got) != c.want {
				t.Fatalf("got %q %v, want %q", got, ok, c.want)
			}
		})
	}
}

// Spec 7.9 "Streams", Spec 10.2.3 (ADR-039; M5 review m5s4 raw-batch-oom):
// the code of a job writes the line, so the line must not grow with the
// number of its members org: it grows by one organization name at most.
func TestPrepareRawLineSize(t *testing.T) {
	org := strings.Repeat("o", 39) // the longest GitHub login
	for _, c := range []struct {
		name, line, want string
	}{
		{"many members org", `{"level":30` + strings.Repeat(`,"org":1`, 1<<17) + `}`, `{"level":30,"org":"` + org + `"}`},
		{"many escaped members org", `{"level":30` + strings.Repeat(`,"o\u0072g":"evil"`, 1<<15) + `}`, `{"level":30,"o\u0072g":"` + org + `"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := PrepareRawLine([]byte(c.line), org)
			if !ok || string(got) != c.want {
				t.Fatalf("a line of %d bytes gives %d bytes (%v), want %q", len(c.line), len(got), ok, c.want)
			}
			// The publisher bounds a call by the length of its lines, so a
			// line holds no buffer of the size of the input line.
			if cap(got) != len(got) {
				t.Errorf("the line of %d bytes holds %d bytes", len(got), cap(got))
			}
		})
	}
	// Without a member org, the line grows by `,"org":` and the name.
	line := `{"level":30,"msg":"` + strings.Repeat("m", 1<<20) + `"}`
	got, ok := PrepareRawLine([]byte(line), org)
	if want := len(line) + len(`,"org":""`) + len(org); !ok || len(got) != want || cap(got) != want {
		t.Errorf("a line of %d bytes gives %d bytes in %d (%v), want %d", len(line), len(got), cap(got), ok, want)
	}
}

// UT-15 (Spec 7.9 "Raw key", EV:L54-L82): the first candidate that the line
// has gives the key; strings as they are, numbers and booleans as JSON
// text, null, objects and arrays count as absent. The EE example value
// " no_such_key, repository" keys by repository. A value longer than
// MaxRawKey (4096 bytes) counts as absent too (M5 review m5s4
// raw-batch-oom): its length counts after the decode, in which a byte that
// is not UTF-8 becomes the 3 bytes of U+FFFD.
func TestRawKey(t *testing.T) {
	if MaxRawKey != 4096 {
		t.Errorf("MaxRawKey = %d, want 4096 (Spec 7.9 \"Raw key\", initial)", MaxRawKey)
	}
	line := []byte(`{"level":30,"repository":"coderpunch/h3xinfra","n":42,"b":true,"z":null,"o":{"a":1},"a":[1],"org":"coderpunch"` +
		`,"key4096":"` + strings.Repeat("k", 4096) + `","key4097":"` + strings.Repeat("k", 4097) + `"` +
		`,"esc4096":"` + strings.Repeat(`\u00e9`, 2048) + `","esc4098":"` + strings.Repeat(`\u00e9`, 2049) + `"` +
		`,"num4096":` + strings.Repeat("1", 4096) + `,"num4097":` + strings.Repeat("1", 4097) +
		`,"bad1365":"` + strings.Repeat("\xff", 1365) + `","bad1366":"` + strings.Repeat("\xff", 1366) + `"}`)
	cases := []struct {
		name       string
		candidates []string
		want       string // "<nil>" no key
	}{
		{"EE example", []string{" no_such_key, repository"}, "coderpunch/h3xinfra"},
		{"list form", []string{"no_such_key", " repository "}, "coderpunch/h3xinfra"},
		{"number", []string{"n"}, "42"},
		{"boolean", []string{"b"}, "true"},
		{"null is absent", []string{"z", "org"}, "coderpunch"},
		{"object is absent", []string{"o", "a", "n"}, "42"},
		{"org after it is set", []string{"org"}, "coderpunch"},
		{"none", []string{"missing"}, "<nil>"},
		{"the longest key", []string{"key4096"}, strings.Repeat("k", 4096)},
		{"a longer value is absent", []string{"key4097", "n"}, "42"},
		{"escapes count after the decode", []string{"esc4096"}, strings.Repeat("\u00e9", 2048)},
		{"a longer decoded value is absent", []string{"esc4098", "n"}, "42"},
		{"the longest number", []string{"num4096"}, strings.Repeat("1", 4096)},
		{"a longer number is absent", []string{"num4097", "n"}, "42"},
		{"bytes that are not UTF-8 count as U+FFFD", []string{"bad1365"}, strings.Repeat("\uFFFD", 1365)},
		{"a longer value of such bytes is absent", []string{"bad1366", "n"}, "42"},
		{"no candidates", nil, "<nil>"},
		{"empty entries", []string{" , "}, "<nil>"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := RawKey(line, c.candidates)
			s := string(got)
			if got == nil {
				s = "<nil>"
			}
			if s != c.want {
				t.Fatalf("key %q, want %q", s, c.want)
			}
		})
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

// Spec 10.4.7: the code of a failed call.
func TestErrorCode(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{&SinkError{Code: "503", Err: errors.New("x")}, "503"},
		{fmt.Errorf("wrapped: %w", &SinkError{Code: "write", Err: errors.New("x")}), "write"},
		{&PoisonError{Code: "message_too_large", Index: []int{1}}, "message_too_large"},
		{context.DeadlineExceeded, CodeTimeout},
		{timeoutErr{}, CodeTimeout},
		{&net.OpError{Op: "dial", Err: errors.New("refused")}, CodeNetwork},
		{errors.New("something"), CodeOther},
	}
	for _, c := range cases {
		if got := ErrorCode(c.err); got != c.want {
			t.Errorf("%v: %q, want %q", c.err, got, c.want)
		}
	}
	if s := (&PoisonError{Code: "invalid_record", Index: []int{0, 2}}).Error(); !strings.Contains(s, "2 item") {
		t.Errorf("text %q", s)
	}
}

// Spec 7.9 "Poison items" and "Failure records", Spec 10.4.7 (M5 review
// kafka-poison-code): each poison item has its own code; without Codes,
// Code is the code of each item.
func TestPoisonCodes(t *testing.T) {
	cases := []struct {
		pe    *PoisonError
		codes string
		items string
	}{
		{&PoisonError{Code: "invalid_record", Index: []int{0, 2, 5}, Codes: []string{"invalid_record", "message_too_large", "invalid_record"}},
			"[invalid_record message_too_large]", "map[invalid_record:[0 5] message_too_large:[2]]"},
		{&PoisonError{Code: "message_too_large", Index: []int{1, 3}}, "[message_too_large]", "map[message_too_large:[1 3]]"},
	}
	for _, c := range cases {
		codes, items := c.pe.ByCode()
		if fmt.Sprint(codes) != c.codes || fmt.Sprint(items) != c.items {
			t.Errorf("%+v: codes %v items %v, want %s %s", c.pe, codes, items, c.codes, c.items)
		}
	}
	if got := cases[0].pe.CodeAt(1); got != "message_too_large" {
		t.Errorf("CodeAt(1) = %q", got)
	}
}
