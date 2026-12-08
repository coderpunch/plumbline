package restapi

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
)

// poolsConfig has three pools in this YAML order: default (all values
// set), canary (only the required values: the defaults of Spec 9.2 apply)
// and exec (a pool that allows commands, with depot-kv ro). depot.kv is off
// for all pools.
func poolsConfig() *config.Config {
	cfg := testConfig("strict")
	cfg.Limits.DefaultClass = "s"
	cfg.Limits.ClusterMaxJobs = 4
	cfg.Limits.JobTimeoutMinutes = 30
	cfg.Depot.KV.Enabled = false
	cfg.Depot.HTTP.Enabled = true
	cfg.Depot.State.Enabled = true
	cfg.Depot.MergeConfidence.Enabled = true
	cfg.Pools = []config.Pool{
		{Name: "default", Queues: []string{"main", "batch"}, Class: "m", Image: testImage, MaxConcurrentJobs: 6,
			JobTimeoutMinutes: 50, Depot: config.PoolDepot{KV: "rw", HTTP: true, State: true, MergeConfidence: true}},
		{Name: "canary", Image: "ghcr.io/coderpunch/plumbline-job:45.4.0@sha256:" + strings.Repeat("f", 64),
			Depot: config.PoolDepot{KV: "rw", HTTP: true, State: false}},
		{Name: "exec", Queues: []string{"all"}, Class: "l", Image: testImage, MaxConcurrentJobs: 1, JobTimeoutMinutes: 20,
			RenovateConfig: config.RenovateConfig{"allowedCommands": []any{"^npm ci$"}},
			Depot:          config.PoolDepot{KV: "ro", HTTP: false, State: true}},
	}
	return cfg
}

// poolBody decodes one pool with the timestamps as strings.
type poolBody struct {
	Name            string   `json:"name"`
	Queues          []string `json:"queues"`
	Class           string   `json:"class"`
	Image           string   `json:"image"`
	RenovateVersion *string  `json:"renovateVersion"`
	Exec            bool     `json:"exec"`
	Caps            struct {
		MaxConcurrentJobs int `json:"maxConcurrentJobs"`
		JobTimeoutMinutes int `json:"jobTimeoutMinutes"`
	} `json:"caps"`
	Depot struct {
		KV              string `json:"kv"`
		HTTP            bool   `json:"http"`
		State           bool   `json:"state"`
		MergeConfidence bool   `json:"mergeConfidence"`
	} `json:"depot"`
	ActiveJobs []struct {
		JobID      string  `json:"jobId"`
		Repository string  `json:"repository"`
		State      string  `json:"state"`
		SizeClass  *string `json:"sizeClass"`
		StartedAt  *string `json:"startedAt"`
	} `json:"activeJobs"`
	ConfigCheck struct {
		State          string  `json:"state"`
		ConfigChecksum string  `json:"configChecksum"`
		Message        *string `json:"message"`
		FinishedAt     *string `json:"finishedAt"`
	} `json:"configCheck"`
}

var (
	poolSumA = strings.Repeat("a", 64)
	poolSumB = strings.Repeat("b", 64)
	poolSumC = strings.Repeat("c", 64)
	poolSumD = strings.Repeat("d", 64)
)

// seedPools writes the pool_state and pool_check rows and the active jobs
// of the pools test.
func seedPools(t *testing.T, e *env) {
	t.Helper()
	e.Exec(t, `INSERT INTO plumbline.pool_state (pool, config_checksum, image, renovate_version, image_state) VALUES
  ('default', $1, $2, '45.3.2', 'usable'), ('exec', '', $2, NULL, 'pending'), ('removed', $3, $2, '45.3.2', 'usable')`,
		poolSumA, testImage, poolSumC)
	e.Exec(t, `INSERT INTO plumbline.pool_check (pool, config_checksum, state, attempts, exit_code, message, started_at, finished_at, created_at) VALUES
  ('default', $1, 'passed', 1, 0, 'INFO: Config validated successfully', '2026-12-05T09:00:00Z', '2026-12-05T09:01:00.250Z', '2026-12-05T08:00:00Z'),
  ('default', $2, 'failed', 1, 1, 'invalid', '2026-12-05T09:30:00Z', '2026-12-05T09:31:00Z', '2026-12-05T09:30:00Z'),
  ('canary', $3, 'passed', 1, 0, 'ok', '2026-12-04T09:00:00Z', '2026-12-04T09:01:00Z', '2026-12-04T09:00:00Z'),
  ('canary', $4, 'running', 1, NULL, NULL, '2026-12-05T09:00:00Z', NULL, '2026-12-05T09:00:00Z'),
  ('exec', $1, 'passed', 1, 0, 'ok', '2026-12-05T09:00:00Z', '2026-12-05T09:01:00Z', '2026-12-05T09:00:00Z')`,
		poolSumA, poolSumB, poolSumC, poolSumD)
	// default: a running job (claimed at 10:30), and two claimed jobs of
	// one claim time that the job id orders; a pending job of no pool.
	_, repo1 := e.Repo(t, "coderpunch/h3xinfra")
	_, repo2 := e.Repo(t, "coderpunch/plumbline")
	_, repo3 := e.Repo(t, "coderpunch/renovate")
	_, repo4 := e.Repo(t, "coderpunch/pending")
	e.Exec(t, `INSERT INTO plumbline.job (id, repo_id, reason, priority, state, claimed_at, claimed_epoch, pool,
       queue_at_dequeue, attempts, size_class, started_at) VALUES
  ('00000000-0000-4000-8000-000000000001', $1, 'hourly', 10, 'running', '2026-12-05T09:30:00Z', 1, 'default', 'main', 1, 'm', '2026-12-05T09:30:05.5Z'),
  ('00000000-0000-4000-8000-000000000003', $2, 'hourly', 10, 'claimed', '2026-12-05T09:40:00Z', 1, 'default', 'batch', 1, NULL, NULL),
  ('00000000-0000-4000-8000-000000000002', $3, 'hourly', 10, 'claimed', '2026-12-05T09:40:00Z', 1, 'default', 'main', 1, NULL, NULL)`,
		repo1, repo2, repo3)
	e.Exec(t, `INSERT INTO plumbline.job (id, repo_id, reason, priority) VALUES ('00000000-0000-4000-8000-000000000009', $1, 'hourly', 10)`, repo4)
}

func readPoolsAnswer(t *testing.T, e *env, cfg *config.Config) []poolBody {
	t.Helper()
	w := do(g5Handler(e, "strict", cfg, nil), "GET", "/plumbline/v1/pools", "", authBearer)
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/json; charset=utf-8" ||
		w.Header().Get("Link") != "" || w.Header().Get(HeaderNextCursor) != "" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	checkContract(t, opListPools, w)
	var raw []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, p := range raw {
		if len(p) != 10 {
			t.Fatalf("pool fields %v", p)
		}
		for _, k := range []string{"queues", "activeJobs", "configCheck", "caps", "depot"} {
			if p[k] == nil {
				t.Fatalf("%s is null: %v", k, p)
			}
		}
	}
	return decode[[]poolBody](t, w)
}

// Spec 7.4 "Pools": one object for each pool of the configuration, in the
// order of the YAML file; queues, class, image (from the configuration),
// exec, caps (with the defaults of Spec 9.2) and the effective depot
// switches (Spec 6.8: a global switch off turns the part off).
func TestPoolsConfiguration(t *testing.T) {
	e := newEnv(t)
	pools := readPoolsAnswer(t, e, poolsConfig())
	if len(pools) != 3 || pools[0].Name != "default" || pools[1].Name != "canary" || pools[2].Name != "exec" {
		t.Fatalf("pools %+v", pools)
	}
	d, c, x := pools[0], pools[1], pools[2]
	if strings.Join(d.Queues, ",") != "main,batch" || d.Class != "m" || d.Image != testImage || d.Exec ||
		d.Caps.MaxConcurrentJobs != 6 || d.Caps.JobTimeoutMinutes != 50 ||
		d.Depot.KV != "off" || !d.Depot.HTTP || !d.Depot.State || !d.Depot.MergeConfidence {
		t.Errorf("default %+v", d)
	}
	if len(c.Queues) != 0 || c.Class != "s" || c.Caps.MaxConcurrentJobs != 4 || c.Caps.JobTimeoutMinutes != 30 ||
		c.Depot.KV != "off" || !c.Depot.HTTP || c.Depot.State || c.Depot.MergeConfidence {
		t.Errorf("canary (defaults) %+v", c)
	}
	if strings.Join(x.Queues, ",") != "all" || x.Class != "l" || !x.Exec || x.Caps.MaxConcurrentJobs != 1 ||
		x.Depot.KV != "off" || x.Depot.HTTP || !x.Depot.State {
		t.Errorf("exec %+v", x)
	}
	for _, p := range pools {
		if p.RenovateVersion != nil || len(p.ActiveJobs) != 0 || p.ConfigCheck.State != "pending" ||
			p.ConfigCheck.ConfigChecksum != "" || p.ConfigCheck.Message != nil || p.ConfigCheck.FinishedAt != nil {
			t.Errorf("%s without rows: %+v", p.Name, p)
		}
	}
}

// Spec 7.4 "Pools": renovateVersion from pool_state; activeJobs are the
// claimed and later jobs of the pool by claimedAt, then jobId, with
// sizeClass and startedAt null before the start; configCheck uses the
// pool_check row of the pool_state checksum (an older row of another
// checksum does not count), else the newest pool_check row of the pool,
// else pending with "" (M3 critic addition C-13: never null). A pool_state
// row with the checksum "" answers pending.
func TestPoolsState(t *testing.T) {
	e := newEnv(t)
	seedPools(t, e)
	pools := readPoolsAnswer(t, e, poolsConfig())
	d, c, x := pools[0], pools[1], pools[2]
	if strOf(d.RenovateVersion) != "45.3.2" || c.RenovateVersion != nil || x.RenovateVersion != nil {
		t.Errorf("renovateVersion %s %s %s", strOf(d.RenovateVersion), strOf(c.RenovateVersion), strOf(x.RenovateVersion))
	}
	dc := d.ConfigCheck
	if dc.State != "passed" || dc.ConfigChecksum != poolSumA || strOf(dc.Message) != "INFO: Config validated successfully" ||
		strOf(dc.FinishedAt) != "2026-12-05T09:01:00.250Z" {
		t.Errorf("default configCheck %+v (the row of the pool_state checksum, not the newest)", dc)
	}
	cc := c.ConfigCheck
	if cc.State != "running" || cc.ConfigChecksum != poolSumD || cc.Message != nil || cc.FinishedAt != nil {
		t.Errorf("canary configCheck %+v (the newest pool_check row)", cc)
	}
	xc := x.ConfigCheck
	if xc.State != "pending" || xc.ConfigChecksum != "" || xc.Message != nil || xc.FinishedAt != nil {
		t.Errorf("exec configCheck %+v", xc)
	}
	if len(d.ActiveJobs) != 3 {
		t.Fatalf("default activeJobs %+v", d.ActiveJobs)
	}
	j0, j1, j2 := d.ActiveJobs[0], d.ActiveJobs[1], d.ActiveJobs[2]
	if j0.JobID != "00000000-0000-4000-8000-000000000001" || j0.Repository != "coderpunch/h3xinfra" || j0.State != "running" ||
		strOf(j0.SizeClass) != "m" || strOf(j0.StartedAt) != "2026-12-05T09:30:05.500Z" {
		t.Errorf("job 0 %+v", j0)
	}
	if j1.JobID != "00000000-0000-4000-8000-000000000002" || j2.JobID != "00000000-0000-4000-8000-000000000003" ||
		j1.State != "claimed" || j1.SizeClass != nil || j1.StartedAt != nil || j2.Repository != "coderpunch/plumbline" {
		t.Errorf("jobs 1 and 2 %+v %+v", j1, j2)
	}
	if len(c.ActiveJobs) != 0 || len(x.ActiveJobs) != 0 {
		t.Errorf("activeJobs of canary and exec %+v %+v", c.ActiveJobs, x.ActiveJobs)
	}
}

// Spec 7.4 and Spec 3.2.14: a database of schema 1 has no pool_state table;
// the API answers renovateVersion null, and configCheck uses the newest
// pool_check row of each pool.
func TestPoolsSchemaOne(t *testing.T) {
	e := newEnv(t)
	seedPools(t, e)
	e.Exec(t, `DROP TABLE plumbline.pool_state`)
	pools := readPoolsAnswer(t, e, poolsConfig())
	d, c, x := pools[0], pools[1], pools[2]
	for _, p := range pools {
		if p.RenovateVersion != nil {
			t.Errorf("%s: renovateVersion %s", p.Name, *p.RenovateVersion)
		}
	}
	if d.ConfigCheck.State != "failed" || d.ConfigCheck.ConfigChecksum != poolSumB || strOf(d.ConfigCheck.Message) != "invalid" {
		t.Errorf("default %+v", d.ConfigCheck)
	}
	if c.ConfigCheck.State != "running" || c.ConfigCheck.ConfigChecksum != poolSumD {
		t.Errorf("canary %+v", c.ConfigCheck)
	}
	if x.ConfigCheck.State != "passed" || x.ConfigCheck.ConfigChecksum != poolSumA {
		t.Errorf("exec %+v", x.ConfigCheck)
	}
	if len(d.ActiveJobs) != 3 {
		t.Errorf("activeJobs %+v", d.ActiveJobs)
	}
}

// Spec 7.4 and Spec 8.4: the pools read needs system and writes no audit
// row; a platform token gets 403 on it (M3 critic addition C-6).
func TestPoolsNeedSystem(t *testing.T) {
	e := newEnv(t)
	h := g5Handler(e, "strict", poolsConfig(), keyPrincipal(t, "3f9c0a7e5d1b2c48", "org:write@*", "repo:read@*/*"))
	w := do(h, "GET", "/plumbline/v1/pools", "", "Bearer x")
	wantError(t, w, 403, "")
	checkContract(t, opListPools, w)
	if n := e.Int(t, `SELECT count(*) FROM plumbline.audit_log`); n != 0 {
		t.Fatalf("%d audit rows", n)
	}
	h = g5Handler(e, "strict", poolsConfig(), keyPrincipal(t, "3f9c0a7e5d1b2c48", "system"))
	if w := do(h, "GET", "/plumbline/v1/pools", "", "Bearer x"); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}
