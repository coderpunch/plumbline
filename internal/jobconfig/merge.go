package jobconfig

// appendKeys are the array keys that append in layer order instead of
// replacing the array of a lower layer (Spec 5.4.2, Spec 9.5).
//
// Design choice: the rule applies at each depth (for example in `force`),
// as the CLI merges these mergeable options in each child configuration.
var appendKeys = map[string]bool{"hostRules": true, "packageRules": true}

// Merge merges the layers in order; a later layer wins (Spec 5.4.2):
//
//   - an object merges key by key, at all depths;
//   - an array replaces the array of a lower layer, except hostRules and
//     packageRules, which append in layer order;
//   - each other value replaces the value of a lower layer.
//
// Merge never changes a layer: the result holds copies.
func Merge(layers ...map[string]any) map[string]any {
	out := map[string]any{}
	for _, l := range layers {
		mergeInto(out, l)
	}
	return out
}

func mergeInto(dst, src map[string]any) {
	for k, v := range src {
		cur, has := dst[k]
		switch sv := v.(type) {
		case map[string]any:
			if dm, ok := cur.(map[string]any); ok && has {
				mergeInto(dm, sv)
				continue
			}
			dst[k] = deepCopy(sv)
		case []any:
			if da, ok := cur.([]any); ok && has && appendKeys[k] {
				dst[k] = append(da, deepCopy(sv).([]any)...)
				continue
			}
			dst[k] = deepCopy(sv)
		default:
			dst[k] = deepCopy(v)
		}
	}
}

// deepCopy copies a JSON-like value: map[string]any, []any and scalars.
func deepCopy(v any) any {
	switch t := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(t))
		for k, x := range t {
			m[k] = deepCopy(x)
		}
		return m
	case []any:
		a := make([]any, len(t))
		for i, x := range t {
			a[i] = deepCopy(x)
		}
		return a
	case []string:
		a := make([]any, len(t))
		for i, x := range t {
			a[i] = x
		}
		return a
	default:
		return v
	}
}
