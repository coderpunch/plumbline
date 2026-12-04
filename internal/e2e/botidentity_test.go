package e2e

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	ghfake "github.com/coderpunch/plumbline/internal/testfake/github"
)

// TestBotIdentityRebuildsChecksum covers D-5 (Spec 5.16.2, Spec 4.1.2 step
// 3): the controller starts while the App has no installation, so the bot
// user ID is unknown and the pool checksum holds the bot without its ID.
// App Sync later finds the installation and stores the bot user ID; the
// controller rebuilds the pool checksums in the same term (the wiring
// OnBot of appsync), the config-check gate waits for the check of the new
// checksum, D-4 removes the row of the old checksum, and a job then runs.
func TestBotIdentityRebuildsChecksum(t *testing.T) {
	t.Parallel()
	f := newFleet(t, fleetOptions{Installations: []ghfake.Installation{}})
	f.start("controller-0", config.RoleController, nil)
	api := f.start("api-0", config.RoleAPI, nil)
	hook := f.start("webhook-0", config.RoleWebhook, nil)
	f.sim.setJobAPI(api.addr("job-api"))

	checksum := func(state string) string {
		var sum string
		_ = f.admin.QueryRow(context.Background(), `SELECT config_checksum FROM plumbline.pool_check
 WHERE pool = $1 AND ($2 = '' OR state = $2) ORDER BY created_at DESC LIMIT 1`, defaultPoolName, state).Scan(&sum)
		return sum
	}
	// The first check: the bot without its user ID.
	eventually(t, 60*time.Second, "the check of the first checksum", func() bool { return checksum("passed") != "" })
	c1 := checksum("passed")
	if id := f.scalar(`SELECT bot_user_id FROM plumbline.platform`); id != nil {
		t.Fatalf("bot_user_id %v without an installation, want NULL", id)
	}

	// The App gets its installation; App Sync stores the bot user ID.
	f.gh.AddInstallation(defaultInstallations()[0])
	f.exec(`INSERT INTO plumbline.task (executor, type, action, reason, priority) VALUES ('controller', 'internal', 'app-sync', 'test', 80)`)
	f.exec(`NOTIFY plumbline_tasks, 'controller'`)
	eventually(t, 60*time.Second, "the bot user ID in the platform row", func() bool {
		id, _ := f.scalar(`SELECT bot_user_id FROM plumbline.platform`).(int64)
		return id == f.gh.BotUserID()
	})

	// D-5: a new checksum for the pool; D-4: the row of the old checksum goes.
	eventually(t, 60*time.Second, "a pool_check row of a new checksum", func() bool {
		c := checksum("")
		return c != "" && c != c1
	})
	c2 := checksum("")
	eventually(t, 60*time.Second, "the check of the new checksum passed", func() bool {
		return f.count(`SELECT count(*) FROM plumbline.pool_check WHERE pool = $1 AND config_checksum = $2 AND state = 'passed'`,
			defaultPoolName, c2) == 1
	})
	eventually(t, 60*time.Second, "D-4 removes the row of the old checksum", func() bool {
		return f.count(`SELECT count(*) FROM plumbline.pool_check WHERE config_checksum = $1`, c1) == 0
	})

	// A job runs once the check of the new checksum passed, and not before.
	push := pushBody(t, repoAppID, repoApp, "main", "2222222222222222222222222222222222222222", human, "go.mod")
	if c := f.deliver(hook, "push", "push-bot-1", push); c != http.StatusAccepted {
		t.Fatalf("POST /webhook: %d", c)
	}
	jobID := f.jobOf(repoApp, 30*time.Second)
	if h := f.historyOf(jobID, 90*time.Second); h.Outcome != "success" {
		t.Errorf("history %+v", h)
	}
	var early int
	if err := f.admin.QueryRow(context.Background(), `SELECT count(*) FROM plumbline.job_attempt a, plumbline.pool_check c
 WHERE a.job_id = $1 AND c.pool = $2 AND c.config_checksum = $3 AND a.claimed_at < c.finished_at`,
		jobID, defaultPoolName, c2).Scan(&early); err != nil {
		t.Fatal(err)
	}
	if early != 0 {
		t.Error("the job was claimed before the check of the new checksum passed")
	}
}
