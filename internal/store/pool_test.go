package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/store"
)

// Spec 9.2 database.*: settings that stop the start before any connection.
func TestOpenRefusesBadOptions(t *testing.T) {
	tests := []struct {
		name    string
		opts    store.Options
		wantErr error
		wantMsg string
	}{
		{name: "iamAuth before M7", opts: store.Options{MaxConns: 4, IAMAuth: true}, wantErr: store.ErrIAMAuthNotSupported},
		{name: "no connections", opts: store.Options{MaxConns: 0}, wantMsg: "maxConnections"},
		{name: "bad connection string", opts: store.Options{MaxConns: 4, ConnString: "postgres://u:secret@host:notaport/db"}, wantMsg: "parsing"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pool, err := store.Open(context.Background(), tc.opts)
			if pool != nil {
				pool.Close()
				t.Fatal("Open returned a pool")
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
			if tc.wantMsg != "" && (err == nil || !strings.Contains(err.Error(), tc.wantMsg)) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.wantMsg)
			}
			if err != nil && strings.Contains(err.Error(), "secret") {
				t.Fatalf("error leaks the password: %v", err)
			}
		})
	}
}

// Spec 3.1.1: the first connection is retried for the start window, then
// Open gives up.
func TestOpenRetriesThenGivesUp(t *testing.T) {
	start := time.Now()
	pool, err := store.Open(context.Background(), store.Options{
		ConnString: "postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1",
		MaxConns:   1,
		StartRetry: 1500 * time.Millisecond,
	})
	if err == nil {
		pool.Close()
		t.Fatal("Open succeeded against a closed port")
	}
	if d := time.Since(start); d < 1500*time.Millisecond || d > 15*time.Second {
		t.Fatalf("Open gave up after %v, want about the start window", d)
	}
}

// Spec 3.1.1, Spec 2.8.3: the pool settings for CNPG failovers.
func TestOpenPoolSettings(t *testing.T) {
	db := dbtest.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := store.Open(ctx, store.Options{ConnString: dbtest.URLAs(t, db, dbtest.RoleAPI), MaxConns: 16})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	cfg := pool.Config()
	if cfg.MaxConns != 16 || cfg.MaxConnLifetime != 30*time.Minute || cfg.MaxConnIdleTime != 5*time.Minute ||
		cfg.HealthCheckPeriod != 30*time.Second {
		t.Fatalf("pool settings = max %d, life %v, idle %v, health %v",
			cfg.MaxConns, cfg.MaxConnLifetime, cfg.MaxConnIdleTime, cfg.HealthCheckPeriod)
	}
	if err := store.CheckSchema(ctx, pool, store.RequiredSchemaAPI); err != nil {
		t.Fatal(err)
	}
}
