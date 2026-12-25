package cluster

// The evaluators of ET-14 (et14_test.go) with their tests on fixed data: the
// check of the stub records, the Merge Confidence error kind, the
// certificate errors and the package name of a lookup. This file has no
// build tag, so they are tested in each `go test ./...` without h3xinfra (as
// et10_parse_test.go, M4 Q-96).

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/testfake/mend"
)

// et14Package returns the package name of <datasource>/<package>/<from>/<to>
// as the CLI names it in a pull request (%2f and %3A undone).
func et14Package(lookup string) string {
	parts := strings.Split(lookup, "/")
	if len(parts) < 2 {
		return lookup
	}
	if p, err := url.PathUnescape(parts[1]); err == nil {
		return p
	}
	return parts[1]
}

// checkStubRequests returns the problems of the records against Spec 6.12:
// each wanted path (below base) arrived as a GET; each request has exactly
// the headers Accept, Authorization and User-Agent; the credential is a
// Bearer value other than the placeholder. It never returns a credential.
func checkStubRequests(reqs []mend.Request, base string, want []string, placeholder string) []string {
	sum := sha256.Sum256([]byte(placeholder))
	placeholderHash := "Bearer sha256:" + hex.EncodeToString(sum[:])
	var problems []string
	seen := map[string]bool{}
	for _, r := range reqs {
		seen[r.Method+" "+r.RequestURI] = true
		var names []string
		for n := range r.Header {
			names = append(names, n)
		}
		slices.Sort(names)
		if !slices.Equal(names, []string{"Accept", "Authorization", "User-Agent"}) {
			problems = append(problems, fmt.Sprintf("%s: headers %v, want Accept, Authorization, User-Agent (Spec 6.12)", r.RequestURI, names))
		}
		switch auth := r.Header.Get("Authorization"); {
		case auth == placeholderHash:
			problems = append(problems, r.RequestURI+": the stub got the placeholder, not the key (Spec 6.12)")
		case !strings.HasPrefix(auth, "Bearer sha256:"):
			problems = append(problems, r.RequestURI+": the credential is not a Bearer value")
		}
	}
	for _, p := range want {
		if !seen[http.MethodGet+" "+base+p] {
			problems = append(problems, "the stub got no GET "+base+p)
		}
	}
	return problems
}

// mcErrors returns the Merge Confidence error lines of a debug log of the
// CLI (renovate/lib/util/merge-confidence/index.ts apiErrorHandler): the
// message, err.code and err.statusCode.
func mcErrors(lines []map[string]any) []string {
	var out []string
	for _, l := range lines {
		msg, _ := l["msg"].(string)
		lower := strings.ToLower(msg)
		if !strings.Contains(lower, "merge confidence") ||
			!(strings.Contains(lower, "fail") || strings.Contains(lower, "error") || strings.Contains(lower, "rejected")) {
			continue
		}
		e := msg
		if err, ok := l["err"].(map[string]any); ok {
			if c, ok := err["code"].(string); ok {
				e += " code=" + c
			}
			if s, ok := num(err["statusCode"]); ok {
				e += " statusCode=" + strconv.Itoa(int(s))
			}
		}
		out = append(out, e)
	}
	return out
}

// errorKind classifies the Merge Confidence errors of a run for the record
// of Section 7.8: ECONNREFUSED, ETIMEDOUT, ECONNRESET, http-<status>, other
// or none; aborted tells whether the CLI stopped the run.
func errorKind(errs []string) (kind string, aborted bool) {
	kind = "none"
	for _, e := range errs {
		aborted = aborted || strings.Contains(e, "aborting run")
		switch {
		case strings.Contains(e, "code=ECONNREFUSED"):
			kind = "ECONNREFUSED"
		case strings.Contains(e, "code=ETIMEDOUT"):
			kind = "ETIMEDOUT"
		case strings.Contains(e, "code=ECONNRESET"):
			kind = "ECONNRESET"
		case strings.Contains(e, "statusCode="):
			kind = "http-" + e[strings.LastIndex(e, "statusCode=")+len("statusCode="):]
		case kind == "none":
			kind = "other"
		}
	}
	return kind, aborted
}

// certErrorCodes are the Node.js codes of a failed certificate check.
var certErrorCodes = []string{
	"UNABLE_TO_VERIFY_LEAF_SIGNATURE", "SELF_SIGNED_CERT_IN_CHAIN", "DEPTH_ZERO_SELF_SIGNED_CERT",
	"UNABLE_TO_GET_ISSUER_CERT_LOCALLY", "UNABLE_TO_GET_ISSUER_CERT", "CERT_HAS_EXPIRED",
	"ERR_TLS_CERT_ALTNAME_INVALID", "CERT_UNTRUSTED",
}

// certErrors returns the certificate error codes of a debug log.
func certErrors(lines []map[string]any) []string {
	var out []string
	for _, l := range lines {
		b, _ := json.Marshal(l)
		for _, c := range certErrorCodes {
			if strings.Contains(string(b), c) && !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
	}
	return out
}

// TestET14Helpers checks the evaluation rules of ET-14 on fixed data; it
// needs no cluster and runs in each go test ./...
func TestET14Helpers(t *testing.T) {
	hash := func(s string) string {
		h := sha256.Sum256([]byte(s))
		return "Bearer sha256:" + hex.EncodeToString(h[:])
	}
	hdr := func(auth string) http.Header {
		return http.Header{"Accept": {"application/json"}, "Authorization": {auth}, "User-Agent": {"plumbline/1"}}
	}
	good := []mend.Request{
		{Method: "GET", RequestURI: "/api/mc/availability", Header: hdr(hash("dummy"))},
		{Method: "GET", RequestURI: "/api/mc/json/npm/@sp%2fa/1.0.0/1.1.0", Header: hdr(hash("dummy"))},
	}
	want := []string{"api/mc/availability", "api/mc/json/npm/@sp%2fa/1.0.0/1.1.0"}
	if p := checkStubRequests(good, "/", want, "plumbline-mc-placeholder"); len(p) != 0 {
		t.Errorf("good records: %v", p)
	}
	bad := []mend.Request{
		{Method: "GET", RequestURI: "/api/mc/availability", Header: hdr(hash("plumbline-mc-placeholder"))},
		{Method: "GET", RequestURI: "/x", Header: http.Header{"Authorization": {hash("dummy")}, "Cookie": {"c"}}},
	}
	if p := checkStubRequests(bad, "/", want, "plumbline-mc-placeholder"); len(p) != 3 {
		t.Errorf("bad records: %d problems %v, want placeholder, headers and a missing path", len(p), p)
	}

	lines := []map[string]any{
		{"msg": "merge confidence API - successfully authenticated"},
		{"msg": "error fetching merge confidence data", "err": map[string]any{"code": "ECONNREFUSED"}},
	}
	if k, ab := errorKind(mcErrors(lines)); k != "ECONNREFUSED" || ab {
		t.Errorf("ECONNREFUSED: %s %v", k, ab)
	}
	lines = []map[string]any{{"msg": "merge confidence API failure: 5xx - aborting run", "err": map[string]any{"statusCode": 502.0}}}
	if k, ab := errorKind(mcErrors(lines)); k != "http-502" || !ab {
		t.Errorf("502: %s %v", k, ab)
	}
	lines = []map[string]any{{"msg": "merge confidence API request failed - aborting run", "err": map[string]any{"code": "ETIMEDOUT"}}}
	if k, ab := errorKind(mcErrors(lines)); k != "ETIMEDOUT" || !ab {
		t.Errorf("ETIMEDOUT: %s %v", k, ab)
	}
	if k, _ := errorKind(nil); k != "none" {
		t.Errorf("no error: %s", k)
	}
	if got := certErrors([]map[string]any{{"err": map[string]any{"code": "SELF_SIGNED_CERT_IN_CHAIN"}}}); len(got) != 1 {
		t.Errorf("certErrors: %v", got)
	}
	if et14Package("npm/@sp10%2fpkg/1.0.0/1.1.0") != "@sp10/pkg" || et14Package("maven/g%3Aa/1/2") != "g:a" {
		t.Error("et14Package")
	}
}
