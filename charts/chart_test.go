package charts

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/yaml"

	"github.com/coderpunch/plumbline/internal/metrics"
)

// The tests of this file run helm template on the two charts. They skip
// without helm on PATH, except in CI (the variable CI is set), where they
// fail, as the database tests do (Spec 13.1).

const (
	mainChart  = "plumbline"
	jobsChart  = "plumbline-job-namespace"
	specDir    = "../docs/specification/"
	digestTag  = "0.1.0@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	minimalVal = "plumbline/ci/minimal-values.yaml"
)

type object = map[string]any

func helmBinary(t *testing.T) string {
	t.Helper()
	h, err := exec.LookPath("helm")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("helm is not on PATH; the chart tests must run in CI")
		}
		t.Skip("helm not on PATH; skipping the chart tests")
	}
	return h
}

// render runs helm template and returns the error output on a failure.
func render(t *testing.T, chart string, args ...string) ([]object, error) {
	t.Helper()
	cmd := exec.Command(helmBinary(t), append([]string{"template", "plumbline", chart, "--namespace", "plumbline"}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%v: %s", err, stderr.String())
	}
	var docs []object
	for _, part := range regexp.MustCompile(`(?m)^---\s*$`).Split(stdout.String(), -1) {
		var o object
		// Strict: YAML 1.2 forbids a duplicate mapping key, and strict
		// consumers (kubeconform -strict, kustomize) refuse one.
		if err := yaml.UnmarshalStrict([]byte(part), &o); err != nil {
			t.Fatalf("render of %s is not YAML: %v\n%s", chart, err, part)
		}
		if o != nil {
			docs = append(docs, o)
		}
	}
	return docs, nil
}

func mustRender(t *testing.T, chart string, args ...string) []object {
	t.Helper()
	docs, err := render(t, chart, args...)
	if err != nil {
		t.Fatalf("helm template %s %v: %v", chart, args, err)
	}
	return docs
}

func find(t *testing.T, docs []object, kind, name string) object {
	t.Helper()
	for _, d := range docs {
		if d["kind"] == kind && get(d, "metadata", "name") == name {
			return d
		}
	}
	t.Fatalf("no %s %s in the render", kind, name)
	return nil
}

func has(docs []object, kind, name string) bool {
	for _, d := range docs {
		if d["kind"] == kind && (name == "" || get(d, "metadata", "name") == name) {
			return true
		}
	}
	return false
}

func get(v any, path ...string) any {
	for _, p := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[p]
	}
	return v
}

// specYAML returns the YAML code blocks of a specification file that contain
// all needles.
func specYAML(t *testing.T, file string, needles ...string) string {
	t.Helper()
	raw, err := os.ReadFile(specDir + file)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, m := range regexp.MustCompile("(?s)```yaml\n(.*?)```").FindAllStringSubmatch(string(raw), -1) {
		ok := true
		for _, n := range needles {
			ok = ok && strings.Contains(m[1], n)
		}
		if ok {
			found = append(found, m[1])
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s: %d YAML blocks with %q, want 1", file, len(found), needles)
	}
	return found[0]
}

func specDocs(t *testing.T, block string) []object {
	t.Helper()
	var docs []object
	for _, part := range regexp.MustCompile(`(?m)^---\s*$`).Split(block, -1) {
		var o object
		if err := yaml.Unmarshal([]byte(part), &o); err != nil {
			t.Fatalf("spec block is not YAML: %v", err)
		}
		docs = append(docs, o)
	}
	return docs
}

// withoutLabels drops metadata.labels, the only field that the chart adds
// to the objects that the specification gives verbatim.
func withoutLabels(o object) object {
	c := deepCopy(o)
	if md, ok := c["metadata"].(map[string]any); ok {
		delete(md, "labels")
	}
	return c
}

func deepCopy(o object) object {
	b, _ := json.Marshal(o)
	var c object
	_ = json.Unmarshal(b, &c)
	return c
}

func diff(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		g, _ := yaml.Marshal(got)
		w, _ := yaml.Marshal(want)
		t.Errorf("%s differs from the specification\n--- render\n%s\n--- specification\n%s", what, g, w)
	}
}

func promRuleArgs() []string {
	return []string{"-f", minimalVal, "--set", "prometheusRules.enabled=true"}
}

// TestPrometheusRuleGroupsVerbatim checks Spec 10.5.2, Spec 10.4.8,
// Spec 10.4.9 and Spec 6.10: the PrometheusRule plumbline has the three
// groups plumbline.rules, plumbline-depot and plumbline-job-resources, each
// equal to the YAML of the specification, and plumbline-ee-metric-names has
// the group of Spec 10.4.8.
func TestPrometheusRuleGroupsVerbatim(t *testing.T) {
	docs := mustRender(t, mainChart, promRuleArgs()...)
	rule := find(t, docs, "PrometheusRule", "plumbline")
	groups := get(rule, "spec", "groups").([]any)
	var names []string
	for _, g := range groups {
		names = append(names, g.(map[string]any)["name"].(string))
	}
	if want := []string{"plumbline.rules", "plumbline-depot", "plumbline-job-resources"}; !slices.Equal(names, want) {
		t.Fatalf("groups %v, want %v (Spec 10.5.2)", names, want)
	}
	alerts := specDocs(t, specYAML(t, "10-operations.md", "name: plumbline.rules"))[0]
	diff(t, "group plumbline.rules", groups[0], get(alerts, "spec", "groups").([]any)[0])
	depot := specDocs(t, specYAML(t, "06-depot.md", "name: plumbline-depot"))[0]
	diff(t, "group plumbline-depot", groups[1], depot["groups"].([]any)[0])
	jobs := specDocs(t, specYAML(t, "10-operations.md", "name: plumbline-job-resources"))[0]
	diff(t, "group plumbline-job-resources", groups[2], jobs["groups"].([]any)[0])

	ee := find(t, docs, "PrometheusRule", "plumbline-ee-metric-names")
	eeSpec := specDocs(t, specYAML(t, "10-operations.md", "plumbline-ee-metric-names.rules"))[0]
	diff(t, "PrometheusRule plumbline-ee-metric-names", get(ee, "spec"), get(eeSpec, "spec"))
}

// TestPrometheusRuleHasEveryAlert checks Spec 10.5.1: the group
// plumbline.rules has exactly the alerts of the alert list, each with the
// severity of the list and an annotation that names its runbook.
func TestPrometheusRuleHasEveryAlert(t *testing.T) {
	raw, err := os.ReadFile(specDir + "10-operations.md")
	if err != nil {
		t.Fatal(err)
	}
	sec := string(raw)
	sec = sec[strings.Index(sec, "### 10.5.1 Alert list"):strings.Index(sec, "### 10.5.2 PrometheusRule")]
	want := map[string]string{}
	for _, m := range regexp.MustCompile("(?m)^\\| `(Plumbline[A-Za-z]+)` \\|[^|]*\\| (critical|warning) \\| Section (10\\.10\\.[0-9]+) \\|$").FindAllStringSubmatch(sec, -1) {
		want[m[1]] = m[2] + " " + m[3]
	}
	if len(want) < 26 {
		t.Fatalf("parsed %d alerts of Spec 10.5.1, want 26 or more", len(want))
	}
	docs := mustRender(t, mainChart, promRuleArgs()...)
	rule := find(t, docs, "PrometheusRule", "plumbline")
	got := map[string]string{}
	for _, r := range get(rule, "spec", "groups").([]any)[0].(map[string]any)["rules"].([]any) {
		r := r.(map[string]any)
		name, _ := r["alert"].(string)
		sev, _ := get(r, "labels", "severity").(string)
		desc, _ := get(r, "annotations", "description").(string)
		rb := regexp.MustCompile(`Section (10\.10\.[0-9]+)\.'?$`).FindStringSubmatch(strings.TrimSpace(desc))
		if rb == nil {
			t.Errorf("alert %s: the description names no runbook of Section 10.10", name)
			continue
		}
		got[name] = sev + " " + rb[1]
	}
	for name, w := range want {
		if got[name] != w {
			t.Errorf("alert %s: got %q, want %q (severity and runbook of Spec 10.5.1)", name, got[name], w)
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("alert %s is not in the list of Spec 10.5.1", name)
		}
	}
}

// recorder is a prometheus.Registerer that records the metric names of the
// collectors that the role constructors of internal/metrics register.
type recorder struct{ names map[string]bool }

var fqName = regexp.MustCompile(`fqName: "([^"]+)"`)

func (r *recorder) Register(c prometheus.Collector) error {
	ch := make(chan *prometheus.Desc, 64)
	go func() { c.Describe(ch); close(ch) }()
	for d := range ch {
		if m := fqName.FindStringSubmatch(d.String()); m != nil {
			r.names[m[1]] = true
		}
	}
	return nil
}

func (r *recorder) MustRegister(cs ...prometheus.Collector) {
	for _, c := range cs {
		_ = r.Register(c)
	}
}

func (r *recorder) Unregister(prometheus.Collector) bool { return true }

// catalogue returns the names of all metrics of the four roles of
// internal/metrics (Spec 10.4).
func catalogue(t *testing.T) map[string]bool {
	t.Helper()
	r := &recorder{names: map[string]bool{}}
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
	if len(r.names) < 100 {
		t.Fatalf("recorded %d metric names, want the catalogue of Spec 10.4", len(r.names))
	}
	return r.names
}

var (
	plumblineMetric = regexp.MustCompile(`\bplumbline_[a-z0-9_]+`)
	recordedRule    = regexp.MustCompile(`\bplumbline:[a-z0-9_:]+`)
)

// checkExprs checks that each plumbline_* name of the expressions is a
// metric of internal/metrics (a histogram or a summary also by its _bucket,
// _sum and _count series), and that each plumbline:* name is a recording
// rule of the chart.
func checkExprs(t *testing.T, where string, exprs []string, names, records map[string]bool) {
	t.Helper()
	for _, e := range exprs {
		for _, m := range plumblineMetric.FindAllString(e, -1) {
			base := m
			for _, suf := range []string{"_bucket", "_sum", "_count"} {
				if b, ok := strings.CutSuffix(m, suf); ok && names[b] {
					base = b
				}
			}
			if !names[base] {
				t.Errorf("%s: metric %s is not in internal/metrics (Spec 10.4)\n%s", where, m, e)
			}
		}
		for _, m := range recordedRule.FindAllString(e, -1) {
			if !records[m] {
				t.Errorf("%s: %s is not a recording rule of the chart", where, m)
			}
		}
	}
}

// TestRuleMetricsExist checks that each metric that the PrometheusRules and
// the Grafana dashboard name exists in internal/metrics (Spec 10.4, Spec
// 10.5, Spec 10.9.5: "It uses only the metrics of Section 10.4 and the
// recording rules of this specification").
func TestRuleMetricsExist(t *testing.T) {
	names := catalogue(t)
	docs := mustRender(t, mainChart, append(promRuleArgs(), "--set", "grafanaDashboard.enabled=true")...)
	records := map[string]bool{}
	var ruleExprs []string
	for _, n := range []string{"plumbline", "plumbline-ee-metric-names"} {
		for _, g := range get(find(t, docs, "PrometheusRule", n), "spec", "groups").([]any) {
			for _, r := range g.(map[string]any)["rules"].([]any) {
				r := r.(map[string]any)
				if rec, ok := r["record"].(string); ok {
					records[rec] = true
				}
				ruleExprs = append(ruleExprs, fmt.Sprint(r["expr"]))
			}
		}
	}
	checkExprs(t, "PrometheusRule", ruleExprs, names, records)

	cm := find(t, docs, "ConfigMap", "plumbline-dashboard")
	if get(cm, "metadata", "labels", "grafana_dashboard") != "1" || get(cm, "metadata", "annotations", "grafana_folder") != "Plumbline" {
		t.Errorf("dashboard ConfigMap: label grafana_dashboard %v, annotation grafana_folder %v (Spec 10.9.5)",
			get(cm, "metadata", "labels", "grafana_dashboard"), get(cm, "metadata", "annotations", "grafana_folder"))
	}
	var dash struct {
		Templating struct {
			List []struct{ Name string } `json:"list"`
		} `json:"templating"`
		Panels []struct {
			Type    string `json:"type"`
			Title   string `json:"title"`
			Targets []struct {
				Expr string `json:"expr"`
			} `json:"targets"`
		} `json:"panels"`
	}
	if err := json.Unmarshal([]byte(get(cm, "data", "plumbline.json").(string)), &dash); err != nil {
		t.Fatalf("plumbline.json: %v", err)
	}
	if len(dash.Templating.List) != 1 || dash.Templating.List[0].Name != "pool" {
		t.Errorf("dashboard variables %+v, want one variable pool (Spec 10.9.5)", dash.Templating.List)
	}
	var dashExprs []string
	rows := map[string]bool{}
	for _, p := range dash.Panels {
		if p.Type == "row" {
			rows[p.Title] = true
		}
		for _, tg := range p.Targets {
			dashExprs = append(dashExprs, tg.Expr)
		}
	}
	checkExprs(t, "dashboard", dashExprs, names, records)
	for _, r := range []string{"Control plane", "Queue", "Dispatch", "Jobs", "Intake", "GitHub", "Depot", "Events and database"} {
		if !rows[r] {
			t.Errorf("dashboard has no row %q (Spec 10.9.5)", r)
		}
	}
	// Each metric or rule of the panel table of Spec 10.9.5 is on the dashboard.
	raw, _ := os.ReadFile(specDir + "10-operations.md")
	sec := string(raw)
	sec = sec[strings.Index(sec, "### 10.9.5"):strings.Index(sec, "### 10.9.6")]
	all := strings.Join(dashExprs, "\n")
	for _, m := range regexp.MustCompile("`(plumbline[_:][a-z0-9_:]+)`").FindAllStringSubmatch(sec, -1) {
		if !strings.Contains(all, m[1]) {
			t.Errorf("dashboard does not use %s of the panel table of Spec 10.9.5", m[1])
		}
	}
}

// TestDefaultRender checks the chart defaults with the two required values
// (Spec 10.9.4) and the depot off as in M1: the three Plumbline roles, no depot, no
// monitoring objects, no PodDisruptionBudget (FR-OPS-022), the checksum of the
// rendered file (Spec 12.2.6) and the Pod rules of Spec 9.3 and Spec 11.4.3.
func TestDefaultRender(t *testing.T) {
	docs := mustRender(t, mainChart, "-f", minimalVal)
	for _, n := range []string{"plumbline-controller", "plumbline-api", "plumbline-webhook"} {
		find(t, docs, "Deployment", n)
		find(t, docs, "Service", n)
	}
	for _, kind := range []string{"StatefulSet", "PodDisruptionBudget", "ServiceMonitor", "PrometheusRule", "HTTPRoute"} {
		if has(docs, kind, "") {
			t.Errorf("the defaults render a %s", kind)
		}
	}
	if has(docs, "Deployment", "depot-kv") {
		t.Error("the minimal values render depot-kv; they turn the depot off as in M1")
	}
	cm := find(t, docs, "ConfigMap", "plumbline-config")
	file := get(cm, "data", "config.yaml").(string)
	sum := sha256.Sum256([]byte(file))
	ctl := find(t, docs, "Deployment", "plumbline-controller")
	if got := get(ctl, "spec", "template", "metadata", "annotations", "checksum/config"); got != hex.EncodeToString(sum[:]) {
		t.Errorf("checksum/config %v, want the SHA-256 of config.yaml %x", got, sum)
	}
	if get(ctl, "spec", "strategy") != nil {
		t.Errorf("controller strategy %v, want the Kubernetes default (no field, Spec 10.9.2)", get(ctl, "spec", "strategy"))
	}
	for _, d := range docs {
		if d["kind"] != "Deployment" {
			continue
		}
		name := get(d, "metadata", "name")
		pod := get(d, "spec", "template", "spec").(map[string]any)
		if pod["enableServiceLinks"] != false {
			t.Errorf("%s: enableServiceLinks %v, want false (Spec 9.3)", name, pod["enableServiceLinks"])
		}
		token := pod["automountServiceAccountToken"]
		if (name == "plumbline-controller") != (token == true) {
			t.Errorf("%s: automountServiceAccountToken %v; only the controller mounts a token (Spec 11.4.2)", name, token)
		}
		for _, c := range pod["containers"].([]any) {
			sc := get(c, "securityContext").(map[string]any)
			if sc["readOnlyRootFilesystem"] != true || sc["allowPrivilegeEscalation"] != false {
				t.Errorf("%s: container security context %v (Spec 11.4.3)", name, sc)
			}
		}
	}
}

// TestH3xinfraValues renders the values examples of Spec 12.2.8 and
// Spec 12.4.2 and checks the rules of Spec 10.9.4 and Spec 12.4.
func TestH3xinfraValues(t *testing.T) {
	ctl := mustRender(t, mainChart, "-f", "plumbline/ci/h3xinfra-controller-values.yaml", "--namespace", "plumbline-system")
	if has(ctl, "ConfigMap", "plumbline-config") {
		t.Error("config.existingConfigMap renders a ConfigMap (Spec 12.2.6)")
	}
	dep := find(t, ctl, "Deployment", "plumbline-controller")
	if s := get(dep, "spec", "strategy", "rollingUpdate"); !reflect.DeepEqual(s, map[string]any{"maxSurge": float64(0), "maxUnavailable": float64(1)}) {
		t.Errorf("controller rollingUpdate %v, want maxSurge 0 and maxUnavailable 1 (Spec 12.2.8)", s)
	}
	for _, n := range []string{"plumbline", "plumbline-ee-metric-names"} {
		r := find(t, ctl, "PrometheusRule", n)
		if get(r, "metadata", "namespace") != "monitoring" || get(r, "metadata", "labels", "release") != "h3xinfra-monitoring-main" {
			t.Errorf("PrometheusRule %s: namespace or labels of Spec 12.7.1 missing", n)
		}
	}
	sm := find(t, ctl, "ServiceMonitor", "plumbline")
	if ns := get(sm, "spec", "namespaceSelector", "matchNames"); !reflect.DeepEqual(ns, []any{"plumbline-system", "plumbline"}) {
		t.Errorf("ServiceMonitor namespaces %v (Spec 12.7.1)", ns)
	}
	if get(sm, "spec", "jobLabel") != nil {
		t.Error("ServiceMonitor sets jobLabel; PlumblineDepotHttpDown needs job=<Service name> (Spec 10.5.2)")
	}

	apps := mustRender(t, mainChart, "-f", "plumbline/ci/h3xinfra-apps-values.yaml")
	headless := find(t, apps, "Service", "depot-http-headless")
	if get(headless, "spec", "clusterIP") != "None" || get(headless, "spec", "publishNotReadyAddresses") != true {
		t.Errorf("depot-http-headless: clusterIP %v, publishNotReadyAddresses %v (ADR-027)",
			get(headless, "spec", "clusterIP"), get(headless, "spec", "publishNotReadyAddresses"))
	}
	for _, p := range get(headless, "spec", "ports").([]any) {
		if get(p, "name") == "metrics" {
			t.Error("depot-http-headless has a port metrics (Spec 10.5.2)")
		}
	}
	sts := find(t, apps, "StatefulSet", "depot-http")
	if get(sts, "spec", "serviceName") != "depot-http-headless" {
		t.Errorf("StatefulSet serviceName %v", get(sts, "spec", "serviceName"))
	}
	if strings.Contains(fmt.Sprint(sts), "mc-key") {
		t.Error("depot-http mounts the Mend key with an empty mergeConfidenceKey (OD-4)")
	}
	api := find(t, apps, "Deployment", "plumbline-api")
	vols := map[string]any{}
	for _, v := range get(api, "spec", "template", "spec", "volumes").([]any) {
		vols[get(v, "name").(string)] = v
	}
	if items := get(vols["api-secrets-api"], "secret", "items"); !reflect.DeepEqual(items, []any{map[string]any{"key": "server-secret", "path": "server-secret"}}) {
		t.Errorf("api-secrets-api items %v (Spec 10.9.4)", items)
	}
	if items := get(vols["api-secrets-ui"], "secret", "items"); len(items.([]any)) != 2 {
		t.Errorf("api-secrets-ui items %v (Spec 10.9.4)", items)
	}
	// Each Plumbline Pod mounts only the Secrets of its own secretMounts, and
	// no mount uses subPath (Spec 10.9.4, ADR-013).
	for _, d := range append(apps, ctl...) {
		if !strings.Contains(fmt.Sprint(d["kind"]), "Deployment") && d["kind"] != "StatefulSet" {
			continue
		}
		if strings.Contains(fmt.Sprintf("%v", d), "subPath") {
			t.Errorf("%v uses subPath", get(d, "metadata", "name"))
		}
	}
	if strings.Contains(fmt.Sprint(find(t, apps, "Deployment", "plumbline-webhook")), "plumbline-api-secrets") {
		t.Error("the webhook Pod names the Secret of the API (ADR-013)")
	}
	kv := find(t, apps, "Deployment", "depot-kv")
	c := get(kv, "spec", "template", "spec", "containers").([]any)[0]
	if probe := get(c, "livenessProbe", "exec", "command"); !reflect.DeepEqual(probe, []any{"cmp", "-s", "/tls/tls.crt", "/run/depot-kv/tls.crt.loaded"}) {
		t.Errorf("depot-kv liveness %v (Spec 10.1.4)", probe)
	}
	pref := get(kv, "spec", "template", "spec", "affinity", "nodeAffinity", "preferredDuringSchedulingIgnoredDuringExecution")
	if !strings.Contains(fmt.Sprint(pref), "h3xinfra.io/kata-ci") {
		t.Errorf("depot-kv affinity %v, want the block of preferNonKataNodes (Spec 12.4.3)", pref)
	}
	pol := find(t, apps, "CiliumNetworkPolicy", "depot-http")
	if !strings.Contains(fmt.Sprint(pol), "developer.mend.io") {
		t.Error("depot-http policy has not the egressHosts (Spec 12.4.5)")
	}
	_ = mustRender(t, mainChart, "-f", "plumbline/ci/inline-config-values.yaml")
}

// TestChartRefusals checks the render failures of Spec 10.9.4 and the
// schema rules of Spec 9.8 (EE-243).
func TestChartRefusals(t *testing.T) {
	base := []string{"-f", minimalVal}
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no image tag", []string{"--set", "caConfigMap=ca"}, "image/tag"},
		{"tag without digest", append(base, "--set", "image.tag=0.1.0"), "image/tag"},
		{"no CA ConfigMap", []string{"--set", "image.tag=" + digestTag}, "caConfigMap"},
		{"unknown value", append(base, "--set", "foo=1"), "foo"},
		{"unknown config key", append(base, "--set", "config.foo=1"), "foo"},
		{"string for a bool", append(base, "--set-string", "api.enabled=yes"), "enabled"},
		{"YAML 1.1 off for kv", append(base, "-f", "plumbline/ci/inline-config-values.yaml", "--set", "config.pools[3].depot.kv=false"), "kv"},
		{"existingConfigMap without checksum", append(base, "--set", "config.existingConfigMap=x"), "config.checksum"},
		{"depot-kv without tag", append(base, "--set", "depotKv.enabled=true,depotKv.aclSecret=a,depotKv.tlsSecret=b"), "depotKv.image.tag"},
		// Spec 10.9.4 caConfigMap: depotKv is a component, so a release
		// that renders only depot-kv also needs a CA ConfigMap.
		{"depot-kv without CA ConfigMap", []string{"--set", "image.tag=" + digestTag,
			"--set", "controller.enabled=false,api.enabled=false,webhook.enabled=false,depotHttp.enabled=false",
			"--set", "depotKv.image.tag=" + digestTag + ",depotKv.aclSecret=a,depotKv.tlsSecret=b"}, "depotKv.caConfigMap"},
		{"depot-http without egress hosts", append(base, "--set", "depotHttp.enabled=true"), "egressHosts"},
		{"route without parents", append(base, "--set", "webhookRoute.enabled=true"), "parentRefs"},
		{"PG variable in env", append(base, "--set", "api.env.PGPASSWORD=x"), "PGPASSWORD"},
		{"replicas mismatch", append(base, "--set", "config.depot.http.replicas=3"), "depotHttp.replicas"},
		{"depot-http above 9 replicas", append(base, "--set", "depotHttp.replicas=10"), "replicas"},
		// Spec 9.2 int (1 to 50), Spec 9.8 Schema: helm template refuses the
		// value, not CHK-06 at the start of each role.
		{"jobTimeoutMinutes above 50", append(base, "--set", "config.limits.jobTimeoutMinutes=60"), "jobTimeoutMinutes"},
		{"pool jobTimeoutMinutes 0", append(base, "-f", "plumbline/ci/inline-config-values.yaml", "--set", "config.pools[0].jobTimeoutMinutes=0"), "jobTimeoutMinutes"},
		{"rule jobTimeoutMinutes above 50", append(base, "--set", "config.repositoryRules[0].match[0]=a/b,config.repositoryRules[0].jobTimeoutMinutes=51"), "jobTimeoutMinutes"},
		// CHK-18 range (design choice 0 to 1000000): job.priority is a
		// PostgreSQL integer.
		{"jobPriorities value above the range", append(base, "--set", "config.limits.jobPriorities.automerge=3000000000"), "automerge"},
		// Spec 10.1.4 and Spec 10.9.4: with server.httpDisabled the Service
		// plumbline-webhook has no port http, and the Gateway speaks plain
		// HTTP to the backend, so the route has no backend port.
		{"route with httpDisabled", append(base, "--set", "webhookRoute.enabled=true,webhookRoute.parentRefs[0].name=gw,webhookRoute.hostnames[0]=hooks.example.com",
			"--set", "config.server.httpDisabled=true", "--set-json", `webhook.env.PLUMBLINE_SERVER_HTTPS_CONFIG="{\"baseConfig\":{\"cert\":\"file:///tls/tls.crt\",\"key\":\"file:///tls/tls.key\"}}"`,
			"--set-json", `api.env.PLUMBLINE_SERVER_HTTPS_CONFIG="{\"baseConfig\":{\"cert\":\"file:///tls/tls.crt\",\"key\":\"file:///tls/tls.key\"}}"`), "webhookRoute.enabled"},
		// The M5 render rules of Spec 10.9.4 (ADR-039); TestM5RenderRules
		// has the accepted cases.
		{"http sink egress", m5API(append(m5Events(httpSink), "--set", eventsHTTP)...), "config.events.http.url"},
		{"kafka broker egress", m5API(m5Events(kafkaSink)...), "k1.example.com:9093"},
		{"mc upstream egress", m5Depot("--set", "depotHttp.secretMounts.mergeConfidenceKey=k", "--set", "config.depot.mergeConfidence.upstream=https://mc.example.com/"), "config.depot.mergeConfidence.upstream"},
		{"http sink hmac mount", append(noPolicies(), m5Events(httpSink)...), "api.secretMounts.eventsHttp"},
		{"kafka file mount", append(noPolicies(), m5Events(`{"sinks":["kafka"],"kafka":{"producerGlobalConfig":{"metadata.broker.list":"k1:9092","ssl.ca.location":"/etc/k/ca.pem"}}}`)...), "api.extraSecretMounts"},
		{"mc key mount", m5Depot(), "depotHttp.secretMounts.mergeConfidenceKey"},
		{"egressEndpoints entry without ports", m5API("--set-json", `api.egressEndpoints=[{"namespace":"n","matchLabels":{"a":"b"},"ports":[]}]`), "ports"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := render(t, mainChart, tc.args...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("render %v: error %v, want one that names %q", tc.args, err, tc.want)
			}
		})
	}
}

// TestPodDisruptionBudgetValue checks Spec 10.9.2: podDisruptionBudget.enabled
// renders the PodDisruptionBudgets only when true.
func TestPodDisruptionBudgetValue(t *testing.T) {
	docs := mustRender(t, mainChart, "-f", minimalVal, "--set", "podDisruptionBudget.enabled=true")
	for _, n := range []string{"plumbline-controller", "plumbline-api", "plumbline-webhook"} {
		find(t, docs, "PodDisruptionBudget", n)
	}
}

// TestJobNamespaceChartVerbatim checks Spec 10.9.6 with the defaults: the
// admission policy and its binding of Spec 5.8.1 (with the second shape for
// the configuration check Pod), the RBAC of Spec 5.8.3, the quota and the
// PriorityClass of Spec 5.12.3 and the network policies of Spec 5.7, each
// equal to the YAML of the specification. The chart makes no Namespace.
func TestJobNamespaceChartVerbatim(t *testing.T) {
	docs := mustRender(t, jobsChart)
	if has(docs, "Namespace", "") {
		t.Error("the chart makes a Namespace (Spec 10.9.6)")
	}
	compare := func(block string) {
		for _, want := range specDocs(t, block) {
			got := find(t, docs, want["kind"].(string), get(want, "metadata", "name").(string))
			diff(t, fmt.Sprintf("%s %s", want["kind"], get(want, "metadata", "name")), withoutLabels(got), want)
		}
	}
	compare(specYAML(t, "05-execution.md", "kind: ValidatingAdmissionPolicy\n"))
	compare(specYAML(t, "05-execution.md", "kind: ClusterRole", "kind: ServiceAccount"))
	compare(specYAML(t, "05-execution.md", "kind: ResourceQuota"))
	compare(specYAML(t, "05-execution.md", "name: plumbline-jobs-base"))
	compare(specYAML(t, "05-execution.md", "name: plumbline-jobs-validate"))

	// The validate shape: the CEL variable validate and the second env entry.
	vap := find(t, docs, "ValidatingAdmissionPolicy", "plumbline-job-pods")
	if !strings.Contains(fmt.Sprint(vap), "PLUMBLINE_MODE") || !strings.Contains(fmt.Sprint(vap), "plumbline-validate-") {
		t.Error("the policy has no second shape for the configuration check Pod (Spec 5.8.1)")
	}

	// public443: the spec YAML without the two site placeholders.
	pub := specDocs(t, strings.NewReplacer(", <site public IPv4>/32]", "]", `, <site IPv6 prefix>]`, "]").
		Replace(specYAML(t, "05-execution.md", "name: plumbline-jobs-public443")))
	compare2 := find(t, docs, "NetworkPolicy", "plumbline-jobs-public443")
	diff(t, "NetworkPolicy plumbline-jobs-public443", withoutLabels(compare2), pub[0])

	for _, n := range []string{"plumbline-controller", "plumbline-controller-nodes"} {
		kind := map[string]string{"plumbline-controller": "RoleBinding", "plumbline-controller-nodes": "ClusterRoleBinding"}[n]
		b := find(t, docs, kind, n)
		want := []any{map[string]any{"kind": "ServiceAccount", "name": "plumbline-controller", "namespace": "plumbline-system"}}
		if !reflect.DeepEqual(get(b, "subjects"), want) {
			t.Errorf("%s subjects %v (Spec 5.8.3)", kind, get(b, "subjects"))
		}
	}
	if has(docs, "CiliumNetworkPolicy", "plumbline-jobs-allowlist") {
		t.Error("the allowlist profile renders by default (Spec 5.7.4)")
	}
	on := mustRender(t, jobsChart, "--set", "networkProfiles.allowlist.enabled=true")
	allow := specDocs(t, specYAML(t, "05-execution.md", "name: plumbline-jobs-allowlist"))[0]
	diff(t, "CiliumNetworkPolicy plumbline-jobs-allowlist", withoutLabels(find(t, on, "CiliumNetworkPolicy", "plumbline-jobs-allowlist")), allow)
}

// TestJobNamespaceValues checks the values of Spec 10.9.6: the site
// placeholders, the IPv4 and IPv6 split of publicEgressExceptCidrs,
// fullImagePools as a CEL list, and the namespace values.
func TestJobNamespaceValues(t *testing.T) {
	docs := mustRender(t, jobsChart, "-f", "plumbline-job-namespace/ci/h3xinfra-values.yaml",
		"--set", "fullImagePools={default-full,canary-full}", "--set", "namespace=jobs-x", "--set", "apiNamespace=api-x")
	pub := find(t, docs, "NetworkPolicy", "plumbline-jobs-public443")
	to := get(pub, "spec", "egress").([]any)[0].(map[string]any)["to"].([]any)
	v4 := get(to[0], "ipBlock", "except").([]any)
	v6 := get(to[1], "ipBlock", "except").([]any)
	if v4[len(v4)-1] != "203.0.113.10/32" || v6[len(v6)-1] != "2001:db8:1234::/48" || !slices.Contains(v6, any("64:ff9b::/96")) {
		t.Errorf("public443 except lists %v %v (Spec 10.9.6)", v4, v6)
	}
	for _, c := range v4 {
		if strings.Contains(c.(string), ":") {
			t.Errorf("IPv6 range %v in the IPv4 block", c)
		}
	}
	vap := find(t, docs, "ValidatingAdmissionPolicy", "plumbline-job-pods")
	var pools string
	for _, v := range get(vap, "spec", "variables").([]any) {
		if get(v, "name") == "fullImagePools" {
			pools = get(v, "expression").(string)
		}
	}
	if pools != "['default-full', 'canary-full']" {
		t.Errorf("fullImagePools expression %q", pools)
	}
	bind := find(t, docs, "ValidatingAdmissionPolicyBinding", "plumbline-job-pods")
	if get(bind, "spec", "matchResources", "namespaceSelector", "matchLabels", "kubernetes.io/metadata.name") != "jobs-x" {
		t.Error("binding does not select the namespace value")
	}
	base := find(t, docs, "NetworkPolicy", "plumbline-jobs-base")
	if strings.Count(fmt.Sprint(base), "api-x") != 3 || get(base, "metadata", "namespace") != "jobs-x" {
		t.Error("base policy does not use apiNamespace and namespace")
	}
	if _, err := render(t, jobsChart, "--set", "fullImagePools={Bad Name}"); err == nil {
		t.Error("a pool name with a space renders into the CEL list")
	}
	if _, err := render(t, jobsChart, "--set", "unknown=1"); err == nil {
		t.Error("an unknown value renders (additionalProperties false)")
	}
}

// TestChartValuesDocumented checks that values.yaml and the defaults of
// values.schema.json agree for each key of both charts (Spec 10.9.4: "the
// same keys, types and defaults").
func TestChartValuesDocumented(t *testing.T) {
	for _, chart := range []string{mainChart, jobsChart} {
		raw, err := os.ReadFile(chart + "/values.yaml")
		if err != nil {
			t.Fatal(err)
		}
		var values map[string]any
		if err := yaml.Unmarshal(raw, &values); err != nil {
			t.Fatal(err)
		}
		sraw, err := os.ReadFile(chart + "/values.schema.json")
		if err != nil {
			t.Fatal(err)
		}
		var schema map[string]any
		if err := json.Unmarshal(sraw, &schema); err != nil {
			t.Fatal(err)
		}
		var keys []string
		var walk func(path string, v any, s map[string]any)
		walk = func(path string, v any, s map[string]any) {
			props, _ := s["properties"].(map[string]any)
			if m, ok := v.(map[string]any); ok && props != nil {
				for k, ps := range props {
					// A key with a schema default must be in values.yaml.
					if _, hasDefault := ps.(map[string]any)["default"]; !hasDefault {
						continue
					}
					if _, ok := m[k]; !ok && path != ".config" {
						t.Errorf("%s: schema key %s%s is not in values.yaml", chart, path, "."+k)
					}
				}
				for k, child := range m {
					ps, ok := props[k].(map[string]any)
					if !ok {
						t.Errorf("%s: values key %s.%s is not in values.schema.json", chart, path, k)
						continue
					}
					keys = append(keys, path+"."+k)
					if d, ok := ps["default"]; ok && !reflect.DeepEqual(d, normalize(t, child)) {
						t.Errorf("%s: %s.%s: schema default %v, values.yaml %v", chart, path, k, d, child)
					}
					walk(path+"."+k, child, ps)
				}
			}
		}
		walk("", values, schema)
		sort.Strings(keys)
		if len(keys) < 10 {
			t.Errorf("%s: only %d keys", chart, len(keys))
		}
	}
}

// TestCIRequiredValuesStep runs the run script of the CI step "The chart
// plumbline refuses a render without the required values" (job charts of
// .github/workflows/ci.yml) as CI runs it. The step must pass with the chart
// as it is, so that a change of the chart defaults cannot break the merge
// gate ci-ok unnoticed (Spec 13.1.5, Spec 10.9.4).
func TestCIRequiredValuesStep(t *testing.T) {
	helm := helmBinary(t)
	const stepName = "The chart plumbline refuses a render without the required values"
	raw, err := os.ReadFile("../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Env  map[string]string `json:"env"`
		Jobs map[string]struct {
			Steps []struct {
				Name string `json:"name"`
				Run  string `json:"run"`
			} `json:"steps"`
		} `json:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	script := ""
	for _, s := range wf.Jobs["charts"].Steps {
		if s.Name == stepName {
			script = s.Run
		}
	}
	if script == "" || wf.Env["TEST_IMAGE_TAG"] == "" {
		t.Fatalf("job charts has no step %q, or the workflow has no TEST_IMAGE_TAG", stepName)
	}
	cmd := exec.Command("bash", "-c", script)
	cmd.Dir = ".."
	cmd.Env = append(os.Environ(), "TEST_IMAGE_TAG="+wf.Env["TEST_IMAGE_TAG"],
		"PATH="+filepath.Dir(helm)+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("the CI step %q fails: %v\n%s", stepName, err, out)
	}
}
