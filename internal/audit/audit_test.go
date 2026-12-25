package audit

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

type recQ struct {
	sql  string
	args []any
}

func (q *recQ) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	q.sql, q.args = sql, args
	return pgconn.CommandTag{}, nil
}

// Spec 3.2 CHECKs and Spec 8.3 "Audit catalogue": a row without actor or
// action, with an actor kind or a result outside the CHECK lists, is
// refused before any statement runs.
func TestInsertRefusesInvalidRows(t *testing.T) {
	good := Row{Actor: "oidc:https://i#s", ActorKind: "oidc", Action: ActionSessionSignOut, Target: SessionTarget("oidc:https://i#s"), Result: ResultOK}
	for _, tc := range []struct {
		name string
		edit func(r *Row)
	}{
		{"no actor", func(r *Row) { r.Actor = "" }},
		{"no action", func(r *Row) { r.Action = "" }},
		{"actor kind", func(r *Row) { r.ActorKind = "ui-session" }},
		{"result", func(r *Row) { r.Result = "error" }},
		{"details", func(r *Row) { r.Details = map[string]any{"x": func() {}} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := good
			tc.edit(&r)
			q := &recQ{}
			if err := Insert(context.Background(), q, r); !errors.Is(err, ErrInvalidRow) || q.sql != "" {
				t.Fatalf("Insert = %v, sql %q", err, q.sql)
			}
		})
	}
	q := &recQ{}
	if err := Insert(context.Background(), q, good); err != nil {
		t.Fatal(err)
	}
	if q.args[3] != "session:oidc:https://i#s" || q.args[5] != "{}" {
		t.Fatalf("args = %v", q.args)
	}
	// Spec 8.3: target NULL when the action has no single object.
	good.Target = ""
	if err := Insert(context.Background(), q, good); err != nil || q.args[3] != nil {
		t.Fatalf("NULL target args = %v, %v", q.args, err)
	}
}
