package jobconfig

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/model"
)

// mcYAML is baseYAML with the three Merge Confidence switches of Spec 6.12
// ("Configuration"): the global switch, the tenant switch and the pool
// switch, each on unless the test turns it off, and a datasource list
// other than the default.
func mcYAML(global, tenant, pool bool) string {
	yaml := strings.Replace(baseYAML, "    hostRulesFile:", "    mergeConfidence: "+boolText(tenant)+"\n    hostRulesFile:", 1)
	yaml = strings.Replace(yaml, "    class: m\n", "    class: m\n    depot: {mergeConfidence: "+boolText(pool)+"}\n", 1)
	return yaml + "depot:\n  mergeConfidence:\n    enabled: " + boolText(global) + "\n    datasources: [npm, pypi, maven]\n"
}

func boolText(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// mcKeys returns the three Merge Confidence items of a job config.json:
// mergeConfidenceEndpoint, mergeConfidenceDatasources and the
// merge-confidence host rule.
func mcKeys(cfg map[string]any) (endpoint, datasources any, rule map[string]any) {
	for _, r := range cfg["hostRules"].([]any) {
		if m := r.(map[string]any); m["hostType"] == "merge-confidence" {
			rule = m
		}
	}
	return cfg["mergeConfidenceEndpoint"], cfg["mergeConfidenceDatasources"], rule
}

// TestMergeConfidenceKeys is UT-06 (Spec 5.4.1, Spec 6.12 "Configuration",
// Spec 7.8 step 3; FR-SUB-010, FR-SUB-016; M5 Q-95): the controller writes
// mergeConfidenceEndpoint, mergeConfidenceDatasources (a copy of
// depot.mergeConfidence.datasources) and the merge-confidence host rule
// with the placeholder only when all three switches are on; else none of
// them. Golden files hold each case.
func TestMergeConfidenceKeys(t *testing.T) {
	cases := []struct {
		name                 string
		global, tenant, pool bool
	}{
		{"mc-on", true, true, true},
		{"mc-off-global", false, true, true},
		{"mc-off-tenant", true, false, true},
		{"mc-off-pool", true, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			files := baseFiles()
			b := load(t, mcYAML(c.global, c.tenant, c.pool), files)
			f, cfg := build(t, b, testJob(t, b, files))
			endpoint, ds, rule := mcKeys(cfg)
			on := c.global && c.tenant && c.pool
			if on {
				if endpoint != "https://depot-http.plumbline.svc:8443/mc/" {
					t.Errorf("mergeConfidenceEndpoint = %v", endpoint)
				}
				if !reflect.DeepEqual(ds, []any{"npm", "pypi", "maven"}) {
					t.Errorf("mergeConfidenceDatasources = %v, want the configured list", ds)
				}
				if rule == nil || rule["matchHost"] != endpoint || rule["token"] != "plumbline-mc-placeholder" {
					t.Errorf("merge-confidence host rule = %v", rule)
				}
			} else if endpoint != nil || ds != nil || rule != nil || bytes.Contains(f.ConfigJSON, []byte("plumbline-mc-placeholder")) {
				t.Errorf("a switch is off: endpoint %v, datasources %v, rule %v", endpoint, ds, rule)
			}
			var pretty bytes.Buffer
			if err := json.Indent(&pretty, f.ConfigJSON, "", "  "); err != nil {
				t.Fatal(err)
			}
			pretty.WriteByte('\n')
			golden(t, c.name+".config.json", pretty.Bytes())
			noBadgePreset(t, c.name, f.ConfigJSON)
		})
	}
}

// TestMergeConfidenceDatasourcesCopy: the job gets a copy of the
// configured list; a change of the result does not change the
// configuration (Spec 5.4.1: the list is depot.mergeConfidence.datasources).
func TestMergeConfidenceDatasourcesCopy(t *testing.T) {
	files := baseFiles()
	b := load(t, mcYAML(true, true, true), files)
	_, cfg := build(t, b, testJob(t, b, files))
	ds := cfg["mergeConfidenceDatasources"].([]any)
	ds[0] = "changed"
	if b.cfg.Depot.MergeConfidence.Datasources[0] != "npm" {
		t.Error("the job list shares the configuration slice")
	}
}

// TestMergeConfidenceCheckConfig is Spec 5.16.2 and Spec 5.16.4 with Merge
// Confidence on: the check configuration holds the endpoint, the
// datasources and the host rule with the token "redacted" (golden file).
func TestMergeConfidenceCheckConfig(t *testing.T) {
	files := baseFiles()
	b := load(t, mcYAML(true, true, true), files)
	data, err := b.CheckSecretConfig("default", githubPlatform())
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	endpoint, ds, rule := mcKeys(cfg)
	if endpoint == nil || !reflect.DeepEqual(ds, []any{"npm", "pypi", "maven"}) || rule == nil || rule["token"] != Redacted {
		t.Errorf("check configuration: endpoint %v, datasources %v, rule %v", endpoint, ds, rule)
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, data, "", "  "); err != nil {
		t.Fatal(err)
	}
	pretty.WriteByte('\n')
	golden(t, "mc-on.check.json", pretty.Bytes())
	noBadgePreset(t, "check", data)

	off := load(t, mcYAML(true, true, false), baseFiles())
	data, err = off.CheckSecretConfig("default", githubPlatform())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("mergeConfidence")) {
		t.Errorf("check configuration with the pool switch off has Merge Confidence keys: %s", data)
	}
}

// noBadgePreset is IN-15 support (Spec 7.8 EE-226): no layer that
// Plumbline writes has a mergeConfidence:* preset; badges are only the
// user's own choice.
func noBadgePreset(t *testing.T, name string, data []byte) {
	t.Helper()
	if bytes.Contains(data, []byte(`"mergeConfidence:`)) {
		t.Errorf("%s: a mergeConfidence:* preset in a configuration that Plumbline writes", name)
	}
}

// remediateYAML is baseYAML with the remediate scheduler of Spec 4.11.2 and
// its prerequisites (Spec 4.11.3: api.enableReporting,
// api.betaPackagesEnabled and a pool with packageIndex; CHK-23).
func remediateYAML(schedulers, tenant string) string {
	yaml := strings.Replace(baseYAML, "    hostRulesFile:", tenant+"    hostRulesFile:", 1)
	yaml = strings.Replace(yaml, "    class: m\n", "    class: m\n    packageIndex: true\n", 1)
	return yaml + "api:\n  enableReporting: true\n  betaPackagesEnabled: true\nschedulers:\n  remediate:\n" + schedulers
}

// TestRemediatePresetLayers is UT-06 for layer 5 (Spec 4.11.2 effective
// settings, Spec 4.11.4; ADR-039, M5 Q-77 and C-7): the release default is
// always merged under every remediate preset, so a preset that names other
// keys keeps force.osvVulnerabilityAlerts: true; the tenant preset adds
// keys and wins over the global one; the organization preset wins over
// both, key by key, with the organization name compared without case.
func TestRemediatePresetLayers(t *testing.T) {
	sched := `    enabled: true
    preset:
      labels: [global]
      prPriority: 1
      force: {vulnerabilityFixStrategy: highest}
    orgs:
      CoderPunch:
        preset:
          prPriority: 3
`
	tenant := "    remediate:\n      preset:\n        commitMessageSuffix: tenant\n        labels: [tenant]\n"
	files := baseFiles()
	b := load(t, remediateYAML(sched, tenant), files)
	j := testJob(t, b, files)
	j.Reason = model.ReasonRemediate
	_, cfg := build(t, b, j)
	force, _ := cfg["force"].(map[string]any)
	if force["osvVulnerabilityAlerts"] != true || force["vulnerabilityFixStrategy"] != "highest" {
		t.Errorf("force = %v: the release default must stay under the global preset", force)
	}
	if !reflect.DeepEqual(cfg["labels"], []any{"tenant"}) || cfg["commitMessageSuffix"] != "tenant" {
		t.Errorf("labels %v, commitMessageSuffix %v: the tenant preset wins over the global one", cfg["labels"], cfg["commitMessageSuffix"])
	}
	if cfg["prPriority"] != 3.0 {
		t.Errorf("prPriority = %v, want 3 of the organization preset", cfg["prPriority"])
	}

	// Another reason gets no layer 5.
	j.Reason = model.ReasonMainCommit
	_, cfg = build(t, b, j)
	if _, ok := cfg["force"]; ok || cfg["prPriority"] != nil {
		t.Errorf("a job with reason main-commit has the remediate layer: force %v", cfg["force"])
	}

	// A preset with no force key at all still gets the default.
	b = load(t, remediateYAML("    enabled: true\n    preset: {labels: [only]}\n", ""), files)
	j = testJob(t, b, files)
	j.Reason = model.ReasonRemediate
	_, cfg = build(t, b, j)
	if f, _ := cfg["force"].(map[string]any); f["osvVulnerabilityAlerts"] != true || !reflect.DeepEqual(cfg["labels"], []any{"only"}) {
		t.Errorf("force %v labels %v", cfg["force"], cfg["labels"])
	}
}

// TestCheckRemediateLayers is Spec 5.16.2 item 4 (ADR-039, M5 Q-66, C-7):
// the check configuration has the remediate overlays when the scheduler is
// on for any tenant (also only through tenants[].remediate.enabled), in
// the order release default, schedulers.remediate.preset, each tenant
// preset in file order (also of a tenant with enabled: false), and the
// organization presets in byte order; with the scheduler off for every
// tenant it has none. The cases here have one tenant: the order of two
// tenant presets is TestCheckRemediateLayersTenantOrder, the preset of a
// tenant with enabled: false TestCheckRemediateLayersDisabledTenant.
func TestCheckRemediateLayers(t *testing.T) {
	orgs := "    orgs:\n      coderpunch: {preset: {labels: [org-c], prPriority: 5}}\n      Coderpunch2: {preset: {labels: [org-C2]}}\n"
	cases := []struct {
		name, sched, tenant string
		on                  bool
	}{
		{"global on", "    enabled: true\n    preset: {labels: [global], prPriority: 1}\n" + orgs, "", true},
		{"tenant only on", "    enabled: false\n    preset: {labels: [global]}\n",
			"    remediate: {enabled: true, preset: {labels: [tenant]}}\n", true},
		{"global on, tenant off", "    enabled: true\n    preset: {labels: [global]}\n",
			"    remediate: {enabled: false, preset: {commitMessageSuffix: off-tenant}}\n", false},
		{"off", "    enabled: false\n    preset: {labels: [global]}\n", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			yaml := remediateYAML(c.sched, c.tenant)
			if strings.Contains(c.sched, "Coderpunch2") {
				yaml = strings.Replace(yaml, "    orgs: [coderpunch]\n", "    orgs: [coderpunch, Coderpunch2]\n", 1)
			}
			b := load(t, yaml, baseFiles())
			cfg, err := b.CheckConfig("default", githubPlatform())
			if err != nil {
				t.Fatal(err)
			}
			force, _ := cfg["force"].(map[string]any)
			if c.on != (force["osvVulnerabilityAlerts"] == true) {
				t.Errorf("force = %v, overlays expected %v", cfg["force"], c.on)
			}
			switch c.name {
			case "global on":
				// Byte order: "Coderpunch2" < "coderpunch", so org-c is last.
				if !reflect.DeepEqual(cfg["labels"], []any{"org-c"}) || cfg["prPriority"] != int64(5) {
					t.Errorf("labels %v prPriority %v", cfg["labels"], cfg["prPriority"])
				}
			case "tenant only on":
				if !reflect.DeepEqual(cfg["labels"], []any{"tenant"}) {
					t.Errorf("labels %v", cfg["labels"])
				}
			case "off", "global on, tenant off":
				if cfg["labels"] != nil || cfg["commitMessageSuffix"] != nil {
					t.Errorf("overlays with the scheduler off: %v", cfg)
				}
			}
		})
	}
	layers := checkRemediateLayers(&config.Config{})
	if len(layers) != 2 || !reflect.DeepEqual(layers[0], map[string]any(config.DefaultRemediatePreset())) {
		t.Errorf("the release default is not the first overlay: %v", layers)
	}
}

// remediateYAML2 is remediateYAML with a second tenant "acme" (org acme)
// after the tenant coderpunch; tenantA and tenantB are their remediate
// blocks. The ID of the second tenant comes first in byte order, so the
// order of the file and the order of the IDs differ.
func remediateYAML2(schedulers, tenantA, tenantB string) string {
	first := "    hostRulesFile: " + hostRulesFn + "\n"
	second := first + "  - id: acme\n    orgs: [acme]\n" + tenantB
	return strings.Replace(remediateYAML(schedulers, tenantA), first, second, 1)
}

// TestCheckRemediateLayersDisabledTenant is Spec 5.16.2 item 4 (ADR-039,
// M5 C-7): "each tenants[].remediate.preset in the order of the file (also
// of a tenant with remediate.enabled: false)". Tenant coderpunch keeps the
// scheduler on through the global enabled: true; tenant acme has
// remediate.enabled: false, and its preset is still a layer of the check
// configuration, under the later organization preset.
func TestCheckRemediateLayersDisabledTenant(t *testing.T) {
	sched := "    enabled: true\n    orgs:\n      coderpunch: {preset: {labels: [org]}}\n"
	tenantB := "    remediate: {enabled: false, preset: {commitMessageSuffix: off-tenant, labels: [b]}}\n"
	yaml := remediateYAML2(sched, "", tenantB)
	if !strings.Contains(yaml, "  - id: acme\n") {
		t.Fatalf("the second tenant is missing from the test configuration:\n%s", yaml)
	}
	b := load(t, yaml, baseFiles())
	if len(b.cfg.Tenants) != 2 || !b.cfg.RemediateOn() {
		t.Fatalf("tenants %d, remediate on %v: want 2 tenants and the scheduler on", len(b.cfg.Tenants), b.cfg.RemediateOn())
	}
	cfg, err := b.CheckConfig("default", githubPlatform())
	if err != nil {
		t.Fatal(err)
	}
	if force, _ := cfg["force"].(map[string]any); force["osvVulnerabilityAlerts"] != true {
		t.Errorf("force = %v: the remediate overlays are missing", cfg["force"])
	}
	if cfg["commitMessageSuffix"] != "off-tenant" {
		t.Errorf("commitMessageSuffix = %v, want off-tenant: the preset of the tenant with remediate.enabled: false is not a layer", cfg["commitMessageSuffix"])
	}
	if !reflect.DeepEqual(cfg["labels"], []any{"org"}) {
		t.Errorf("labels = %v, want [org]: the organization preset comes after the tenant presets", cfg["labels"])
	}
}

// TestCheckRemediateLayersTenantOrder is Spec 5.16.2 item 4 (ADR-039, M5
// C-7): "each tenants[].remediate.preset in the order of the file". Both
// tenants set labels and commitMessageSuffix, and neither
// schedulers.remediate.preset nor an organization preset sets them, so the
// preset of the later tenant in the file wins. A key that only the first
// tenant sets stays, because the presets merge key by key. The later tenant
// acme comes first in byte order of the tenant IDs, so neither the reverse
// order nor the order of the IDs gives this result.
func TestCheckRemediateLayersTenantOrder(t *testing.T) {
	sched := "    enabled: true\n    preset: {prPriority: 2}\n"
	tenantA := "    remediate: {preset: {labels: [first], commitMessageSuffix: first, commitMessagePrefix: only-first}}\n"
	tenantB := "    remediate: {preset: {labels: [second], commitMessageSuffix: second}}\n"
	b := load(t, remediateYAML2(sched, tenantA, tenantB), baseFiles())
	var ids []string
	for _, tn := range b.cfg.Tenants {
		ids = append(ids, tn.ID)
	}
	if !reflect.DeepEqual(ids, []string{"coderpunch", "acme"}) || !b.cfg.RemediateOn() {
		t.Fatalf("tenants %v, remediate on %v: want coderpunch, then acme, and the scheduler on", ids, b.cfg.RemediateOn())
	}
	cfg, err := b.CheckConfig("default", githubPlatform())
	if err != nil {
		t.Fatal(err)
	}
	if force, _ := cfg["force"].(map[string]any); force["osvVulnerabilityAlerts"] != true {
		t.Errorf("force = %v: the remediate overlays are missing", cfg["force"])
	}
	if !reflect.DeepEqual(cfg["labels"], []any{"second"}) || cfg["commitMessageSuffix"] != "second" {
		t.Errorf("labels %v, commitMessageSuffix %v: want [second] and second of the later tenant in the file",
			cfg["labels"], cfg["commitMessageSuffix"])
	}
	if cfg["commitMessagePrefix"] != "only-first" || cfg["prPriority"] != int64(2) {
		t.Errorf("commitMessagePrefix %v, prPriority %v: want only-first of the first tenant and 2 of the global preset",
			cfg["commitMessagePrefix"], cfg["prPriority"])
	}
}
