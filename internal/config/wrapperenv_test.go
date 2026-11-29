package config

import "testing"

// TestIsWrapperEnvName: the I-01 allowlist of the wrapper (Spec 5.3.3,
// Spec 5.3.4): the exported names and the PLUMBLINE_* settings; every other
// name stops the job with exit code 80.
func TestIsWrapperEnvName(t *testing.T) {
	for name, want := range map[string]bool{
		"LOG_LEVEL": true, "RENOVATE_X_YARN_PROXY": true, "URL_REPLACE_12_TO": true, "OSV_OFFLINE_DATABASE_URL": true,
		"NO_PROXY": true, "PLUMBLINE_JOB_ID": true, "PLUMBLINE_DISK_FILTERS": true,
		"PLUMBLINE_MODE": false, "PLUMBLINE_JOB_DIR": false, "SSL_CERT_FILE": false, "URL_REPLACE_X_TO": false,
		"log_level": false, "": false,
	} {
		if got := IsWrapperEnvName(name); got != want {
			t.Errorf("IsWrapperEnvName(%q) = %v, want %v", name, got, want)
		}
	}
}

// TestCheckJobEnvName: the allowlist of Spec 9.2 for pools[].env (pool) and
// tenants[].jobEnvFile: RENOVATE_X_* and PIP_INDEX_URL, the Node.js names
// only for a pool, never a refused RENOVATE_X_* name.
func TestCheckJobEnvName(t *testing.T) {
	cases := []struct {
		name     string
		pool, ok bool
	}{
		{"RENOVATE_X_REBASE_PAGINATION_LINKS", false, true},
		{"PIP_INDEX_URL", false, true},
		{"NODE_OPTIONS", false, false},
		{"NODE_OPTIONS", true, true},
		{"RENOVATE_NODE_ARGS", true, true},
		{"RENOVATE_X_EXEC_GPID_HANDLE", true, false},
		{"RENOVATE_X_DELETE_CONFIG_FILE", false, false},
		{"LOG_LEVEL", true, false},
		{"HTTPS_PROXY", true, false},
	}
	for _, c := range cases {
		if err := CheckJobEnvName(c.name, c.pool); (err == nil) != c.ok {
			t.Errorf("CheckJobEnvName(%q, pool %v) = %v, want ok %v", c.name, c.pool, err, c.ok)
		}
	}
}
