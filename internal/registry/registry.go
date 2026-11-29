// Package registry defines the Renovate hostRule shape shared by every
// credential source: static basic credentials (REGISTRY_<N>_* environment,
// any container registry) and Azure Container Registry workload-identity
// tokens (internal/acr). The runner merges rules from all sources — plus any
// user-supplied RENOVATE_HOST_RULES — into the renovate child environment.
package registry

// HostRule is a Renovate hostRule. HostType is empty unless a rule should be
// limited to one datasource; without it the credentials apply to Docker
// images AND OCI Helm charts on the same host.
//
// Username+Password and Token are mutually exclusive: renovate's docker auth
// only applies basic credentials when BOTH username and password are set (a
// password-only rule would silently fall through to anonymous access), so
// username-less credentials must be sent as a bearer Token instead.
type HostRule struct {
	HostType  string `json:"hostType,omitempty"`
	MatchHost string `json:"matchHost"`
	Username  string `json:"username,omitempty"`
	Password  string `json:"password,omitempty"`
	Token     string `json:"token,omitempty"`
}
