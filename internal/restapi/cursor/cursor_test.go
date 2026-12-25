package cursor

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

// UT-10, Spec 7.2 "Pagination" and Spec 7.7 "Pagination": the round trip
// and the cursor JSON without HTML escape (Design choice: M5 Q-12).
func TestRoundTripWithoutHTMLEscape(t *testing.T) {
	f := Hash("scope=system;packageNameContains=null")
	k := []string{"npm", "<a&b>", "https://r.example/?x=1&y=2"}
	c, err := Encode("searchPackages", f, k)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(c, "+/=") {
		t.Fatalf("not base64url without padding: %s", c)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(c)
	if strings.Contains(string(raw), `\u003c`) || !strings.Contains(string(raw), `"<a&b>"`) {
		t.Fatalf("cursor JSON has HTML escapes: %s", raw)
	}
	if want := `{"v":1,"op":"searchPackages","k":["npm","<a&b>","https://r.example/?x=1&y=2"],"f":"` + f + `"}`; string(raw) != want {
		t.Fatalf("cursor JSON %s, want %s", raw, want)
	}
	got, err := Decode(c, "searchPackages", f, 3)
	if err != nil || strings.Join(got, "|") != strings.Join(k, "|") {
		t.Fatalf("Decode = %v, %v", got, err)
	}
	if EncodedLen("searchPackages", f, k) != len(c) {
		t.Fatalf("EncodedLen = %d, len = %d", EncodedLen("searchPackages", f, k), len(c))
	}
	// A cursor of the release before (json.Marshal with HTML escapes) still
	// decodes: the JSON is the same value.
	old := base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"op":"searchPackages","k":["npm","\u003ca\u0026b\u003e","x"],"f":"` + f + `"}`))
	if got, err := Decode(old, "searchPackages", f, 3); err != nil || got[1] != "<a&b>" {
		t.Fatalf("escaped cursor: %v, %v", got, err)
	}
}

// Spec 7.2: f is the first 16 hex digits of the SHA-256 of the filter.
func TestHash(t *testing.T) {
	// sha256("") = e3b0c44298fc1c149afbf4c8996fb924...
	if Hash("") != "e3b0c44298fc1c14" {
		t.Fatalf("Hash(\"\") = %s", Hash(""))
	}
	if Hash("a") == Hash("b") || len(Hash("x")) != 16 {
		t.Fatal("Hash does not separate filters")
	}
}

// Spec 7.2: "A cursor longer than 1024 bytes also gets 400"; Encode never
// returns such a cursor (Spec 7.7, M5 Q-12): the largest searchPackages
// triple of the index caps (64, 300 and 300 bytes) fits, and the encoder
// refuses one that does not.
func TestEncodeLimit(t *testing.T) {
	f := Hash("x")
	fits := []string{strings.Repeat("d", 64), strings.Repeat("p", 300), strings.Repeat("r", 300)}
	c, err := Encode("searchPackages", f, fits)
	if err != nil || len(c) > MaxBytes {
		t.Fatalf("largest triple of the caps: len %d, %v", len(c), err)
	}
	if len(c) != 975 {
		t.Errorf("largest triple of the caps: %d bytes, Spec 7.7 says 975", len(c))
	}
	// JSON escape growth: '"' becomes two bytes, U+2028 six.
	over := []string{strings.Repeat("d", 64), strings.Repeat("\"", 300), strings.Repeat("r", 300)}
	if _, err := Encode("searchPackages", f, over); !errors.Is(err, ErrInvalid) {
		t.Fatalf("over the limit: %v, want ErrInvalid", err)
	}
	if n := EncodedLen("searchPackages", f, over); n <= MaxBytes {
		t.Fatalf("EncodedLen over the limit = %d", n)
	}
	if _, err := Encode("op", f, []string{"a\x00"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("NUL keyset value: %v, want ErrInvalid", err)
	}
	if _, err := Encode("op", f, []string{"\xff"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid UTF-8 keyset value: %v, want ErrInvalid", err)
	}
}

// UT-10, Spec 7.2: the refusals of Decode, with the error kind.
func TestDecodeRefusals(t *testing.T) {
	f := Hash("")
	c, err := Encode("getJobQueue", f, []string{"1", "2", "3", "4"})
	if err != nil {
		t.Fatal(err)
	}
	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	tests := []struct {
		name, cur, op, f string
		want             int
		err              error
	}{
		{"empty", "", "getJobQueue", f, 4, ErrInvalid},
		{"garbage", "!!!", "getJobQueue", f, 4, ErrInvalid},
		{"padding", c + "==", "getJobQueue", f, 4, ErrInvalid},
		{"too long", strings.Repeat("A", MaxBytes+1), "getJobQueue", f, 4, ErrInvalid},
		{"not JSON", enc("nope"), "getJobQueue", f, 4, ErrInvalid},
		{"unknown member", enc(`{"v":1,"op":"getJobQueue","k":["1","2","3","4"],"f":"` + f + `","x":1}`), "getJobQueue", f, 4, ErrInvalid},
		{"data after the value", enc(`{"v":1,"op":"getJobQueue","k":["1","2","3","4"],"f":"` + f + `"} {}`), "getJobQueue", f, 4, ErrInvalid},
		{"other version", enc(`{"v":2,"op":"getJobQueue","k":["1","2","3","4"],"f":"` + f + `"}`), "getJobQueue", f, 4, ErrInvalid},
		{"NUL in k", enc(`{"v":1,"op":"getJobQueue","k":["1","a\u0000","3","4"],"f":"` + f + `"}`), "getJobQueue", f, 4, ErrInvalid},
		// The member names are exact (Spec 7.2 cursor JSON {"v","op","k","f"};
		// M3 decoded with apierr.DecodeStrictBytes): encoding/json alone
		// matches them without case.
		{"upper-case members", enc(`{"V":1,"OP":"getJobQueue","K":["1","2","3","4"],"F":"` + f + `"}`), "getJobQueue", f, 4, ErrInvalid},
		{"case variant after k", enc(`{"v":1,"op":"getJobQueue","k":["1","2","3","4"],"f":"` + f + `","K":["5","6","7","8"]}`), "getJobQueue", f, 4, ErrInvalid},
		{"other op", c, "getTaskQueue", f, 4, ErrMismatch},
		{"other filter", c, "getJobQueue", Hash("state=x"), 4, ErrMismatch},
		{"other length", c, "getJobQueue", f, 3, ErrMismatch},
	}
	for _, tc := range tests {
		if _, err := Decode(tc.cur, tc.op, tc.f, tc.want); !errors.Is(err, tc.err) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.err)
		}
	}
}

// FuzzDecode: Decode never panics, and a cursor that decodes encodes again
// to a cursor that decodes to the same keyset.
func FuzzDecode(f *testing.F) {
	h := Hash("")
	c, _ := Encode("op", h, []string{"a", "b"})
	f.Add(c)
	f.Add("e30")
	f.Fuzz(func(t *testing.T, s string) {
		k, err := Decode(s, "op", h, 2)
		if err != nil {
			return
		}
		again, err := Encode("op", h, k)
		if err != nil {
			t.Fatalf("a decoded keyset does not encode: %v", err)
		}
		k2, err := Decode(again, "op", h, 2)
		if err != nil || k2[0] != k[0] || k2[1] != k[1] {
			t.Fatalf("round trip: %v, %v", k2, err)
		}
	})
}
