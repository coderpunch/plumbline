package cursor

import (
	"encoding/base64"
	"errors"
	"slices"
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

// lineSepCursor is a cursor of op "op" with the filter hash h whose JSON has
// 230 raw copies of sep (U+2028 or U+2029, 3 bytes each) in its first
// keyset value: 991 bytes, so Decode accepts it. encoding/json writes each
// of the two as the 6 bytes \u2028 or \u2029, also without the HTML escape,
// so Encode of its keyset needs more than MaxBytes.
func lineSepCursor(h, sep string) string {
	raw := `{"v":1,"op":"op","k":["` + strings.Repeat(sep, 230) + `","b"],"f":"` + h + `"}`
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// Spec 7.2 "Pagination" (a cursor longer than 1024 bytes gets 400) and
// Spec 7.7 (the JSON escapes of U+2028 and U+2029; Design choice: M5
// Q-12): Decode accepts a cursor of at most MaxBytes whose JSON has raw
// U+2028 or U+2029, but its keyset can need more than MaxBytes when it is
// encoded again. Encode then refuses it with ErrInvalid; it never returns
// a cursor that Decode refuses. The server never encodes a decoded cursor
// again: the next cursor comes from the last row of the page. The seed of
// FuzzDecode reaches this branch.
func TestDecodedCursorAboveLimitAfterEscape(t *testing.T) {
	h := Hash("")
	for _, sep := range []string{"\u2028", "\u2029"} {
		c := lineSepCursor(h, sep)
		if len(c) > MaxBytes {
			t.Fatalf("%q: the cursor has %d bytes, want at most %d", sep, len(c), MaxBytes)
		}
		k, err := Decode(c, "op", h, 2)
		if err != nil || !slices.Equal(k, []string{strings.Repeat(sep, 230), "b"}) {
			t.Fatalf("%q: Decode = %q, %v; want the keyset", sep, k, err)
		}
		if n := EncodedLen("op", h, k); n <= MaxBytes {
			t.Fatalf("%q: EncodedLen = %d, want above %d (6 bytes for each escape)", sep, n, MaxBytes)
		}
		if again, err := Encode("op", h, k); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%q: Encode = %d bytes, %v; want ErrInvalid", sep, len(again), err)
		}
	}
}

// FuzzDecode: Decode never panics. A cursor that decodes encodes again to
// a cursor that decodes to the same keyset, unless the JSON escapes of
// Encode make it longer than MaxBytes: then Encode returns ErrInvalid
// (TestDecodedCursorAboveLimitAfterEscape). The size is the only reason,
// because Decode and Encode apply the same text check to the keyset.
func FuzzDecode(f *testing.F) {
	h := Hash("")
	c, _ := Encode("op", h, []string{"a", "b"})
	f.Add(c)
	f.Add("e30")
	f.Add(lineSepCursor(h, "\u2028"))
	f.Add(lineSepCursor(h, "\u2029"))
	f.Fuzz(func(t *testing.T, s string) {
		k, err := Decode(s, "op", h, 2)
		if err != nil {
			return
		}
		again, err := Encode("op", h, k)
		if n := EncodedLen("op", h, k); n > MaxBytes {
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("a keyset of %d encoded bytes: Encode = %d bytes, %v; want ErrInvalid", n, len(again), err)
			}
			return
		}
		if err != nil {
			t.Fatalf("a decoded keyset does not encode: %v", err)
		}
		k2, err := Decode(again, "op", h, 2)
		if err != nil || !slices.Equal(k2, k) {
			t.Fatalf("round trip: %v, %v", k2, err)
		}
	})
}
