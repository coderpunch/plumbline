package charts

import (
	"context"
	"errors"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/logstore"
)

// s3Base is a render of the log store s3 with the Secret of the keys.
var s3Base = []string{"-f", minimalVal, "--set", "config.logStore.type=s3,api.secretMounts.s3=plumbline-s3"}

// apiPolicyFQDNs returns the toFQDNs names and the ports of each toFQDNs
// rule of the plumbline-api network policy.
func apiPolicyFQDNs(t *testing.T, docs []object) map[string]string {
	t.Helper()
	pol := find(t, docs, "CiliumNetworkPolicy", "plumbline-api")
	out := map[string]string{}
	for _, e := range get(pol, "spec", "egress").([]any) {
		fqdns, ok := get(e, "toFQDNs").([]any)
		if !ok {
			continue
		}
		port := get(get(e, "toPorts").([]any)[0], "ports").([]any)[0]
		for _, f := range fqdns {
			out[get(f, "matchName").(string)] = get(port, "port").(string)
		}
	}
	return out
}

// TestS3EgressHosts checks the value api.egressHosts of Spec 10.9.4 and the
// api policy of Spec 12.4.5 (ADR-037): an extra toFQDNs rule on the port of
// the endpoint (default 443); with logStore.type s3 and networkPolicies the
// render fails when the list is empty or misses the S3 host of the inline
// configuration. The S3 host is covered like the hosts of the event sinks
// (ADR-039): an api.egressHosts entry, or an api.egressEndpoints entry for a
// <service>.<namespace>.svc host. An IPv4 endpoint host can be covered by
// neither (toFQDNs needs a DNS answer), so the render fails and names
// config.logStore.s3.endpoint and the IP host. A refusal never shows the
// value of the endpoint: user information in it is a credential (Spec 9.3,
// Spec 10.9.4 "never a secret value"; m5s3 chart-s3-ip-secret).
func TestS3EgressHosts(t *testing.T) {
	const (
		ipEndpoint  = "config.logStore.s3.url=s3://logs/p,config.logStore.s3.endpoint=https://10.0.0.5:9000,config.logStore.s3.forcePathStyle=true"
		svcEndpoint = "config.logStore.s3.url=s3://logs/p,config.logStore.s3.endpoint=https://minio.storage.svc:9000,config.logStore.s3.forcePathStyle=true"
		minioPeer   = "api.egressEndpoints[0].namespace=storage,api.egressEndpoints[0].matchLabels.app=minio,api.egressEndpoints[0].ports[0]=9000"
		ipRefused   = "config.logStore.s3.endpoint has the IP address host 10.0.0.5:"
		// s3Secret is the secret key of the user information of the
		// endpoints below; no refusal may show it.
		s3Secret   = "wJalrXUtnFEMI-K7MDENG-bPxRfiCY"
		pathStyle  = "config.logStore.s3.url=s3://logs/p,config.logStore.s3.forcePathStyle=true"
		unreadable = "config.logStore.s3.endpoint has no host name or IP address with an optional port after the scheme"
	)
	// endpoint sets config.logStore.s3.endpoint as a JSON string, so that the
	// characters of a secret are not --set syntax.
	endpoint := func(url string) []string {
		return []string{"--set", pathStyle, "--set-json", `config.logStore.s3.endpoint="` + url + `"`}
	}
	refused := []struct {
		name string
		args []string
		want string
	}{
		{"empty list", nil, "api.egressHosts is required"},
		{"endpoint host missing", []string{"--set", "config.logStore.s3.url=s3://logs/p,config.logStore.s3.endpoint=https://s3.example:9000,config.logStore.s3.forcePathStyle=true,api.egressHosts[0]=other.example"},
			"has no entry s3.example"},
		{"virtual host style", []string{"--set", "config.logStore.s3.url=s3://logs/p,config.logStore.s3.endpoint=https://s3.example,api.egressHosts[0]=s3.example"},
			"has no entry logs.s3.example"},
		{"aws host missing", []string{"--set", "config.logStore.s3.url=s3://logs/p,config.logStore.s3.region=eu-central-1,api.egressHosts[0]=s3.amazonaws.com"},
			"has no entry logs.s3.eu-central-1.amazonaws.com"},
		{"IPv4 endpoint, IP entry", []string{"--set", ipEndpoint + ",api.egressHosts={10.0.0.5:9000}"}, ipRefused},
		{"IPv4 endpoint, egressEndpoints", []string{"--set", ipEndpoint + "," + minioPeer}, ipRefused},
		{"svc endpoint without cover", []string{"--set", svcEndpoint + ",api.egressHosts={other.example}"},
			"has no entry minio.storage.svc, the S3 host of config.logStore.s3, on the port 9000 of the endpoint, and no api.egressEndpoints entry covers it"},
		{"svc endpoint, peer in another namespace", []string{"--set", svcEndpoint + "," + strings.ReplaceAll(minioPeer, "=storage", "=other")},
			"has no entry minio.storage.svc"},
		{"svc endpoint, peer on another port", []string{"--set", svcEndpoint + "," + strings.ReplaceAll(minioPeer, "=9000", "=9001")},
			"has no entry minio.storage.svc"},
		// User information in the endpoint: the IPv4 refusal names the key
		// and the IP host only.
		{"IPv4 endpoint with user information", endpoint("https://ak:" + s3Secret + "@10.0.0.5:9000"), ipRefused},
		// The chart reads the host as the URL parser of Go does: after the
		// last "@" of the authority. User information that urlParse cannot
		// parse (a space, a bad escape) is dropped before the host is read,
		// so no parse error shows it.
		{"user information with a space", append(endpoint("https://ak:"+s3Secret+" x@10.0.0.5:9000"), "--set", "api.egressHosts={s3.example}"), ipRefused},
		{"user information with a bad escape", append(endpoint("https://ak:"+s3Secret+"%zz@s3.example:9000"), "--set", "api.egressHosts={other.example}"),
			"has no entry s3.example, the S3 host of config.logStore.s3, on the port 9000"},
		// A "/", "?" or "#" in the secret ends the authority for Go: the rest
		// of it is no host and port, so the render fails and names only the
		// key.
		{"user information with a slash", endpoint("https://ak:" + s3Secret + "/x@s3.example:9000"), unreadable},
		{"user information with a hash", endpoint("https://ak:" + s3Secret + "#x@s3.example:9000"), unreadable},
		{"no host", endpoint("https:///bucket"), unreadable},
	}
	for _, c := range refused {
		t.Run(c.name, func(t *testing.T) {
			_, err := render(t, mainChart, append(append([]string{}, s3Base...), c.args...)...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want one with %q", err, c.want)
			}
			if strings.Contains(errString(err), s3Secret) {
				t.Errorf("the refusal shows the secret of the endpoint (Spec 9.3, Spec 10.9.4): %v", err)
			}
		})
	}
	accepted := []struct {
		name  string
		args  []string
		hosts map[string]string
	}{
		{"endpoint port", []string{"--set", "config.logStore.s3.url=s3://logs/p,config.logStore.s3.endpoint=https://s3.example:9000,config.logStore.s3.forcePathStyle=true,api.egressHosts[0]=s3.example"},
			map[string]string{"s3.example": "9000"}},
		{"dotted bucket, default port", []string{"--set", "config.logStore.s3.url=s3://logs.h3x/p,config.logStore.s3.endpoint=https://s3.example,api.egressHosts[0]=s3.example"},
			map[string]string{"s3.example": "443"}},
		{"aws", []string{"--set", "config.logStore.s3.url=s3://logs/p,config.logStore.s3.region=eu-central-1,api.egressHosts[0]=logs.s3.eu-central-1.amazonaws.com"},
			map[string]string{"logs.s3.eu-central-1.amazonaws.com": "443"}},
		// An empty port after the ":" is the default port of the scheme, as
		// the URL parser of Go and the S3 client read it (m5s4
		// chart-empty-port): the entry without a port takes it.
		{"endpoint empty port", []string{"--set", "config.logStore.s3.url=s3://logs/p,config.logStore.s3.endpoint=https://s3.example:,config.logStore.s3.forcePathStyle=true,api.egressHosts[0]=s3.example"},
			map[string]string{"s3.example": "443"}},
		{"http endpoint empty port", []string{"--set", "config.logStore.s3.url=s3://logs/p,config.logStore.s3.endpoint=http://s3.example:,config.logStore.s3.forcePathStyle=true,api.egressHosts[0]=s3.example"},
			map[string]string{"s3.example": "80"}},
	}
	for _, c := range accepted {
		t.Run(c.name, func(t *testing.T) {
			got := apiPolicyFQDNs(t, mustRender(t, mainChart, append(append([]string{}, s3Base...), c.args...)...))
			for h, port := range c.hosts {
				if got[h] != port {
					t.Errorf("toFQDNs %s: port %q, want %q (rules %v)", h, got[h], port, got)
				}
			}
			if got["api.github.com"] != "443" {
				t.Errorf("the GitHub rule changed: %v", got)
			}
		})
	}
	// An S3 store in the cluster: an api.egressEndpoints entry alone covers
	// the svc host, and the policy gets its toEndpoints rule on port 9000.
	// Without a known S3 host an api.egressEndpoints entry also meets the
	// rule that the lists must not both be empty.
	for _, set := range []string{svcEndpoint + "," + minioPeer, minioPeer} {
		docs := mustRender(t, mainChart, append(append([]string{}, s3Base...), "--set", set)...)
		pol := find(t, docs, "CiliumNetworkPolicy", "plumbline-api")
		found := false
		for _, e := range get(pol, "spec", "egress").([]any) {
			eps, ok := get(e, "toEndpoints").([]any)
			if !ok || get(eps[0], "matchLabels", "app") != "minio" {
				continue
			}
			found = get(eps[0], "matchLabels", "k8s:io.kubernetes.pod.namespace") == "storage" &&
				get(get(get(e, "toPorts").([]any)[0], "ports").([]any)[0], "port") == "9000"
		}
		if !found {
			t.Errorf("%s: no toEndpoints rule for the S3 peer on port 9000", set)
		}
	}
	// Without network policies the list is not needed.
	mustRender(t, mainChart, append(append([]string{}, s3Base...), "--set", "networkPolicies.enabled=false")...)
	// The default render has no extra rule.
	if got := apiPolicyFQDNs(t, mustRender(t, mainChart, "-f", minimalVal)); len(got) != 2 {
		t.Errorf("default api toFQDNs %v", got)
	}
}

// TestS3AddressMatchesStore keeps the S3 host of the chart check
// (plumbline.s3Address) equal to the host that the s3 store dials (Spec
// 3.5.2): the render error names the host, and a request of the store goes
// to the same host.
func TestS3AddressMatchesStore(t *testing.T) {
	hostRe := regexp.MustCompile(`has no entry (\S+),`)
	for _, s3 := range []config.LogStoreS3{
		{URL: "s3://logs/p", Endpoint: "https://s3.example:9000"},
		{URL: "s3://logs/p", Endpoint: "https://s3.example", ForcePathStyle: true},
		{URL: "s3://logs/p", Endpoint: "https://s3.example:", ForcePathStyle: true},
		{URL: "s3://logs.h3x/p", Endpoint: "https://s3.example"},
		{URL: "s3://logs/p", Region: "eu-central-1"},
		{URL: "s3://logs", Region: "eu-central-1", ForcePathStyle: true},
		{URL: "s3://logs.h3x", Region: "us-west-2"},
	} {
		set := "config.logStore.s3.url=" + s3.URL + ",api.egressHosts[0]=none.example"
		if s3.Endpoint != "" {
			set += ",config.logStore.s3.endpoint=" + string(s3.Endpoint)
		}
		if s3.Region != "" {
			set += ",config.logStore.s3.region=" + s3.Region
		}
		if s3.ForcePathStyle {
			set += ",config.logStore.s3.forcePathStyle=true"
		}
		_, err := render(t, mainChart, append(append([]string{}, s3Base...), "--set", set)...)
		m := hostRe.FindStringSubmatch(errString(err))
		if m == nil {
			t.Fatalf("%+v: render error %v", s3, err)
		}
		st, err := logstore.NewS3(s3, config.NewSecret("id"), config.NewSecret("secret"), hostRecorder{}, false)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err = st.Put(ctx, 1, "org/repo/20261128_103000_6f1c2e8a-6d3b-4c55-9a4e-1d2b3c4d5e6f.log", strings.NewReader("x"), 10)
		cancel()
		var se *logstore.S3Error
		if !errors.As(err, &se) || se.Err == nil || !strings.HasPrefix(se.Err.Error(), "host ") {
			t.Fatalf("%+v: put %v", s3, err)
		}
		if got := strings.TrimPrefix(se.Err.Error(), "host "); got != m[1] {
			t.Errorf("%+v: the store dials %s, the chart checks %s", s3, got, m[1])
		}
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// hostRecorder fails each request with an error that names its host.
type hostRecorder struct{}

func (hostRecorder) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, errors.New("host " + r.URL.Hostname())
}

// TestS3SecretOnlyInAPI checks Spec 10.9.4 (render failure without
// api.secretMounts.s3 for the type s3) and FR-RPT-016 / Spec 3.5.2 (DT-04:
// only plumbline-api holds the S3 keys): the Secret volume of the keys is
// in the api Deployment only, at /etc/plumbline/secrets/s3, with the keys
// access-key-id and secret-access-key.
func TestS3SecretOnlyInAPI(t *testing.T) {
	_, err := render(t, mainChart, "-f", minimalVal, "--set", "config.logStore.type=s3,networkPolicies.enabled=false")
	if err == nil || !strings.Contains(err.Error(), "api.secretMounts.s3") {
		t.Errorf("type s3 without api.secretMounts.s3: %v", err)
	}
	docs := mustRender(t, mainChart, append(append([]string{}, s3Base...), "--set", "networkPolicies.enabled=false")...)
	found := 0
	for _, d := range workloads(docs) {
		name := get(d, "metadata", "name")
		for vname, v := range volumes(d) {
			if get(v, "secret", "secretName") != "plumbline-s3" {
				continue
			}
			found++
			if name != "plumbline-api" {
				t.Errorf("%v mounts the S3 Secret (volume %s)", name, vname)
				continue
			}
			var keys []string
			for _, it := range get(v, "secret", "items").([]any) {
				keys = append(keys, get(it, "key").(string))
			}
			if !reflect.DeepEqual(keys, []string{"access-key-id", "secret-access-key"}) {
				t.Errorf("S3 Secret keys %v", keys)
			}
			ok := false
			for _, m := range get(container(t, d), "volumeMounts").([]any) {
				ok = ok || (get(m, "name") == vname && get(m, "mountPath") == "/etc/plumbline/secrets/s3" && get(m, "readOnly") == true)
			}
			if !ok {
				t.Errorf("no read-only mount of %s at /etc/plumbline/secrets/s3", vname)
			}
		}
	}
	if found != 1 {
		t.Errorf("the S3 Secret is mounted %d times, want once (plumbline-api)", found)
	}
}

// TestRBACValues is the DT-04 case of FR-AUTH-012: every key of
// config.rbac renders into the configuration file with its type, also the
// values false and 0, and the binary reads them; the values schema refuses
// a wrong type or value of each key.
func TestRBACValues(t *testing.T) {
	cases := []struct {
		name string
		rbac string
		want config.RBAC
	}{
		{"on", `rbac:
    enabled: true
    systemAllowedUsers: [alice, bob]
    bypassUsers: [ci-bot]
    githubTriageScope: repo:write
    cacheTtl: {rbac: 10m, rbacIdentity: 90s}
    cacheMaxEntries: 5000
    oidcGroups: {k8s-admins: admin, devs: viewer}`,
			config.RBAC{Enabled: true, SystemAllowedUsers: []string{"alice", "bob"}, BypassUsers: []string{"ci-bot"},
				GitHubTriageScope: "repo:write", CacheTTL: config.RBACCacheTTL{RBAC: 10 * time.Minute, RBACIdentity: 90 * time.Second},
				CacheMaxEntries: 5000, OIDCGroups: map[string]string{"k8s-admins": "admin", "devs": "viewer"}}},
		{"off and zero", `rbac:
    enabled: false
    systemAllowedUsers: []
    bypassUsers: []
    githubTriageScope: repo:read
    cacheTtl: {rbac: 0, rbacIdentity: 0}
    cacheMaxEntries: 1
    oidcGroups: {k8s-admins: operator}`,
			config.RBAC{Enabled: false, SystemAllowedUsers: []string{}, BypassUsers: []string{}, GitHubTriageScope: "repo:read",
				CacheMaxEntries: 1, OIDCGroups: map[string]string{"k8s-admins": "operator"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			extra := t.TempDir() + "/rbac.yaml"
			if err := os.WriteFile(extra, []byte("config:\n  "+c.rbac+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			docs := mustRender(t, mainChart, "-f", "plumbline/ci/inline-config-values.yaml", "-f", extra)
			data := get(find(t, docs, "ConfigMap", "plumbline-config"), "data", "config.yaml").(string)
			var file, in map[string]any
			if err := yaml.Unmarshal([]byte(data), &file); err != nil {
				t.Fatal(err)
			}
			if err := yaml.Unmarshal([]byte(c.rbac), &in); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(file["rbac"], in["rbac"]) {
				t.Errorf("rendered rbac %#v, want %#v", file["rbac"], in["rbac"])
			}
			path := t.TempDir() + "/config.yaml"
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, problems := config.LoadWith(path, config.Options{Role: config.RoleCheck,
				Getenv: func(string) string { return "" }, Environ: []string{}})
			if cfg == nil {
				t.Fatalf("the binary refuses the rendered file: %v", problems)
			}
			if !reflect.DeepEqual(cfg.RBAC, c.want) {
				t.Errorf("binary rbac %+v, want %+v", cfg.RBAC, c.want)
			}
		})
	}
	for _, bad := range []struct{ set, key string }{
		{"config.rbac.enabled=yes", "enabled"},
		{"config.rbac.systemAllowedUsers=alice", "systemAllowedUsers"},
		{"config.rbac.bypassUsers=ci-bot", "bypassUsers"},
		{"config.rbac.githubTriageScope=repo:admin", "githubTriageScope"},
		{"config.rbac.cacheTtl.rbac=10 minutes", "rbac"},
		{"config.rbac.cacheTtl.rbacIdentity=-1s", "rbacIdentity"},
		{"config.rbac.cacheMaxEntries=0", "cacheMaxEntries"},
		{"config.rbac.oidcGroups.admins=1", "admins"},
		{"config.rbac.unknown=1", "unknown"},
	} {
		// helm --set types each value: yes and alice are strings, 0 and 1 integers.
		args := []string{"-f", minimalVal, "--set", bad.set}
		_, err := render(t, mainChart, args...)
		if err == nil || !strings.Contains(err.Error(), bad.key) {
			t.Errorf("%s: error %v, want a schema refusal that names %s", bad.set, err, bad.key)
		}
	}
}
