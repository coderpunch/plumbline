// Package credprovider gives the registry credentials of a job as Renovate
// host rules (Spec 2.8.2, Spec 2.8.3). The controller calls the providers at
// each dispatch, so a rotated value reaches the next job without a restart
// (Spec 5.5.1).
//
// Providers:
//
//   - Static: the tenant host-rule files of Terraform (tenants[].hostRulesFile
//     and repositoryRules[].hostRulesFiles, Spec 9.2). They replace the
//     REGISTRY_<N>_* variables of the prototype (Spec 2.8.3).
//   - acr: the optional Azure Container Registry provider of the prototype
//     (prototype:internal/acr). It is not ported (OD-1, Spec 2.8.3). If an
//     owner needs it, the package internal/credprovider/acr implements
//     Provider without other changes, and Chain puts it after Static: for
//     Renovate, a later rule wins on a conflict. Its refresh tokens live
//     approximately 3 hours, longer than a job (Spec 11.7).
package credprovider

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/coderpunch/plumbline/internal/config"
)

// HostRule is a Renovate hostRule (prototype:internal/registry/registry.go:
// L8-L22, Spec 2.8.3). HostType is empty unless a rule should be limited to
// one datasource; without it the credentials apply to Docker images AND OCI
// Helm charts on the same host.
//
// Username+Password and Token are mutually exclusive: renovate's docker auth
// only applies basic credentials when BOTH username and password are set (a
// password-only rule would silently fall through to anonymous access), so
// username-less credentials must be sent as a bearer Token instead.
//
// Plumbline adds the fields that tenant host rules need (Spec 2.8.3): a
// tenant file is a list of Renovate host rules, so Extra keeps each other
// key of the rule (for example authType, encrypted or timeout) unchanged.
// Source names the place of the rule for the pool checksum of Spec 5.16.2.
type HostRule struct {
	HostType  string `json:"hostType,omitempty"`
	MatchHost string `json:"matchHost"`
	Username  string `json:"username,omitempty"`
	Password  string `json:"password,omitempty"`
	Token     string `json:"token,omitempty"`
	// Extra holds the other keys of the rule. It never holds the five keys
	// above.
	Extra map[string]any `json:"-"`
	// Source is "<file path>#<index>" for a rule of a file. A secret value of
	// the rule has the source name Source + "." + key (Spec 5.16.2).
	Source string `json:"-"`
}

// Map returns the rule as one JSON object: Extra plus the typed fields that
// have a value. The map is a new value; a change does not change r.
func (r HostRule) Map() map[string]any {
	out := make(map[string]any, len(r.Extra)+5)
	for k, v := range r.Extra {
		out[k] = v
	}
	set := func(k, v string) {
		if v != "" {
			out[k] = v
		}
	}
	set("hostType", r.HostType)
	out["matchHost"] = r.MatchHost
	set("username", r.Username)
	set("password", r.Password)
	set("token", r.Token)
	return out
}

// MarshalJSON writes Map.
func (r HostRule) MarshalJSON() ([]byte, error) { return json.Marshal(r.Map()) }

// FromConfig converts the host rules of one file, as config.ParseHostRules
// read them, and sets Source to "<path>#<index>". config.ParseHostRules has
// checked that the five typed keys hold strings.
func FromConfig(path string, rules []config.HostRule) []HostRule {
	out := make([]HostRule, 0, len(rules))
	for i, r := range rules {
		hr := HostRule{Source: fmt.Sprintf("%s#%d", path, i)}
		for k, v := range r.Fields {
			s, _ := v.(string)
			switch k {
			case "hostType":
				hr.HostType = s
			case "matchHost":
				hr.MatchHost = s
			case "username":
				hr.Username = s
			case "password":
				hr.Password = s
			case "token":
				hr.Token = s
			default:
				if hr.Extra == nil {
					hr.Extra = map[string]any{}
				}
				hr.Extra[k] = v
			}
		}
		out = append(out, hr)
	}
	return out
}

// Request names the credential sources of one job.
type Request struct {
	// Tenant is the tenant of the job repository.
	Tenant config.Tenant
	// RuleFiles are the repositoryRules[].hostRulesFiles of the rule that
	// gives the credential set of the repository (Spec 6.3), or nil.
	RuleFiles []config.Path
	// Repository is "<org>/<repo>".
	Repository string
}

// Provider gives the credential host rules of one job. A provider never
// logs a value.
type Provider interface {
	// Name names the provider in errors and logs, for example "static".
	Name() string
	// HostRules returns the rules in the order that the job gets them.
	HostRules(ctx context.Context, req Request) ([]HostRule, error)
}

// Chain calls each provider in order and appends the rules. For Renovate, a
// later rule of the same rank and matchHost length wins (Spec 5.4.2), so
// the order of the chain is the precedence.
type Chain []Provider

// Name implements Provider.
func (Chain) Name() string { return "chain" }

// HostRules implements Provider. The first error stops the chain; the job
// then gets no rules of any provider.
func (c Chain) HostRules(ctx context.Context, req Request) ([]HostRule, error) {
	var out []HostRule
	for _, p := range c {
		rules, err := p.HostRules(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("credential provider %s: %w", p.Name(), err)
		}
		out = append(out, rules...)
	}
	return out, nil
}

// Static is the provider of the tenant host-rule files (Spec 2.8.3,
// Spec 9.2). It reads the files at each call (Spec 5.5.1, design decision of
// Spec 5.5.1: a rotated value reaches the next job without a restart).
type Static struct {
	// ReadFile reads one file; os.ReadFile in production.
	ReadFile func(string) ([]byte, error)
}

// Name implements Provider.
func (Static) Name() string { return "static" }

// HostRules implements Provider: the rules of tenants[].hostRulesFile, then
// the rules of each file of req.RuleFiles in order. A file must be the
// strict JSON array of config.ParseHostRules; an error never holds a value.
func (s Static) HostRules(_ context.Context, req Request) ([]HostRule, error) {
	var paths []string
	if req.Tenant.HostRulesFile != "" {
		paths = append(paths, string(req.Tenant.HostRulesFile))
	}
	for _, p := range req.RuleFiles {
		paths = append(paths, string(p))
	}
	var out []HostRule
	for _, p := range paths {
		data, err := s.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("cannot read the host-rule file: %w", err)
		}
		rules, err := config.ParseHostRules(data)
		if err != nil {
			return nil, fmt.Errorf("host-rule file %s %v", p, err)
		}
		out = append(out, FromConfig(p, rules)...)
	}
	return out, nil
}
