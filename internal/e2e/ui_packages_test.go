package e2e

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	oidcfake "github.com/coderpunch/plumbline/internal/testfake/oidc"
)

// TestST06PackagesRun is the in-process case of ST-06 for the Packages run
// (Spec 8.6 "Packages run", Spec 8.7 "CSRF"; M5): POST /ui/packages/jobs
// without the CSRF token, with the token of another session, from another
// origin or as a cross-site request gets 403 and adds no package-fanout
// task and no audit row; with the token of the session it answers 303 to
// the screen with result=queued and the matched count, adds one task and
// one audit row package-jobs.enqueue. A viewer gets 403 (System). The API
// switches api.betaPackagesEnabled and api.enableReporting are off: the
// screen ignores them (Spec 8.6, ADR-038).
func TestST06PackagesRun(t *testing.T) {
	e := newUIEnv(t, uiEnvOptions{Modes: []string{"oidc"}})
	// Spec 8.6: the Packages screen calls the service layer of Section 7.7
	// and ignores the API switches (ADR-038); both gates of the REST package
	// operations (Spec 7.1) are off here.
	e.env["PLUMBLINE_API_BETA_PACKAGES_ENABLED"] = "false"
	e.env["PLUMBLINE_API_ENABLE_REPORTING"] = "false"
	e.build()
	if e.cfg.API.BetaPackagesEnabled || e.cfg.API.EnableReporting {
		t.Fatalf("the API switches are on: betaPackagesEnabled %v, enableReporting %v", e.cfg.API.BetaPackagesEnabled, e.cfg.API.EnableReporting)
	}
	_, repoID := e.db.Repo(t, repoApp)
	e.db.Exec(t, `INSERT INTO plumbline.package_usage (repo_id, job_id, base_branch, package_file, manager, package_name, datasource)
VALUES ($1, gen_random_uuid(), 'main', 'package.json', 'npm', 'lodash', 'npm')`, repoID)

	e.idp.SetUser(oidcfake.Claims{"sub": "st06-a", "groups": []any{"plumbline-admins"}})
	a := e.browser()
	a.signInOIDC("/ui/")
	e.idp.SetUser(oidcfake.Claims{"sub": "st06-b", "groups": []any{"plumbline-admins"}})
	b := e.browser()
	b.signInOIDC("/ui/")
	e.idp.SetUser(oidcfake.Claims{"sub": "st06-v", "groups": []any{"plumbline-viewers"}})
	v := e.browser()
	v.signInOIDC("/ui/")

	form := func(tok string) url.Values {
		return url.Values{"datasource": {"npm"}, "packageName": {"lodash"}, "_csrf": {tok}}
	}
	for _, c := range []struct {
		name string
		do   func() answer
	}{
		{"no token", func() answer {
			return a.do(http.MethodPost, "/ui/packages/jobs", url.Values{"datasource": {"npm"}, "packageName": {"lodash"}}, nil)
		}},
		{"token of session B", func() answer { return a.do(http.MethodPost, "/ui/packages/jobs", form(b.csrf()), nil) }},
		{"foreign origin", func() answer {
			return a.do(http.MethodPost, "/ui/packages/jobs", form(a.csrf()), map[string]string{"Origin": "https://evil.example"})
		}},
		{"cross-site", func() answer {
			return a.do(http.MethodPost, "/ui/packages/jobs", form(a.csrf()), map[string]string{"Sec-Fetch-Site": "cross-site"})
		}},
		{"viewer", func() answer { return v.do(http.MethodPost, "/ui/packages/jobs", form(v.csrf()), nil) }},
	} {
		if got := c.do(); got.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", c.name, got.StatusCode)
		}
	}
	if n := e.int(`SELECT count(*) FROM plumbline.task WHERE action = 'package-fanout'`); n != 0 {
		t.Fatalf("a refused request added %d package-fanout tasks", n)
	}
	if n := e.int(`SELECT count(*) FROM plumbline.audit_log WHERE action = 'package-jobs.enqueue' AND result = 'ok'`); n != 0 {
		t.Fatalf("a refused request wrote %d ok audit rows", n)
	}
	ok := a.do(http.MethodPost, "/ui/packages/jobs", form(a.csrf()), nil)
	if ok.StatusCode != http.StatusSeeOther || !strings.HasSuffix(ok.Header.Get("Location"), "/ui/packages?result=queued&matched=1") {
		t.Fatalf("run with the token: %d Location %q", ok.StatusCode, ok.Header.Get("Location"))
	}
	if n := e.int(`SELECT count(*) FROM plumbline.task WHERE action = 'package-fanout'`); n != 1 {
		t.Errorf("%d package-fanout tasks after the run, want 1", n)
	}
	if n := e.int(`SELECT count(*) FROM plumbline.audit_log WHERE action = 'package-jobs.enqueue' AND result = 'ok' AND actor_kind = 'oidc'`); n != 1 {
		t.Errorf("%d audit rows package-jobs.enqueue of the run, want 1", n)
	}
}
