package jobconfig

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

// update rewrites the golden files of UT-06: go test ./internal/jobconfig/
// -run TestGoldenPools -update.
var update = flag.Bool("update", false, "rewrite the golden files of UT-06 in testdata/golden")

// goldenYAML holds the keys of the coderpunch file of Spec 12.10 (end of
// M2) that the job configuration reads: the tenant, the queues, the
// assignments, the four pools, rateLimits, limits and depot. The API, RBAC,
// UI, event and log-store keys do not change a job Secret; the image and
// the App ID are the placeholders of the tests.
const goldenYAML = `schemaVersion: 1
platform:
  type: github
  endpoint: https://api.github.com/
github:
  appId: 123456
timeZone: UTC
tenants:
  - id: coderpunch
    orgs: [coderpunch]
    trustTier: trusted
    maxConcurrentJobs: 2
    hostRulesFile: ` + hostRulesFn + `
    mergeConfidence: false
queues:
  - {name: canary, description: "New job image digests first", locked: true}
  - {name: dryrun, description: "Dry runs before a cut-over", locked: true}
  - {name: dryrun-nodepot, description: "Dry runs without the depot (cycle Z)", locked: true}
assignments:
  repos:
    coderpunch/warren: canary
pools:
  - name: default
    queues: [main]
    class: m
    image: ` + testImage + `
    maxConcurrentJobs: 6
    jobTimeoutMinutes: 50
    depot:
      kv: rw
      http: true
      state: true
      mergeConfidence: false
    egress: public443
  - name: canary
    queues: [canary]
    class: m
    maxConcurrentJobs: 1
    image: ` + testImage + `
    jobTimeoutMinutes: 50
    egress: public443
  - name: measure
    queues: [dryrun]
    class: m
    maxConcurrentJobs: 1
    image: ` + testImage + `
    jobTimeoutMinutes: 50
    dryRun: full
    egress: public443
  - name: measure-nodepot
    queues: [dryrun-nodepot]
    class: m
    maxConcurrentJobs: 1
    image: ` + testImage + `
    jobTimeoutMinutes: 50
    dryRun: full
    depot: {kv: off, http: false, state: false}
    egress: public443
rateLimits:
  github:
    monitoringEnabled: true
    holdEnabled: true
    lowPercent: 10
    measurePerJob: false
limits:
  clusterMaxJobs: 6
  perNodeMaxJobs: 2
  tenantStartsPerMinute: 2
  defaultClass: m
depot:
  mergeConfidence:
    enabled: false
`

// goldenPools are the four pools of Spec 12.10.
var goldenPools = []string{"default", "canary", "measure", "measure-nodepot"}

// TestGoldenPools is UT-06 with golden files (M2 plan DRJ-1): the keys
// config.json and env of a job of coderpunch/h3xinfra-apps in each pool of
// Spec 12.10, with a fixed Valkey password. They show the pool key dryRun
// (FR-QUEUE-014 / SP-17 in-repo part: dryRun: full only for the two
// measurement pools), the depot switches of each pool (Spec 6.8), the
// computed host rules with integer values (FR-GOV-001, FR-GOV-002) and the
// depot keys of FR-DEPOT-014 (cachePrivatePackages, cacheHardTtlMinutes,
// redisPrefix plb:<domainId>:, Spec 6.3 I5).
func TestGoldenPools(t *testing.T) {
	files := baseFiles()
	b := load(t, goldenYAML, files)
	for _, pool := range goldenPools {
		t.Run(pool, func(t *testing.T) {
			j := testJob(t, b, files)
			j.Pool = pool
			access, err := b.KVAccess(pool, j.Tenant, j.Repository)
			if err != nil {
				t.Fatal(err)
			}
			if access != KVOff {
				j.KV = &KVUser{Name: "plb-job-" + string(testJobID), Password: kvPassword}
			}
			f, cfg := build(t, b, j)
			var pretty bytes.Buffer
			if err := json.Indent(&pretty, f.ConfigJSON, "", "  "); err != nil {
				t.Fatal(err)
			}
			pretty.WriteByte('\n')
			golden(t, pool+".config.json", pretty.Bytes())
			golden(t, pool+".env", f.Env)

			dry := pool == "measure" || pool == "measure-nodepot"
			if got, ok := cfg["dryRun"]; dry != ok || (ok && got != "full") {
				t.Errorf("dryRun = %v (present %v), want present %v with full", got, ok, dry)
			}
			for k, want := range map[string]any{"cachePrivatePackages": true, "cacheHardTtlMinutes": 10080.0, "redisPrefix": "plb:coderpunch:"} {
				if cfg[k] != want {
					t.Errorf("%s = %v, want %v (FR-DEPOT-014, Spec 6.8)", k, cfg[k], want)
				}
			}
			hasRedis := bytes.Contains(f.Env, []byte("RENOVATE_REDIS_URL="))
			hasReplace := bytes.Contains(f.Env, []byte("URL_REPLACE_0_FROM="))
			nodepot := pool == "measure-nodepot"
			if hasRedis == nodepot || hasReplace == nodepot {
				t.Errorf("env: RENOVATE_REDIS_URL %v, URL_REPLACE %v; want both %v (Spec 6.8 depot switches)", hasRedis, hasReplace, !nodepot)
			}
		})
	}

	// The check configuration of a pool with dryRun differs from the same
	// pool without it: a new check runs after the change (Spec 5.16.2).
	canary, err := b.PoolChecksum("canary", githubPlatform())
	if err != nil {
		t.Fatal(err)
	}
	measure, err := b.PoolChecksum("measure", githubPlatform())
	if err != nil {
		t.Fatal(err)
	}
	if canary == measure {
		t.Error("the pool checksums of canary and measure are equal; dryRun must change the check configuration")
	}
	check, err := b.CheckConfig("measure", githubPlatform())
	if err != nil {
		t.Fatal(err)
	}
	if check["dryRun"] != "full" {
		t.Errorf("check configuration of measure: dryRun = %v, want full", check["dryRun"])
	}
}

// golden compares got with testdata/golden/name, or writes the file with
// -update.
func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", "golden", name)
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run the test with -update to write the golden file)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the golden file:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}
