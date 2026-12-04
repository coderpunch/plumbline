package config

import "testing"

// TestJobAPIURLBase: server.jobApiUrl is the base URL of the job API (Spec
// 9.2, Spec 5.2.5 key job-api). The wrapper appends the paths /job/v1/...
// to it (Spec 5.3.4) and the job API matches them exactly (Spec 7.5), so a
// path, a query or a fragment would send every job request to a wrong path.
// The load refuses them; an empty path or "/" passes.
func TestJobAPIURLBase(t *testing.T) {
	for _, u := range []string{"https://plumbline-api.plumbline.svc:8444", "https://plumbline-api.plumbline.svc:8444/"} {
		newFixture(RoleController, minimalYAML+"server:\n  jobApiUrl: "+u+"\n").mustLoad(t)
	}
	for _, u := range []string{
		"https://plumbline-api.plumbline.svc:8444//",
		"https://plumbline-api.plumbline.svc:8444/api",
		"https://plumbline-api.plumbline.svc:8444/job/v1/",
		"https://plumbline-api.plumbline.svc:8444?x=1",
		"https://plumbline-api.plumbline.svc:8444/?",
		"https://plumbline-api.plumbline.svc:8444#top",
	} {
		t.Run(u, func(t *testing.T) {
			newFixture(RoleController, minimalYAML+"server:\n  jobApiUrl: \""+u+"\"\n").
				wantOneProblem(t, "server.jobApiUrl", "no path, query or fragment")
		})
	}
}
