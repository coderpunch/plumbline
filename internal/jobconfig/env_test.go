package jobconfig

import "testing"

// TestCheckVariableName: a pool, a tenant file and the platform adapter get
// the allowlist of the configuration load (Spec 9.2, config.CheckJobEnvName):
// they cannot set a line of the controller (Spec 5.2.4) or a refused
// RENOVATE_X_* name; the Node.js names only come from a pool.
func TestCheckVariableName(t *testing.T) {
	cases := []struct {
		name     string
		pool, ok bool
	}{
		{"RENOVATE_X_REBASE_PAGINATION_LINKS", false, true},
		{"NODE_OPTIONS", true, true},
		{"NODE_OPTIONS", false, false},
		{"RENOVATE_X_EXEC_GPID_HANDLE", true, false},
		{"RENOVATE_REDIS_URL", true, false},
		{"PLUMBLINE_JOB_ID", false, false},
	}
	for _, c := range cases {
		if err := checkVariableName("test", c.name, c.pool); (err == nil) != c.ok {
			t.Errorf("checkVariableName(%q, pool %v) = %v, want ok %v", c.name, c.pool, err, c.ok)
		}
	}
}
