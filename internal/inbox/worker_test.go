package inbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/platform/github"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

// Fixture values.
const (
	botID       = 4242
	botLogin    = "plumbline[bot]"
	instKnown   = 1001 // installation of the org coderpunch
	instUnknown = 2002
	repoPID     = 555 // platform ID of coderpunch/app
)

// fakeMapper parses with the GitHub adapter and returns acts from Map when
// acts is set.
type fakeMapper struct {
	mu     sync.Mutex
	acts   []platform.Action
	parsed int
	views  []platform.RepoView
	bots   []platform.Bot
}

func (f *fakeMapper) Parse(d platform.Delivery, body []byte) (platform.Event, error) {
	f.mu.Lock()
	f.parsed++
	f.mu.Unlock()
	return github.Mapper{}.Parse(d, body)
}

func (f *fakeMapper) Map(e platform.Event, v platform.RepoView, b platform.Bot, c platform.MapConfig) []platform.Action {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.views = append(f.views, v)
	f.bots = append(f.bots, b)
	if f.acts != nil {
		return f.acts
	}
	return github.Mapper{}.Map(e, v, b, c)
}

// fakeJobs and fakeTasks record the requests; err fails each call.
type fakeJobs struct {
	reqs []queue.EnqueueRequest
	err  error
	// hook, if set, runs first in each call; its error fails the call.
	hook func(context.Context) error
}

func (f *fakeJobs) Enqueue(ctx context.Context, tx pgx.Tx, r queue.EnqueueRequest) (queue.EnqueueResult, error) {
	if tx == nil {
		return queue.EnqueueResult{}, errors.New("no transaction")
	}
	if f.hook != nil {
		if err := f.hook(ctx); err != nil {
			return queue.EnqueueResult{}, err
		}
	}
	if f.err != nil {
		return queue.EnqueueResult{}, f.err
	}
	f.reqs = append(f.reqs, r)
	return queue.EnqueueResult{Change: queue.ChangeInserted}, nil
}

type fakeTasks struct {
	tasks []queue.NewTask
	err   error
}

func (f *fakeTasks) Add(_ context.Context, tx pgx.Tx, t queue.NewTask) (string, bool, error) {
	if tx == nil {
		return "", false, errors.New("no transaction")
	}
	if f.err != nil {
		return "", false, f.err
	}
	f.tasks = append(f.tasks, t)
	return "t1", true, nil
}

type tenv struct {
	*queuetest.Env
	pool    *pgxpool.Pool
	orgID   int64
	repoID  int64
	mapper  *fakeMapper
	jobs    *fakeJobs
	tasks   *fakeTasks
	suspect prometheus.Counter
	w       *Worker
}

func baseSettings() Settings {
	return Settings{
		Map: platform.MapConfig{
			BaseBranches:   []string{"master", "main", "develop"},
			BranchPrefixes: []string{"renovate/"},
			TenantOrgs:     []string{"coderpunch"},
		},
		Debounce:      10 * time.Second,
		RetentionDays: 7,
	}
}

// newTEnv makes a migrated database with the platform row, one organization
// with installation instKnown and the repository coderpunch/app. The worker
// logs in as plumbline_api, so a missing grant fails the test.
func newTEnv(t *testing.T, mod func(*Options)) *tenv {
	t.Helper()
	e := &tenv{Env: queuetest.New(t), mapper: &fakeMapper{}, jobs: &fakeJobs{}, tasks: &fakeTasks{}}
	e.Exec(`INSERT INTO plumbline.platform (type, endpoint, bot_user_id, bot_login)
VALUES ('github', 'https://api.github.com/', $1, $2)`, botID, botLogin)
	e.Exec(`INSERT INTO plumbline.tenant (id) VALUES ('core')`)
	e.orgID = e.Int(`INSERT INTO plumbline.org (tenant_id, platform_key, name, installation_id)
VALUES ('core', '77', 'coderpunch', $1) RETURNING id`, instKnown)
	e.repoID = e.Int(`INSERT INTO plumbline.repo (org_id, platform_key, full_name, name, default_branch, effective_branch_prefix)
VALUES ($1, $2, 'coderpunch/app', 'app', 'main', 'deps/') RETURNING id`, e.orgID, fmt.Sprint(repoPID))
	e.pool = e.Pool(dbtest.RoleAPI)
	e.suspect = prometheus.NewCounter(prometheus.CounterOpts{Name: "plumbline_suspect_push_total"})
	o := Options{
		Pool: e.pool, Mapper: e.mapper, Jobs: e.jobs, Tasks: e.tasks, Settings: baseSettings(),
		SuspectPush: e.suspect,
		Timing:      Timing{SuspectRecheck: 100 * time.Millisecond},
	}
	if mod != nil {
		mod(&o)
	}
	w, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	e.w = w
	return e
}

// deliver inserts one inbox row as the webhook role would (Spec 3.3.11).
func (e *tenv) deliver(id, event string, body []byte, age time.Duration) {
	e.T.Helper()
	e.Exec(`INSERT INTO plumbline.webhook_inbox (delivery_id, event, body, received_at)
VALUES ($1, $2, $3, now() - make_interval(secs => $4))`, id, event, body, age.Seconds())
}

type inboxState struct {
	action    *string
	result    *string
	jobs      *int
	errText   *string
	attempts  int
	processed bool
}

func (e *tenv) state(id string) inboxState {
	e.T.Helper()
	var s inboxState
	e.Scan(`SELECT action, result, jobs_enqueued, error, attempts, processed_at IS NOT NULL
  FROM plumbline.webhook_inbox WHERE delivery_id = $1`, []any{id},
		&s.action, &s.result, &s.jobs, &s.errText, &s.attempts, &s.processed)
	return s
}

func (e *tenv) process() {
	e.T.Helper()
	ok, err := e.w.ProcessOne(context.Background())
	if err != nil || !ok {
		e.T.Fatalf("ProcessOne: %v, %v", ok, err)
	}
}

func str(p *string) string {
	if p == nil {
		return "<NULL>"
	}
	return *p
}

func payload(t *testing.T, v map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func repoJSON(id int64, name string) map[string]any {
	return map[string]any{"id": id, "full_name": name, "default_branch": "main",
		"owner": map[string]any{"login": strings.Split(name, "/")[0]}}
}

func installationJSON(id int64, account string) map[string]any {
	return map[string]any{"id": id, "account": map[string]any{"login": account}}
}

// pushBody is a push of sender to branch with the changed files.
func pushBody(t *testing.T, repoID int64, branch, after string, sender map[string]any, files ...string) []byte {
	return payload(t, map[string]any{
		"ref": "refs/heads/" + branch, "after": after, "deleted": false,
		"commits":      []any{map[string]any{"added": []string{}, "modified": files, "removed": []string{}}},
		"repository":   repoJSON(repoID, "coderpunch/app"),
		"installation": installationJSON(instKnown, "coderpunch"),
		"sender":       sender,
	})
}

var (
	human = map[string]any{"login": "alice", "id": 7}
	bot   = map[string]any{"login": botLogin, "id": botID}
)

// TestActionKinds runs each action kind of Spec 4.5.3 through the worker
// (Spec 4.5.2 steps 4 and 5, Spec 3.3.11): the enqueue and the task inserts
// run in the transaction of the row, the result is mapped if one ran, else
// ignored with the rule in error.
func TestActionKinds(t *testing.T) {
	knownRepoBody := func(t *testing.T) []byte { return pushBody(t, repoPID, "main", "abc", human, "renovate.json") }
	unknownRepoBody := func(t *testing.T, inst int64) []byte {
		return payload(t, map[string]any{"action": "created", "repository": repoJSON(999, "coderpunch/new"),
			"installation": installationJSON(inst, "coderpunch"), "sender": human})
	}
	cases := []struct {
		name       string
		event      string
		body       func(t *testing.T) []byte
		acts       []platform.Action
		wantResult model.InboxResult
		wantJobs   int
		wantError  string
		wantAction string
		check      func(t *testing.T, e *tenv)
	}{
		{
			name: "enqueue", event: "push", body: knownRepoBody,
			acts:       []platform.Action{{Kind: platform.ActionEnqueue, RepoID: repoPID, Reason: string(model.ReasonRenovateConfigCommit), Rule: "push-config"}},
			wantResult: model.InboxMapped, wantJobs: 1, wantError: "<NULL>", wantAction: "<NULL>",
			check: func(t *testing.T, e *tenv) {
				want := queue.EnqueueRequest{RepoID: e.repoID, Reason: "renovate-config-commit", Priority: 40,
					Delay: 10 * time.Second, TriggerRef: "d"}
				if len(e.jobs.reqs) != 1 || fmt.Sprint(e.jobs.reqs[0]) != fmt.Sprint(want) {
					t.Errorf("enqueues %+v, want %+v", e.jobs.reqs, want)
				}
			},
		},
		{
			name: "sync of a known installation", event: "repository",
			body: func(t *testing.T) []byte {
				return payload(t, map[string]any{"action": "renamed", "repository": repoJSON(repoPID, "coderpunch/app"),
					"installation": installationJSON(instKnown, "coderpunch"), "sender": human})
			},
			acts:       []platform.Action{{Kind: platform.ActionSync, RepoID: repoPID, Installation: instKnown, Rule: "repository-renamed"}},
			wantResult: model.InboxMapped, wantError: "<NULL>", wantAction: "renamed",
			check: func(t *testing.T, e *tenv) {
				if len(e.tasks.tasks) != 1 {
					t.Fatalf("tasks %+v", e.tasks.tasks)
				}
				got := e.tasks.tasks[0]
				if got.Action != model.TaskAppSync || got.Executor != model.ExecutorController || got.Type != model.TaskExternal ||
					got.Reason != "webhook" || got.Priority != 80 || got.DedupKey != "app-sync:1001" ||
					got.OrgID == nil || *got.OrgID != e.orgID || string(got.Payload) != `{"installationId":1001,"fromWebhook":true}` {
					t.Errorf("task %+v (payload %s)", got, got.Payload)
				}
			},
		},
		{
			// Spec 4.5.7 rule 3: repository not in the database, installation known.
			name: "unknown repository in a known installation", event: "repository",
			body:       func(t *testing.T) []byte { return unknownRepoBody(t, instKnown) },
			acts:       nil, // the GitHub map
			wantResult: model.InboxMapped, wantError: "<NULL>", wantAction: "created",
			check: func(t *testing.T, e *tenv) {
				if len(e.tasks.tasks) != 1 || e.tasks.tasks[0].DedupKey != "app-sync:1001" {
					t.Errorf("tasks %+v, want one app-sync of installation 1001", e.tasks.tasks)
				}
			},
		},
		{
			// Spec 4.5.7 rule 4 (U-42): repository and installation not in the database.
			name: "unknown repository and installation", event: "repository",
			body:       func(t *testing.T) []byte { return unknownRepoBody(t, instUnknown) },
			wantResult: model.InboxIgnored, wantError: github.RuleUnknownRepo, wantAction: "created",
			check: func(t *testing.T, e *tenv) {
				if len(e.tasks.tasks) != 0 {
					t.Errorf("tasks %+v, want none", e.tasks.tasks)
				}
			},
		},
		{
			// Row 2: a new installation has no org row yet.
			name: "installation created", event: "installation",
			body: func(t *testing.T) []byte {
				return payload(t, map[string]any{"action": "created", "installation": installationJSON(instUnknown, "coderpunch"), "sender": human})
			},
			wantResult: model.InboxMapped, wantError: "<NULL>", wantAction: "created",
			check: func(t *testing.T, e *tenv) {
				if len(e.tasks.tasks) != 1 || e.tasks.tasks[0].OrgID != nil || e.tasks.tasks[0].DedupKey != "app-sync:2002" {
					t.Errorf("tasks %+v, want one app-sync without org", e.tasks.tasks)
				}
			},
		},
		{
			name: "remediate scan", event: "security_advisory",
			body:       func(t *testing.T) []byte { return payload(t, map[string]any{"action": "published"}) },
			acts:       []platform.Action{{Kind: platform.ActionRemediateScan, Rule: "security-advisory"}},
			wantResult: model.InboxMapped, wantError: "<NULL>", wantAction: "published",
			check: func(t *testing.T, e *tenv) {
				want := queue.NewTask{Executor: model.ExecutorAPI, Type: model.TaskInternal, Action: model.TaskRemediateScan,
					Reason: "webhook", Priority: 50, DedupKey: "remediate-scan"}
				if len(e.tasks.tasks) != 1 || fmt.Sprint(e.tasks.tasks[0]) != fmt.Sprint(want) {
					t.Errorf("tasks %+v, want %+v", e.tasks.tasks, want)
				}
			},
		},
		{
			name: "ignore", event: "push", body: knownRepoBody,
			acts:       []platform.Action{{Kind: platform.ActionIgnore, RepoID: repoPID, Rule: "push-other-paths"}},
			wantResult: model.InboxIgnored, wantError: "push-other-paths", wantAction: "<NULL>",
		},
		{
			// Spec 4.5.7 rule 1 (ADR-026): an account in no tenants[].orgs list.
			name: "no tenant", event: "push",
			body: func(t *testing.T) []byte {
				return payload(t, map[string]any{"ref": "refs/heads/main", "after": "abc",
					"commits":      []any{map[string]any{"added": []string{"renovate.json"}, "modified": []string{}, "removed": []string{}}},
					"repository":   repoJSON(repoPID, "stranger/app"),
					"installation": installationJSON(instUnknown, "stranger"), "sender": human})
			},
			wantResult: model.InboxIgnored, wantError: model.InboxErrorNoTenant, wantAction: "<NULL>",
			check: func(t *testing.T, e *tenv) {
				if len(e.jobs.reqs)+len(e.tasks.tasks) != 0 {
					t.Errorf("work for a delivery without a tenant: %+v %+v", e.jobs.reqs, e.tasks.tasks)
				}
			},
		},
		{
			name: "enqueue and sync", event: "repository",
			body: func(t *testing.T) []byte {
				return payload(t, map[string]any{"action": "edited", "changes": map[string]any{"default_branch": map[string]any{"from": "master"}},
					"repository": repoJSON(repoPID, "coderpunch/app"), "installation": installationJSON(instKnown, "coderpunch"), "sender": human})
			},
			wantResult: model.InboxMapped, wantJobs: 1, wantError: "<NULL>", wantAction: "edited",
			check: func(t *testing.T, e *tenv) {
				if len(e.tasks.tasks) != 1 || len(e.jobs.reqs) != 1 || e.jobs.reqs[0].Reason != "main-commit" {
					t.Errorf("row 14: tasks %+v, jobs %+v", e.tasks.tasks, e.jobs.reqs)
				}
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newTEnv(t, nil)
			e.mapper.acts = c.acts
			e.deliver("d", c.event, c.body(t), time.Second)
			e.process()
			s := e.state("d")
			if !s.processed || str(s.result) != string(c.wantResult) || str(s.errText) != c.wantError ||
				str(s.action) != c.wantAction || s.jobs == nil || *s.jobs != c.wantJobs || s.attempts != 0 {
				t.Errorf("row: result %s, error %s, action %s, jobs %v, attempts %d; want %s, %s, %s, %d",
					str(s.result), str(s.errText), str(s.action), s.jobs, s.attempts, c.wantResult, c.wantError, c.wantAction, c.wantJobs)
			}
			if c.check != nil {
				c.check(t, e)
			}
			if ok, err := e.w.ProcessOne(context.Background()); ok || err != nil {
				t.Errorf("second ProcessOne: %v %v, want no row", ok, err)
			}
		})
	}
}

// TestSecurityAdvisoryRemediate: row 43 of Spec 4.5.4 (UT-04 row 43) with
// the settings of the configuration: with schedulers.remediate.enabled
// true (the 12.10 file), a security_advisory delivery inserts the
// remediate-scan task with the webhook reason (Spec 4.10.2, Spec 4.11.2);
// with the scheduler off, the delivery is ignored with the rule of the
// scheduler that is off and inserts nothing.
func TestSecurityAdvisoryRemediate(t *testing.T) {
	for _, on := range []bool{true, false} {
		t.Run(fmt.Sprintf("remediate %v", on), func(t *testing.T) {
			cfg := &config.Config{Tenants: []config.Tenant{{ID: "core", Orgs: []string{"coderpunch"}}}}
			cfg.Schedulers.Remediate.Enabled = on
			e := newTEnv(t, func(o *Options) { o.Settings = SettingsFrom(cfg) })
			e.deliver("d", "security_advisory", payload(t, map[string]any{"action": "published",
				"installation": installationJSON(instKnown, "coderpunch"), "sender": human}), time.Second)
			e.process()
			s := e.state("d")
			if !on {
				if str(s.result) != string(model.InboxIgnored) || str(s.errText) != github.RuleSecurityAdvisoryOff {
					t.Errorf("row: result %s, error %s; want ignored, %s", str(s.result), str(s.errText), github.RuleSecurityAdvisoryOff)
				}
				if len(e.tasks.tasks)+len(e.jobs.reqs) != 0 {
					t.Errorf("work with the remediate scheduler off: tasks %+v, jobs %+v", e.tasks.tasks, e.jobs.reqs)
				}
				return
			}
			if str(s.result) != string(model.InboxMapped) {
				t.Errorf("row: result %s, error %s; want mapped", str(s.result), str(s.errText))
			}
			want := queue.NewTask{Executor: model.ExecutorAPI, Type: model.TaskInternal, Action: model.TaskRemediateScan,
				Reason: "webhook", Priority: 50, DedupKey: "remediate-scan"}
			if len(e.tasks.tasks) != 1 || fmt.Sprint(e.tasks.tasks[0]) != fmt.Sprint(want) || len(e.jobs.reqs) != 0 {
				t.Errorf("tasks %+v, jobs %+v; want %+v", e.tasks.tasks, e.jobs.reqs, want)
			}
		})
	}
}

// TestRepoView: the worker builds the RepoView of Spec 4.5.3 from the
// database (last report, base branches, branch prefix, package files) and
// the bot from the platform row (Spec 4.5.2).
func TestRepoView(t *testing.T) {
	e := newTEnv(t, func(o *Options) { o.Settings.OnboardingBranch = "bot/configure" })
	e.Exec(`UPDATE plumbline.repo SET status = 'onboarded', effective_base_branches = '{release}',
       package_files = '{go.mod,web/package.json}', config_file_name = '.github/renovate.json5', dashboard_issue = 12
 WHERE id = $1`, e.repoID)
	e.Exec(`INSERT INTO plumbline.repo_report (repo_id, job_id, automerge_branches)
VALUES ($1, gen_random_uuid(), '{deps/lodash-4.x}')`, e.repoID)
	e.Exec(`UPDATE plumbline.org SET suspended = true WHERE id = $1`, e.orgID)
	e.deliver("d", "push", pushBody(t, repoPID, "main", "abc", human, "x"), time.Second)
	e.process()

	want := platform.RepoView{Known: true, Enabled: true, OrgSuspended: true, Status: "onboarded",
		BaseBranches: []string{"release"}, BranchPrefix: "deps/", AutomergeBranches: []string{"deps/lodash-4.x"},
		PackageFiles: []string{"go.mod", "web/package.json"}, ConfigFileName: ".github/renovate.json5",
		DashboardIssue: 12, OnboardingBranch: "bot/configure"}
	if len(e.mapper.views) != 1 || fmt.Sprint(e.mapper.views[0]) != fmt.Sprint(want) {
		t.Errorf("view %+v\nwant %+v", e.mapper.views, want)
	}
	if b := e.mapper.bots[0]; b.UserID != botID || b.Login != botLogin {
		t.Errorf("bot %+v", b)
	}
}

// TestInvalidJSON: a body that is not JSON, or whose top level is not an
// object, gets result ignored with error invalid-json, jobs_enqueued 0 and
// action NULL, and is not tried again (Spec 4.5.2 step 1, Spec 3.3.11, ADR-029).
func TestInvalidJSON(t *testing.T) {
	bodies := map[string]string{
		"not json": "hello", "array": `[{"action":"opened"}]`, "string": `"x"`, "number": "1",
		"null": "null", "empty": "", "truncated": `{"action":`, "NUL byte": "{\"a\":\"\x00\"}",
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			e := newTEnv(t, nil)
			e.deliver("d", "push", []byte(body), time.Second)
			e.process()
			s := e.state("d")
			if str(s.result) != "ignored" || str(s.errText) != "invalid-json" || s.action != nil ||
				s.jobs == nil || *s.jobs != 0 || s.attempts != 0 || !s.processed {
				t.Errorf("row %+v (result %s, error %s)", s, str(s.result), str(s.errText))
			}
			if e.mapper.parsed != 0 {
				t.Errorf("Parse called %d times", e.mapper.parsed)
			}
		})
	}
}

// TestAttempts: a map or database error rolls back; the worker adds 1 to
// attempts and stores the error; after 3 attempts the row gets result failed
// (Spec 4.5.2, Spec 3.3.11).
func TestAttempts(t *testing.T) {
	cases := map[string]func(e *tenv){
		"enqueue error": func(e *tenv) { e.jobs.err = errors.New("enqueue broke") },
		"task error":    func(e *tenv) { e.tasks.err = errors.New("enqueue broke") },
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			e := newTEnv(t, nil)
			breakIt(e)
			e.mapper.acts = []platform.Action{
				{Kind: platform.ActionSync, Installation: instKnown, Rule: "installation-created"},
				{Kind: platform.ActionEnqueue, RepoID: repoPID, Reason: "main-commit", Rule: "push-fail-open"},
			}
			e.deliver("d", "push", pushBody(t, repoPID, "main", "abc", human, "x"), time.Second)
			for attempt := 1; attempt <= 3; attempt++ {
				ok, err := e.w.ProcessOne(context.Background())
				if !ok || err == nil || !strings.Contains(err.Error(), "enqueue broke") {
					t.Fatalf("attempt %d: %v %v", attempt, ok, err)
				}
				s := e.state("d")
				if s.attempts != attempt || !strings.Contains(str(s.errText), "enqueue broke") {
					t.Fatalf("attempt %d: attempts %d, error %s", attempt, s.attempts, str(s.errText))
				}
				wantFailed := attempt == 3
				if s.processed != wantFailed || (str(s.result) == "failed") != wantFailed {
					t.Fatalf("attempt %d: processed %v, result %s", attempt, s.processed, str(s.result))
				}
			}
			if ok, err := e.w.ProcessOne(context.Background()); ok || err != nil {
				t.Errorf("after 3 attempts: %v %v, want no row", ok, err)
			}
			// The rollback left no last_valid_webhook_at.
			if n := e.Int(`SELECT count(*) FROM plumbline.platform WHERE last_valid_webhook_at IS NOT NULL`); n != 0 {
				t.Errorf("a failed row set last_valid_webhook_at")
			}
		})
	}
}

// TestParseErrorIsFinal: the parser gives the same error for a body each time.
// Thus, the row gets the result failed at its first parse error, and the rows
// behind it do not wait (Spec 4.5.2, Spec 3.3.11).
func TestParseErrorIsFinal(t *testing.T) {
	var log logBuffer
	e := newTEnv(t, func(o *Options) { o.Log = log.logger() })
	for i, age := range []time.Duration{time.Hour, time.Hour, 0} {
		e.deliver(fmt.Sprintf("bad%d", i), "push", []byte(`{"ref": 1}`), age)
	}
	e.Exec(`UPDATE plumbline.webhook_inbox SET attempts = 1, error = 'before' WHERE delivery_id = 'bad1'`)
	e.deliver("good", "push", pushBody(t, repoPID, "main", "abc", human, "renovate.json"), time.Minute)
	if n, err := e.w.Drain(context.Background()); n != 4 || err != nil {
		t.Errorf("Drain: %d rows, error %v; want 4 and no error", n, err)
	}
	if s := e.state("good"); str(s.result) != "mapped" {
		t.Errorf("the row behind two of them has the result %s, want mapped", str(s.result))
	}
	for i, attempts := range []int{1, 2, 1} {
		id := fmt.Sprintf("bad%d", i)
		s := e.state(id)
		if str(s.result) != "failed" || s.attempts != attempts || !strings.Contains(str(s.errText), "the member ref has a wrong type") {
			t.Errorf("%s: result %s, attempts %d, error %s; want failed, %d and the wrong member", id, str(s.result), s.attempts, str(s.errText), attempts)
		}
		if got := log.lines("delivery " + id); len(got) != 1 || !strings.Contains(got[0], "level=WARN") {
			t.Errorf("%s: log lines %q, want one warning", id, got)
		}
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.platform WHERE last_valid_webhook_at < now() - interval '30 seconds'`); n != 1 {
		t.Error("last_valid_webhook_at is not the time of the good row")
	}
}

// TestLongCommitMessage: a user chooses the message of the commit in a check
// suite. A long one changes nothing (Spec 4.5.3 "Limits of a payload").
func TestLongCommitMessage(t *testing.T) {
	e := newTEnv(t, nil)
	e.Exec(`INSERT INTO plumbline.repo_report (repo_id, job_id, automerge_branches) VALUES ($1, gen_random_uuid(), '{auto}')`, e.repoID)
	message := strings.Repeat("m", 3<<20)
	for action, want := range map[string]string{"completed": "mapped <NULL>", "requested": "ignored " + github.RuleCheckSuiteOther} {
		e.deliver(action, "check_suite", payload(t, map[string]any{"action": action,
			"check_suite": map[string]any{"head_branch": "auto", "conclusion": "success", "head_commit": map[string]any{"message": message}},
			"repository":  repoJSON(repoPID, "coderpunch/app"), "installation": installationJSON(instKnown, "coderpunch"), "sender": human}), 0)
		e.process()
		if s := e.state(action); str(s.result)+" "+str(s.errText) != want || s.attempts != 0 {
			t.Errorf("%s: result %s, error %s, attempts %d; want %s and 0", action, str(s.result), str(s.errText), s.attempts, want)
		}
	}
}

// TestStopLeavesRowClaimable: Spec 4.5.2 ("A worker that stops in the
// middle leaves the row claimable. The next worker repeats it."). A cancel
// of the worker context while the row maps rolls back and keeps attempts,
// error and processed_at; the next worker maps the row. The RowTimeout is
// not a stop of the worker: it counts as an attempt (Spec 3.3.11).
func TestStopLeavesRowClaimable(t *testing.T) {
	cases := []struct {
		name         string
		stop         bool // cancel the worker context, else the RowTimeout ends the map
		wantAttempts int
	}{
		{name: "worker stops", stop: true, wantAttempts: 0},
		{name: "row timeout", stop: false, wantAttempts: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newTEnv(t, func(o *Options) { o.Timing.RowTimeout = 500 * time.Millisecond })
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			e.jobs.hook = func(ctx context.Context) error {
				if tc.stop {
					cancel()
				}
				<-ctx.Done()
				return ctx.Err()
			}
			e.deliver("d", "push", pushBody(t, repoPID, "main", "abc", human, "renovate.json"), time.Second)
			if ok, err := e.w.ProcessOne(parent); !ok || err == nil {
				t.Fatalf("ProcessOne: %v %v, want the row and an error", ok, err)
			}
			s := e.state("d")
			if s.attempts != tc.wantAttempts || s.processed || s.result != nil {
				t.Fatalf("row after the cancel: attempts %d (want %d), processed %v, result %s",
					s.attempts, tc.wantAttempts, s.processed, str(s.result))
			}
			if tc.stop && s.errText != nil {
				t.Errorf("a stop stored the error %s", str(s.errText))
			}
			e.jobs.hook = nil
			e.process()
			if s := e.state("d"); str(s.result) != "mapped" || s.attempts != tc.wantAttempts {
				t.Errorf("next worker: result %s, attempts %d", str(s.result), s.attempts)
			}
		})
	}
}

// TestAttemptsRecover: a row whose first attempt failed maps at the next.
func TestAttemptsRecover(t *testing.T) {
	e := newTEnv(t, nil)
	e.jobs.err = errors.New("serialization failure")
	e.deliver("d", "push", pushBody(t, repoPID, "main", "abc", human, "renovate.json"), time.Second)
	if _, err := e.w.ProcessOne(context.Background()); err == nil {
		t.Fatal("no error")
	}
	e.jobs.err = nil
	e.process()
	if s := e.state("d"); str(s.result) != "mapped" || s.attempts != 1 || s.errText != nil {
		t.Errorf("row %+v (result %s, error %s)", s, str(s.result), str(s.errText))
	}
}

// TestOrderAndLastValid: the oldest row first (Spec 3.3.11), and
// platform.last_valid_webhook_at takes the received_at of a row only if it
// is newer (Spec 4.5.2 step 5, Spec 4.5.8).
func TestOrderAndLastValid(t *testing.T) {
	e := newTEnv(t, nil)
	e.mapper.acts = []platform.Action{{Kind: platform.ActionIgnore, Rule: "ping"}}
	e.deliver("new", "ping", []byte(`{}`), time.Minute)
	e.deliver("old", "ping", []byte(`{}`), time.Hour)
	e.process()
	if s := e.state("old"); !s.processed {
		t.Fatal("the oldest row was not first")
	}
	e.Exec(`UPDATE plumbline.platform SET last_valid_webhook_at = now() - interval '30 minutes'`)
	e.process()
	var newer, older bool
	e.Scan(`SELECT last_valid_webhook_at = (SELECT received_at FROM plumbline.webhook_inbox WHERE delivery_id = 'new'),
       last_valid_webhook_at > now() - interval '31 minutes'
  FROM plumbline.platform`, nil, &newer, &older)
	if !newer || !older {
		t.Errorf("last_valid_webhook_at: equals the newest row %v", newer)
	}
	e.deliver("older", "ping", []byte(`{}`), 2*time.Hour)
	e.process()
	e.Scan(`SELECT last_valid_webhook_at = (SELECT received_at FROM plumbline.webhook_inbox WHERE delivery_id = 'new')
  FROM plumbline.platform`, nil, &newer)
	if !newer {
		t.Error("an older row moved last_valid_webhook_at back")
	}
}

// TestEndToEnd runs the GitHub map with the real queue and task queue as
// plumbline_api: a config push gives one job with the debounce and the
// delivery ID; a lifecycle event gives one app-sync task (Spec 4.5.2,
// Spec 4.5.5, FR-HOOK-011).
func TestEndToEnd(t *testing.T) {
	e := newTEnv(t, nil)
	w, err := New(Options{Pool: e.pool, Mapper: github.Mapper{}, Jobs: queue.New(e.pool, nil),
		Tasks: queue.NewTasks(e.pool, nil), Settings: baseSettings()})
	if err != nil {
		t.Fatal(err)
	}
	e.deliver("p1", "push", pushBody(t, repoPID, "main", "abc", human, "renovate.json"), 0)
	e.deliver("p2", "push", pushBody(t, repoPID, "main", "def", human, "go.mod"), 0)
	e.deliver("i1", "installation_repositories", payload(t, map[string]any{"action": "added",
		"installation": installationJSON(instKnown, "coderpunch"), "sender": human}), 0)
	if n, err := w.Drain(context.Background()); n != 3 || err != nil {
		t.Fatalf("Drain: %d %v", n, err)
	}
	var (
		reason, ref string
		prio        int
		delay       float64
		jobs        int64
	)
	e.Scan(`SELECT reason, priority, trigger_ref, extract(epoch FROM not_before - added_at)::float8 FROM plumbline.job WHERE repo_id = $1`,
		[]any{e.repoID}, &reason, &prio, &ref, &delay)
	jobs = e.Int(`SELECT count(*) FROM plumbline.job`)
	// Two events merge into one entry; the first reason keeps the equal priority.
	if jobs != 1 || reason != "renovate-config-commit" || prio != 40 || ref != "p1" || delay < 9 || delay > 11 {
		t.Errorf("job: %d rows, reason %s, priority %d, ref %s, delay %.1f s", jobs, reason, prio, ref, delay)
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.task WHERE action = 'app-sync' AND dedup_key = 'app-sync:1001'
   AND type = 'external' AND payload = '{"installationId": 1001, "fromWebhook": true}'::jsonb`); n != 1 {
		t.Errorf("%d app-sync tasks, want 1", n)
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.webhook_inbox WHERE result = 'mapped'`); n != 3 {
		t.Errorf("%d mapped rows, want 3", n)
	}
}

// TestPriority: limits.jobPriorities overrides the base priority (Spec 4.6),
// and the Priority seam receives the repository name.
func TestPriority(t *testing.T) {
	e := newTEnv(t, func(o *Options) { o.Settings.JobPriorities = map[string]int{"automerge": 95} })
	e.mapper.acts = []platform.Action{{Kind: platform.ActionEnqueue, RepoID: repoPID, Reason: "automerge"}}
	e.deliver("d", "push", pushBody(t, repoPID, "main", "abc", human, "x"), time.Second)
	e.process()
	if e.jobs.reqs[0].Priority != 95 {
		t.Errorf("priority %d, want 95", e.jobs.reqs[0].Priority)
	}

	var gotName string
	e2 := newTEnv(t, func(o *Options) {
		o.Priority = func(r model.Reason, name string) int { gotName = name; return r.BasePriority() + 7 }
	})
	e2.mapper.acts = e.mapper.acts
	e2.deliver("d", "push", pushBody(t, repoPID, "main", "abc", human, "x"), time.Second)
	e2.process()
	if e2.jobs.reqs[0].Priority != 37 || gotName != "coderpunch/app" {
		t.Errorf("priority %d for %q, want 37 for coderpunch/app", e2.jobs.reqs[0].Priority, gotName)
	}
}

func counterValue(t *testing.T, c prometheus.Counter) float64 {
	t.Helper()
	var m dto.Metric
	if err := c.Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetCounter().GetValue()
}

func closedPRBody(t *testing.T, repoID int64, merged bool, mergeSHA, head string, author map[string]any) []byte {
	return payload(t, map[string]any{"action": "closed",
		"pull_request": map[string]any{"number": 3, "user": author, "head": map[string]any{"ref": head},
			"state": "closed", "merged": merged, "merge_commit_sha": mergeSHA},
		"repository": repoJSON(repoID, "coderpunch/app"), "installation": installationJSON(instKnown, "coderpunch"),
		"sender": bot})
}

// TestSuspectPush: a push of the bot to the default branch counts in
// plumbline_suspect_push_total unless the inbox has a merged bot pull
// request with the same merge commit, at the first check or at the second
// check after 60 s (Spec 4.5.2, ADR-034, TM-28). The count does not change
// the map result.
func TestSuspectPush(t *testing.T) {
	type pr struct {
		repo     int64
		merged   bool
		sha      string
		head     string
		author   map[string]any
		late     bool // inserted after the first check
		received time.Duration
	}
	cases := []struct {
		name      string
		push      []byte
		pr        *pr
		wantCount float64
	}{
		{"bot push without a pull request", pushBody(t, repoPID, "main", "abc", bot, "x"), nil, 1},
		{"merge of a bot pull request", pushBody(t, repoPID, "main", "abc", bot, "x"),
			&pr{repo: repoPID, merged: true, sha: "abc", head: "renovate/lodash", author: human}, 0},
		{"merge of a pull request by the bot author", pushBody(t, repoPID, "main", "abc", bot, "x"),
			&pr{repo: repoPID, merged: true, sha: "abc", head: "feature", author: bot}, 0},
		{"merge on the report branch prefix", pushBody(t, repoPID, "main", "abc", bot, "x"),
			&pr{repo: repoPID, merged: true, sha: "abc", head: "deps/x", author: human}, 0},
		{"merge that arrives before the second check", pushBody(t, repoPID, "main", "abc", bot, "x"),
			&pr{repo: repoPID, merged: true, sha: "abc", head: "renovate/lodash", author: human, late: true}, 0},
		{"other merge commit", pushBody(t, repoPID, "main", "abc", bot, "x"),
			&pr{repo: repoPID, merged: true, sha: "fff", head: "renovate/lodash", author: human}, 1},
		{"not merged", pushBody(t, repoPID, "main", "abc", bot, "x"),
			&pr{repo: repoPID, merged: false, sha: "abc", head: "renovate/lodash", author: human}, 1},
		{"pull request of a human", pushBody(t, repoPID, "main", "abc", bot, "x"),
			&pr{repo: repoPID, merged: true, sha: "abc", head: "feature", author: human}, 1},
		{"other repository", pushBody(t, repoPID, "main", "abc", bot, "x"),
			&pr{repo: 777, merged: true, sha: "abc", head: "renovate/lodash", author: human}, 1},
		{"merge outside the window", pushBody(t, repoPID, "main", "abc", bot, "x"),
			&pr{repo: repoPID, merged: true, sha: "abc", head: "renovate/lodash", author: human, received: 11 * time.Minute}, 1},
		{"human push", pushBody(t, repoPID, "main", "abc", human, "x"), nil, 0},
		{"bot push to another branch", pushBody(t, repoPID, "renovate/x", "abc", bot, "x"), nil, 0},
		{"bot push to a base branch that is not the default", pushBody(t, repoPID, "develop", "abc", bot, "x"), nil, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newTEnv(t, nil)
			insertPR := func() {
				e.deliver("pr", "pull_request", closedPRBody(t, c.pr.repo, c.pr.merged, c.pr.sha, c.pr.head, c.pr.author), c.pr.received)
				e.Exec(`UPDATE plumbline.webhook_inbox SET action = 'closed', result = 'mapped', processed_at = now() WHERE delivery_id = 'pr'`)
			}
			if c.pr != nil && !c.pr.late {
				insertPR()
			}
			e.deliver("push", "push", c.push, 0)
			e.process()
			if c.pr != nil && c.pr.late {
				insertPR()
			}
			e.w.Wait()
			if got := counterValue(t, e.suspect); got != c.wantCount {
				t.Errorf("suspect pushes %v, want %v", got, c.wantCount)
			}
			if s := e.state("push"); !s.processed || str(s.result) == "failed" {
				t.Errorf("push row %+v", s)
			}
		})
	}
}

// TestSuspectPushAtStart: at its start a worker checks again each bot push
// to the default branch that was mapped in the last 5 minutes (Spec 4.5.2).
func TestSuspectPushAtStart(t *testing.T) {
	e := newTEnv(t, nil)
	e.deliver("recent", "push", pushBody(t, repoPID, "main", "abc", bot, "x"), 0)
	e.deliver("old", "push", pushBody(t, repoPID, "main", "def", bot, "x"), 0)
	e.Exec(`UPDATE plumbline.webhook_inbox SET result = 'mapped', processed_at = now() WHERE delivery_id = 'recent'`)
	e.Exec(`UPDATE plumbline.webhook_inbox SET result = 'mapped', processed_at = now() - interval '6 minutes' WHERE delivery_id = 'old'`)
	e.w.recheckRecentPushes(context.Background())
	e.w.Wait()
	if got := counterValue(t, e.suspect); got != 1 {
		t.Errorf("suspect pushes %v, want 1 (only the recent push)", got)
	}
}

// TestRun: Run deletes the rows older than 7 days (Spec 3.6.3), wakes on
// NOTIFY plumbline_inbox (I-06) and returns when its context ends.
func TestRun(t *testing.T) {
	e := newTEnv(t, func(o *Options) { o.Timing.Poll = time.Hour })
	e.mapper.acts = []platform.Action{{Kind: platform.ActionIgnore, Rule: "ping"}}
	e.deliver("ancient", "ping", []byte(`{}`), 8*24*time.Hour)
	e.Exec(`UPDATE plumbline.webhook_inbox SET result = 'ignored', processed_at = received_at WHERE delivery_id = 'ancient'`)
	e.deliver("week", "ping", []byte(`{}`), 6*24*time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.w.Run(ctx) }()
	waitFor(t, func() bool {
		return e.Int(`SELECT count(*) FROM plumbline.webhook_inbox WHERE delivery_id = 'ancient'`) == 0 &&
			e.Int(`SELECT count(*) FROM plumbline.webhook_inbox WHERE delivery_id = 'week' AND processed_at IS NOT NULL`) == 1
	})
	// The LISTEN connection needs a moment; send until the row is mapped.
	e.deliver("live", "ping", []byte(`{}`), 0)
	waitFor(t, func() bool {
		e.Exec(`SELECT pg_notify('plumbline_inbox', '')`)
		return e.Int(`SELECT count(*) FROM plumbline.webhook_inbox WHERE delivery_id = 'live' AND processed_at IS NOT NULL`) == 1
	})
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run: %v", err)
		}
	case <-time.After(waitLimit):
		t.Fatal("Run did not return")
	}
}

// waitLimit is the longest time that a test waits for an event. The map of the
// largest push takes more than 10 s on a slow machine with the race detector.
const waitLimit = time.Minute

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(waitLimit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("condition not met in %v", waitLimit)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestReadStats: the inbox gauges of Spec 10.4.4.
func TestReadStats(t *testing.T) {
	e := newTEnv(t, nil)
	s, err := ReadStats(context.Background(), e.pool)
	if err != nil || s.Backlog != 0 || s.Oldest != 0 || s.LastValid != nil {
		t.Fatalf("empty: %+v %v", s, err)
	}
	e.deliver("a", "ping", []byte(`{}`), time.Minute)
	e.deliver("b", "ping", []byte(`{}`), 0)
	e.Exec(`UPDATE plumbline.platform SET last_valid_webhook_at = now()`)
	s, err = ReadStats(context.Background(), e.pool)
	if err != nil || s.Backlog != 2 || s.Oldest < 59 || s.Oldest > 120 || s.LastValid == nil {
		t.Errorf("stats %+v %v", s, err)
	}
}

// inflightMapper counts the Parse calls of pull_request rows that run at the
// same time. Each such Parse waits a moment, so that checks that are not
// bounded overlap.
type inflightMapper struct {
	fakeMapper
	mu       sync.Mutex
	inflight int
	max      int
}

func (f *inflightMapper) Parse(d platform.Delivery, body []byte) (platform.Event, error) {
	if d.Event != "pull_request" {
		return f.fakeMapper.Parse(d, body)
	}
	f.mu.Lock()
	f.inflight++
	f.max = max(f.max, f.inflight)
	f.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	defer func() {
		f.mu.Lock()
		f.inflight--
		f.mu.Unlock()
	}()
	return f.fakeMapper.Parse(d, body)
}

// TestSuspectCheckBound: many bot pushes at the same time (a burst of
// automerges, or a restart) do not run their checks all at once. At most
// suspectChecks checks read and parse the pull_request rows of the window at
// the same time; the other checks wait and none is dropped (Spec 4.5.2).
func TestSuspectCheckBound(t *testing.T) {
	m := &inflightMapper{}
	e := newTEnv(t, func(o *Options) {
		o.Mapper = m
		o.Timing.SuspectRecheck = 10 * time.Millisecond
	})
	for i := range 3 {
		e.deliver(fmt.Sprintf("pr%d", i), "pull_request", closedPRBody(t, repoPID, true, "fff", "renovate/x", human), 0)
	}
	e.Exec(`UPDATE plumbline.webhook_inbox SET action = 'closed', result = 'mapped', processed_at = now()`)
	b, err := loadBot(context.Background(), e.pool)
	if err != nil {
		t.Fatal(err)
	}
	const n = 30
	for i := range n {
		e.w.startSuspectCheck(context.Background(), pushCandidate{
			deliveryID: fmt.Sprintf("push%d", i), receivedAt: time.Now(), repoID: repoPID,
			repoName: "coderpunch/app", after: fmt.Sprintf("a%d", i), bot: b,
			prefixes: []string{"renovate/"},
		}, 0)
	}
	e.w.Wait()
	if got := counterValue(t, e.suspect); got != n {
		t.Errorf("suspect pushes %v, want %v (no check dropped)", got, n)
	}
	if m.max > suspectChecks {
		t.Errorf("%d checks parsed at the same time, want at most %d", m.max, suspectChecks)
	}
}
