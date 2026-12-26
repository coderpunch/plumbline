package charts

import (
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/depot/kvtest"
)

// The tests of this file cover the depot parts of the chart plumbline that
// M2 adds (Spec 13.4.4): the depot-http volume, size and grace rules, the
// render checks of the inline configuration and the network policies of
// Spec 12.4.5.

// appsValues renders the h3xinfra apps values (api, webhook, depot-kv and
// depot-http, Spec 12.4.2) with more arguments.
func appsValues(args ...string) []string {
	return append([]string{"-f", "plumbline/ci/h3xinfra-apps-values.yaml"}, args...)
}

// depotEgress is the egressHosts list that covers the host list of the
// release (Spec 6.6, Spec 12.4.2).
const depotEgress = "depotHttp.egressHosts={github.com,release-assets.githubusercontent.com,objects.githubusercontent.com," +
	"containerbase.github.io,nodejs.org,osv-vulnerabilities.storage.googleapis.com,developer.mend.io}"

// inlineDepot renders the inline configuration of Spec 12.10 with depot-http
// on and the egress list of the release.
func inlineDepot(args ...string) []string {
	return append([]string{"-f", minimalVal, "-f", "plumbline/ci/inline-config-values.yaml",
		"--set", "depotHttp.enabled=true", "--set", depotEgress}, args...)
}

func mountPath(t *testing.T, d object, volume string) any {
	t.Helper()
	for _, m := range get(container(t, d), "volumeMounts").([]any) {
		if get(m, "name") == volume {
			return get(m, "mountPath")
		}
	}
	return nil
}

// TestDepotHttpCacheVolume: Spec 9.2 depot.http.cacheDir ("Longhorn volume
// of each replica") and Spec 10.1.4 (readiness needs the cache volume
// mounted and writable): the claim template cache mounts at
// depot.http.cacheDir of an inline configuration, else at its default
// /var/cache/depot-http (also with config.existingConfigMap).
func TestDepotHttpCacheVolume(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"h3xinfra apps (existingConfigMap)", appsValues(), "/var/cache/depot-http"},
		{"inline default", inlineDepot(), "/var/cache/depot-http"},
		{"inline cacheDir", inlineDepot("--set", "config.depot.http.cacheDir=/data/depot"), "/data/depot"},
		{"existingConfigMap ignores config", appsValues("--set", "config.depot.http.cacheDir=/data/depot"), "/var/cache/depot-http"},
	} {
		t.Run(c.name, func(t *testing.T) {
			sts := find(t, mustRender(t, mainChart, c.args...), "StatefulSet", "depot-http")
			if got := mountPath(t, sts, "cache"); got != c.want {
				t.Errorf("cache mount %v, want %s", got, c.want)
			}
		})
	}
}

// TestDepotHttpStorageSize: Spec 10.9.4 depotHttp.storage.size ("It must be
// larger than depot.http.cacheMaxBytes"): with an inline configuration the
// render fails when the volume is not larger than the store limit (default
// 16Gi, Spec 9.2), and for a size that is not a quantity.
func TestDepotHttpStorageSize(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		ok   bool
	}{
		{"defaults 20Gi over 16Gi", nil, true},
		{"equal to the default limit", []string{"--set", "depotHttp.storage.size=16Gi"}, false},
		{"below the default limit", []string{"--set", "depotHttp.storage.size=10Gi"}, false},
		{"limit above the size", []string{"--set-string", "config.depot.http.cacheMaxBytes=21Gi"}, false},
		{"decimal limit below", []string{"--set-string", "config.depot.http.cacheMaxBytes=19.5Gi"}, true},
		{"SI units: 21G is less than 20Gi", []string{"--set-string", "config.depot.http.cacheMaxBytes=21G"}, true},
		{"SI units: 22G is more than 20Gi", []string{"--set-string", "config.depot.http.cacheMaxBytes=22G"}, false},
		{"number of bytes", []string{"--set", "config.depot.http.cacheMaxBytes=1000000"}, true},
		// Spec 9.2 quantity and Spec 9.8 Schema: a number is a quantity.
		// Helm decodes a number of a values file or of --set-json as a
		// float64, so a large one must not reach the check in exponent form.
		{"numeric limit below the size", []string{"--set-json", "config.depot.http.cacheMaxBytes=1073741824"}, true},
		{"numeric limit above the size", []string{"--set-json", "config.depot.http.cacheMaxBytes=32212254720"}, false},
		{"numeric size above the limit", []string{"--set-json", "depotHttp.storage.size=21474836480"}, true},
		{"numeric size below the limit", []string{"--set-json", "depotHttp.storage.size=10737418240"}, false},
		{"numeric size and limit", []string{"--set-json", "depotHttp.storage.size=21474836480", "--set-json", "config.depot.http.cacheMaxBytes=17179869184"}, true},
		// The schema refuses it before the template (Spec 9.8 Schema).
		{"size not a quantity", []string{"--set", "depotHttp.storage.size=20 GB"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := render(t, mainChart, inlineDepot(c.args...)...)
			if c.ok && err != nil {
				t.Errorf("render failed: %v", err)
			}
			if !c.ok && (err == nil || !regexp.MustCompile(`depotHttp[./]storage[./]size`).MatchString(err.Error())) {
				t.Errorf("render error %v, want one that names depotHttp.storage.size", err)
			}
		})
	}
	// With config.existingConfigMap the chart cannot read the limit.
	mustRender(t, mainChart, appsValues("--set", "depotHttp.storage.size=1Gi")...)
}

// TestDepotHttpTerminationGrace: Spec 6.6 (ADR-036): "The chart derives
// terminationGracePeriodSeconds of depot-http in the same way as for the api
// role"; Spec 10.9.4 depotHttp.terminationGracePeriodSeconds wins.
func TestDepotHttpTerminationGrace(t *testing.T) {
	grace := func(docs []object, kind, name string) any {
		return get(find(t, docs, kind, name), "spec", "template", "spec", "terminationGracePeriodSeconds")
	}
	for _, c := range []struct {
		value string
		want  float64
	}{{"", 30}, {"60s", 70}, {"1m30s", 100}} {
		args := inlineDepot()
		if c.value != "" {
			args = append(args, "--set-string", "config.server.shutdownGrace="+c.value)
		}
		docs := mustRender(t, mainChart, args...)
		if got, api := grace(docs, "StatefulSet", "depot-http"), grace(docs, "Deployment", "plumbline-api"); got != c.want || got != api {
			t.Errorf("shutdownGrace %q: depot-http grace %v, api %v, want %v for both", c.value, got, api, c.want)
		}
	}
	if got := grace(mustRender(t, mainChart, appsValues("--set", "depotHttp.terminationGracePeriodSeconds=95")...), "StatefulSet", "depot-http"); got != float64(95) {
		t.Errorf("depotHttp.terminationGracePeriodSeconds 95: got %v", got)
	}
}

// TestDepotHttpProbes: Spec 10.1.4: depot-http has /livez and /readyz on
// port 9090 (the port metrics), with the probe periods of the table.
func TestDepotHttpProbes(t *testing.T) {
	c := container(t, find(t, mustRender(t, mainChart, appsValues()...), "StatefulSet", "depot-http"))
	for probe, path := range map[string]string{"livenessProbe": "/livez", "readinessProbe": "/readyz"} {
		if hg := get(c, probe, "httpGet"); get(hg, "path") != path || get(hg, "port") != "metrics" {
			t.Errorf("%s %v, want %s on the port metrics", probe, hg, path)
		}
	}
	for _, p := range get(c, "ports").([]any) {
		if get(p, "name") == "metrics" && get(p, "containerPort") != float64(9090) {
			t.Errorf("port metrics %v, want 9090", get(p, "containerPort"))
		}
	}
	if get(c, "readinessProbe", "periodSeconds") != float64(5) || get(c, "readinessProbe", "timeoutSeconds") != float64(3) {
		t.Errorf("readiness %v, want period 5 s and timeout 3 s", get(c, "readinessProbe"))
	}
}

// TestDepotHttpDownTarget is the render part of DT-08 for
// PlumblineDepotHttpDown (Spec 10.5.2, Spec 13.2.13): the alert reads
// up{job="depot-http"}, so the Service depot-http has the port metrics, the
// ServiceMonitor selects it without jobLabel, and depot-http-headless has no
// port metrics (no second target).
func TestDepotHttpDownTarget(t *testing.T) {
	docs := mustRender(t, mainChart, appsValues("--set", "serviceMonitors.enabled=true")...)
	svc := find(t, docs, "Service", "depot-http")
	if !strings.Contains(fmt.Sprint(get(svc, "spec", "ports")), "name:metrics") {
		t.Errorf("Service depot-http ports %v, want a port metrics", get(svc, "spec", "ports"))
	}
	if !strings.Contains(fmt.Sprint(get(svc, "metadata", "labels")), "app.kubernetes.io/part-of:plumbline") {
		t.Error("Service depot-http lacks app.kubernetes.io/part-of: plumbline, the ServiceMonitor selector (Spec 12.7.1)")
	}
	sm := find(t, docs, "ServiceMonitor", "plumbline")
	if get(sm, "spec", "jobLabel") != nil || get(sm, "spec", "selector", "matchLabels", "app.kubernetes.io/part-of") != "plumbline" {
		t.Errorf("ServiceMonitor jobLabel %v selector %v", get(sm, "spec", "jobLabel"), get(sm, "spec", "selector"))
	}
	if strings.Contains(fmt.Sprint(get(find(t, docs, "Service", "depot-http-headless"), "spec", "ports")), "metrics") {
		t.Error("depot-http-headless has a port metrics")
	}
}

// TestDepotHttpReplicaService: Spec 9.2 depot.http.replicaService ("The
// chart refuses another value", ADR-036): the chart names the headless
// Service depot-http-headless (ADR-027), so an inline configuration with
// another value fails the render, and the env name is refused.
func TestDepotHttpReplicaService(t *testing.T) {
	mustRender(t, mainChart, inlineDepot("--set", "config.depot.http.replicaService=depot-http-headless")...)
	for _, args := range [][]string{
		inlineDepot("--set", "config.depot.http.replicaService=depot-replicas"),
		// Also when this release renders no depot-http: api and controller
		// would look for the replicas under the other name.
		{"-f", minimalVal, "--set", "config.depot.http.replicaService=depot-replicas"},
	} {
		if _, err := render(t, mainChart, args...); err == nil || !strings.Contains(err.Error(), "replicaService") {
			t.Errorf("render %v: error %v, want one that names replicaService", args, err)
		}
	}
}

// TestDepotHttpEnvRefused: Spec 9.1 (an environment value wins over the
// file) and Spec 10.9.4: the chart derives the cache mount, the size check
// and the headless Service from config.depot.http and fixes the ports of
// depot-http, so <component>.env must not set their variables.
func TestDepotHttpEnvRefused(t *testing.T) {
	for _, name := range []string{"PLUMBLINE_DEPOT_HTTP_CACHE_DIR", "PLUMBLINE_DEPOT_HTTP_CACHE_MAX_BYTES", "PLUMBLINE_DEPOT_HTTP_REPLICA_SERVICE",
		// Spec 10.9.4 <component>.env: "the port names"; the chart fixes the
		// ports of depot-http (TestDepotHttpPorts).
		"PLUMBLINE_DEPOT_HTTP_MIRROR_PORT", "PLUMBLINE_DEPOT_HTTP_ADMIN_PORT"} {
		for _, comp := range []string{"depotHttp", "api", "controller"} {
			set := comp + ".env." + name + "=x"
			if _, err := render(t, mainChart, appsValues("--set", "controller.enabled=true", "--set-string", set)...); err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("render with %s: error %v, want one that names %s", set, err, name)
			}
		}
	}
}

// TestDepotHttpPorts: Spec 9.2 depot.http.mirrorPort (8443) and
// depot.http.adminPort (8445) are the listen ports of the depot-http role.
// The Services, the network policies (Spec 12.4.5) and the policy of the
// chart plumbline-job-namespace (Spec 10.9.6) use 8443 and 8445 (Spec
// 10.1.4), so with an inline configuration the render fails for another
// value; the container ports stay 8443 and 8445. With
// config.existingConfigMap the chart cannot read the file (IN-17).
func TestDepotHttpPorts(t *testing.T) {
	ports := func(docs []object) map[any]any {
		m := map[any]any{}
		for _, p := range get(container(t, find(t, docs, "StatefulSet", "depot-http")), "ports").([]any) {
			m[get(p, "name")] = get(p, "containerPort")
		}
		return m
	}
	for _, args := range [][]string{
		inlineDepot(),
		inlineDepot("--set", "config.depot.http.mirrorPort=8443,config.depot.http.adminPort=8445"),
		appsValues("--set", "config.depot.http.mirrorPort=9443"),
	} {
		if got := ports(mustRender(t, mainChart, args...)); got["mirror"] != float64(8443) || got["admin"] != float64(8445) {
			t.Errorf("render %v: container ports %v, want mirror 8443 and admin 8445", args, got)
		}
	}
	for _, c := range []struct{ set, key string }{
		{"config.depot.http.mirrorPort=9443", "config.depot.http.mirrorPort"},
		{"config.depot.http.adminPort=9445", "config.depot.http.adminPort"},
	} {
		if _, err := render(t, mainChart, inlineDepot("--set", c.set)...); err == nil || !strings.Contains(err.Error(), c.key) {
			t.Errorf("render with %s: error %v, want one that names %s", c.set, err, c.key)
		}
	}
}

// TestDepotKvCaConfigMap: Spec 10.9.4 caConfigMap ("Each component needs a
// value, from <component>.caConfigMap or from this value"): depotKv is a
// component, so a release that renders only depot-kv renders with
// depotKv.caConfigMap and fails without a value (TestChartRefusals).
func TestDepotKvCaConfigMap(t *testing.T) {
	mustRender(t, mainChart, "--set", "image.tag="+digestTag,
		"--set", "controller.enabled=false,api.enabled=false,webhook.enabled=false,depotHttp.enabled=false",
		"--set", "depotKv.image.tag="+digestTag+",depotKv.aclSecret=a,depotKv.tlsSecret=b,depotKv.caConfigMap=ca")
}

// TestExtraSecretMounts: Spec 10.9.4 <component>.extraSecretMounts
// ("Entries {secret, mountPath}", default []) holds for each component,
// depotKv included: the row names no exception, and values.schema.json has
// the same keys. Each entry renders a read-only mount without subPath and a
// Secret volume (Spec 10.9.4 Secret mounts).
func TestExtraSecretMounts(t *testing.T) {
	const entry = `[{"secret":"extra-files","mountPath":"/etc/extra"}]`
	for _, c := range []struct{ comp, values, kind, name string }{
		{"controller", minimalVal, "Deployment", "plumbline-controller"},
		{"api", minimalVal, "Deployment", "plumbline-api"},
		{"webhook", minimalVal, "Deployment", "plumbline-webhook"},
		{"depotKv", "plumbline/ci/h3xinfra-apps-values.yaml", "Deployment", "depot-kv"},
		{"depotHttp", "plumbline/ci/h3xinfra-apps-values.yaml", "StatefulSet", "depot-http"},
	} {
		t.Run(c.comp, func(t *testing.T) {
			// The default [] renders.
			mustRender(t, mainChart, "-f", c.values, "--set-json", c.comp+".extraSecretMounts=[]")
			d := find(t, mustRender(t, mainChart, "-f", c.values, "--set-json", c.comp+".extraSecretMounts="+entry), c.kind, c.name)
			if got := mountPath(t, d, "extra-0"); got != "/etc/extra" {
				t.Errorf("%s: mount extra-0 at %v, want /etc/extra", c.name, got)
			}
			for _, m := range get(container(t, d), "volumeMounts").([]any) {
				if get(m, "name") == "extra-0" && (get(m, "readOnly") != true || get(m, "subPath") != nil) {
					t.Errorf("%s: mount extra-0 %v, want readOnly and no subPath", c.name, m)
				}
			}
			if got := get(volumes(d)["extra-0"], "secret", "secretName"); got != "extra-files" {
				t.Errorf("%s: volume extra-0 has the Secret %v, want extra-files", c.name, got)
			}
		})
	}
}

// TestEgressHostsCoverDepotHosts: Spec 10.9.4 depotHttp.egressHosts (ADR-036,
// M2 Q-71): with an inline configuration the render fails when a host or a
// redirect target of config.depot.http.hosts is not in the list. Without
// depot.http.hosts the chart checks the host list of the release. With
// config.existingConfigMap the chart cannot see the hosts (IN-17).
func TestEgressHostsCoverDepotHosts(t *testing.T) {
	mustRender(t, mainChart, inlineDepot()...)
	cases := []struct {
		name string
		args []string
		host string
	}{
		{"default list, no redirect target", inlineDepot("--set", "depotHttp.egressHosts={github.com,containerbase.github.io,nodejs.org,osv-vulnerabilities.storage.googleapis.com}"),
			"release-assets.githubusercontent.com"},
		{"own host", inlineDepot("--set-json", `config.depot.http.hosts=[{"host":"proxy.golang.org","replace":true,"rules":[{"path":"/**","class":"immutable"}]}]`),
			"proxy.golang.org"},
		{"own redirect target", inlineDepot("--set-json", `config.depot.http.hosts=[{"host":"github.com","replace":true,"redirectTargets":["codeload.github.com"],"rules":[{"path":"/**","class":"immutable"}]}]`),
			"codeload.github.com"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := render(t, mainChart, c.args...); err == nil || !strings.Contains(err.Error(), "egressHosts has no entry "+c.host) {
				t.Errorf("render error %v, want one that names %s", err, c.host)
			}
		})
	}
	// Network policies off: no policy, no check.
	mustRender(t, mainChart, append(cases[1].args, "--set", "networkPolicies.enabled=false")...)
	// existingConfigMap: the chart cannot check.
	mustRender(t, mainChart, appsValues("--set", "depotHttp.egressHosts={github.com}")...)
}

// TestDefaultDepotHostsMatchConfig keeps the host list of the release in the
// chart (plumbline.defaultDepotHosts, used by the egressHosts check) equal
// to config.DefaultDepotHosts (Spec 6.6), and checks that the h3xinfra
// egressHosts of Spec 12.4.2 cover it.
func TestDefaultDepotHostsMatchConfig(t *testing.T) {
	raw := readFile(t, mainChart+"/templates/_helpers.tpl")
	start := strings.Index(raw, `{{- define "plumbline.defaultDepotHosts" -}}`)
	if start < 0 {
		t.Fatal("no helper plumbline.defaultDepotHosts")
	}
	body := raw[start:]
	body = body[strings.Index(body, "\n")+1 : strings.Index(body, "{{- end -}}")]
	var chart []struct {
		Host            string   `json:"host"`
		RedirectTargets []string `json:"redirectTargets"`
	}
	if err := yaml.UnmarshalStrict([]byte(body), &chart); err != nil {
		t.Fatalf("plumbline.defaultDepotHosts: %v\n%s", err, body)
	}
	var got, want []string
	for _, h := range chart {
		got = append(got, h.Host+" "+strings.Join(h.RedirectTargets, ","))
	}
	for _, h := range config.DefaultDepotHosts() {
		want = append(want, h.Host+" "+strings.Join(h.RedirectTargets, ","))
	}
	if !slices.Equal(got, want) {
		t.Errorf("chart default hosts %q, internal/config %q", got, want)
	}
	var apps struct {
		DepotHTTP struct {
			EgressHosts []string `json:"egressHosts"`
		} `json:"depotHttp"`
	}
	if err := yaml.Unmarshal([]byte(readFile(t, mainChart+"/ci/h3xinfra-apps-values.yaml")), &apps); err != nil {
		t.Fatal(err)
	}
	for _, h := range config.DefaultDepotHosts() {
		for _, n := range append([]string{h.Host}, h.RedirectTargets...) {
			if !slices.Contains(apps.DepotHTTP.EgressHosts, n) {
				t.Errorf("the h3xinfra egressHosts miss %s (Spec 12.4.2, Spec 12.4.5)", n)
			}
		}
	}
}

// peerName gives a short name for a peer of a network policy (the peer
// table of Spec 12.4.5).
func peerName(t *testing.T, labels map[string]any) string {
	t.Helper()
	ns := fmt.Sprint(labels["k8s:io.kubernetes.pod.namespace"])
	switch {
	case labels["k8s:k8s-app"] == "kube-dns" && ns == "kube-system":
		return "kube-dns"
	case labels["cnpg.io/cluster"] == "plumbline-pg" && ns == "plumbline-system":
		return "pg"
	case labels["gateway.envoyproxy.io/owning-gateway-name"] == "h3xinfra-gateway-pre-shared" && ns == "envoy-gateway-system" &&
		labels["gateway.envoyproxy.io/owning-gateway-namespace"] == "envoy-gateway-system":
		return "envoy"
	case labels["app.kubernetes.io/name"] == "prometheus" && ns == "monitoring" &&
		labels["operator.prometheus.io/name"] == "h3xinfra-monitoring-main-prometheus":
		return "prometheus"
	case labels["app.kubernetes.io/name"] == "plumbline-job" && ns == "plumbline-jobs":
		return "jobs"
	case labels["app.kubernetes.io/name"] == "plumbline-controller" && ns == "plumbline-system":
		return "controller"
	case ns == "plumbline" && len(labels) == 2:
		return fmt.Sprint(labels["app.kubernetes.io/name"])
	}
	t.Errorf("peer %v is not in the peer table of Spec 12.4.5", labels)
	return fmt.Sprint(labels)
}

// policyRules flattens a CiliumNetworkPolicy into "in <port>/<proto> <peer>"
// and "out <port>/<proto> <peer>" lines.
func policyRules(t *testing.T, pol object) []string {
	t.Helper()
	var out []string
	for _, dir := range []struct{ key, word, eps, ents string }{
		{"ingress", "in", "fromEndpoints", "fromEntities"},
		{"egress", "out", "toEndpoints", "toEntities"},
	} {
		rules, _ := get(pol, "spec", dir.key).([]any)
		for _, r := range rules {
			var peers []string
			if eps, ok := get(r, dir.eps).([]any); ok {
				for _, ep := range eps {
					peers = append(peers, peerName(t, get(ep, "matchLabels").(map[string]any)))
				}
			}
			if ents, ok := get(r, dir.ents).([]any); ok {
				for _, e := range ents {
					peers = append(peers, "entity:"+fmt.Sprint(e))
				}
			}
			if fq, ok := get(r, "toFQDNs").([]any); ok {
				for _, f := range fq {
					peers = append(peers, "fqdn:"+fmt.Sprint(get(f, "matchName")))
				}
			}
			ports := []string{"any"}
			if tp, ok := get(r, "toPorts").([]any); ok {
				ports = nil
				for _, p := range tp {
					for _, pp := range get(p, "ports").([]any) {
						ports = append(ports, fmt.Sprintf("%v/%v", get(pp, "port"), get(pp, "protocol")))
					}
				}
			}
			for _, p := range ports {
				for _, peer := range peers {
					out = append(out, dir.word+" "+p+" "+peer)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// TestNetworkPolicyTable is the render part of DT-06 (Spec 13.2.13) against
// the table of Spec 12.4.5: each component has exactly the ingress and
// egress peers and ports of its row; 9090 only from Prometheus (and the host
// for the probes of the roles that probe on 9090); depot-kv has no egress;
// port 8445 of depot-http only for plumbline-api; depot-http reaches only
// kube-dns (with the DNS rule) and the names of depotHttp.egressHosts.
func TestNetworkPolicyTable(t *testing.T) {
	docs := append(mustRender(t, mainChart, appsValues()...),
		mustRender(t, mainChart, "-f", "plumbline/ci/h3xinfra-controller-values.yaml")...)
	egress := []string{"github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com",
		"containerbase.github.io", "nodejs.org", "osv-vulnerabilities.storage.googleapis.com", "developer.mend.io"}
	depotHTTP := []string{"in 8443/TCP jobs", "in 8443/TCP controller", "in 8443/TCP plumbline-api", "in 8445/TCP plumbline-api",
		"in 9090/TCP prometheus", "in 9090/TCP entity:host", "out 53/ANY kube-dns"}
	for _, h := range egress {
		depotHTTP = append(depotHTTP, "out 443/TCP fqdn:"+h)
	}
	want := map[string][]string{
		"plumbline-webhook": {"in 8080/TCP envoy", "in 8080/TCP entity:host", "in 9090/TCP prometheus",
			"out 53/ANY kube-dns", "out 5432/TCP pg"},
		"plumbline-api": {"in 8080/TCP envoy", "in 8080/TCP entity:host", "in 8444/TCP jobs", "in 9090/TCP prometheus",
			"out 53/ANY kube-dns", "out 5432/TCP pg", "out 8443/TCP depot-http", "out 8445/TCP depot-http",
			"out 10443/TCP envoy", "out 443/TCP fqdn:api.github.com", "out 443/TCP fqdn:github.com"},
		// Spec 12.4.5 rules: the controller reaches depot-kv (INFO, Section
		// 10.1.3) and port 8443 of depot-http (/readyz); D-6 adds the image
		// reads of Spec 5.3.2.
		"plumbline-controller": {"in 9090/TCP prometheus", "in 9090/TCP entity:host",
			"out 53/ANY kube-dns", "out any entity:kube-apiserver", "out 5432/TCP pg", "out 6379/TCP depot-kv",
			"out 8443/TCP depot-http", "out 443/TCP fqdn:api.github.com", "out 443/TCP fqdn:ghcr.io",
			"out 443/TCP fqdn:pkg-containers.githubusercontent.com"},
		"depot-kv":   {"in 6379/TCP jobs", "in 6379/TCP controller"},
		"depot-http": depotHTTP,
	}
	for name, rules := range want {
		pol := find(t, docs, "CiliumNetworkPolicy", name)
		sort.Strings(rules)
		if got := policyRules(t, pol); !reflect.DeepEqual(got, rules) {
			t.Errorf("CiliumNetworkPolicy %s (Spec 12.4.5)\n got %q\nwant %q", name, got, rules)
		}
	}
	if kv := find(t, docs, "CiliumNetworkPolicy", "depot-kv"); get(kv, "spec", "egress") != nil {
		t.Error("depot-kv has an egress section; the default-deny policy blocks all egress (Spec 12.4.5)")
	}
	// The DNS rule that toFQDNs needs (Spec 12.4.5).
	if !strings.Contains(fmt.Sprint(find(t, docs, "CiliumNetworkPolicy", "depot-http")), "matchPattern:*") {
		t.Error("depot-http has no DNS rule on kube-dns")
	}
}

// TestJobNamespaceDepotEgress: Spec 5.7 and Spec 12.4.5 (DT-06 render part):
// the job Pods of the chart plumbline-job-namespace reach depot-kv on 6379
// and depot-http on 8443, and the policies of the chart plumbline accept
// exactly these flows from the job Pods. The configuration check Pod
// reaches neither (Spec 5.16).
func TestJobNamespaceDepotEgress(t *testing.T) {
	jobs := mustRender(t, jobsChart)
	flows := map[string]bool{}
	for _, name := range []string{"plumbline-jobs-base", "plumbline-jobs-validate"} {
		pol := find(t, jobs, "NetworkPolicy", name)
		egress, _ := get(pol, "spec", "egress").([]any)
		for _, e := range egress {
			for _, to := range get(e, "to").([]any) {
				ns := get(to, "namespaceSelector", "matchLabels", "kubernetes.io/metadata.name")
				app := get(to, "podSelector", "matchLabels", "app.kubernetes.io/name")
				if ns != "plumbline" || (app != "depot-kv" && app != "depot-http") {
					continue
				}
				if name == "plumbline-jobs-validate" {
					t.Errorf("the configuration check Pod reaches %v (Spec 5.16)", app)
				}
				for _, p := range get(e, "ports").([]any) {
					flows[fmt.Sprintf("%v %v/%v", app, get(p, "port"), get(p, "protocol"))] = true
				}
			}
		}
	}
	if want := map[string]bool{"depot-kv 6379/TCP": true, "depot-http 8443/TCP": true}; !reflect.DeepEqual(flows, want) {
		t.Errorf("job egress to the depot %v, want %v", flows, want)
	}
	docs := mustRender(t, mainChart, appsValues()...)
	for flow := range flows {
		app, port, _ := strings.Cut(flow, " ")
		if !slices.Contains(policyRules(t, find(t, docs, "CiliumNetworkPolicy", app)), "in "+port+" jobs") {
			t.Errorf("the policy %s does not accept %s from the job Pods", app, port)
		}
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestDepotKvConf: the valkey.conf of the chart has the lines of Spec 6.2,
// with the ACL file in place of the user lines.
func TestDepotKvConf(t *testing.T) {
	raw, err := os.ReadFile(specDir + "06-depot.md")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile("(?s)```text\n(port 0\n.*?)```").FindStringSubmatch(string(raw))
	if m == nil {
		t.Fatal("no configuration of depot-kv in Section 6.2")
	}
	want := regexp.MustCompile(`(?m)^user .*\n`).ReplaceAllString(m[1], "") + "aclfile /acl/users.acl"
	conf := get(find(t, mustRender(t, mainChart, appsValues()...), "ConfigMap", "depot-kv"), "data", "valkey.conf")
	if got := strings.TrimSpace(fmt.Sprint(conf)); got != want {
		t.Errorf("valkey.conf of the chart:\n%s\nwant the lines of Section 6.2:\n%s", got, want)
	}
	for _, line := range append([]string{"maxmemory " + kvtest.MaxMemory}, kvtest.MemoryDirectives...) {
		if !strings.Contains("\n"+want+"\n", "\n"+line+"\n") {
			t.Errorf("Section 6.2 has no line %q, which the test IT-12 uses", line)
		}
	}
}

// TestDepotKvPodSettings (Spec 6.2, ADR-040): the settings of depot-kv
// outside valkey.conf that bound its memory: the allocator, the socket
// buffers of the kernel and the memory limit. Section 6.2 has the same
// values, and the test IT-12 (internal/depot/kvtest) runs with them.
func TestDepotKvPodSettings(t *testing.T) {
	raw, err := os.ReadFile(specDir + "06-depot.md")
	if err != nil {
		t.Fatal(err)
	}
	dep := find(t, mustRender(t, mainChart, appsValues()...), "Deployment", "depot-kv")
	got := map[string]string{"memory limit": fmt.Sprint(get(container(t, dep), "resources", "limits", "memory"))}
	for _, e := range get(container(t, dep), "env").([]any) {
		got[fmt.Sprint(get(e, "name"))] = fmt.Sprint(get(e, "value"))
	}
	for _, s := range get(dep, "spec", "template", "spec", "securityContext", "sysctls").([]any) {
		got[fmt.Sprint(get(s, "name"))] = fmt.Sprint(get(s, "value"))
	}
	want := map[string]string{"memory limit": kvtest.MemoryLimit}
	for _, s := range append([]string{kvtest.AllocatorEnv}, kvtest.Sysctls...) {
		name, value, _ := strings.Cut(s, "=")
		want[name] = value
		if !regexp.MustCompile("`" + regexp.QuoteMeta(name) + "`[^\n]*`" + regexp.QuoteMeta(value) + "`").Match(raw) {
			t.Errorf("Section 6.2 does not give %s the value %q", name, value)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the chart sets %v, want %v", got, want)
	}
}

// TestDepotKvMemoryLimit (Spec 10.9.4 depotKv.maxmemory, Spec 6.2): the
// render fails when the memory limit leaves too little room above maxmemory
// for the connections of the jobs and the gaps of deleted keys, and for
// maxmemory 0.
func TestDepotKvMemoryLimit(t *testing.T) {
	for _, c := range []struct {
		maxmemory, limit string
		ok               bool
	}{
		{"1gb", "2048Mi", true}, // 2 times
		{"1gb", "2047Mi", false},
		{"1gb", "2147483648", true}, // 2048 MiB
		{"1gb", "2147483647", false},
		{"2gb", "2048Mi", false},
		{"2GB", "4Gi", true},
		{"2gb", "4095Mi", false},
		{"64mb", "576Mi", true}, // 512 MiB more
		{"64mb", "575Mi", false},
		{"1g", "2000M", true}, // units of 1000
		{"1g", "1999M", false},
		{"524288k", "1012Mi", true}, // 500 MiB, thus 512 MiB more
		{"524288k", "1011Mi", false},
		{"1073741824", "2048Mi", true},
		{"1073741824b", "2047Mi", false},
		{"0", "2048Mi", false},
		{"0gb", "2048Mi", false},
		{"8gb", "", true}, // no limit of the container
	} {
		args := []string{"--set-string", "depotKv.maxmemory=" + c.maxmemory, "--set-string", "depotKv.resources.limits.memory=" + c.limit}
		if c.limit == "" {
			args = []string{"--set-string", "depotKv.maxmemory=" + c.maxmemory, "--set", "depotKv.resources.limits.memory=null"}
		}
		_, err := render(t, mainChart, appsValues(args...)...)
		if c.ok && err != nil {
			t.Errorf("maxmemory %s with the limit %q: %v", c.maxmemory, c.limit, err)
		}
		if !c.ok && (err == nil || !strings.Contains(err.Error(), "depotKv.maxmemory")) {
			t.Errorf("maxmemory %s with the limit %q: error %v, want one that names depotKv.maxmemory", c.maxmemory, c.limit, err)
		}
	}
	// Without depot-kv the values have no effect.
	mustRender(t, mainChart, appsValues("--set", "depotKv.enabled=false", "--set-string", "depotKv.maxmemory=9gb")...)
}
