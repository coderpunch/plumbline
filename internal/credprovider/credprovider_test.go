package credprovider

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"reflect"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
)

type memFS map[string]string

func (m memFS) read(p string) ([]byte, error) {
	s, ok := m[p]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
	}
	return []byte(s), nil
}

// TestHostRuleMap: the typed fields and the other keys of a tenant rule
// make one object; an empty typed field is left out (Spec 2.8.3).
func TestHostRuleMap(t *testing.T) {
	r := HostRule{MatchHost: "ghcr.io", Username: "u", Password: "p", Extra: map[string]any{"timeout": 1000.0, "authType": "Basic"}}
	want := map[string]any{"matchHost": "ghcr.io", "username": "u", "password": "p", "timeout": 1000.0, "authType": "Basic"}
	if got := r.Map(); !reflect.DeepEqual(got, want) {
		t.Errorf("Map = %v, want %v", got, want)
	}
	data, err := json.Marshal(r)
	if err != nil || string(data) != `{"authType":"Basic","matchHost":"ghcr.io","password":"p","timeout":1000,"username":"u"}` {
		t.Errorf("MarshalJSON = %s, %v", data, err)
	}
	r.Map()["matchHost"] = "changed"
	if r.MatchHost != "ghcr.io" {
		t.Error("a change of Map changed the rule")
	}
}

// TestStatic reads the tenant file and the rule files at each call
// (Spec 5.5.1): a rotated value reaches the next job.
func TestStatic(t *testing.T) {
	files := memFS{
		"/t.json": `[{"matchHost":"ghcr.io","username":"u","password":"old-secret","timeout":1000}]`,
		"/r.json": `[{"matchHost":"corp.io","hostType":"docker","token":"rule-secret"}]`,
	}
	s := Static{ReadFile: files.read}
	req := Request{Tenant: config.Tenant{ID: "coderpunch", HostRulesFile: "/t.json"}, RuleFiles: []config.Path{"/r.json"}}
	rules, err := s.HostRules(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	want := []HostRule{
		{MatchHost: "ghcr.io", Username: "u", Password: "old-secret", Extra: map[string]any{"timeout": 1000.0}, Source: "/t.json#0"},
		{MatchHost: "corp.io", HostType: "docker", Token: "rule-secret", Source: "/r.json#0"},
	}
	if !reflect.DeepEqual(rules, want) {
		t.Errorf("HostRules = %+v, want %+v", rules, want)
	}
	files["/t.json"] = `[{"matchHost":"ghcr.io","username":"u","password":"new-secret"}]`
	rules, err = s.HostRules(context.Background(), req)
	if err != nil || rules[0].Password != "new-secret" {
		t.Errorf("after the rotation: %+v, %v", rules, err)
	}
	if rules, err := s.HostRules(context.Background(), Request{Tenant: config.Tenant{ID: "x"}}); err != nil || len(rules) != 0 {
		t.Errorf("a tenant without files: %v, %v", rules, err)
	}
}

// TestStaticErrors: a missing or invalid file is an error that never holds
// a value.
func TestStaticErrors(t *testing.T) {
	files := memFS{"/bad.json": `{"matchHost":"x","password":"secret-in-file"}`}
	s := Static{ReadFile: files.read}
	for _, p := range []config.Path{"/missing.json", "/bad.json"} {
		_, err := s.HostRules(context.Background(), Request{Tenant: config.Tenant{HostRulesFile: p}})
		if err == nil {
			t.Errorf("%s: no error", p)
			continue
		}
		if strings.Contains(err.Error(), "secret-in-file") {
			t.Errorf("%s: the error holds a value: %v", p, err)
		}
	}
}

type fakeProvider struct {
	name  string
	rules []HostRule
	err   error
}

func (f fakeProvider) Name() string { return f.name }

func (f fakeProvider) HostRules(context.Context, Request) ([]HostRule, error) { return f.rules, f.err }

// TestChain: the rules of the providers append in chain order; the static
// rules come before the rules of the optional acr provider (Spec 2.8.3).
func TestChain(t *testing.T) {
	c := Chain{
		fakeProvider{name: "static", rules: []HostRule{{MatchHost: "a"}}},
		fakeProvider{name: "acr", rules: []HostRule{{MatchHost: "b"}, {MatchHost: "c"}}},
	}
	rules, err := c.HostRules(context.Background(), Request{})
	if err != nil || len(rules) != 3 || rules[0].MatchHost != "a" || rules[2].MatchHost != "c" {
		t.Errorf("Chain = %+v, %v", rules, err)
	}
	c = append(c, fakeProvider{name: "broken", err: errors.New("down")})
	if rules, err := c.HostRules(context.Background(), Request{}); err == nil || rules != nil || !strings.Contains(err.Error(), "broken") {
		t.Errorf("Chain with an error = %+v, %v", rules, err)
	}
}
