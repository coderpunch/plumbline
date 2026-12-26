package e2e

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/remediate/osvtest"
)

// osvUpstream serves the OSV export of npm (Spec 4.11.3) to the depot-http
// replicas and counts the requests of the export host.
type osvUpstream struct {
	mu    sync.Mutex
	npm   []byte
	calls int
}

func (o *osvUpstream) set(b []byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.npm = b
}

func (o *osvUpstream) requests() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.calls
}

func (o *osvUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Host != "osv-vulnerabilities.storage.googleapis.com" {
		http.NotFound(w, r)
		return
	}
	o.mu.Lock()
	o.calls++
	b := o.npm
	o.mu.Unlock()
	if r.URL.Path != "/npm/all.zip" || b == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	_, _ = w.Write(b)
}

// remediateYAML turns on the remediate scheduler (Spec 4.11.2) with a long
// spread, so that no remediate job is due during the test.
const remediateYAML = "api:\n  enabled: true\n  enableSystem: true\n  enableExtension: true\n  enableReporting: true\n" +
	"  betaPackagesEnabled: true\nschedulers:\n  remediate:\n    enabled: true\n    minSeverity: HIGH\n    spread: 1h\n"

// advisory is an OSV record of npm for the package with the severity of
// the GitHub database and the modified time.
func advisory(id, pkg, severity string, modified time.Time) map[string]any {
	return map[string]any{
		"schema_version": "1.6.0", "id": id,
		"modified":  modified.UTC().Format(time.RFC3339Nano),
		"published": modified.UTC().Format(time.RFC3339Nano),
		"affected": []any{map[string]any{"package": map[string]any{"ecosystem": "npm", "name": pkg},
			"ranges": []any{map[string]any{"type": "SEMVER", "events": []any{map[string]any{"introduced": "0"}, map[string]any{"fixed": "4.17.21"}}}}}},
		"database_specific": map[string]any{"severity": severity},
	}
}

// waitTask waits until no task of the action is open and returns the
// number of task_history rows of the action with the result.
func (f *fleet) waitTaskAction(action string, limit time.Duration) {
	f.t.Helper()
	eventually(f.t, limit, "tasks "+action+" done", func() bool {
		return f.count(`SELECT count(*) FROM plumbline.task WHERE action = $1`, action) == 0
	})
}

func (f *fleet) addScanTask() {
	f.t.Helper()
	f.exec(`INSERT INTO plumbline.task (executor, type, action, reason, priority, dedup_key)
VALUES ('api', 'internal', 'remediate-scan', 'test', 50, 'remediate-scan')`)
	f.exec(`SELECT pg_notify('plumbline_tasks', 'api')`)
}

// securityAdvisory sends a signed security_advisory delivery and waits
// until the inbox map ran (Spec 4.5.4 row 43).
func (f *fleet) securityAdvisory(hook *running, delivery string) string {
	f.t.Helper()
	body := []byte(`{"action":"published","security_advisory":{"ghsa_id":"GHSA-it24-hook","severity":"high"}}`)
	if c := f.deliver(hook, "security_advisory", delivery, body); c != http.StatusAccepted {
		f.t.Fatalf("security_advisory %s: %d", delivery, c)
	}
	var result string
	eventually(f.t, 30*time.Second, "inbox row "+delivery, func() bool {
		r, _ := f.scalar(`SELECT coalesce(result, '') FROM plumbline.webhook_inbox WHERE delivery_id = $1`, delivery).(string)
		result = r
		return r != ""
	})
	return result
}

// TestIT24RemediateScan is IT-24 (Spec 4.11; FR-SUB-001, FR-SUB-002,
// FR-SUB-007): the remediate-scan task of the api task runner reads the OSV
// export of npm through the in-process depot-http (the mirror client of
// plumbline-api, Spec 4.11.3) from the test upstream (the osvtest builder,
// Spec 13.1.3):
//   - the first scan writes the watermark only and does not fetch;
//   - an export that is not a zip fails the run (result failed);
//   - the OSV fixture of testdata (a CRITICAL lodash record, Spec 13.1.3)
//     after the watermark enqueues a remediate job at priority 85 with
//     requested_by system:remediate-scan, trigger_ref the first matching
//     advisory at or above the minimum and not_before inside the spread,
//     and sets vulnerable_at for the enabled repository that uses lodash;
//     the disabled repository is skipped;
//   - a signed security_advisory delivery adds the remediate-scan task with
//     the dedup key of the scheduler: a pending task takes no second row;
//   - plumbline_remediate_scans_total counts each result.
//
// The tenant without the scheduler is TestIT24RemediateScanOff.
func TestIT24RemediateScan(t *testing.T) {
	t.Parallel()
	up := &osvUpstream{}
	d := newDepotFleet(t, depotOptions{fleetOptions: fleetOptions{YAML: remediateYAML}, HTTP: true, Upstream: up.ServeHTTP})
	ctrl, api, hook := d.startDepot()
	d.waitPoolCheck()
	s := script{PackageFiles: lodashFiles}
	for _, r := range []struct {
		id   int64
		name string
	}{{repoAppID, repoApp}, {repoLibID, repoLib}} {
		id, _ := d.pushJob(hook, r.id, r.name, "it24-"+r.name[len(org)+1:], s)
		if h := d.historyOf(id, 90*time.Second); h.Outcome != "success" {
			t.Fatalf("job of %s: outcome %s", r.name, h.Outcome)
		}
		d.waitIngested(id, 60*time.Second)
	}
	// The controller stops: its scheduler adds no remediate-scan fire and
	// its dispatcher starts no remediate job; the scans run from the tasks
	// that the test adds.
	d.stopRole(ctrl)
	d.exec(`UPDATE plumbline.repo SET enabled = false, disabled_reason = 'rule' WHERE full_name = $1`, repoLib)

	// The first scan: the watermark only, no fetch.
	start := time.Now()
	d.addScanTask()
	d.waitTaskAction("remediate-scan", 60*time.Second)
	if n := d.count(`SELECT count(*) FROM plumbline.remediate_ecosystem WHERE ecosystem = 'npm' AND last_modified_seen >= $1`, start.Add(-time.Minute)); n != 1 {
		t.Fatalf("watermark rows of npm after the first scan: %d, want 1", n)
	}
	if up.requests() != 0 {
		t.Errorf("the first scan fetched the export %d times", up.requests())
	}
	if n := d.count(`SELECT count(*) FROM plumbline.job WHERE reason = 'remediate'`); n != 0 {
		t.Errorf("the first scan enqueued %d remediate jobs", n)
	}

	// An export that is not a zip: the run fails (Spec 4.11.3 step 4).
	up.set([]byte("NOT-A-ZIP"))
	d.addScanTask()
	eventually(t, 60*time.Second, "a failed scan", func() bool {
		v, _ := metricValue(api.metrics(t), "plumbline_remediate_scans_total", `result="failed"`)
		return v >= 1
	})
	d.exec(`DELETE FROM plumbline.task WHERE action = 'remediate-scan'`)
	if c, b := apiCall(t, api, http.MethodPost, "/plumbline/v1/depot/purge", `{"host":"osv-vulnerabilities.storage.googleapis.com"}`, systemAuth); c != http.StatusOK {
		t.Fatalf("purge of the export host: %d %s", c, b)
	}

	// The OSV fixture of Spec 13.1.3 (internal/remediate/osvtest/testdata
	// with its SOURCE file), moved after the watermark: its CRITICAL lodash
	// record GHSA-crit-v4-FIXTURE matches coderpunch/app. A MODERATE lodash
	// record (below the minimum HIGH) comes first in archive order, so a
	// scan that ignored the minimum would take it as trigger_ref.
	now := time.Now()
	fixture := osvtest.Load("npm")
	export := osvtest.New().AddRecord(advisory("GHSA-it24-moderate", "lodash", "MODERATE", now))
	for _, name := range fixture.Names {
		export.Add(name, fixture.Entries[name])
	}
	up.set(export.SetModified(now).Zip())
	enq := time.Now()
	d.addScanTask()
	d.waitTaskAction("remediate-scan", 60*time.Second)
	appID, libID := d.repoID(repoApp), d.repoID(repoLib)
	var (
		prio      int
		ref, by   string
		notBefore time.Time
	)
	if err := d.admin.QueryRow(t.Context(), `SELECT priority, coalesce(trigger_ref, ''), coalesce(requested_by, ''), not_before
  FROM plumbline.job WHERE repo_id = $1 AND reason = 'remediate'`, appID).Scan(&prio, &ref, &by, &notBefore); err != nil {
		t.Fatalf("remediate job of %s: %v", repoApp, err)
	}
	if prio != 85 || ref != "GHSA-crit-v4-FIXTURE" || by != "system:remediate-scan" {
		t.Errorf("remediate job: priority %d trigger_ref %q requested_by %q, want 85 GHSA-crit-v4-FIXTURE system:remediate-scan (Spec 4.11.3)",
			prio, ref, by)
	}
	if notBefore.Before(enq.Add(-5*time.Second)) || notBefore.After(time.Now().Add(time.Hour+5*time.Second)) {
		t.Errorf("not_before %s outside the spread of 1h from %s", notBefore, enq)
	}
	if n := d.count(`SELECT count(*) FROM plumbline.repo WHERE id = $1 AND vulnerable_at IS NOT NULL`, appID); n != 1 {
		t.Error("vulnerable_at of coderpunch/app is not set")
	}
	if n := d.count(`SELECT count(*) FROM plumbline.job WHERE repo_id = $1`, libID); n != 0 {
		t.Errorf("the disabled repository has %d jobs", n)
	}
	if n := d.count(`SELECT count(*) FROM plumbline.job WHERE reason = 'remediate'`); n != 1 {
		t.Errorf("%d remediate jobs, want 1", n)
	}
	m := api.metrics(t)
	for res, want := range map[string]float64{"first-scan": 1, "success": 1} {
		if v, _ := metricValue(m, "plumbline_remediate_scans_total", fmt.Sprintf("result=%q", res)); v != want {
			t.Errorf("plumbline_remediate_scans_total{result=%q} %v, want %v", res, v, want)
		}
	}

	// security_advisory: the task of the webhook has the dedup key of the
	// scheduler; with a pending task of that key, two deliveries add no row.
	d.exec(`INSERT INTO plumbline.task (executor, type, action, reason, priority, dedup_key, not_before)
VALUES ('api', 'internal', 'remediate-scan', 'cron', 50, 'remediate-scan', now() + interval '1 hour')`)
	for _, id := range []string{"it24-advisory-1", "it24-advisory-2"} {
		if r := d.securityAdvisory(hook, id); r != "mapped" {
			t.Errorf("security_advisory %s: inbox result %s, want mapped", id, r)
		}
	}
	if n := d.count(`SELECT count(*) FROM plumbline.task WHERE action = 'remediate-scan'`); n != 1 {
		t.Errorf("%d remediate-scan tasks after two deliveries with a pending task, want 1", n)
	}
	// Without a pending task, a delivery adds one task (reason webhook).
	d.exec(`DELETE FROM plumbline.task WHERE action = 'remediate-scan'`)
	d.securityAdvisory(hook, "it24-advisory-3")
	eventually(t, 60*time.Second, "the task of the delivery ran", func() bool {
		return d.count(`SELECT count(*) FROM plumbline.task_history WHERE action = 'remediate-scan' AND reason = 'webhook'`) >= 1
	})
}

// TestIT24RemediateScanOff is the tenant part of IT-24 (Spec 4.11.2, Spec
// 4.5.4 row 43): with the global switch on and the scheduler off for the
// only tenant, the remediate scheduler is off for every tenant, so the
// scheduler has no remediate-scan fire: the state sync of the controller
// (Spec 3.4.5) writes the value off to the scheduler_state row
// remediate-scan. A signed security_advisory delivery is ignored and adds
// no task.
func TestIT24RemediateScanOff(t *testing.T) {
	t.Parallel()
	f := newFleet(t, fleetOptions{YAML: remediateYAML, Tenant: "remediate:\n  enabled: false\n"})
	_, _, hook := f.startAll()
	// The value, not the absence of a task: the default cron "15 * * * *"
	// of schedulers.remediate.cron fires once an hour, and the first check
	// of a term skips a fire before configured_at (Spec 3.4.5), so a
	// scheduler that wrongly stayed on adds no task during the test. Nor
	// next_fire_at: only a recorded fire writes it (Spec 3.4.4). The wait
	// for the row also fails when the controller drops the entry.
	eventually(t, 60*time.Second, "the scheduler_state row remediate-scan", func() bool {
		return f.count(`SELECT count(*) FROM plumbline.scheduler_state WHERE name = 'remediate-scan'`) == 1
	})
	if c, _ := f.scalar(`SELECT cron FROM plumbline.scheduler_state WHERE name = 'remediate-scan'`).(string); c != "off" {
		t.Errorf("scheduler_state.cron of remediate-scan %q with the scheduler off for every tenant, want off (Spec 4.11.2)", c)
	}
	if r := f.securityAdvisory(hook, "it24-off-1"); r != "ignored" {
		t.Errorf("security_advisory with the scheduler off: inbox result %s, want ignored", r)
	}
	if n := f.count(`SELECT count(*) FROM plumbline.task WHERE action = 'remediate-scan'`) +
		f.count(`SELECT count(*) FROM plumbline.task_history WHERE action = 'remediate-scan'`); n != 0 {
		t.Errorf("%d remediate-scan tasks with the scheduler off", n)
	}
}
