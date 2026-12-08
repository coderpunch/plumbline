package e2e

import (
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/model"
)

// orgAggregate is the org_aggregate row of coderpunch without updated_at.
func (f *fleet) orgAggregate() string {
	f.t.Helper()
	s, _ := f.scalar(`SELECT row(a.repo_counts, a.status_counts, a.pr_counts, a.libyears)::text
  FROM plumbline.org_aggregate a JOIN plumbline.org o ON o.id = a.org_id WHERE o.name = $1`, org).(string)
	return s
}

// TestRollupRepairAssembly is the repair part of IT-16 (Spec 7.6
// "LibYears", Spec 3.3.7, Spec 3.6.4; FR-RPT-003; Design choice M3 Q-67):
// two jobs end through the finalize of the controller and the ingest of
// plumbline-api, which keep org_aggregate current. A run of the controller
// task rollup-repair after a drift of the row gives the same row again.
func TestRollupRepairAssembly(t *testing.T) {
	t.Parallel()
	f := newFleet(t, fleetOptions{})
	_, _, hook := f.startAll()
	f.waitPoolCheck()
	for _, r := range []struct {
		id   int64
		name string
	}{{repoAppID, repoApp}, {repoLibID, repoLib}} {
		id, _ := f.pushJob(hook, r.id, r.name, "it16-"+r.name, script{})
		if h := f.historyOf(id, 90*time.Second); h.Outcome != "success" {
			t.Fatalf("job of %s: outcome %s", r.name, h.Outcome)
		}
		f.waitIngested(id, 60*time.Second)
	}
	live := f.orgAggregate()
	if live == "" || !strings.Contains(live, "activated") {
		t.Fatalf("org_aggregate after the jobs: %q", live)
	}

	// A drift of the row (for example a lost update): the repair task of
	// the controller computes it again from the checked columns.
	f.exec(`UPDATE plumbline.org_aggregate SET repo_counts = '{}', status_counts = '{}', pr_counts = '{}', libyears = '{}'`)
	id := f.fireTask(model.TaskRollupRepair)
	eventually(t, 60*time.Second, "task rollup-repair "+id, func() bool {
		return f.count(`SELECT count(*) FROM plumbline.task_history WHERE id = $1 AND result = 'success'`, id) == 1
	})
	if got := f.orgAggregate(); got != live {
		t.Errorf("org_aggregate after rollup-repair differs from the row of finalize and ingest:\nlive   %s\nrepair %s", live, got)
	}
}
