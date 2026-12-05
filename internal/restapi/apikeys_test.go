package restapi

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

// Spec 7.4 "API keys" create checks without a database: the lifetime rule
// (M3 critic addition C-4: each positive duration up to the maximum), the
// name rule and the scope grammar with the removal of duplicates.
func TestParseCreateKey(t *testing.T) {
	keys := config.APIKeys{DefaultLifetime: 2160 * time.Hour, MaxLifetime: 8760 * time.Hour}
	for _, tc := range []struct {
		body     string
		ok       bool
		lifetime time.Duration
		scopes   string
	}{
		{`{"name": "a", "scopes": ["system"]}`, true, 2160 * time.Hour, "system"},
		{`{"name": "a", "scopes": ["system", "org:read@x", "system"], "expiresIn": "1ns"}`, true, time.Nanosecond, "system,org:read@x"},
		{`{"name": "a", "scopes": ["system"], "expiresIn": "8760h"}`, true, 8760 * time.Hour, "system"},
		{`{"name": "a", "scopes": ["system"], "expiresIn": "8760h1s"}`, false, 0, ""},
		{`{"name": "a", "scopes": ["system"], "expiresIn": "0"}`, false, 0, ""},
		{`{"name": "a", "scopes": ["system"], "expiresIn": "99999999999999h"}`, false, 0, ""},
		{`{"name": "` + strings.Repeat("x", 100) + `", "scopes": ["system"]}`, true, 2160 * time.Hour, "system"},
		{`{"name": "a\u0085", "scopes": ["system"]}`, false, 0, ""},
		{`{"name": "a", "scopes": ["repo:write@coderpunch/h3xinfra/x"]}`, true, 2160 * time.Hour, "repo:write@coderpunch/h3xinfra/x"},
		{`{"name": "a", "scopes": ["repo:write@*/*"]}`, true, 2160 * time.Hour, "repo:write@*/*"},
		{`{"name": "a", "scopes": ["System"]}`, false, 0, ""},
		{`{"name": "a", "scopes": [""]}`, false, 0, ""},
	} {
		k, err := parseCreateKey([]byte(tc.body), keys)
		if (err == nil) != tc.ok {
			t.Fatalf("%s: err %v, want ok %v", tc.body, err, tc.ok)
		}
		if !tc.ok {
			if e, ok := asAPIError(err); !ok || e.Code != "invalid-body" {
				t.Fatalf("%s: error %v, want invalid-body", tc.body, err)
			}
			continue
		}
		if k.lifetime != tc.lifetime || strings.Join(k.scopes, ",") != tc.scopes {
			t.Fatalf("%s: %+v", tc.body, k)
		}
	}
}

// Spec 8.3: the target api-key:<id> uses an id that an api_key row can
// have, else NULL (design choice of apiKeyTarget).
func TestAPIKeyTarget(t *testing.T) {
	for id, want := range map[string]string{
		"0123456789abcdef":      "api-key:0123456789abcdef",
		"abcd1234":              "api-key:abcd1234",
		"abc":                   "",
		"0123456789ABCDEF":      "",
		strings.Repeat("a", 33): "",
		"a b c d e f":           "",
	} {
		if got := apiKeyTarget(id); got != want {
			t.Errorf("apiKeyTarget(%q) = %q, want %q", id, got, want)
		}
	}
}

// Spec 7.4 "Audit log" parameters without a database: each RFC 3339 form
// of from and to; one canonical filter for two spellings of one time; the
// 256-byte limit of actor and action.
func TestParseAuditQuery(t *testing.T) {
	a, err := parseAuditQuery(url.Values{"from": {"2026-12-05T11:00:00+01:00"}, "actor": {"x"}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := parseAuditQuery(url.Values{"from": {"2026-12-05t10:00:00.000z"}, "actor": {"x"}})
	if err != nil {
		t.Fatal(err)
	}
	if a.filter != b.filter || !a.from.Equal(*b.from) || a.limit != DefaultLimit {
		t.Fatalf("filters %q %q", a.filter, b.filter)
	}
	c, err := parseAuditQuery(url.Values{"actor": {""}})
	if err != nil || c.filter == "" || c.actor == nil {
		t.Fatalf("an empty actor is a filter: %+v %v", c, err)
	}
	for _, q := range []url.Values{
		{"from": {"2026-12-05 10:00:00Z"}},
		{"to": {"10:00"}},
		{"action": {strings.Repeat("é", 129)}},
	} {
		if _, err := parseAuditQuery(q); err == nil {
			t.Errorf("%v: no error", q)
		} else if e, ok := asAPIError(err); !ok || e.Code != "invalid-parameter" {
			t.Errorf("%v: %v", q, err)
		}
	}
	if string(auditDetails([]byte(`null`))) != "{}" || string(auditDetails([]byte(` {"a":1}`))) != `{"a":1}` {
		t.Fatal("auditDetails")
	}
}
