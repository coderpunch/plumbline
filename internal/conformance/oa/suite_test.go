// Package oa holds tests CT-04 and CT-08 (Spec 13.2): the OpenAPI
// conformance method of Spec 7.11 against the OA copy in third_party/mend,
// with the harness of internal/conformance/harness and the seeded
// environment of internal/conformance/ctenv. CT-08 is the subset of the M1
// System operations and enqueueRepoJobPublic (Spec 7.3.1 row 19); CT-04 is
// the full run of all 35 operations of OA at M5 (FR-API-001).
package oa

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/conformance/ctenv"
	"github.com/coderpunch/plumbline/internal/conformance/harness"
)

// suite is one mode of a run: the harness, the environment and the handlers
// of the mode.
type suite struct {
	h    *harness.Harness
	e    *ctenv.Env
	mode harness.Mode
	hs   ctenv.Handlers
}

// cred is one credential with its scheme label (Spec 7.2 short forms).
type cred struct{ auth, scheme string }

func (s *suite) creds() (sec, plain, bad, allow, bypass, reader, outsider, gsys, grbac, limited cred) {
	c := s.e.Creds
	return cred{c.Secret, harness.SchemeSecret}, cred{c.SecretPlain, harness.SchemeSecretPlain},
		cred{c.Bad, harness.SchemeInvalid}, cred{c.Allow, harness.SchemeAllowlist}, cred{c.Bypass, harness.SchemeBypass},
		cred{c.Reader, harness.SchemeRBAC}, cred{c.Outsider, harness.SchemeRBAC}, cred{c.GSystem, harness.SchemeGrant},
		cred{c.GRBAC, harness.SchemeGrant}, cred{c.Limited, harness.SchemeGrant}
}

// do sends rq in the mode of the suite with the credential c (a zero cred
// sends none).
func (s *suite) do(t *testing.T, handler http.Handler, c cred, rq harness.Request) *httptest.ResponseRecorder {
	t.Helper()
	rq.Mode = s.mode
	rq.Auth, rq.Scheme = c.auth, c.scheme
	return s.h.Do(t, handler, rq)
}

// q builds query values from pairs; a repeated key gets each value.
func q(kv ...string) url.Values {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Add(kv[i], kv[i+1])
	}
	return v
}

// p builds path parameters from pairs.
func p(kv ...string) map[string]string {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

// authCases are the cases shared by each operation: 401 without a
// credential and with a refused one, 403 for an API key without the grant
// (Spec 8.1, EE-106) or the empty list of U-34, and 500 for a database fault where OA documents it.
func (s *suite) authCases(t *testing.T, rq harness.Request, with500 bool) {
	t.Helper()
	sec, _, bad, _, _, _, _, _, _, limited := s.creds()
	s.do(t, s.hs.OK, cred{}, withExpect(rq, 401, false))
	s.do(t, s.hs.OK, bad, withExpect(rq, 401, false))
	// U-34 (Spec 8.4 "List filters"): a key always has a static grant, so a
	// list operation gives it the filtered list, which is empty here; an
	// operation that names an object gives 403.
	w := s.do(t, s.hs.OK, limited, withExpect(rq, statusWithoutAnyScope(rq.Op), rq.Valid))
	if w.Code == 200 && strings.TrimSpace(w.Body.String()) != "[]" && !contains(w, `"total":0,`) {
		t.Errorf("%s for a key without a scope on the seed: %s, want an empty list (U-34)", rq.Op, harness.Truncate(w.Body.String()))
	}
	if with500 {
		s.do(t, s.hs.Broken, sec, withExpect(rq, 500, rq.Valid))
	}
}

func withExpect(rq harness.Request, status int, valid bool) harness.Request {
	rq.Expect, rq.Valid = status, valid
	return rq
}

// header returns the header of a recorder, for the state asserts.
func header(w *httptest.ResponseRecorder, k string) string { return w.Header().Get(k) }

// contains reports whether the body of w contains s.
func contains(w *httptest.ResponseRecorder, s string) bool {
	return strings.Contains(w.Body.String(), s)
}
