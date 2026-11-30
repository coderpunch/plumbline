package charts

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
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
}
