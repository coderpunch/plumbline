package charts

import (
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/yaml"

	"github.com/coderpunch/plumbline/internal/metrics"
)

// workloads returns the Deployments and StatefulSets of docs.
func workloads(docs []object) []object {
	var out []object
	for _, d := range docs {
		if d["kind"] == "Deployment" || d["kind"] == "StatefulSet" {
			out = append(out, d)
		}
	}
	return out
}

// container returns the first container of a workload.
func container(t *testing.T, d object) object {
	t.Helper()
	return get(d, "spec", "template", "spec", "containers").([]any)[0].(map[string]any)
}

// volumes returns the volumes of a workload by name.
func volumes(d object) map[string]object {
	out := map[string]object{}
	vs, _ := get(d, "spec", "template", "spec", "volumes").([]any)
	for _, v := range vs {
		out[get(v, "name").(string)] = v.(map[string]any)
	}
	return out
}

// TestNoSharedPVC is DT-04 (Spec 13.2.13: "Check that no PDB and no shared
// PVC exist"; Spec 10.9.2, EE-240): no render of the defaults or of the
// h3xinfra values has a PersistentVolumeClaim object or a Pod volume of a
// claim; the only claims are the per-replica volumeClaimTemplates of
// depot-http, with ReadWriteOnce.
func TestNoSharedPVC(t *testing.T) {
	renders := map[string][]object{
		"defaults":            mustRender(t, mainChart, "-f", minimalVal),
		"h3xinfra controller": mustRender(t, mainChart, "-f", "plumbline/ci/h3xinfra-controller-values.yaml"),
		"h3xinfra apps":       mustRender(t, mainChart, "-f", "plumbline/ci/h3xinfra-apps-values.yaml"),
	}
	templates := 0
	for name, docs := range renders {
		if has(docs, "PersistentVolumeClaim", "") {
			t.Errorf("%s: the chart renders a PersistentVolumeClaim (DT-04)", name)
		}
		for _, d := range workloads(docs) {
			wn := get(d, "metadata", "name")
			for vn, v := range volumes(d) {
				if _, ok := v["persistentVolumeClaim"]; ok {
					t.Errorf("%s: %v has the claim volume %s (DT-04: no shared PVC)", name, wn, vn)
				}
			}
			vct, _ := get(d, "spec", "volumeClaimTemplates").([]any)
			if len(vct) == 0 {
				continue
			}
			if d["kind"] != "StatefulSet" || wn != "depot-http" {
				t.Errorf("%s: %s %v has volumeClaimTemplates; only depot-http may", name, d["kind"], wn)
			}
			for _, c := range vct {
				templates++
				if modes := get(c, "spec", "accessModes"); !reflect.DeepEqual(modes, []any{"ReadWriteOnce"}) {
					t.Errorf("%s: depot-http claim template accessModes %v, want [ReadWriteOnce] (per replica)", name, modes)
				}
			}
		}
	}
	if templates == 0 {
		t.Error("the h3xinfra apps render has no depot-http claim template")
	}
}

// TestChartRefusalsChartSet: Spec 9.3: the chart sets PLUMBLINE_ROLE,
// PLUMBLINE_CONFIG_FILE and PLUMBLINE_DISPATCH_ENABLED, and must not set
// PLUMBLINE_DEV_MODE: <component>.env with one of them fails the render.
func TestChartRefusalsChartSet(t *testing.T) {
	base := []string{"-f", minimalVal}
	for _, c := range []struct{ set, want string }{
		{"webhook.env.PLUMBLINE_DEV_MODE=true", "PLUMBLINE_DEV_MODE"},
		{"controller.env.PLUMBLINE_DEV_MODE=true", "PLUMBLINE_DEV_MODE"},
		{"api.env.PLUMBLINE_ROLE=api", "PLUMBLINE_ROLE"},
		{"api.env.PLUMBLINE_CONFIG_FILE=/x", "PLUMBLINE_CONFIG_FILE"},
		{"controller.env.PLUMBLINE_DISPATCH_ENABLED=false", "PLUMBLINE_DISPATCH_ENABLED"},
	} {
		t.Run(c.set, func(t *testing.T) {
			_, err := render(t, mainChart, append(base, "--set-string", c.set)...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("render with %s: error %v, want one that names %s", c.set, err, c.want)
			}
		})
	}
}

// TestControllerEgressRegistry: Spec 5.3.2 step 1 and D-6: the controller
// reads the pool image from ghcr.io without credentials, so its network
// policy allows ghcr.io (registry API and token service) and
// pkg-containers.githubusercontent.com (the blob redirects) on 443, beside
// api.github.com.
func TestControllerEgressRegistry(t *testing.T) {
	docs := mustRender(t, mainChart, "-f", minimalVal)
	pol := fmt.Sprint(find(t, docs, "CiliumNetworkPolicy", "plumbline-controller"))
	for _, host := range []string{"api.github.com", "ghcr.io", "pkg-containers.githubusercontent.com"} {
		if !strings.Contains(pol, "matchName:"+host) {
			t.Errorf("the controller policy does not allow %s", host)
		}
	}
}

// TestLogStoreFilesystem: Spec 3.5 and Spec 9.2 logStore.sharedVolume: the
// type filesystem with more than one plumbline-api replica stops the start
// unless sharedVolume is true (the chart owns the replica check); the store
// needs a writable volume at logStore.filesystem.dir (api.logStoreClaim).
func TestLogStoreFilesystem(t *testing.T) {
	base := []string{"-f", minimalVal, "--set", "config.logStore.type=filesystem"}
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"two replicas without sharedVolume", append(base, "--set", "api.logStoreClaim=logs"), "sharedVolume"},
		{"no claim", append(base, "--set", "api.replicas=1"), "api.logStoreClaim"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := render(t, mainChart, c.args...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("render %v: error %v, want one that names %s", c.args, err, c.want)
			}
		})
	}
	for _, args := range [][]string{
		append(base, "--set", "api.replicas=1,api.logStoreClaim=logs"),
		append(base, "--set", "api.logStoreClaim=logs,config.logStore.sharedVolume=true,config.logStore.filesystem.dir=/data/logs"),
	} {
		docs := mustRender(t, mainChart, args...)
		api := find(t, docs, "Deployment", "plumbline-api")
		if claim := get(volumes(api)["log-store"], "persistentVolumeClaim", "claimName"); claim != "logs" {
			t.Errorf("%v: log-store claim %v", args, claim)
		}
		want := "/var/lib/plumbline/logs"
		if strings.Contains(strings.Join(args, " "), "/data/logs") {
			want = "/data/logs"
		}
		found := false
		for _, m := range get(container(t, api), "volumeMounts").([]any) {
			found = found || (get(m, "name") == "log-store" && get(m, "mountPath") == want)
		}
		if !found {
			t.Errorf("%v: no log-store mount at %s", args, want)
		}
	}
	// The other stores need no claim.
	if api := find(t, mustRender(t, mainChart, "-f", minimalVal), "Deployment", "plumbline-api"); volumes(api)["log-store"] != nil {
		t.Error("the postgres store mounts a log-store volume")
	}
}

// TestAPISecretsOptional: Spec 9.2 api.serverSecretFile ("An absent file
// turns the scheme off") and CHK-11 (the UI keys only with a sign-in mode):
// the two api-secrets volumes are optional, so a Secret without some of the
// keys does not block the Pod; the other Secret volumes stay required.
func TestAPISecretsOptional(t *testing.T) {
	docs := mustRender(t, mainChart, "-f", "plumbline/ci/h3xinfra-apps-values.yaml")
	for _, d := range workloads(docs) {
		for name, v := range volumes(d) {
			sec, ok := v["secret"].(map[string]any)
			if !ok {
				continue
			}
			want := strings.HasPrefix(name, "api-secrets-")
			if got := sec["optional"] == true; got != want {
				t.Errorf("%v volume %s: optional %v, want %v", get(d, "metadata", "name"), name, sec["optional"], want)
			}
		}
	}
	api := find(t, docs, "Deployment", "plumbline-api")
	for _, n := range []string{"api-secrets-api", "api-secrets-ui"} {
		if volumes(api)[n] == nil {
			t.Errorf("no volume %s", n)
		}
	}
}

// TestHTTPDisabledProbes: Spec 9.2 server.httpDisabled ("true needs an
// HTTPS configuration", EE-207, CHK-14), Spec 10.9.1 ports and Spec 10.1.4
// probes: with httpDisabled the webhook and api Pods do not serve 8080, so
// the probes use the https port with the scheme HTTPS, and the Pods, the
// Services and the network policies have the https port.
func TestHTTPDisabledProbes(t *testing.T) {
	https := "--set=config.server.httpDisabled=true,config.server.httpsConfigFile=/etc/plumbline/tls/https/config.json"
	docs := mustRender(t, mainChart, "-f", minimalVal, https)
	for _, comp := range []string{"plumbline-api", "plumbline-webhook"} {
		c := container(t, find(t, docs, "Deployment", comp))
		for _, probe := range []string{"livenessProbe", "readinessProbe"} {
			if hg := get(c, probe, "httpGet"); get(hg, "port") != "https" || get(hg, "scheme") != "HTTPS" {
				t.Errorf("%s %s: %v, want port https with the scheme HTTPS", comp, probe, hg)
			}
		}
		ports := fmt.Sprint(get(c, "ports"))
		if !strings.Contains(ports, "containerPort:8443") || strings.Contains(ports, "containerPort:8080") {
			t.Errorf("%s container ports %s, want 8443 and no 8080", comp, ports)
		}
		svc := fmt.Sprint(get(find(t, docs, "Service", comp), "spec", "ports"))
		if !strings.Contains(svc, "name:https") || strings.Contains(svc, "port:8080") {
			t.Errorf("%s Service ports %s", comp, svc)
		}
		pol := fmt.Sprint(find(t, docs, "CiliumNetworkPolicy", comp))
		if !strings.Contains(pol, "port:8443") {
			t.Errorf("%s policy has no ingress on 8443", comp)
		}
	}
	// HTTPS beside HTTP: both ports; the probes stay on 8080.
	both := mustRender(t, mainChart, "-f", minimalVal, "--set", "config.server.httpsConfigFile=/x,config.server.httpsPort=9443")
	c := container(t, find(t, both, "Deployment", "plumbline-api"))
	if ports := fmt.Sprint(get(c, "ports")); !strings.Contains(ports, "containerPort:9443") || !strings.Contains(ports, "containerPort:8080") {
		t.Errorf("api ports %s, want 8080 and 9443", ports)
	}
	if get(c, "readinessProbe", "httpGet", "port") != "http" {
		t.Errorf("readiness %v, want port http", get(c, "readinessProbe"))
	}
	// httpDisabled without an HTTPS configuration fails the render (CHK-14).
	if _, err := render(t, mainChart, "-f", minimalVal, "--set", "config.server.httpDisabled=true"); err == nil || !strings.Contains(err.Error(), "httpDisabled") {
		t.Errorf("httpDisabled without HTTPS: %v", err)
	}
}

// TestComponentsEnabledByDefault: Spec 10.9.4: "<component>.enabled | bool
// | true" for each component, also depotKv and depotHttp, in values.yaml and
// values.schema.json. The M1 releases turn the depot off explicitly (Spec
// 13.4.3, Spec 12.2).
func TestComponentsEnabledByDefault(t *testing.T) {
	raw, err := os.ReadFile(mainChart + "/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]any
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	for _, comp := range []string{"controller", "api", "webhook", "depotKv", "depotHttp"} {
		if get(values, comp, "enabled") != true {
			t.Errorf("%s.enabled defaults to %v, want true (Spec 10.9.4)", comp, get(values, comp, "enabled"))
		}
	}
	// The required values of the depot then make a render without them fail.
	if _, err := render(t, mainChart, "--set", "image.tag="+digestTag+",caConfigMap=ca"); err == nil {
		t.Error("the defaults render the depot without depotKv.image.tag")
	}
}

// TestDepotAlertsOff: Spec 10.5.1 PlumblineDepotHttpDown and
// PlumblineDepotKvDown fire for good without the depot (M1, Spec 13.4.3):
// prometheusRules.depotAlerts: false leaves out the alerts PlumblineDepot*
// and the group plumbline-depot; every other alert of the group stays.
func TestDepotAlertsOff(t *testing.T) {
	alerts := func(docs []object) ([]string, []string) {
		var groups, names []string
		for _, g := range get(find(t, docs, "PrometheusRule", "plumbline"), "spec", "groups").([]any) {
			groups = append(groups, get(g, "name").(string))
			for _, r := range get(g, "rules").([]any) {
				if a, ok := get(r, "alert").(string); ok {
					names = append(names, a)
				}
			}
		}
		return groups, names
	}
	_, all := alerts(mustRender(t, mainChart, promRuleArgs()...))
	groups, off := alerts(mustRender(t, mainChart, append(promRuleArgs(), "--set", "prometheusRules.depotAlerts=false")...))
	if !reflect.DeepEqual(groups, []string{"plumbline.rules", "plumbline-job-resources"}) {
		t.Errorf("groups %v", groups)
	}
	var want []string
	for _, a := range all {
		if !strings.HasPrefix(a, "PlumblineDepot") {
			want = append(want, a)
		}
	}
	if len(want) == len(all) || !reflect.DeepEqual(off, want) {
		t.Errorf("alerts without the depot %v, want %v", off, want)
	}
	// Spec 10.9.4: the default is true, so a chart with the depot keeps
	// the depot alerts.
	values := map[string]any{}
	raw, err := os.ReadFile(mainChart + "/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	if get(values, "prometheusRules", "depotAlerts") != true {
		t.Errorf("prometheusRules.depotAlerts defaults to %v, want true (Spec 10.9.4)", get(values, "prometheusRules", "depotAlerts"))
	}
	// Spec 12.2.8: the block shows the state at the end of M2, with the depot
	// and depotAlerts: true; ci/h3xinfra-controller-values.yaml has the same
	// value, so the controller release renders the depot group and alerts.
	groups, ctl := alerts(mustRender(t, mainChart, "-f", "plumbline/ci/h3xinfra-controller-values.yaml"))
	if !slices.Contains(groups, "plumbline-depot") || !reflect.DeepEqual(ctl, all) {
		t.Errorf("the h3xinfra controller values: groups %v, alerts %v; want the group plumbline-depot and every alert (Spec 12.2.8)", groups, ctl)
	}
	raw, err = os.ReadFile(specDir + "12-h3xinfra-deployment.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "depotAlerts: true, labels:") {
		t.Error("the controller values block of Spec 12.2.8 does not set depotAlerts: true")
	}
}

// TestDepotHttpDownNamespace: Spec 10.5.2 (ADR-036): the chart writes the
// namespace of depot-http into the expression of PlumblineDepotHttpDown.
// The release namespace when the release renders depot-http; else the
// namespace of an inline config.depot.http.adminUrl; else the namespace of
// the default adminUrl of Spec 9.2. The h3xinfra controller release
// (namespace plumbline-system) must name plumbline, the namespace of the
// apps release (Spec 12.2.8, Spec 12.4.2).
func TestDepotHttpDownNamespace(t *testing.T) {
	expr := func(docs []object) string {
		for _, g := range get(find(t, docs, "PrometheusRule", "plumbline"), "spec", "groups").([]any) {
			for _, r := range get(g, "rules").([]any) {
				if get(r, "alert") == "PlumblineDepotHttpDown" {
					return get(r, "expr").(string)
				}
			}
		}
		t.Fatal("no alert PlumblineDepotHttpDown")
		return ""
	}
	apps := append([]string{"-f", "plumbline/ci/h3xinfra-apps-values.yaml"}, "--set", "prometheusRules.enabled=true")
	for _, c := range []struct {
		name string
		args []string
		ns   string
	}{
		{"h3xinfra controller release", []string{"-f", "plumbline/ci/h3xinfra-controller-values.yaml", "--namespace", "plumbline-system"}, "plumbline"},
		{"depot-http in the release", append(apps, "--namespace", "depot-x"), "depot-x"},
		{"inline adminUrl", append(promRuleArgs(), "--set", "config.depot.http.adminUrl=https://depot-http.cache-ns.svc.cluster.local:8445", "--namespace", "other"), "cache-ns"},
		{"defaults", append(promRuleArgs(), "--namespace", "other"), "plumbline"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := expr(mustRender(t, mainChart, c.args...))
			want := fmt.Sprintf(`up{namespace=%q, job="depot-http"}`, c.ns)
			if strings.Count(e, want) != 2 || strings.Count(e, "namespace=") != 2 {
				t.Errorf("expression %q, want two selectors %s", e, want)
			}
		})
	}
}

// TestServerPorts: Spec 9.2 server.httpPort and server.metricsPort are
// configurable, and the processes listen on them; Spec 10.1.4 fixes the
// Service ports 8080 and 9090 and the probes. The chart takes the container
// ports, the Service targetPorts (by name) and the network policy ports
// from config.server, so a non-default port keeps the probes, the
// ServiceMonitor and the policy right.
func TestServerPorts(t *testing.T) {
	docs := mustRender(t, mainChart, "-f", minimalVal, "--set", "config.server.httpPort=8081,config.server.metricsPort=9191")
	want := map[string]map[string]float64{
		"plumbline-webhook":    {"http": 8081, "metrics": 9191},
		"plumbline-api":        {"http": 8081, "job-api": 8444, "metrics": 9191},
		"plumbline-controller": {"metrics": 9191},
	}
	for comp, ports := range want {
		c := container(t, find(t, docs, "Deployment", comp))
		got := map[string]float64{}
		for _, p := range get(c, "ports").([]any) {
			got[get(p, "name").(string)] = get(p, "containerPort").(float64)
		}
		diff(t, comp+" container ports", got, ports)
		for _, probe := range []string{"livenessProbe", "readinessProbe"} {
			if port := get(c, probe, "httpGet", "port"); port != "http" && port != "metrics" {
				t.Errorf("%s %s port %v, want a named port", comp, probe, port)
			}
		}
		svc := map[string]any{}
		for _, p := range get(find(t, docs, "Service", comp), "spec", "ports").([]any) {
			svc[get(p, "name").(string)] = fmt.Sprint(get(p, "port"), "->", get(p, "targetPort"))
		}
		for name := range ports {
			fixed := map[string]string{"http": "8080", "job-api": "8444", "metrics": "9090"}[name]
			if comp == "plumbline-controller" && name != "metrics" {
				continue
			}
			if svc[name] != fixed+"->"+name {
				t.Errorf("%s Service port %s = %v, want %s->%s (Spec 10.1.4)", comp, name, svc[name], fixed, name)
			}
		}
		pol := fmt.Sprint(find(t, docs, "CiliumNetworkPolicy", comp))
		for name, port := range ports {
			if !strings.Contains(pol, fmt.Sprintf("port:%d ", int(port))) {
				t.Errorf("%s policy has no ingress on %s port %d: %s", comp, name, int(port), pol)
			}
		}
		if strings.Contains(pol, "port:8080 ") || strings.Contains(pol, "port:9090 ") {
			t.Errorf("%s policy still allows a default port: %s", comp, pol)
		}
	}
	// The job Pods reach the job API on 8444: the policy of the chart
	// plumbline-job-namespace (Spec 10.9.6) names that port, so another
	// config.server.jobApiPort fails the render.
	if _, err := render(t, mainChart, "-f", minimalVal, "--set", "config.server.jobApiPort=9444"); err == nil || !strings.Contains(err.Error(), "jobApiPort") {
		t.Errorf("jobApiPort 9444: error %v, want one that names jobApiPort", err)
	}
	mustRender(t, mainChart, "-f", minimalVal, "--set", "config.server.jobApiPort=8444")
}

// TestChartRefusalsServerEnv: the chart reads the ports and the HTTPS
// switches from config.server (Spec 9.2, Spec 10.1.4), so <component>.env
// must not set them: the env value would win in the process (Spec 9.1) and
// the probes, ports and policies of the chart would not follow.
func TestChartRefusalsServerEnv(t *testing.T) {
	for _, name := range []string{"PLUMBLINE_SERVER_PORT", "PLUMBLINE_SERVER_HTTPS_PORT", "PLUMBLINE_SERVER_METRICS_PORT",
		"PLUMBLINE_SERVER_JOB_API_PORT", "PLUMBLINE_HTTP_SERVER_DISABLED"} {
		for _, comp := range []string{"webhook", "api", "controller"} {
			set := comp + ".env." + name + "=1"
			if _, err := render(t, mainChart, "-f", minimalVal, "--set-string", set); err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("render with %s: error %v, want one that names %s", set, err, name)
			}
		}
	}
	// PLUMBLINE_SERVER_HTTPS_CONFIG_PATH is an HTTPS configuration like
	// config.server.httpsConfigFile: the https port is added.
	docs := mustRender(t, mainChart, "-f", minimalVal, "--set-string", "api.env.PLUMBLINE_SERVER_HTTPS_CONFIG_PATH=/etc/plumbline/tls/https/config.json")
	if ports := fmt.Sprint(get(container(t, find(t, docs, "Deployment", "plumbline-api")), "ports")); !strings.Contains(ports, "name:https") {
		t.Errorf("api ports %s, want the port https", ports)
	}
}

// TestNoDuplicateKeys: Spec 10.5.2 (the PrometheusRule labels
// app.kubernetes.io/part-of: kube-prometheus-stack and release of the
// h3xinfra values replace the common labels) and Spec 12.7.1: each rendered
// document of each values file decodes with a strict YAML decoder, so no
// mapping has a key twice (render uses yaml.UnmarshalStrict).
func TestNoDuplicateKeys(t *testing.T) {
	for _, f := range []string{minimalVal, "plumbline/ci/h3xinfra-controller-values.yaml", "plumbline/ci/h3xinfra-apps-values.yaml",
		"plumbline/ci/inline-config-values.yaml"} {
		args := []string{"-f", f}
		if f == "plumbline/ci/inline-config-values.yaml" {
			args = []string{"-f", minimalVal, "-f", f}
		}
		docs := mustRender(t, mainChart, args...)
		for _, name := range []string{"plumbline", "plumbline-ee-metric-names"} {
			if !has(docs, "PrometheusRule", name) {
				continue
			}
			labels := get(find(t, docs, "PrometheusRule", name), "metadata", "labels").(map[string]any)
			if f == "plumbline/ci/h3xinfra-controller-values.yaml" && labels["app.kubernetes.io/part-of"] != "kube-prometheus-stack" {
				t.Errorf("%s: PrometheusRule %s part-of %v, want kube-prometheus-stack (Spec 10.5.2)", f, name, labels["app.kubernetes.io/part-of"])
			}
			if labels["app.kubernetes.io/instance"] == nil || labels["helm.sh/chart"] == nil {
				t.Errorf("%s: PrometheusRule %s lost the common labels: %v", f, name, labels)
			}
		}
	}
}

// TestServiceAccounts: Spec 11.4.2 (ST-08): each Plumbline role has a
// ServiceAccount of its own. Only plumbline-controller has rights and a
// mounted token; plumbline-api, plumbline-webhook, depot-kv and depot-http
// have none, so a binding of the namespace default ServiceAccount reaches no
// Plumbline Pod.
func TestServiceAccounts(t *testing.T) {
	want := map[string]string{
		"plumbline-controller": "plumbline-controller", "plumbline-api": "plumbline-api",
		"plumbline-webhook": "plumbline-webhook", "depot-kv": "depot-kv", "depot-http": "depot-http",
	}
	renders := map[string][]object{
		"defaults":            mustRender(t, mainChart, "-f", minimalVal),
		"h3xinfra controller": mustRender(t, mainChart, "-f", "plumbline/ci/h3xinfra-controller-values.yaml"),
		"h3xinfra apps":       mustRender(t, mainChart, "-f", "plumbline/ci/h3xinfra-apps-values.yaml"),
	}
	seen := map[string]bool{}
	for name, docs := range renders {
		accounts := map[string]object{}
		for _, d := range docs {
			if d["kind"] == "ServiceAccount" {
				accounts[get(d, "metadata", "name").(string)] = d
			}
			if k := d["kind"]; k == "RoleBinding" || k == "ClusterRoleBinding" {
				t.Errorf("%s: the chart renders the %s %v; Spec 11.4.2 gives the roles of plumbline no rights", name, k, get(d, "metadata", "name"))
			}
		}
		for _, d := range workloads(docs) {
			wn := get(d, "metadata", "name").(string)
			seen[wn] = true
			sa, _ := get(d, "spec", "template", "spec", "serviceAccountName").(string)
			if sa != want[wn] {
				t.Errorf("%s: %s runs as ServiceAccount %q, want %q (Spec 11.4.2)", name, wn, sa, want[wn])
				continue
			}
			acc, ok := accounts[sa]
			if !ok {
				t.Errorf("%s: the release does not render the ServiceAccount %s of %s", name, sa, wn)
				continue
			}
			controller := wn == "plumbline-controller"
			if got := get(d, "spec", "template", "spec", "automountServiceAccountToken"); got != controller {
				t.Errorf("%s: %s Pod automountServiceAccountToken = %v, want %v (Spec 11.4.2)", name, wn, got, controller)
			}
			if got := get(acc, "automountServiceAccountToken"); got != controller {
				t.Errorf("%s: ServiceAccount %s automountServiceAccountToken = %v, want %v (Spec 11.4.2)", name, sa, got, controller)
			}
			delete(accounts, sa)
		}
		for sa := range accounts {
			t.Errorf("%s: the ServiceAccount %s has no workload in the release", name, sa)
		}
	}
	for wn := range want {
		if !seen[wn] {
			t.Errorf("no render has the workload %s", wn)
		}
	}
}

// TestInlineConfigYAML11: Spec 9.1 layer 2, Spec 9.8 File format. Helm reads
// the values file as YAML 1.1 before the schema and the template see it, so
// a bare no of the inline config value is already the boolean false, and the
// ConfigMap holds false. The strict YAML 1.2 rule of Spec 9.8 (yes, no, on,
// y and n are not booleans) applies to a file that the binary reads as is:
// config.existingConfigMap or a file given to plumbline config check. The
// comment at config in values.yaml says so.
func TestInlineConfigYAML11(t *testing.T) {
	extra := t.TempDir() + "/yaml11.yaml"
	if err := os.WriteFile(extra, []byte("config:\n  sync: {onStartup: no}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	docs := mustRender(t, mainChart, "-f", "plumbline/ci/inline-config-values.yaml", "-f", extra)
	var file map[string]any
	if err := yaml.Unmarshal([]byte(get(find(t, docs, "ConfigMap", "plumbline-config"), "data", "config.yaml").(string)), &file); err != nil {
		t.Fatal(err)
	}
	if got := get(file, "sync", "onStartup"); got != false {
		t.Errorf("inline sync.onStartup: no renders as %#v, want false (Helm reads values as YAML 1.1)", got)
	}
	raw, err := os.ReadFile(mainChart + "/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "YAML 1.1") || !strings.Contains(string(raw), "(config.existingConfigMap) gets the strict YAML 1.2") {
		t.Error("values.yaml does not document the YAML 1.1 reading of the inline config value")
	}
}

// labelRecorder records the label names of the metrics of internal/metrics.
type labelRecorder struct{ labels map[string][]string }

var variableLabels = regexp.MustCompile(`fqName: "([^"]+)".*variableLabels: \{([^}]*)\}`)

func (r *labelRecorder) Register(c prometheus.Collector) error {
	ch := make(chan *prometheus.Desc, 64)
	go func() { c.Describe(ch); close(ch) }()
	for d := range ch {
		if m := variableLabels.FindStringSubmatch(d.String()); m != nil && m[2] != "" {
			r.labels[m[1]] = strings.Split(m[2], ",")
		}
	}
	return nil
}

func (r *labelRecorder) MustRegister(cs ...prometheus.Collector) {
	for _, c := range cs {
		_ = r.Register(c)
	}
}

func (r *labelRecorder) Unregister(prometheus.Collector) bool { return true }

// TestServiceMonitorTargetLabelCollision: Spec 10.4.2 (the metric label
// endpoint of plumbline_tls_certificate_expiry_timestamp_seconds and
// plumbline_github_requests_total), Spec 10.5.2 (PlumblineTlsCertificateExpiring
// groups by endpoint and names it in its summary) and Spec 10.4.9 (the same
// collision for pod). The Prometheus Operator puts the target labels job,
// instance, namespace, service, pod, container and endpoint on each target;
// with honorLabels: false a metric label of the same name becomes
// exported_<name>. The ServiceMonitor gives each metric label endpoint its
// value back and drops exported_endpoint; series without the label keep the
// target value. No metric has a label pod (job_pod instead, Spec 10.4.9) or
// another target label.
func TestServiceMonitorTargetLabelCollision(t *testing.T) {
	r := &labelRecorder{labels: map[string][]string{}}
	if _, err := metrics.NewCommon(r, metrics.Info{Role: "controller"}); err != nil {
		t.Fatal(err)
	}
	if _, err := metrics.NewWebhook(r, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := metrics.NewAPI(r, metrics.APISets{}); err != nil {
		t.Fatal(err)
	}
	if _, err := metrics.NewController(r); err != nil {
		t.Fatal(err)
	}
	if _, err := metrics.NewDepotHTTP(r); err != nil {
		t.Fatal(err)
	}
	if len(r.labels) < 50 || !slices.Contains(r.labels["plumbline_tls_certificate_expiry_timestamp_seconds"], "endpoint") {
		t.Fatalf("recorded labels of %d metrics: %v", len(r.labels), r.labels["plumbline_tls_certificate_expiry_timestamp_seconds"])
	}
	collide := map[string]bool{}
	for name, labels := range r.labels {
		for _, l := range labels {
			switch l {
			case "endpoint":
				collide[l] = true
			case "job", "instance", "namespace", "service", "pod", "container":
				t.Errorf("metric %s has the label %s, which the Prometheus Operator sets on the target (Spec 10.4.9)", name, l)
			}
		}
	}
	docs := mustRender(t, mainChart, "-f", minimalVal, "--set", "serviceMonitors.enabled=true")
	eps := get(find(t, docs, "ServiceMonitor", "plumbline"), "spec", "endpoints").([]any)
	if len(eps) != 1 {
		t.Fatalf("ServiceMonitor endpoints %v, want one", eps)
	}
	if hl := get(eps[0], "honorLabels"); hl != nil && hl != false {
		t.Errorf("honorLabels %v: a job could then set the target labels", hl)
	}
	var want []any
	for l := range collide {
		want = append(want,
			map[string]any{"sourceLabels": []any{"exported_" + l}, "regex": "(.+)", "targetLabel": l, "replacement": "$1", "action": "replace"},
			map[string]any{"regex": "exported_" + l, "action": "labeldrop"})
	}
	if got := get(eps[0], "metricRelabelings"); !reflect.DeepEqual(got, want) {
		t.Errorf("ServiceMonitor metricRelabelings\n got %v\nwant %v", got, want)
	}
}

// TestChartRefusalsDerivedEnv: the chart derives the log-store volume and
// the replica rule (Spec 3.5, Spec 9.2 logStore.sharedVolume, Spec 10.9.4
// api.logStoreClaim), the depot-http replicas (ADR-027) and the Pod grace
// (Spec 9.2 server.shutdownGrace) from config. An environment value wins
// over the YAML file in the process (Spec 9.1), so <component>.env must not
// set these names: the chart checks and mounts would not follow.
func TestChartRefusalsDerivedEnv(t *testing.T) {
	for _, c := range []struct{ name, value, key string }{
		{"PLUMBLINE_LOG_STORE", "filesystem", "config.logStore"},
		{"PLUMBLINE_LOG_HISTORY_DIR", "/data/logs", "config.logStore"},
		{"PLUMBLINE_LOG_STORE_SHARED_VOLUME", "true", "config.logStore"},
		{"PLUMBLINE_DEPOT_HTTP_REPLICAS", "3", "depotHttp.replicas"},
		{"PLUMBLINE_SERVER_SHUTDOWN_GRACE", "60s", "config.server.shutdownGrace"},
	} {
		for _, comp := range []string{"webhook", "api", "controller"} {
			set := comp + ".env." + c.name + "=" + c.value
			_, err := render(t, mainChart, "-f", minimalVal, "--set-string", set)
			if err == nil || !strings.Contains(err.Error(), c.name) || !strings.Contains(err.Error(), c.key) {
				t.Errorf("render with %s: error %v, want one that names %s and %s", set, err, c.name, c.key)
			}
		}
	}
}

// TestTerminationGrace: Spec 9.2 server.shutdownGrace ("Time to finish open
// HTTP requests after SIGTERM") and Spec 10.1: the kubelet must not kill a
// role before the drain ends. The Pods of webhook, api and controller get
// terminationGracePeriodSeconds = ceil(shutdownGrace) + 10 s for Close and
// the lease release, at least 30 (the Kubernetes default). With
// config.existingConfigMap the chart cannot read the key, so
// <component>.terminationGracePeriodSeconds sets the value.
func TestTerminationGrace(t *testing.T) {
	grace := func(t *testing.T, docs []object, name string) any {
		t.Helper()
		return get(find(t, docs, "Deployment", name), "spec", "template", "spec", "terminationGracePeriodSeconds")
	}
	for _, c := range []struct {
		value string // config.server.shutdownGrace; "" keeps the default 20s
		want  float64
	}{
		{"", 30}, {"0s", 30}, {"500ms", 30}, {"25s", 35}, {"60s", 70}, {"1m30s", 100}, {"20.5s", 31}, {"1h", 3610},
	} {
		args := []string{"-f", minimalVal}
		if c.value != "" {
			args = append(args, "--set-string", "config.server.shutdownGrace="+c.value)
		}
		docs := mustRender(t, mainChart, args...)
		for _, name := range []string{"plumbline-webhook", "plumbline-api", "plumbline-controller"} {
			if got := grace(t, docs, name); got != c.want {
				t.Errorf("shutdownGrace %q: %s terminationGracePeriodSeconds %v, want %v", c.value, name, got, c.want)
			}
		}
	}
	if _, err := render(t, mainChart, "-f", minimalVal, "--set-string", "config.server.shutdownGrace=ten seconds"); err == nil ||
		!strings.Contains(err.Error(), "shutdownGrace") {
		t.Errorf("render with a bad duration: %v, want an error that names shutdownGrace", err)
	}
	docs := mustRender(t, mainChart, "-f", minimalVal, "--set", "api.terminationGracePeriodSeconds=120")
	if got := grace(t, docs, "plumbline-api"); got != float64(120) {
		t.Errorf("api.terminationGracePeriodSeconds 120: got %v", got)
	}
	if got := grace(t, docs, "plumbline-webhook"); got != float64(30) {
		t.Errorf("webhook without its own value: got %v, want 30", got)
	}
}

// TestLogStoreClaimExistingConfigMap: Spec 3.5 and Spec 10.9.4
// api.logStoreClaim ("The chart mounts it at logStore.filesystem.dir").
// With config.existingConfigMap the chart cannot read logStore, so it mounts
// a given api.logStoreClaim at the default directory
// /var/lib/plumbline/logs; the api role checks at start that the directory
// is writable. Without a claim nothing is mounted.
func TestLogStoreClaimExistingConfigMap(t *testing.T) {
	base := []string{"-f", minimalVal, "--set", "config.existingConfigMap=my-config,config.checksum=" + strings.Repeat("a", 64)}
	api := find(t, mustRender(t, mainChart, append(base, "--set", "api.logStoreClaim=logs")...), "Deployment", "plumbline-api")
	if claim := get(volumes(api)["log-store"], "persistentVolumeClaim", "claimName"); claim != "logs" {
		t.Errorf("log-store claim %v, want logs", claim)
	}
	found := false
	for _, m := range get(container(t, api), "volumeMounts").([]any) {
		found = found || (get(m, "name") == "log-store" && get(m, "mountPath") == "/var/lib/plumbline/logs")
	}
	if !found {
		t.Error("no log-store mount at /var/lib/plumbline/logs")
	}
	if api := find(t, mustRender(t, mainChart, base...), "Deployment", "plumbline-api"); volumes(api)["log-store"] != nil {
		t.Error("a log-store volume without api.logStoreClaim")
	}
}
