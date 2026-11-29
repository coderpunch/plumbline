package jobconfig

import (
	"reflect"
	"testing"
)

// TestMerge checks the merge rules of Spec 5.4.2 and Spec 9.5.
func TestMerge(t *testing.T) {
	tests := []struct {
		name   string
		layers []map[string]any
		want   map[string]any
	}{
		{
			name: "a later layer wins for a scalar",
			layers: []map[string]any{
				{"prHourlyLimit": int64(2), "onboarding": true},
				{"prHourlyLimit": int64(5)},
			},
			want: map[string]any{"prHourlyLimit": int64(5), "onboarding": true},
		},
		{
			name: "an object merges key by key at all depths",
			layers: []map[string]any{
				{"toolSettings": map[string]any{"jvmMaxMemory": int64(512), "deep": map[string]any{"a": "1", "b": "1"}}},
				{"toolSettings": map[string]any{"nodeMaxMemory": 2048, "deep": map[string]any{"b": "2"}}},
			},
			want: map[string]any{"toolSettings": map[string]any{
				"jvmMaxMemory": int64(512), "nodeMaxMemory": 2048,
				"deep": map[string]any{"a": "1", "b": "2"},
			}},
		},
		{
			name: "an array replaces the array of a lower layer",
			layers: []map[string]any{
				{"labels": []any{"a", "b"}},
				{"labels": []any{"c"}},
			},
			want: map[string]any{"labels": []any{"c"}},
		},
		{
			name: "hostRules and packageRules append in layer order",
			layers: []map[string]any{
				{"hostRules": []any{"h1"}, "packageRules": []any{"p1"}},
				{"hostRules": []any{"h2"}, "packageRules": []any{"p2", "p3"}},
				{"hostRules": []any{"h3"}},
			},
			want: map[string]any{"hostRules": []any{"h1", "h2", "h3"}, "packageRules": []any{"p1", "p2", "p3"}},
		},
		{
			name: "an object replaces a scalar and a scalar replaces an object",
			layers: []map[string]any{
				{"a": "x", "b": map[string]any{"k": "v"}},
				{"a": map[string]any{"k": "v"}, "b": nil},
			},
			want: map[string]any{"a": map[string]any{"k": "v"}, "b": nil},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Merge(tt.layers...); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Merge = %#v, want %#v", got, tt.want)
			}
		})
	}
}

// TestMergeDoesNotChangeLayers: the configuration layers stay the same for
// the next job (Spec 5.4.2).
func TestMergeDoesNotChangeLayers(t *testing.T) {
	low := map[string]any{"hostRules": []any{map[string]any{"matchHost": "a"}}, "o": map[string]any{"k": "1"}}
	high := map[string]any{"hostRules": []any{map[string]any{"matchHost": "b"}}, "o": map[string]any{"k": "2"}}
	got := Merge(low, high)
	got["o"].(map[string]any)["k"] = "changed"
	got["hostRules"].([]any)[0].(map[string]any)["matchHost"] = "changed"
	if low["o"].(map[string]any)["k"] != "1" || high["o"].(map[string]any)["k"] != "2" {
		t.Error("Merge changed an object of a layer")
	}
	if low["hostRules"].([]any)[0].(map[string]any)["matchHost"] != "a" || len(low["hostRules"].([]any)) != 1 {
		t.Error("Merge changed the hostRules of a layer")
	}
}
