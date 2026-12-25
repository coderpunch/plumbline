package charts

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
)

// The tests of this file cover the Web UI and HTTPS parts of the chart
// plumbline that M4 adds (Spec 10.9.4, Spec 11.8.4, ADR-038): the UI
// Secrets of plumbline-api, the httpsTls mount, the HTTPRoute plumbline-ui,
// the env rule of PLUMBLINE_HTTP_SERVER_DISABLED, api.egressHosts with a
// port and the render failures of the UI Secrets.

const uiVal = "plumbline/ci/ui-values.yaml"

// existingCM renders with a ConfigMap of the operator (Spec 10.9.4).
const existingCM = "config.existingConfigMap=cm,config.checksum=3f1d5e0c2b4a69788f0e1d2c3b4a5968778695a4b3c2d1e0f9e8d7c6b5a49382"

// secretMount returns the volume of the Secret secret in the workload d and
// its mount, or nil.
func secretMount(t *testing.T, d object, secret string) (vol object, mount object) {
	t.Helper()
	for name, v := range volumes(d) {
		if get(v, "secret", "secretName") != secret {
			continue
		}
		vol = v
		for _, m := range get(container(t, d), "volumeMounts").([]any) {
			if get(m, "name") == name {
				mount = m.(map[string]any)
			}
		}
	}
	return vol, mount
}

func itemKeys(v object) []string {
	var keys []string
	items, _ := get(v, "secret", "items").([]any)
	for _, it := range items {
		keys = append(keys, get(it, "key").(string))
	}
	return keys
}

// TestUISecretsOnlyInAPI is the DT-04 case of FR-UI-001 ("plumbline-api
// must serve the Web UI", ADR-034: no separate UI Deployment) and
// NFR-SEC-004 ("The UI, the jobs and the owner must not share an admin
// secret"): the Secrets of the session key, the encryption key, the server
// secret and the client secrets of the modes oidc and github mount in the
// plumbline-api Pods only, read-only, at the directories of Spec 10.9.4.
func TestUISecretsOnlyInAPI(t *testing.T) {
	docs := mustRender(t, mainChart, "-f", uiVal)
	for _, d := range workloads(docs) {
		if n := fmt.Sprint(get(d, "metadata", "name")); strings.Contains(n, "ui") {
			t.Errorf("workload %s: the UI is part of plumbline-api (ADR-034)", n)
		}
	}
	type mount struct{ dir, items string }
	want := map[string][]mount{
		"plumbline-api-secrets":  {{"/etc/plumbline/secrets/api", "[server-secret]"}, {"/etc/plumbline/secrets/ui", "[session-key encryption-key]"}},
		"plumbline-oidc":         {{"/etc/plumbline/secrets/oidc", "[client-secret]"}},
		"plumbline-github-oauth": {{"/etc/plumbline/secrets/github-oauth", "[client-secret]"}},
	}
	for secret, mounts := range want {
		var got []mount
		for _, d := range workloads(docs) {
			name := get(d, "metadata", "name")
			for vname, v := range volumes(d) {
				if get(v, "secret", "secretName") != secret {
					continue
				}
				if name != "plumbline-api" {
					t.Errorf("%v mounts the Secret %s (volume %s): only plumbline-api holds the UI secrets (NFR-SEC-004)", name, secret, vname)
					continue
				}
				for _, m := range get(container(t, d), "volumeMounts").([]any) {
					if get(m, "name") == vname {
						if get(m, "readOnly") != true {
							t.Errorf("the mount of %s is not read-only", vname)
						}
						got = append(got, mount{fmt.Sprint(get(m, "mountPath")), fmt.Sprint(itemKeys(v))})
					}
				}
			}
		}
		slices.SortFunc(got, func(a, b mount) int { return strings.Compare(a.dir, b.dir) })
		if !reflect.DeepEqual(got, mounts) {
			t.Errorf("Secret %s: mounts %v, want %v", secret, got, mounts)
		}
	}
	// No other Pod has a mount at a UI directory, also not by
	// extraSecretMounts of another component.
	for _, d := range workloads(docs) {
		if get(d, "metadata", "name") == "plumbline-api" {
			continue
		}
		for _, m := range get(container(t, d), "volumeMounts").([]any) {
			p := fmt.Sprint(get(m, "mountPath"))
			for _, dir := range []string{"/etc/plumbline/secrets/ui", "/etc/plumbline/secrets/api", "/etc/plumbline/secrets/oidc", "/etc/plumbline/secrets/github-oauth"} {
				if strings.HasPrefix(p, dir) {
					t.Errorf("%v mounts %s", get(d, "metadata", "name"), p)
				}
			}
		}
	}
	// The UI and server keys of the values file are valid for the binary
	// (CHK-11, CHK-14); the file has no other keys of a full configuration.
	data := get(find(t, docs, "ConfigMap", "plumbline-config"), "data", "config.yaml").(string)
	path := t.TempDir() + "/config.yaml"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, problems := config.LoadWith(path, config.Options{Role: config.RoleCheck, Getenv: func(string) string { return "" }, Environ: []string{}})
	for _, p := range problems {
		if !p.Warning && (strings.HasPrefix(p.Path, "ui") || strings.HasPrefix(p.Path, "server")) {
			t.Errorf("the binary refuses the configuration of %s: %v", uiVal, p)
		}
	}
	if cfg != nil && !reflect.DeepEqual(cfg.UI.SignInModes, []string{"oidc", "github"}) {
		t.Errorf("signInModes %v", cfg.UI.SignInModes)
	}
}

// TestHTTPSTLSMount: Spec 11.8.4 and Spec 10.9.4: api.secretMounts.httpsTls
// and webhook.secretMounts.httpsTls mount the Secret read-only at
// /etc/plumbline/tls/https/ in plumbline-api and plumbline-webhook only.
// Design choice: the volume has no items, because the key ca.crt is
// optional and an item whose key the Secret lacks stops the Pod.
func TestHTTPSTLSMount(t *testing.T) {
	docs := mustRender(t, mainChart, "-f", uiVal)
	for _, d := range workloads(docs) {
		name := fmt.Sprint(get(d, "metadata", "name"))
		vol, m := secretMount(t, d, "plumbline-https-tls")
		switch name {
		case "plumbline-api", "plumbline-webhook":
			if vol == nil || m == nil {
				t.Errorf("%s: no httpsTls volume", name)
				continue
			}
			if get(m, "mountPath") != "/etc/plumbline/tls/https" || get(m, "readOnly") != true || get(m, "subPath") != nil {
				t.Errorf("%s: mount %v, want read-only /etc/plumbline/tls/https without subPath", name, m)
			}
			if get(vol, "secret", "items") != nil {
				t.Errorf("%s: items %v, want none (ca.crt is optional)", name, get(vol, "secret", "items"))
			}
		default:
			if vol != nil {
				t.Errorf("%s mounts the HTTPS Secret", name)
			}
		}
	}
	// Without the value no volume.
	for _, d := range workloads(mustRender(t, mainChart, "-f", minimalVal)) {
		if volumes(d)["https-tls"] != nil {
			t.Errorf("%v: an https-tls volume without httpsTls", get(d, "metadata", "name"))
		}
	}
}

// TestUIRoute: Spec 10.9.4 uiRoute (ADR-038): the HTTPRoute plumbline-ui
// with PathPrefix /ui and PathPrefix /oauth/ to the port 8080 of
// plumbline-api and the timeouts of 300 s (Spec 8.6, the live log). The
// render fails without parentRefs or hostnames, without api.enabled, with
// the mode gateway (its route needs the SecurityPolicy of the deployment,
// Spec 12.5) and with config.server.httpDisabled. The default renders no
// route.
func TestUIRoute(t *testing.T) {
	if has(mustRender(t, mainChart, "-f", minimalVal), "HTTPRoute", "plumbline-ui") {
		t.Error("the default renders the route plumbline-ui")
	}
	route := find(t, mustRender(t, mainChart, "-f", uiVal), "HTTPRoute", "plumbline-ui")
	rules := get(route, "spec", "rules").([]any)
	if len(rules) != 1 {
		t.Fatalf("%d rules, want 1", len(rules))
	}
	var paths []string
	for _, m := range get(rules[0], "matches").([]any) {
		paths = append(paths, fmt.Sprintf("%v %v", get(m, "path", "type"), get(m, "path", "value")))
	}
	if !reflect.DeepEqual(paths, []string{"PathPrefix /ui", "PathPrefix /oauth/"}) {
		t.Errorf("matches %v", paths)
	}
	if b := get(rules[0], "backendRefs").([]any); len(b) != 1 || get(b[0], "name") != "plumbline-api" || fmt.Sprint(get(b[0], "port")) != "8080" {
		t.Errorf("backendRefs %v", b)
	}
	if to := get(rules[0], "timeouts"); get(to, "request") != "300s" || get(to, "backendRequest") != "300s" {
		t.Errorf("timeouts %v", to)
	}
	if fmt.Sprint(get(route, "spec", "hostnames")) != "[plumbline.example.test]" || get(route, "metadata", "labels", "app.kubernetes.io/name") != "plumbline-api" {
		t.Errorf("hostnames %v labels %v", get(route, "spec", "hostnames"), get(route, "metadata", "labels"))
	}

	for _, c := range []struct {
		name string
		set  string
		want string
	}{
		{"no parentRefs", "uiRoute.parentRefs=null", "uiRoute.parentRefs is required"},
		{"no hostnames", "uiRoute.hostnames=null", "uiRoute.hostnames is required"},
		{"api off", "api.enabled=false", "uiRoute.enabled needs api.enabled"},
		{"mode gateway", "config.ui.signInModes={gateway},config.ui.gateway.issuerUrl=https://auth.example.test/realms/test,config.ui.gateway.audience=plumbline", "the mode gateway"},
		{"httpDisabled", "config.server.httpDisabled=true", "config.server.httpDisabled is true"},
	} {
		if _, err := render(t, mainChart, "-f", uiVal, "--set", c.set); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	// With config.existingConfigMap the env value of api turns the port
	// http off (Spec 10.9.4).
	if _, err := render(t, mainChart, "-f", minimalVal, "--set", existingCM,
		"--set", "uiRoute.enabled=true,uiRoute.parentRefs[0].name=g,uiRoute.hostnames[0]=h.example",
		"--set-string", "api.env.PLUMBLINE_HTTP_SERVER_DISABLED=true,api.env.PLUMBLINE_SERVER_HTTPS_CONFIG=x"); err == nil ||
		!strings.Contains(err.Error(), "config.server.httpDisabled is true") {
		t.Errorf("uiRoute with api.env.PLUMBLINE_HTTP_SERVER_DISABLED=true: %v", err)
	}
}

// TestHTTPDisabledEnv: Spec 10.9.4 (ADR-038): with config.existingConfigMap
// api.env and webhook.env can set PLUMBLINE_HTTP_SERVER_DISABLED (true or
// false, Spec 9.8); the ports, the probes and the Services then follow it.
// With an inline configuration, in another component or with another value
// the render fails.
func TestHTTPDisabledEnv(t *testing.T) {
	base := []string{"-f", minimalVal, "--set", existingCM}
	set := "api.env.PLUMBLINE_HTTP_SERVER_DISABLED=true,api.env.PLUMBLINE_SERVER_HTTPS_CONFIG=x," +
		"webhook.env.PLUMBLINE_HTTP_SERVER_DISABLED=true,webhook.env.PLUMBLINE_SERVER_HTTPS_CONFIG=x"
	docs := mustRender(t, mainChart, append(base, "--set-string", set)...)
	for _, comp := range []string{"plumbline-api", "plumbline-webhook"} {
		c := container(t, find(t, docs, "Deployment", comp))
		if ports := fmt.Sprint(get(c, "ports")); strings.Contains(ports, "containerPort:8080") || !strings.Contains(ports, "containerPort:8443") {
			t.Errorf("%s ports %s, want 8443 and no 8080", comp, ports)
		}
		for _, probe := range []string{"livenessProbe", "readinessProbe"} {
			if hg := get(c, probe, "httpGet"); get(hg, "port") != "https" || get(hg, "scheme") != "HTTPS" {
				t.Errorf("%s %s: %v", comp, probe, hg)
			}
		}
		if svc := fmt.Sprint(get(find(t, docs, "Service", comp), "spec", "ports")); strings.Contains(svc, "port:8080") {
			t.Errorf("%s Service ports %s", comp, svc)
		}
	}
	// false keeps port 8080.
	docs = mustRender(t, mainChart, append(base, "--set-string", "api.env.PLUMBLINE_HTTP_SERVER_DISABLED=false")...)
	if ports := fmt.Sprint(get(container(t, find(t, docs, "Deployment", "plumbline-api")), "ports")); !strings.Contains(ports, "containerPort:8080") {
		t.Errorf("false: ports %s", ports)
	}
	// true without an HTTPS configuration fails (CHK-14).
	if _, err := render(t, mainChart, append(base, "--set-string", "api.env.PLUMBLINE_HTTP_SERVER_DISABLED=true")...); err == nil || !strings.Contains(err.Error(), "needs an HTTPS configuration") {
		t.Errorf("true without HTTPS: %v", err)
	}
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"inline configuration", []string{"-f", minimalVal, "--set-string", "api.env.PLUMBLINE_HTTP_SERVER_DISABLED=true"}, "api.env must not set PLUMBLINE_HTTP_SERVER_DISABLED"},
		{"controller", append(base, "--set-string", "controller.env.PLUMBLINE_HTTP_SERVER_DISABLED=true"), "controller.env must not set PLUMBLINE_HTTP_SERVER_DISABLED"},
		{"not a bool", append(base, "--set-string", "webhook.env.PLUMBLINE_HTTP_SERVER_DISABLED=yes"), "must be true or false"},
		{"a port stays refused", append(base, "--set-string", "api.env.PLUMBLINE_SERVER_PORT=9000"), "api.env must not set PLUMBLINE_SERVER_PORT"},
	} {
		if _, err := render(t, mainChart, c.args...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}

// TestHTTPSOnExistingConfigMap: Spec 10.1.4 ("An HTTPS configuration adds
// the port https to the container, the Service and the network policy")
// and Spec 10.9.4 (config.existingConfigMap: "the chart ... ignores the
// other keys of config"; <component>.env row, ADR-038). With
// config.existingConfigMap the chart cannot read server.httpsConfigFile of
// the ConfigMap: the env value PLUMBLINE_SERVER_HTTPS_CONFIG_PATH or
// PLUMBLINE_SERVER_HTTPS_CONFIG of api and webhook adds the port https, and
// a stale config.server.httpsConfigFile in the values adds none. The port
// keys of config.server (here httpsPort) still set the port numbers.
func TestHTTPSOnExistingConfigMap(t *testing.T) {
	base := []string{"-f", minimalVal, "--set", existingCM}
	hasHTTPS := func(t *testing.T, docs []object, comp string, port int) bool {
		t.Helper()
		c := fmt.Sprint(get(container(t, find(t, docs, "Deployment", comp)), "ports"))
		svc := fmt.Sprint(get(find(t, docs, "Service", comp), "spec", "ports"))
		pol := fmt.Sprint(get(find(t, docs, "CiliumNetworkPolicy", comp), "spec", "ingress"))
		inC := strings.Contains(c, "name:https") && strings.Contains(c, fmt.Sprintf("containerPort:%d", port))
		inSvc := strings.Contains(svc, "name:https")
		inPol := strings.Contains(pol, fmt.Sprintf("port:%d ", port))
		if inC != inSvc || inC != inPol {
			t.Errorf("%s: https in container %v, Service %v, policy %v; want all or none", comp, inC, inSvc, inPol)
		}
		return inC && inSvc && inPol
	}
	for _, name := range []string{"PLUMBLINE_SERVER_HTTPS_CONFIG_PATH", "PLUMBLINE_SERVER_HTTPS_CONFIG"} {
		docs := mustRender(t, mainChart, append(base, "--set-string",
			"api.env."+name+"=/etc/plumbline/tls/https/config.json,webhook.env."+name+"=/etc/plumbline/tls/https/config.json")...)
		for _, comp := range []string{"plumbline-api", "plumbline-webhook"} {
			if !hasHTTPS(t, docs, comp, 8443) {
				t.Errorf("%s with env %s: no port https", comp, name)
			}
		}
	}
	// A stale config.server.httpsConfigFile is ignored (Spec 10.9.4).
	docs := mustRender(t, mainChart, append(base, "--set", "config.server.httpsConfigFile=/etc/plumbline/tls/https/config.json")...)
	for _, comp := range []string{"plumbline-api", "plumbline-webhook"} {
		if hasHTTPS(t, docs, comp, 8443) {
			t.Errorf("%s: a port https from config.server.httpsConfigFile with config.existingConfigMap", comp)
		}
	}
	// httpDisabled needs the env value then; the message names it.
	if _, err := render(t, mainChart, append(base, "--set", "config.server.httpsConfigFile=/x", "--set-string", "api.env.PLUMBLINE_HTTP_SERVER_DISABLED=true")...); err == nil ||
		!strings.Contains(err.Error(), "api.env.PLUMBLINE_SERVER_HTTPS_CONFIG_PATH") {
		t.Errorf("httpDisabled with only config.server.httpsConfigFile: %v", err)
	}
	// The port keys of config.server still set the numbers.
	docs = mustRender(t, mainChart, append(base, "--set", "config.server.httpsPort=9443", "--set-string", "api.env.PLUMBLINE_SERVER_HTTPS_CONFIG_PATH=/x")...)
	if !hasHTTPS(t, docs, "plumbline-api", 9443) {
		t.Error("config.server.httpsPort 9443 is not the https port with config.existingConfigMap")
	}
}

// TestEgressHostsPort: Spec 10.9.4 api.egressHosts (ADR-038): an entry is
// host or host:port; the chart renders one toFQDNs rule for each port. A
// host without a port takes the port of the S3 endpoint with the log store
// s3, else 443. With the log store s3 the S3 host must be in the list on
// the port of the endpoint. A port outside 1 to 65535 fails the render.
func TestEgressHostsPort(t *testing.T) {
	docs := mustRender(t, mainChart, "-f", minimalVal, "--set", "api.egressHosts={auth.example.test,idp.example.test:8443,idp2.example.test:8443}")
	got := apiPolicyFQDNs(t, docs)
	for host, port := range map[string]string{"auth.example.test": "443", "idp.example.test": "8443", "idp2.example.test": "8443", "api.github.com": "443"} {
		if got[host] != port {
			t.Errorf("%s: port %q, want %s (%v)", host, got[host], port, got)
		}
	}
	rules := 0
	for _, e := range get(find(t, docs, "CiliumNetworkPolicy", "plumbline-api"), "spec", "egress").([]any) {
		if fq, ok := get(e, "toFQDNs").([]any); ok && strings.Contains(fmt.Sprint(fq), "idp") {
			rules++
			if len(fq) != 2 {
				t.Errorf("the 8443 rule has %d names, want 2", len(fq))
			}
		}
	}
	if rules != 1 {
		t.Errorf("%d rules for the port 8443, want 1", rules)
	}

	s3 := append(append([]string{}, s3Base...), "--set", "config.logStore.s3.url=s3://logs/p,config.logStore.s3.endpoint=https://s3.example:9000,config.logStore.s3.forcePathStyle=true")
	// A bare host takes the port of the endpoint.
	if got := apiPolicyFQDNs(t, mustRender(t, mainChart, append(s3, "--set", "api.egressHosts={s3.example}")...)); got["s3.example"] != "9000" {
		t.Errorf("bare S3 host: %v, want the port 9000", got)
	}
	if got := apiPolicyFQDNs(t, mustRender(t, mainChart, append(s3, "--set", "api.egressHosts={s3.example:9000,auth.example.test:443}")...)); got["s3.example"] != "9000" || got["auth.example.test"] != "443" {
		t.Errorf("host:port entries: %v", got)
	}
	for _, c := range []struct {
		name  string
		args  []string
		want  string
		value string
	}{
		{"S3 host on another port", s3, "has no entry s3.example, the S3 host of config.logStore.s3, on the port 9000", "api.egressHosts={s3.example:443}"},
		{"port 0", []string{"-f", minimalVal}, "the port must be 1 to 65535", "api.egressHosts={a.example:0}"},
		{"port 70000", []string{"-f", minimalVal}, "the port must be 1 to 65535", "api.egressHosts={a.example:70000}"},
	} {
		_, err := render(t, mainChart, append(c.args, "--set", c.value)...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	// The schema refuses a value that is not a host name with an optional
	// port.
	if _, err := render(t, mainChart, "-f", minimalVal, "--set", "api.egressHosts={https://a.example}"); err == nil {
		t.Error("the schema takes a URL in api.egressHosts")
	}
}

// TestUISecretRenderFailures: Spec 10.9.4 (design choice, ADR-038): with an
// inline configuration and a sign-in mode the render fails without the
// Secret mount of a UI file at its default path: api.secretMounts.apiSecrets
// when the session key or the encryption key stays at its default path,
// oidcClientSecret for the mode oidc, githubOauth for the mode github and for
// ui.github.clientId with any mode (the account link, Spec 8.5, EE-180; the
// condition of CHK-03 for ui.github.clientSecretFile). An extraSecretMounts entry at the
// default directory and a changed file path count as the mount; with
// config.existingConfigMap the chart cannot see the modes and renders.
func TestUISecretRenderFailures(t *testing.T) {
	for _, c := range []struct {
		name, set, want string
	}{
		{"apiSecrets", "api.secretMounts.apiSecrets=", "needs api.secretMounts.apiSecrets"},
		{"oidc", "api.secretMounts.oidcClientSecret=", "the mode oidc in config.ui.signInModes needs api.secretMounts.oidcClientSecret"},
		{"github", "api.secretMounts.githubOauth=", "the mode github in config.ui.signInModes needs api.secretMounts.githubOauth"},
		// Spec 9.2, Spec 8.5 (EE-180): ui.github.clientId with another mode
		// turns on the account link, and the role reads
		// ui.github.clientSecretFile (CHK-03).
		{"account link", "config.ui.signInModes={oidc},api.secretMounts.githubOauth=", "config.ui.github.clientId (the GitHub account link) needs api.secretMounts.githubOauth"},
		// One key file at its default path needs the mount of its directory.
		{"session key moved", "api.secretMounts.apiSecrets=,config.ui.sessionKeyFile=/k/session-key", "needs api.secretMounts.apiSecrets"},
		{"encryption key moved", "api.secretMounts.apiSecrets=,config.ui.encryptionKeyFile=/k/encryption-key", "needs api.secretMounts.apiSecrets"},
	} {
		if _, err := render(t, mainChart, "-f", uiVal, "--set", c.set); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	for _, c := range []struct{ name, set string }{
		{"extraSecretMounts at the default directory", "api.secretMounts.oidcClientSecret=,api.extraSecretMounts[0].secret=s,api.extraSecretMounts[0].mountPath=/etc/plumbline/secrets/oidc"},
		{"another file path", "api.secretMounts.githubOauth=,config.ui.github.clientSecretFile=/etc/plumbline/extra/gh"},
		{"another key path", "api.secretMounts.apiSecrets=,config.ui.sessionKeyFile=/k/session-key,config.ui.encryptionKeyFile=/k/encryption-key"},
		{"account link with extraSecretMounts", "config.ui.signInModes={oidc},api.secretMounts.githubOauth=,api.extraSecretMounts[0].secret=s,api.extraSecretMounts[0].mountPath=/etc/plumbline/secrets/github-oauth/"},
		{"no account link", "config.ui.signInModes={oidc},api.secretMounts.githubOauth=,config.ui.github.clientId="},
	} {
		if _, err := render(t, mainChart, "-f", uiVal, "--set", c.set); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	noMode := t.TempDir() + "/no-mode.yaml"
	if err := os.WriteFile(noMode, []byte("config:\n  ui:\n    signInModes: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := render(t, mainChart, "-f", uiVal, "-f", noMode, "--set",
		"api.secretMounts.apiSecrets=,api.secretMounts.oidcClientSecret=,api.secretMounts.githubOauth="); err != nil {
		t.Errorf("no mode: %v", err)
	}
	if _, err := render(t, mainChart, "-f", minimalVal, "--set", existingCM); err != nil {
		t.Errorf("existingConfigMap: %v", err)
	}
}
