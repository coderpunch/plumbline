package charts

import (
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/coderpunch/plumbline/internal/config"
)

// TestEdgeMatchesConfig checks the objects of Spec 12.5 (the HTTPRoute
// plumbline-ui, the SecurityPolicy and the Keycloak client of layer
// 35-plumbline, ADR-038) against the configuration file of Spec 12.10 and
// the defaults of Spec 9.2: the issuer, the audience, the ID token header,
// the sign-out path, the group claim and the group map, and the hosts of
// ui.publicUrl. A change on one side without the other breaks the sign-in
// of the coderpunch deployment (ET-10).
func TestEdgeMatchesConfig(t *testing.T) {
	route := specDocs(t, specYAML(t, "12-h3xinfra-deployment.md", "kind: HTTPRoute", "the manifest of the UI route"))[0]
	policy := specDocs(t, specYAML(t, "12-h3xinfra-deployment.md", "kind: SecurityPolicy"))[0]
	var clients []map[string]any
	if err := yaml.Unmarshal([]byte(specYAML(t, "12-h3xinfra-deployment.md", `name: "plumbline"`, "redirect_uris")), &clients); err != nil || len(clients) != 1 {
		t.Fatalf("the Keycloak client of Spec 12.5.3: %v (%d entries)", err, len(clients))
	}
	keycloak := clients[0]

	// The configuration of Spec 12.10 as the binary reads it.
	block := specYAML(t, "12-h3xinfra-deployment.md", "schemaVersion: 1", "signInModes: [gateway]")
	var file map[string]any
	if err := yaml.Unmarshal([]byte(block), &file); err != nil {
		t.Fatal(err)
	}
	ui, _ := file["ui"].(map[string]any)
	gw, _ := ui["gateway"].(map[string]any)
	def := config.Defaults().UI.Gateway
	str := func(m map[string]any, key, dflt string) string {
		if v, ok := m[key].(string); ok {
			return v
		}
		return dflt
	}
	issuer := str(gw, "issuerUrl", "")
	audience := str(gw, "audience", "")
	header := str(gw, "idTokenHeader", def.IDTokenHeader)
	signOut := str(gw, "signOutPath", def.SignOutPath)
	groupsClaim := str(gw, "groupsClaim", def.GroupsClaim)
	publicURL := str(ui, "publicUrl", "")
	if !reflect.DeepEqual(ui["signInModes"], []any{"gateway"}) {
		t.Errorf("Spec 12.10 ui.signInModes %v, want [gateway]", ui["signInModes"])
	}

	// SecurityPolicy (Spec 12.5.2) against ui.gateway (Spec 8.5).
	provider := get(policy, "spec", "jwt", "providers").([]any)[0]
	eq := func(what string, got, want any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
	}
	eq("jwt issuer = ui.gateway.issuerUrl", get(provider, "issuer"), issuer)
	eq("oidc issuer = ui.gateway.issuerUrl", get(policy, "spec", "oidc", "provider", "issuer"), issuer)
	eq("jwt audiences = [ui.gateway.audience]", get(provider, "audiences"), []any{audience})
	eq("oidc clientID = ui.gateway.audience (the aud of the ID token)", get(policy, "spec", "oidc", "clientID"), audience)
	eq("Keycloak client name = ui.gateway.audience", keycloak["name"], audience)
	eq("jwks uri under the issuer", strings.HasPrefix(get(provider, "remoteJWKS", "uri").(string), issuer+"/"), true)
	eq("jwt extractFrom header = ui.gateway.idTokenHeader", get(get(provider, "extractFrom", "headers").([]any)[0], "name"), header)
	eq("forwardIDToken header = ui.gateway.idTokenHeader", get(policy, "spec", "oidc", "forwardIDToken", "header"), header)
	eq("logoutPath = ui.gateway.signOutPath", get(policy, "spec", "oidc", "logoutPath"), signOut)
	eq("refreshToken (ADR-038)", get(policy, "spec", "oidc", "refreshToken"), true)

	// The group of the authorization rule maps to admin (Spec 12.10 rbac).
	rule := get(policy, "spec", "authorization", "rules").([]any)[0]
	claim := get(rule, "principal", "jwt", "claims").([]any)[0]
	eq("claim name = ui.gateway.groupsClaim", get(claim, "name"), groupsClaim)
	groups, _ := get(file, "rbac", "oidcGroups").(map[string]any)
	for _, g := range get(claim, "values").([]any) {
		if groups[g.(string)] != "admin" {
			t.Errorf("the group %v of the SecurityPolicy is not admin in rbac.oidcGroups %v", g, groups)
		}
	}
	eq("Keycloak groups_claim", keycloak["groups_claim"], true)

	// The hosts of the route, the redirect URL and the Keycloak client are
	// the host of ui.publicUrl.
	pub, err := url.Parse(publicURL)
	if err != nil || pub.Scheme != "https" {
		t.Fatalf("ui.publicUrl %q", publicURL)
	}
	eq("route hostnames", get(route, "spec", "hostnames"), []any{pub.Host})
	redirect := get(policy, "spec", "oidc", "redirectURL").(string)
	eq("redirectURL under ui.publicUrl", strings.HasPrefix(redirect, publicURL+"/"), true)
	eq("Keycloak root_url", keycloak["root_url"], publicURL)
	eq("Keycloak redirect_uris", keycloak["redirect_uris"], []any{redirect})
	eq("Keycloak web_origins", keycloak["web_origins"], []any{publicURL})
	eq("SecurityPolicy target", get(get(policy, "spec", "targetRefs").([]any)[0], "name"), get(route, "metadata", "name"))

	// The route carries the redirect and sign-out paths of the OIDC filter.
	rules := get(route, "spec", "rules").([]any)
	paths := map[string]string{}
	for _, m := range get(rules[0], "matches").([]any) {
		paths[get(m, "path", "value").(string)] = get(m, "path", "type").(string)
	}
	redir, _ := url.Parse(redirect)
	eq("route paths", paths, map[string]string{"/ui": "PathPrefix", "/oauth/": "PathPrefix", redir.Path: "Exact", signOut: "Exact"})
	eq("route timeouts (the live log, Spec 8.6)", get(rules[0], "timeouts"), map[string]any{"request": "300s", "backendRequest": "300s"})
	eq("route backend", get(rules[0], "backendRefs"), []any{map[string]any{"name": "plumbline-api", "port": float64(8080)}})
}

// TestUIRouteMatchesEdge: Spec 10.9.4 uiRoute and Spec 12.5.1: the route of
// the chart is the route of layer 35-plumbline without the two paths of the
// Envoy OIDC filter (/oauth2/callback and /oauth2/sign_out), which only the
// mode gateway uses. The chart takes parentRefs and hostnames from the
// values.
func TestUIRouteMatchesEdge(t *testing.T) {
	want := specDocs(t, specYAML(t, "12-h3xinfra-deployment.md", "kind: HTTPRoute", "the manifest of the UI route"))[0]
	rule := get(want, "spec", "rules").([]any)[0].(map[string]any)
	var matches []any
	for _, m := range rule["matches"].([]any) {
		if !strings.HasPrefix(get(m, "path", "value").(string), "/oauth2/") {
			matches = append(matches, m)
		}
	}
	rule["matches"] = matches

	spec := get(want, "spec").(map[string]any)
	values, err := yaml.Marshal(map[string]any{"uiRoute": map[string]any{"enabled": true, "parentRefs": spec["parentRefs"], "hostnames": spec["hostnames"]}})
	if err != nil {
		t.Fatal(err)
	}
	extra := t.TempDir() + "/route.yaml"
	if err := os.WriteFile(extra, values, 0o600); err != nil {
		t.Fatal(err)
	}
	got := find(t, mustRender(t, mainChart, "-f", uiVal, "-f", extra), "HTTPRoute", "plumbline-ui")
	diff(t, "HTTPRoute plumbline-ui", withoutLabels(got), withoutLabels(want))
}
