package config

import "testing"

// TestUploadCapsPositive: Spec 9.2 depot.state.maxBytes is the "Body cap of
// PUT /job/v1/repo-cache (Section 7.5)", and Spec 5.3 gives the job the
// same cap as PLUMBLINE_CACHE_MAX_BYTES (Spec 7.5, Spec 5.2: the wrapper
// and the API apply the same caps); limits.uploads.logMaxBytes and
// reportMaxBytes are the caps of PUT /job/v1/log and /report, given to the
// job as PLUMBLINE_LOG_MAX_BYTES and PLUMBLINE_REPORT_MAX_BYTES. A cap of 0
// bytes stops the load with one problem line (UT-01), from the YAML file
// and from the environment, so the API and the job never disagree on it.
func TestUploadCapsPositive(t *testing.T) {
	for _, c := range []struct {
		name, yaml string
		env        map[string]string
		path       string
	}{
		{"depot.state.maxBytes", "depot: {state: {maxBytes: \"0\"}}\n", nil, "depot.state.maxBytes"},
		{"depot.state.maxBytes int", "depot: {state: {maxBytes: 0}}\n", nil, "depot.state.maxBytes"},
		{"depot.state.maxBytes 0Mi", "depot: {state: {maxBytes: 0Mi}}\n", nil, "depot.state.maxBytes"},
		{"PLUMBLINE_DEPOT_STATE_MAX_BYTES", "", map[string]string{"PLUMBLINE_DEPOT_STATE_MAX_BYTES": "0"}, "depot.state.maxBytes"},
		{"limits.uploads.logMaxBytes", "limits: {uploads: {logMaxBytes: \"0\"}}\n", nil, "limits.uploads.logMaxBytes"},
		{"limits.uploads.reportMaxBytes", "limits: {uploads: {reportMaxBytes: \"0\"}}\n", nil, "limits.uploads.reportMaxBytes"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, role := range []Role{RoleController, RoleAPI} {
				f := newFixture(role, minimalYAML+c.yaml)
				for k, v := range c.env {
					f.env[k] = v
				}
				f.wantOneProblem(t, c.path, "1 or more")
			}
		})
	}
	// The smallest cap, 1 byte, loads; Bytes gives the value the job and
	// the API use.
	cfg := newFixture(RoleController, minimalYAML+"depot: {state: {maxBytes: \"1\"}}\nlimits: {uploads: {logMaxBytes: 1, reportMaxBytes: 1Ki}}\n").mustLoad(t)
	if got := cfg.Depot.State.MaxBytes.Bytes(); got != 1 {
		t.Errorf("depot.state.maxBytes = %d, want 1", got)
	}
	if got := cfg.Limits.Uploads.ReportMaxBytes.Bytes(); got != 1024 {
		t.Errorf("limits.uploads.reportMaxBytes = %d, want 1024", got)
	}
}
