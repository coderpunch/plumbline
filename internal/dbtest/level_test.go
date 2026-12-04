package dbtest

import "testing"

// TestLevelSelection: Spec 13.1.5, "Go build tags select the levels: no tag
// for go, integration for pg". Spec 13.1.2: the go level uses "No network,
// no database, no container", so without the tag a database test skips, also
// with a URL and in CI. With the tag it runs; Spec 3.7.8: "In CI, the tests
// fail if the variable is absent. Local runs skip."
func TestLevelSelection(t *testing.T) {
	const u = "postgres://x@127.0.0.1/postgres"
	cases := []struct {
		name string
		env  map[string]string
		// the result at the go level and at the pg level
		goLevel, pgLevel result
	}{
		{"url, local", map[string]string{"PLUMBLINE_TEST_DATABASE_URL": u}, skipped, runs},
		{"url, CI", map[string]string{"PLUMBLINE_TEST_DATABASE_URL": u, "CI": "true"}, skipped, runs},
		{"prototype url", map[string]string{"TEST_DATABASE_URL": u}, skipped, runs},
		{"no url, local", map[string]string{}, skipped, skipped},
		{"no url, CI", map[string]string{"CI": "1"}, skipped, fails},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, skip, fail := baseURL(func(k string) string { return c.env[k] })
			want := c.goLevel
			if integration {
				want = c.pgLevel
			}
			var res result
			switch {
			case fail != "":
				res = fails
			case skip != "":
				res = skipped
			default:
				res = runs
				if got != u {
					t.Errorf("url %q, want %q", got, u)
				}
			}
			if res != want {
				t.Errorf("integration=%v: %s, want %s (skip %q, fail %q)", integration, res, want, skip, fail)
			}
		})
	}
}

type result string

const (
	runs    result = "runs"
	skipped result = "skips"
	fails   result = "fails"
)
