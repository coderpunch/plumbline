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

// UT-15 (Spec 7.9 "Raw key", EV:L54-L82): the first candidate that the line
// has gives the key; strings as they are, numbers and booleans as JSON
// text, null, objects and arrays count as absent. The EE example value
// " no_such_key, repository" keys by repository.
func TestRawKey(t *testing.T) {
	line := []byte(`{"level":30,"repository":"coderpunch/h3xinfra","n":42,"b":true,"z":null,"o":{"a":1},"a":[1],"org":"coderpunch"}`)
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
