package oa

import (
	"testing"

	"github.com/coderpunch/plumbline/internal/conformance/ctenv"
	"github.com/coderpunch/plumbline/internal/conformance/harness"
	"github.com/coderpunch/plumbline/internal/conformance/openapi"
)

// m1Operations are the operations of CT-08: the seven System operations
// that Spec 13.2 names, and enqueueRepoJobPublic, which M1 serves for the
// server API secret (Spec 7.3.1 row 19, "S in M1").
var m1Operations = []string{
	"getStatus", "requestAppSync", "enqueueRepoJob", "getTaskQueue", "getJobQueue", "downloadJobLogs",
	"getPrometheusMetrics", "enqueueRepoJobPublic",
}

// CT-08, Spec 7.11 step 1 and step 4: the copies of third_party/mend match
// SOURCE; the OA file is 3.1; the validator covers each schema keyword of
// the file; the M1 operations have the methods and paths of Spec 7.3.1; each
// operation of the table of Spec 7.11 exists in OA.
func TestCT08Contract(t *testing.T) {
	if err := openapi.VerifySource(harness.MendDir(t)); err != nil {
		t.Fatal(err)
	}
	d := harness.OAProfile(t, ctenv.Version).Doc
	if bad := d.UnsupportedKeywords(); len(bad) != 0 {
		t.Fatalf("keywords outside the validator subset: %v", bad)
	}
	want := map[string]string{
		"getPrometheusMetrics": "GET /metrics",
		"requestAppSync":       "POST /system/v1/sync",
		"enqueueRepoJob":       "POST /system/v1/jobs/add",
		"getStatus":            "GET /system/v1/status",
		"getTaskQueue":         "GET /system/v1/tasks/queue",
		"getJobQueue":          "GET /system/v1/jobs/queue",
		"downloadJobLogs":      "GET /system/v1/jobs/logs/{jobId}",
		"enqueueRepoJobPublic": "POST /api/v1/repos/{orgRepo}/-/jobs/run",
	}
	for id, mp := range want {
		op, err := d.Operation(id)
		if err != nil {
			t.Fatal(err)
		}
		if got := op.Method + " " + op.Path; got != mp {
			t.Errorf("%s: OA has %s, Spec 7.3.1 has %s", id, got, mp)
		}
	}
	if n := len(d.Operations()); n != 35 {
		t.Errorf("OA has %d operations, Spec 7.3 has 35", n)
	}
	for _, row := range harness.OADifferences {
		for _, id := range append(append([]string{}, row.Ops...), row.Except...) {
			if _, err := d.Operation(id); err != nil {
				t.Errorf("row %s of Spec 7.11: %v", row.Kind, err)
			}
		}
	}
	for name := range harness.OAExtensionFields {
		if _, err := d.Node("#/components/schemas/" + name); err != nil {
			t.Errorf("extension table of Spec 7.2: %v", err)
		}
	}
	for _, name := range harness.OAClosedSchemas {
		if ap, err := d.Node("#/components/schemas/" + name + "/additionalProperties"); err != nil || ap != false {
			t.Errorf("%s: additionalProperties %v, %v; Spec 7.2 says false", name, ap, err)
		}
	}
}

// CT-08, Spec 7.11 "Allowed differences", row Status: the test must show
// that license {} passes the schema (ADR-011, EE-250), alone and in a
// minimal Status.
func TestCT08LicenseEmptyObject(t *testing.T) {
	d := harness.OAProfile(t, ctenv.Version).Doc
	lic, err := d.Node("#/components/schemas/Status/properties/license")
	if err != nil {
		t.Fatal(err)
	}
	if r := d.ValidateJSON(lic, []byte(`{}`)); !r.OK() {
		t.Fatalf("license {} fails OA: %v", r.Problems)
	}
	body := `{"bootTime":"2026-11-28T06:00:01.120Z","endpoint":"https://api.github.com/","app":{"repositoryCount":0,"organizationCount":0},
"scheduler":{"allJobs":{"cron":"30 0 1 * *","lastScheduling":null},"sync":{"cron":"0 */4 * * *","lastScheduling":null}},
"webhooks":{"lastValidWebhookReceived":null},"jobs":{"history":{"processed":0},"queue":{"size":0,"inProgress":[]}},
"renovateVersion":"45.3.2","license":{}}`
	if r := d.ValidateJSON(openapi.SchemaRef("Status"), []byte(body)); !r.OK() || len(r.Extensions) != 0 {
		t.Fatalf("a Status with license {} fails OA: %v %v", r.Problems, r.Extensions)
	}
}

// CT-08 (Spec 13.2, Spec 7.11 steps 2 to 5 and 7): each M1 operation, one
// time for each documented status code, in the modes strict and ee. The
// handler has the real authentication chain; the caller of each 403 is a
// real plb_ API key without the system grant (Design choice: M3 Q-8).
func TestCT08Conformance(t *testing.T) {
	e := ctenv.New(t)
	h := harness.New(harness.OAProfile(t, ctenv.Version))
	for _, mode := range harness.Modes {
		s := &suite{h: h, e: e, mode: mode, hs: e.Handlers(t, mode)}
		t.Run(string(mode), func(t *testing.T) { s.m1Cases(t) })
	}
	h.CheckCoverage(t, m1Operations)
}
