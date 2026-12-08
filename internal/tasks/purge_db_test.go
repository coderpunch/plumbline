package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

// TestPurgeHandlerDoneInTx: the purge task writes its jobs.purge audit row
// with the count inside the purge transaction (Design choice: M3 Q-34; Spec
// 8.3, Spec 4.7.6). A failing Done rolls the purge back; the payload carries
// the requester, whose form gives its actor kind. Runs as plumbline_api
// (Spec 3.2.12).
func TestPurgeHandlerDoneInTx(t *testing.T) {
	ctx := context.Background()
	e := queuetest.New(t)
	api := e.Pool(dbtest.RoleAPI)
	q := queue.New(api, nil)
	org := e.Org("default", "acme")
	repo := e.Repo(org, "acme/gone")
	if _, err := q.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: repo, Reason: string(model.ReasonMainCommit), Priority: 1}); err != nil {
		t.Fatal(err)
	}
	e.Exec(`UPDATE plumbline.repo SET enabled = false, disabled_reason = 'filter' WHERE id = $1`, repo)

	payload, _ := json.Marshal(Purge("api-key:0a").Payload)
	run := Run{Task: &queue.Task{Payload: payload}}
	pending := func() int64 {
		return e.Int(`SELECT count(*) FROM plumbline.job WHERE repo_id = $1 AND state = 'pending'`, repo)
	}

	failing := PurgeHandler{Queue: q, DB: api, Done: func(context.Context, pgx.Tx, PurgePayload, int64) error {
		return errors.New("audit insert failed")
	}}
	if err := failing.Handle(ctx, run); err == nil || pending() != 1 {
		t.Fatalf("failing Done: err %v, pending %d; want an error and the row kept", err, pending())
	}
	if err := (PurgeHandler{Queue: q, Done: failing.Done}).Handle(ctx, run); !errors.As(err, new(permanent)) {
		t.Errorf("Done without DB: %v, want a permanent error", err)
	}

	var got PurgePayload
	var gotN int64
	ok := PurgeHandler{Queue: q, DB: api, Done: func(ctx context.Context, tx pgx.Tx, p PurgePayload, n int64) error {
		got, gotN = p, n
		actor, kind := purgeActor(p)
		_, err := tx.Exec(ctx, `INSERT INTO plumbline.audit_log (actor, actor_kind, action, result, details)
			VALUES ($1, $2, 'jobs.purge', 'ok', jsonb_build_object('deleted', $3::bigint))`, actor, kind, n)
		return err
	}}
	if err := ok.Handle(ctx, run); err != nil {
		t.Fatal(err)
	}
	if actor, kind := purgeActor(got); actor != "api-key:0a" || kind != "api-key" || gotN != 1 || pending() != 0 {
		t.Fatalf("payload %+v, n %d, pending %d", got, gotN, pending())
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.audit_log WHERE action = 'jobs.purge' AND (details->>'deleted')::int = 1`); n != 1 {
		t.Errorf("audit rows = %d, want 1", n)
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.job_history WHERE repo_id = $1 AND requested_by = 'api-key:0a'`, repo); n != 1 {
		t.Errorf("history rows = %d, want 1", n)
	}
}
