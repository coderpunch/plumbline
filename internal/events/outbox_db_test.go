package events

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
)

const outboxFixture = `
SET search_path TO plumbline;
INSERT INTO tenant (id) VALUES ('default');
INSERT INTO org (tenant_id, platform_key, name, installation_id) VALUES ('default', '1', 'acme', 10);
INSERT INTO repo (org_id, platform_key, full_name, name) SELECT id, '11', 'acme/one', 'one' FROM org;
`

// Spec 7.9 "Writers of the outbox" and row layout (Design choices: M5
// Q-42, Q-43; plan F item 10): the INSERT of each writer as the roles api
// and controller: pending_sinks are the typed sinks, event_key and the
// names come from the rows in the same statement, absent members are
// absent, and no row is written with sinks [] or typed false.
func TestOutboxInsert(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	db := dbtest.New(t)
	admin := dbtest.Conn(t, db)
	if _, err := admin.Exec(ctx, outboxFixture); err != nil {
		t.Fatal(err)
	}
	var orgID, repoID int64
	if err := admin.QueryRow(ctx, `SELECT org_id, id FROM plumbline.repo`).Scan(&orgID, &repoID); err != nil {
		t.Fatal(err)
	}
	job := uuid.MustParse("fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb")

	for _, role := range []string{dbtest.RoleAPI, dbtest.RoleController} {
		conn := dbtest.ConnAs(t, db, role)
		o := NewOutbox(config.Events{Sinks: []string{"kafka", "log"}, Typed: true})
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := o.WriteForRepo(ctx, tx, TypeJobQueued, repoID, &job, JobQueued{Reason: "hourly", Priority: 10, Change: ChangeInserted}); err != nil {
			t.Fatalf("%s: %v", role, err)
		}
		if err := o.WriteForRepo(ctx, tx, TypePRCreated, repoID, nil, PRCreated{PRNumber: 3, PRTitle: "t", BranchName: "b", Link: "l"}); err != nil {
			t.Fatalf("%s: %v", role, err)
		}
		if err := o.WriteForOrg(ctx, tx, TypeOrgInstalled, orgID, OrgInstallation{InstallationID: 10, RepositorySelection: new("all")}); err != nil {
			t.Fatalf("%s: %v", role, err)
		}
		if err := o.WriteKeyed(ctx, tx, TypeQueueChanged, "big", QueueChanged{Queue: "big", Action: QueueCreated}); err != nil {
			t.Fatalf("%s: %v", role, err)
		}
		if err := o.WriteForRepo(ctx, tx, TypeJobQueued, 999999, nil, JobQueued{}); !errors.Is(err, ErrNoRow) {
			t.Fatalf("%s: unknown repository: %v", role, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}

	rows, err := admin.Query(ctx, `SELECT id, type, schema_version, event_key, payload, created_at, pending_sinks
  FROM plumbline.event_outbox ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		e     TypedEvent
		sinks []string
	}
	got, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var (
			id       int64
			typ, key string
			ver      int
			payload  []byte
			created  time.Time
			sinks    []string
		)
		if err := r.Scan(&id, &typ, &ver, &key, &payload, &created, &sinks); err != nil {
			return row{}, err
		}
		e, err := FromRow(id, typ, ver, key, payload, created)
		return row{e, sinks}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 8 {
		t.Fatalf("%d rows, want 8", len(got))
	}
	want := []struct{ typ, key, org, repo, job, data string }{
		{TypeJobQueued, "acme/one", "acme", "acme/one", job.String(), `{"reason":"hourly","priority":10,"change":"inserted","queueName":null,"notBefore":null}`},
		{TypePRCreated, "acme/one", "acme", "acme/one", "", `{"prNumber":3,"prTitle":"t","branchName":"b","link":"l"}`},
		{TypeOrgInstalled, "acme", "acme", "", "", `{"installationId":10,"repositorySelection":"all"}`},
		{TypeQueueChanged, "big", "", "", "", `{"queue":"big","action":"created","target":null}`},
	}
	for i, r := range got {
		w := want[i%4]
		if r.e.Type != w.typ || r.e.Key != w.key || r.e.Org != w.org || r.e.Repository != w.repo || r.e.JobID != w.job ||
			r.e.SchemaVersion != SchemaVersion || !slices.Equal(r.sinks, []string{"kafka", "log"}) {
			t.Errorf("row %d: %+v sinks %v", i, r.e, r.sinks)
		}
		if !sameJSON(t, r.e.Data, w.data) {
			t.Errorf("row %d: data %s, want %s", i, r.e.Data, w.data)
		}
	}
	// The payload has no member without a value (Q-43).
	var keys []string
	if err := admin.QueryRow(ctx, `SELECT array_agg(k ORDER BY k) FROM plumbline.event_outbox, jsonb_object_keys(payload) k
 WHERE type = 'queue.changed'`).Scan(&keys); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(keys, []string{"data", "data"}) {
		t.Errorf("queue.changed payload members %v", keys)
	}

	// No row with sinks [] or typed false (Spec 7.9, Spec 3.2).
	for _, c := range []config.Events{{Typed: true}, {Sinks: []string{"kafka"}, Typed: false, RawStream: true}} {
		o := NewOutbox(c)
		if err := o.WriteForRepo(ctx, admin, TypeJobQueued, repoID, nil, JobQueued{}); err != nil {
			t.Fatal(err)
		}
		if err := o.WriteKeyed(ctx, admin, TypeQueueChanged, "q", QueueChanged{}); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM plumbline.event_outbox`).Scan(&n); err != nil || n != 8 {
		t.Fatalf("%d rows after writes without typed sinks, want 8 (%v)", n, err)
	}
}

func sameJSON(t *testing.T, a json.RawMessage, b string) bool {
	t.Helper()
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	xa, _ := json.Marshal(x)
	ya, _ := json.Marshal(y)
	return string(xa) == string(ya)
}
