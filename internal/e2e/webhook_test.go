package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	ghfake "github.com/coderpunch/plumbline/internal/testfake/github"
)

const (
	repoSvc   = "coderpunch/svc"
	repoSvcID = 557
	repoWeb   = "coderpunch/web"
	repoWebID = 558
)

func fourRepos() []ghfake.Installation {
	in := defaultInstallations()
	in[0].Repos = append(in[0].Repos,
		ghfake.Repo{ID: repoSvcID, FullName: repoSvc, DefaultBranch: "main", Private: true},
		ghfake.Repo{ID: repoWebID, FullName: repoWeb, DefaultBranch: "main", Private: true})
	return in
}

// inboxRow is the result of one webhook_inbox row once the inbox map ran.
type inboxRow struct {
	Result, Action, Error *string
	Jobs                  *int
}

func (f *fleet) inboxResult(id string) inboxRow {
	f.t.Helper()
	var r inboxRow
	eventually(f.t, 30*time.Second, "the inbox map of "+id, func() bool {
		err := f.admin.QueryRow(context.Background(), `SELECT result, action, error, jobs_enqueued FROM plumbline.webhook_inbox
WHERE delivery_id = $1 AND processed_at IS NOT NULL`, id).Scan(&r.Result, &r.Action, &r.Error, &r.Jobs)
		return err == nil
	})
	return r
}

type jobRow struct {
	ID, Reason string
	Priority   int
	NotBefore  time.Time
	Trigger    *string
}

func (f *fleet) jobsOf(repo string) []jobRow {
	f.t.Helper()
	rows, err := f.admin.Query(context.Background(), `SELECT j.id::text, j.reason, j.priority, j.not_before, j.trigger_ref
  FROM plumbline.job j JOIN plumbline.repo r ON r.id = j.repo_id WHERE r.full_name = $1 ORDER BY j.added_at`, repo)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	var out []jobRow
	for rows.Next() {
		var j jobRow
		if err := rows.Scan(&j.ID, &j.Reason, &j.Priority, &j.NotBefore, &j.Trigger); err != nil {
			f.t.Fatal(err)
		}
		out = append(out, j)
	}
	return out
}

// startIntake starts the controller (App Sync at the start, dispatch off),
// the api role and the webhook role.
func (f *fleet) startIntake() (api, hook *running) {
	f.env["PLUMBLINE_DISPATCH_ENABLED"] = "false"
	f.start("controller-0", config.RoleController, nil)
	eventually(f.t, 30*time.Second, "App Sync at the start", func() bool {
		return f.count(`SELECT count(*) FROM plumbline.repo`) > 0
	})
	api = f.start("api-0", config.RoleAPI, nil)
	hook = f.start("webhook-0", config.RoleWebhook, nil)
	return api, hook
}

// TestPlatformRow: Spec 4.1.2 step 3 (and Spec 4.5.2: "The API role reads
// the bot identity from the platform row that the controller writes"): at
// the start the controller leader writes the platform row with the bot
// identity. The inbox map (the bot rules of Spec 4.5.3 and 4.5.6), the last
// valid webhook time (Spec 7.3.8) and the redelivery cursor (Spec 4.2.6)
// need this row.
func TestPlatformRow(t *testing.T) {
	t.Parallel()
	f := newFleet(t, fleetOptions{})
	f.start("controller-0", config.RoleController, nil)
	eventually(t, 30*time.Second, "App Sync at the start", func() bool {
		return f.count(`SELECT count(*) FROM plumbline.repo`) > 0
	})
	var typ, endpoint string
	var botID *int64
	var botLogin *string
	err := f.admin.QueryRow(context.Background(), `SELECT type, endpoint, bot_user_id, bot_login FROM plumbline.platform WHERE id = 1`).
		Scan(&typ, &endpoint, &botID, &botLogin)
	if err != nil {
		t.Fatalf("the platform row after the start of the controller: %v", err)
	}
	if typ != "github" || endpoint != f.gh.Endpoint() || deref(botID) != f.gh.BotUserID() || deref(botLogin) != f.gh.BotLogin() {
		t.Errorf("platform row %s %s bot %v %v", typ, endpoint, deref(botID), deref(botLogin))
	}
}

// TestWebhookSignature is ST-01 (Spec 4.5.1 step 2, FR-HOOK-002, FR-HOOK-003):
// a delivery with a false signature and a delivery without a signature each
// get 401 and no inbox row.
func TestWebhookSignature(t *testing.T) {
	t.Parallel()
	f := newFleet(t, fleetOptions{})
	hook := f.start("webhook-0", config.RoleWebhook, nil)
	body := pushBody(t, repoAppID, repoApp, "main", "abc", human, "go.mod")
	cases := []struct {
		name, sig string
	}{
		{"false signature", ghfake.Sign([]byte("not-the-secret-0123456789abcdef"), body)},
		{"signature of another body", ghfake.Sign([]byte(webhookSecret), append(body, ' '))},
		{"absent signature", ""},
	}
	for i, c := range cases {
		id := fmt.Sprintf("st01-%d", i)
		req := ghfake.SignedWebhook(t, "http://"+hook.addr("api")+"/webhook", []byte(webhookSecret), "push", id, body)
		if c.sig == "" {
			req.Header.Del("X-Hub-Signature-256")
		} else {
			req.Header.Set("X-Hub-Signature-256", c.sig)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: %d, want 401", c.name, resp.StatusCode)
		}
		if n := f.count(`SELECT count(*) FROM plumbline.webhook_inbox WHERE delivery_id = $1`, id); n != 0 {
			t.Errorf("%s: %d inbox rows, want none", c.name, n)
		}
	}
	if n := f.count(`SELECT count(*) FROM plumbline.webhook_inbox`); n != 0 {
		t.Errorf("inbox rows %d, want 0", n)
	}
	// The control: the good signature gets in.
	if c := f.deliver(hook, "push", "st01-good", body); c != http.StatusAccepted {
		t.Errorf("good delivery: %d", c)
	}
}

// TestWebhookReplay is ST-02 (Spec 4.5.1, FR-HOOK-002): one delivery ID sent
// two times gives one inbox row.
func TestWebhookReplay(t *testing.T) {
	t.Parallel()
	f := newFleet(t, fleetOptions{})
	hook := f.start("webhook-0", config.RoleWebhook, nil)
	body := pushBody(t, repoAppID, repoApp, "main", "abc", human, "go.mod")
	first := f.deliver(hook, "push", "st02-1", body)
	second := f.deliver(hook, "push", "st02-1", body)
	if first != http.StatusAccepted || (second != http.StatusAccepted && second != http.StatusOK) {
		t.Errorf("answers %d and %d", first, second)
	}
	if n := f.count(`SELECT count(*) FROM plumbline.webhook_inbox WHERE delivery_id = 'st02-1'`); n != 1 {
		t.Errorf("inbox rows %d, want 1", n)
	}
}

// lastValid reads webhooks.lastValidWebhookReceived of GET /system/v1/status.
func lastValid(t *testing.T, api *running) *time.Time {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, "http://"+api.addr("api")+"/system/v1/status", nil)
	req.Header.Set("Authorization", "Bearer "+serverSecret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /system/v1/status: %d %s", resp.StatusCode, b)
	}
	var s struct {
		Webhooks struct {
			LastValid *time.Time `json:"lastValidWebhookReceived"`
		} `json:"webhooks"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatalf("status body %s: %v", b, err)
	}
	return s.Webhooks.LastValid
}

const apiYAML = "api:\n  enabled: true\n  enableSystem: true\n  enableExtension: true\n"

// TestWebhookToJob is IT-07 (Spec 4.5): the ported prototype scenarios
// (wrong signature, bot skipped by ID, check suite trigger) plus the
// debounce and the last valid webhook time. The job run and its history row
// are TestHappyPath; ST-01 covers the signature in detail. Dispatch is off,
// so the jobs stay pending and their rows can be read.
func TestWebhookToJob(t *testing.T) {
	t.Parallel()
	f := newFleet(t, fleetOptions{Installations: fourRepos(), YAML: apiYAML})
	api, hook := f.startIntake()
	botID := f.gh.BotUserID()

	t.Run("last valid webhook time", func(t *testing.T) {
		if lv := lastValid(t, api); lv != nil {
			t.Fatalf("lastValidWebhookReceived %v before any delivery, want null", lv)
		}
		// A wrong signature is not a valid webhook (Spec 4.5.1).
		req := ghfake.SignedWebhook(t, "http://"+hook.addr("api")+"/webhook", []byte("wrong-secret-0123456789abcdefghij"),
			"ping", "it07-bad", []byte(`{"zen":"z","hook_id":1}`))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("wrong signature: %d", resp.StatusCode)
		}
		time.Sleep(500 * time.Millisecond)
		if lv := lastValid(t, api); lv != nil {
			t.Errorf("lastValidWebhookReceived %v after a wrong signature, want null", lv)
		}
		before := time.Now().Add(-time.Second)
		if c := f.deliver(hook, "ping", "it07-ping", []byte(`{"zen":"z","hook_id":1}`)); c != http.StatusAccepted {
			t.Fatalf("ping: %d", c)
		}
		if r := f.inboxResult("it07-ping"); deref(r.Result) != "ignored" {
			t.Errorf("ping result %v", deref(r.Result))
		}
		eventually(t, 10*time.Second, "lastValidWebhookReceived", func() bool {
			lv := lastValid(t, api)
			return lv != nil && lv.After(before) && lv.Before(time.Now().Add(time.Second))
		})
	})

	t.Run("bot skipped by ID", func(t *testing.T) {
		// Spec 4.5.3: the sender is the bot if its user ID equals the bot
		// user ID; the login does not matter then. A bot push to a bot
		// branch is row 23 (no job, Spec 4.5.6).
		renamed := map[string]any{"login": "renamed-login", "id": botID, "type": "Bot"}
		f.deliver(hook, "push", "it07-bot", pushBody(t, repoLibID, repoLib, "renovate/lodash", "b1", renamed, "go.mod"))
		if r := f.inboxResult("it07-bot"); deref(r.Result) != "ignored" || len(f.jobsOf(repoLib)) != 0 {
			t.Errorf("bot push: %v %v, jobs %v", deref(r.Result), deref(r.Error), f.jobsOf(repoLib))
		}
		// The control: a push of a human to the bot branch is row 22, pr-update.
		f.deliver(hook, "push", "it07-human", pushBody(t, repoLibID, repoLib, "renovate/lodash", "b2", human, "go.mod"))
		if r := f.inboxResult("it07-human"); deref(r.Result) != "mapped" {
			t.Errorf("push of a human: %v %v", deref(r.Result), deref(r.Error))
		}
		if js := f.jobsOf(repoLib); len(js) != 1 || js[0].Reason != "pr-update" || deref(js[0].Trigger) != "it07-human" {
			t.Errorf("jobs of lib %+v", js)
		}
	})

	t.Run("login does not decide with a known bot ID", func(t *testing.T) {
		// Spec 4.5.3: "A sender is the bot if its user ID equals the bot
		// user ID. Without a bot user ID, the login decides." The bot ID is
		// known, so a sender with the bot login and another ID is not the
		// bot: its push to a bot branch is row 22 (pr-update).
		lookalike := map[string]any{"login": f.gh.BotLogin(), "id": botID + 1000, "type": "User"}
		f.deliver(hook, "push", "it07-lookalike", pushBody(t, repoWebID, repoWeb, "renovate/lodash", "b3", lookalike, "go.mod"))
		if r := f.inboxResult("it07-lookalike"); deref(r.Result) != "mapped" {
			t.Errorf("push of the look-alike: %v %v, want mapped (row 22)", deref(r.Result), deref(r.Error))
		}
		if js := f.jobsOf(repoWeb); len(js) != 1 || js[0].Reason != "pr-update" {
			t.Errorf("jobs of web %+v, want one pr-update", js)
		}
	})

	t.Run("check suite", func(t *testing.T) {
		// Row 38: a passing suite on a branch of repo_report.automerge_branches.
		f.exec(`INSERT INTO plumbline.repo_report (repo_id, job_id, automerge_branches)
SELECT id, gen_random_uuid(), '{renovate/automerge-me}' FROM plumbline.repo WHERE full_name = $1`, repoSvc)
		suite := func(branch, conclusion string) []byte {
			return mustJSON(t, map[string]any{"action": "completed",
				"check_suite":  map[string]any{"head_branch": branch, "conclusion": conclusion},
				"repository":   repoObj(repoSvcID, repoSvc),
				"installation": instObj(), "sender": human})
		}
		f.deliver(hook, "check_suite", "it07-cs-fail", suite("renovate/automerge-me", "failure"))
		f.deliver(hook, "check_suite", "it07-cs-other", suite("renovate/other", "success"))
		f.deliver(hook, "check_suite", "it07-cs", suite("renovate/automerge-me", "success"))
		for _, id := range []string{"it07-cs-fail", "it07-cs-other"} {
			if r := f.inboxResult(id); deref(r.Result) != "ignored" {
				t.Errorf("%s: %v", id, deref(r.Result))
			}
		}
		if r := f.inboxResult("it07-cs"); deref(r.Result) != "mapped" {
			t.Errorf("passing suite: %v %v", deref(r.Result), deref(r.Error))
		}
		if js := f.jobsOf(repoSvc); len(js) != 1 || js[0].Reason != "automerge" || deref(js[0].Trigger) != "it07-cs" {
			t.Errorf("jobs of svc %+v", js)
		}
	})

	t.Run("debounce", func(t *testing.T) {
		// Spec 4.5.5: not_before = now + webhook.debounce (1 s here); a
		// burst merges into one entry, the earlier not_before wins.
		start := time.Now()
		f.deliver(hook, "push", "it07-d1", pushBody(t, repoAppID, repoApp, "main", "d1", human, "go.mod"))
		f.inboxResult("it07-d1")
		f.deliver(hook, "push", "it07-d2", pushBody(t, repoAppID, repoApp, "main", "d2", human, "go.sum"))
		f.inboxResult("it07-d2")
		js := f.jobsOf(repoApp)
		if len(js) != 1 || js[0].Reason != "main-commit" {
			t.Fatalf("jobs of app %+v, want one main-commit entry", js)
		}
		var recv time.Time
		if err := f.admin.QueryRow(context.Background(), `SELECT received_at FROM plumbline.webhook_inbox WHERE delivery_id = 'it07-d1'`).
			Scan(&recv); err != nil {
			t.Fatal(err)
		}
		if nb := js[0].NotBefore; nb.Before(recv.Add(time.Second-50*time.Millisecond)) || nb.After(time.Now().Add(time.Second)) || nb.Before(start) {
			t.Errorf("not_before %v, received %v: want about received + 1 s", nb, recv)
		}
		if deref(js[0].Trigger) != "it07-d1" {
			t.Errorf("trigger_ref %v, want the first delivery", deref(js[0].Trigger))
		}
	})
}

var suspectRe = regexp.MustCompile(`(?m)^plumbline_suspect_push_total(?:\{[^}]*\})? ([0-9.e+]+)$`)

func suspectCount(t *testing.T, api *running) float64 {
	t.Helper()
	m := suspectRe.FindStringSubmatch(api.metrics(t))
	if m == nil {
		t.Fatalf("no plumbline_suspect_push_total in the metrics of plumbline-api")
	}
	v, _ := strconv.ParseFloat(m[1], 64)
	return v
}

// TestSuspectPush is the suspect push part of IT-07 (Spec 4.5.2, Spec 11.14
// TM-28): a direct push of the bot to the default branch counts in
// plumbline_suspect_push_total after the second check (60 s); a push whose
// after commit is the merge commit of a merged bot pull request does not
// count, in both orders of the two deliveries.
func TestSuspectPush(t *testing.T) {
	t.Parallel()
	f := newFleet(t, fleetOptions{Installations: fourRepos()})
	api, hook := f.startIntake()
	bot := f.botSender()
	closed := func(repoID int64, full, sha string) []byte {
		return mustJSON(t, map[string]any{"action": "closed",
			"pull_request": map[string]any{"number": 3, "user": bot, "head": map[string]any{"ref": "renovate/lodash"},
				"state": "closed", "merged": true, "merge_commit_sha": sha},
			"repository": repoObj(repoID, full), "installation": instObj(), "sender": human})
	}
	// 1. A direct bot push: suspect.
	f.deliver(hook, "push", "sp-direct", pushBody(t, repoAppID, repoApp, "main", "aaaa", bot, "go.mod"))
	// 2. The merged bot pull request first, then its merge commit.
	f.deliver(hook, "pull_request", "sp-pr-first", closed(repoLibID, repoLib, "bbbb"))
	f.inboxResult("sp-pr-first")
	f.deliver(hook, "push", "sp-push-second", pushBody(t, repoLibID, repoLib, "main", "bbbb", bot, "go.mod"))
	// 3. The merge commit first, then the merged pull request (before the second check).
	f.deliver(hook, "push", "sp-push-first", pushBody(t, repoSvcID, repoSvc, "main", "cccc", bot, "go.mod"))
	f.inboxResult("sp-push-first")
	f.deliver(hook, "pull_request", "sp-pr-second", closed(repoSvcID, repoSvc, "cccc"))
	for _, id := range []string{"sp-direct", "sp-push-second", "sp-push-first", "sp-pr-second"} {
		if r := f.inboxResult(id); deref(r.Result) == "failed" {
			t.Errorf("%s failed: %v", id, deref(r.Error))
		}
	}
	// The first check finds no merge for the direct push; it counts only
	// after the second check.
	time.Sleep(2 * time.Second)
	if got := suspectCount(t, api); got != 0 {
		t.Errorf("suspect pushes %v before the second check, want 0", got)
	}
	eventually(t, 90*time.Second, "the second check of the direct bot push", func() bool { return suspectCount(t, api) >= 1 })
	time.Sleep(3 * time.Second) // the second checks of the other pushes ran at about the same time
	if got := suspectCount(t, api); got != 1 {
		t.Errorf("suspect pushes %v, want 1 (only the direct push)", got)
	}
}

// fireAppSync inserts the task of a cron fire of the scheduler app-sync, as
// the scheduler of the leader does at the fire time (Spec 3.4.4, Spec 4.2.1):
// the periodic App Sync with the redelivery of Spec 4.2.6. The test moves
// the clock to the next fire this way, without a wait for the cron.
func (f *fleet) fireAppSync() string {
	f.t.Helper()
	var id string
	if err := f.admin.QueryRow(context.Background(), `INSERT INTO plumbline.task (executor, type, action, reason, priority, payload, dedup_key)
VALUES ('controller', 'internal', 'app-sync', 'cron', 80, jsonb_build_object('scheduler', 'app-sync', 'fireAt', now()), 'app-sync:all')
RETURNING id`).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	f.exec(`SELECT pg_notify('plumbline_tasks', 'controller')`)
	return id
}

func (f *fleet) waitTaskDone(id string, limit time.Duration) {
	f.t.Helper()
	eventually(f.t, limit, "task "+id, func() bool {
		return f.count(`SELECT count(*) FROM plumbline.task WHERE id = $1`, id) == 0
	})
}

// TestRedeliveryAfterOutage is IT-08 (Spec 4.2.6, FR-HOOK-012): the intake
// is down while GitHub sends two pushes. The next periodic App Sync lists
// the failed deliveries and asks the fake GitHub to send them again: the
// oldest GUID first, each GUID one time at most with the ID of its newest
// delivery, a stop after 100, and the delivered_at of the last examined GUID
// in platform.redelivery_after. The next sync continues after it, and the
// redelivered pushes run their jobs.
func TestRedeliveryAfterOutage(t *testing.T) {
	t.Parallel()
	f := newFleet(t, fleetOptions{})
	f.start("controller-0", config.RoleController, nil)
	api := f.start("api-0", config.RoleAPI, nil)
	f.sim.setJobAPI(api.addr("job-api"))
	hook := f.start("webhook-0", config.RoleWebhook, nil)
	f.gh.SetHookTarget("http://"+hook.addr("api")+"/webhook", []byte(webhookSecret))
	f.waitPoolCheck()

	// Older failed deliveries of the last two hours: 105 GUIDs, one of them
	// with two failed deliveries, one GUID with an OK delivery, one GUID
	// already in webhook_inbox, and one delivery older than 3 days.
	now := time.Now().UTC().Truncate(time.Microsecond)
	ping := []byte(`{"zen":"redelivered","hook_id":1}`)
	type guidAt struct {
		guid string
		at   time.Time
		id   int64
	}
	var want []guidAt
	failed := func(guid string, at time.Time) ghfake.Delivery {
		return f.gh.AddDelivery(ghfake.Delivery{GUID: guid, DeliveredAt: at, Status: "Invalid HTTP Response: 502", StatusCode: 502}, "ping", ping)
	}
	failed("too-old", now.Add(-73*time.Hour))
	for i := range 105 {
		at := now.Add(-2*time.Hour + time.Duration(i)*time.Second)
		d := failed(fmt.Sprintf("old-%03d", i), at)
		if i == 7 {
			// A second failed delivery of the same GUID, later: the
			// redelivery takes its ID (step 4).
			d = failed(d.GUID, at.Add(30*time.Minute))
		}
		want = append(want, guidAt{d.GUID, at, d.ID})
	}
	f.gh.AddDelivery(ghfake.Delivery{GUID: "ok-guid", DeliveredAt: now.Add(-90 * time.Minute), Status: "OK", StatusCode: 202}, "ping", ping)
	failed("in-inbox", now.Add(-80*time.Minute))
	f.exec(`INSERT INTO plumbline.webhook_inbox (delivery_id, event, body, received_at, processed_at, result)
VALUES ('in-inbox', 'ping', '\x7b7d', now(), now(), 'ignored')`)

	// The outage: the webhook role is down while GitHub sends two pushes.
	f.stopRole(hook)
	pushApp := pushBody(t, repoAppID, repoApp, "main", "1234", human, "go.mod")
	pushLib := pushBody(t, repoLibID, repoLib, "main", "5678", human, "go.mod")
	d1 := f.gh.Send("push", "outage-app", pushApp, false)
	time.Sleep(10 * time.Millisecond)
	d2 := f.gh.Send("push", "outage-lib", pushLib, false)
	if d1.Status == "OK" || d2.Status == "OK" {
		t.Fatalf("the deliveries of the outage did not fail: %+v %+v", d1, d2)
	}
	hook = f.start("webhook-1", config.RoleWebhook, nil)
	f.gh.SetHookTarget("http://"+hook.addr("api")+"/webhook", []byte(webhookSecret))

	// The first periodic sync: the 100 oldest incomplete GUIDs.
	f.waitTaskDone(f.fireAppSync(), 60*time.Second)
	got := f.gh.Redelivered()
	sort.SliceStable(want, func(i, j int) bool { return want[i].at.Before(want[j].at) })
	var wantIDs []int64
	for _, w := range want[:100] {
		wantIDs = append(wantIDs, w.id)
	}
	if !slices.Equal(got, wantIDs) {
		t.Errorf("first sync redelivered %d IDs %v\nwant %v", len(got), got, wantIDs)
	}
	var after *time.Time
	if err := f.admin.QueryRow(context.Background(), `SELECT redelivery_after FROM plumbline.platform WHERE id = 1`).Scan(&after); err != nil {
		t.Errorf("platform.redelivery_after: %v (the platform row of Spec 3.2 must exist, see TestPlatformRow)", err)
	}
	if after == nil || !after.Equal(want[99].at) {
		t.Errorf("redelivery_after %v, want the delivered_at of the 100th GUID %v", deref(after), want[99].at)
	}
	if n := f.count(`SELECT count(*) FROM plumbline.webhook_inbox WHERE delivery_id LIKE 'old-%'`); n != 100 {
		t.Errorf("redelivered GUIDs in the inbox: %d, want 100", n)
	}

	// The second sync continues after redelivery_after: the 5 other old
	// GUIDs and the two pushes, oldest first.
	f.waitTaskDone(f.fireAppSync(), 60*time.Second)
	got = f.gh.Redelivered()[100:]
	wantIDs = nil
	for _, w := range want[100:] {
		wantIDs = append(wantIDs, w.id)
	}
	wantIDs = append(wantIDs, d1.ID, d2.ID)
	if !slices.Equal(got, wantIDs) {
		t.Errorf("second sync redelivered %v, want %v", got, wantIDs)
	}
	// The redelivered pushes reach the inbox and run their jobs.
	for _, c := range []struct{ guid, repo string }{{"outage-app", repoApp}, {"outage-lib", repoLib}} {
		if r := f.inboxResult(c.guid); deref(r.Result) != "mapped" {
			t.Errorf("%s: %v %v", c.guid, deref(r.Result), deref(r.Error))
		}
		h := f.historyOf(f.jobOf(c.repo, 30*time.Second), 90*time.Second)
		if h.Outcome != "success" || deref(h.TriggerRef) != c.guid {
			t.Errorf("job of %s: %+v trigger %v", c.repo, h, deref(h.TriggerRef))
		}
	}
	// A third sync finds nothing to redeliver.
	f.waitTaskDone(f.fireAppSync(), 60*time.Second)
	if n := len(f.gh.Redelivered()); n != 107 {
		t.Errorf("redeliveries %d after the third sync, want 107", n)
	}
}
