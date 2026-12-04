package jobconfig

import (
	"encoding/json"
	"math"
	"testing"
)

// TestCanonicalNumbers uses number vectors of RFC 8785 Appendix B and the
// ECMAScript rules of RFC 8785 Section 3.2.2.3 (Spec 5.16.2).
func TestCanonicalNumbers(t *testing.T) {
	tests := []struct {
		in   float64
		want string
	}{
		{0, "0"},
		{math.Copysign(0, -1), "0"},
		{1, "1"},
		{-1, "-1"},
		{4.5, "4.5"},
		{0.002, "0.002"},
		{0.000001, "0.000001"},
		{1e-7, "1e-7"},
		{1e21, "1e+21"},
		{1e30, "1e+30"},
		{1e20, "100000000000000000000"},
		{123456789012345680000, "123456789012345680000"},
		{9007199254740992, "9007199254740992"},
		{9007199254740994, "9007199254740994"},
		{5e-324, "5e-324"},
		{1.7976931348623157e308, "1.7976931348623157e+308"},
		{-1.5e-10, "-1.5e-10"},
		{333333333.3333333, "333333333.3333333"},
		{0.1, "0.1"},
	}
	for _, tt := range tests {
		got, err := Canonical(tt.in)
		if err != nil {
			t.Fatalf("Canonical(%v): %v", tt.in, err)
		}
		if string(got) != tt.want {
			t.Errorf("Canonical(%v) = %s, want %s", tt.in, got, tt.want)
		}
	}
	for _, bad := range []float64{math.NaN(), math.Inf(1)} {
		if _, err := Canonical(bad); err == nil {
			t.Errorf("Canonical(%v): no error", bad)
		}
	}
}

// TestCanonical checks the key order, the white space and the string
// escapes of RFC 8785 (Spec 5.16.2).
func TestCanonical(t *testing.T) {
	tests := []struct {
		name string
		in   any
		want string
	}{
		{"keys in byte order, no white space",
			map[string]any{"b": int64(1), "a": []any{true, false, nil}, "A": map[string]any{"z": 1, "y": 2}},
			`{"A":{"y":2,"z":1},"a":[true,false,null],"b":1}`},
		{"escapes of RFC 8785",
			"\"\\\b\f\n\r\t\x01\x1f/<>& é€😀",
			`"\"\\\b\f\n\r\t\u0001\u001f/<>&` + " é€😀" + `"`},
		{"json.Number and []string", map[string]any{"n": json.Number("16"), "s": []string{"x"}}, `{"n":16,"s":["x"]}`},
		{"empty containers", map[string]any{"a": []any{}, "o": map[string]any{}}, `{"a":[],"o":{}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Canonical(tt.in)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("Canonical = %s, want %s", got, tt.want)
			}
		})
	}
	if _, err := Canonical(map[string]any{"x": struct{}{}}); err == nil {
		t.Error("Canonical of an unsupported type: no error")
	}
	if _, err := Canonical("\xff"); err == nil {
		t.Error("Canonical of a string that is not UTF-8: no error")
	}
}
