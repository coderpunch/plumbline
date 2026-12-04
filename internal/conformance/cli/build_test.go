package cli

import (
	"os"
	"path/filepath"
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
	// only with Merge Confidence on).
	optionalFixed []string
}

// buildCases builds the config.json of three jobs with the coderpunch
// configuration of Spec 12.10 (internal/config/testdata): the pool
// default, the dry-run pool measure, and a remediate job (layer 5).
func buildCases(t *testing.T) []buildCase {
	t.Helper()
	path := filepath.Join(repoRoot, "internal", "config", "testdata", "coderpunch-12.10.yaml")
	cfg, problems := config.LoadWith(path, config.Options{
		Role: config.RoleCheck, Getenv: func(string) string { return "" }, Environ: []string{}, ReadFile: os.ReadFile,
	})
	if cfg == nil {
		t.Fatalf("config load: %v", problems)
	}
	b, err := jobconfig.New(cfg, os.ReadFile)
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
	}{
		{"pool default", "default", model.ReasonScheduleHot, []string{"dryRun", "mergeConfidenceEndpoint"}},
		{"dry-run pool", "measure", model.ReasonScheduleHot, []string{"mergeConfidenceEndpoint"}},
		{"remediate", "default", model.ReasonRemediate, []string{"dryRun", "mergeConfidenceEndpoint"}},
	} {
		files, err := b.Build(job(c.pool, c.reason))
		if err != nil {
			t.Fatalf("%s: Build: %v", c.name, err)
		}
		out = append(out, buildCase{name: c.name, configJSON: files.ConfigJSON, optionalFixed: c.optional})
	}
	return out
}
