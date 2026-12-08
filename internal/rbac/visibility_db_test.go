package rbac

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/dbtest"
)

// Spec 8.4 (EE-172): a repo row with private = false needs no permission
// call for repo:read; DBVisibility reads the column as plumbline-api, with
// a case-insensitive name and only installed rows.
func TestDBVisibility(t *testing.T) {
	u := dbtest.New(t)
	admin := dbtest.Conn(t, u)
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO plumbline.tenant (id) VALUES ('default') ON CONFLICT (id) DO NOTHING`,
		`INSERT INTO plumbline.org (tenant_id, platform_key, name) VALUES ('default', '1', 'coderpunch')`,
		`INSERT INTO plumbline.repo (org_id, platform_key, full_name, name, private) SELECT id, '11', 'coderpunch/Open', 'Open', false FROM plumbline.org`,
		`INSERT INTO plumbline.repo (org_id, platform_key, full_name, name, private) SELECT id, '12', 'coderpunch/closed', 'closed', true FROM plumbline.org`,
		`INSERT INTO plumbline.repo (org_id, platform_key, full_name, name, private, state, removed_at) SELECT id, '13', 'coderpunch/gone', 'gone', false, 'removed', now() FROM plumbline.org`,
	} {
		if _, err := admin.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	pool, err := pgxpool.New(ctx, dbtest.URLAs(t, u, dbtest.RoleAPI))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	v := DBVisibility{Pool: pool}
	for repo, want := range map[string]bool{"open": true, "OPEN": true, "closed": false, "gone": false, "unknown": false} {
		got, err := v.Public(ctx, "CoderPunch", repo)
		if err != nil || got != want {
			t.Errorf("%s: %v %v, want %v", repo, got, err, want)
		}
	}
}
