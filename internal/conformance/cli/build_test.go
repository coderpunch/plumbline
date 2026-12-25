package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
)

// buildCase is one config.json of internal/jobconfig.
type buildCase struct {
	name       string
	configJSON []byte
	// optionalFixed are the fixed keys that this job leaves out by rule
	// (Spec 5.4.1: dryRun only for a dry-run pool, mergeConfidenceEndpoint
	// and mergeConfidenceDatasources only with Merge Confidence on; the
	// coderpunch configuration has it off, OD-4).
	optionalFixed []string
}

// mcDatasources is a non-default depot.mergeConfidence.datasources list of
// the case "merge confidence on" (Spec 6.12 "CLI facts").
var mcDatasources = []string{"npm", "pypi", "maven"}

// buildCases builds the config.json of four jobs with the coderpunch
// configuration of Spec 12.10 (internal/config/testdata): the pool
// default, the dry-run pool measure, a remediate job (layer 5), and the
// pool default with the three Merge Confidence switches on (Spec 5.4.1,
// Spec 6.12; M5 MC-3), so that mergeConfidenceEndpoint,
// mergeConfidenceDatasources and the merge-confidence host rule are checked
// against the pin.
func buildCases(t *testing.T) []buildCase {
	t.Helper()
	path := filepath.Join(repoRoot, "internal", "config", "testdata", "coderpunch-12.10.yaml")
	load := func() *config.Config {
		cfg, problems := config.LoadWith(path, config.Options{
			Role: config.RoleCheck, Getenv: func(string) string { return "" }, Environ: []string{}, ReadFile: os.ReadFile,
		})
		if cfg == nil {
			t.Fatalf("config load: %v", problems)
		}
		return cfg
	}
	b, err := jobconfig.New(load(), os.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	// The three switches of Spec 5.4.1 (as mcYAML(true, true, true) of
	// internal/jobconfig/m5_test.go): depot.mergeConfidence.enabled, the
	// tenant switch and the pool switch.
	mcCfg := load()
	mcCfg.Depot.MergeConfidence.Enabled = true
	mcCfg.Depot.MergeConfidence.Datasources = mcDatasources
	for i := range mcCfg.Tenants {
		if mcCfg.Tenants[i].ID == "coderpunch" {
			mcCfg.Tenants[i].MergeConfidence = true
		}
	}
	for i := range mcCfg.Pools {
		if mcCfg.Pools[i].Name == "default" {
			mcCfg.Pools[i].Depot.MergeConfidence = true
		}
	}
	mcBuilder, err := jobconfig.New(mcCfg, os.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	job := func(pool string, reason model.Reason) jobconfig.Job {
		return jobconfig.Job{
			ID: model.JobID("0f8fad5b-d9cb-469f-a165-70867728950e"), Tenant: "coderpunch", Pool: pool,
			SizeClass: model.SizeClass("m"), Repository: "coderpunch/h3xinfra-apps", Reason: reason,
			CheckedBranches: []string{"renovate/lodash-4.x"}, RepositorySelection: "all", InstallationJobs: 1,
			Platform: platform.JobPlatformConfig{
				Platform: "github", Endpoint: "https://api.github.com/", Username: "coderpunch-plumbline[bot]",
				GitAuthor: "coderpunch-plumbline[bot] <123+coderpunch-plumbline[bot]@users.noreply.github.com>",
			},
			JobToken: "ghs_ct07placeholder", JobAPIToken: "ct07-job-api-placeholder",
			CA: []byte("-----BEGIN CERTIFICATE-----\nct07\n-----END CERTIFICATE-----\n"),
		}
	}
	var out []buildCase
	for _, c := range []struct {
		name, pool string
		reason     model.Reason
		optional   []string
		b          *jobconfig.Builder
	}{
		{"pool default", "default", model.ReasonScheduleHot, []string{"dryRun", "mergeConfidenceEndpoint", "mergeConfidenceDatasources"}, b},
		{"dry-run pool", "measure", model.ReasonScheduleHot, []string{"mergeConfidenceEndpoint", "mergeConfidenceDatasources"}, b},
		{"remediate", "default", model.ReasonRemediate, []string{"dryRun", "mergeConfidenceEndpoint", "mergeConfidenceDatasources"}, b},
		{"merge confidence on", "default", model.ReasonScheduleHot, []string{"dryRun"}, mcBuilder},
	} {
		files, err := c.b.Build(job(c.pool, c.reason))
		if err != nil {
			t.Fatalf("%s: Build: %v", c.name, err)
		}
		out = append(out, buildCase{name: c.name, configJSON: files.ConfigJSON, optionalFixed: c.optional})
	}
	assertMergeConfidenceKeys(t, out[len(out)-1].configJSON)
	return out
}

// assertMergeConfidenceKeys fails unless the config.json holds the three
// Merge Confidence items with the datasources of the case: else CT-07 would
// not check them against the pin.
func assertMergeConfidenceKeys(t *testing.T, configJSON []byte) {
	t.Helper()
	var cfg struct {
		Endpoint    string           `json:"mergeConfidenceEndpoint"`
		Datasources []string         `json:"mergeConfidenceDatasources"`
		HostRules   []map[string]any `json:"hostRules"`
	}
	if err := json.Unmarshal(configJSON, &cfg); err != nil {
		t.Fatal(err)
	}
	rule := false
	for _, h := range cfg.HostRules {
		if h["hostType"] == "merge-confidence" {
			rule = true
		}
	}
	if cfg.Endpoint == "" || !slices.Equal(cfg.Datasources, mcDatasources) || !rule {
		t.Fatalf("merge confidence on: the config.json lacks a Merge Confidence key (endpoint %q, datasources %v, host rule %v)",
			cfg.Endpoint, cfg.Datasources, rule)
	}
}
