package store_test

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"syscall"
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
	// Spec 3.1.1 "Pool rules" (ADR-040): the socket buffers have a fixed
	// size. The kernel gives the double value back (socket(7)).
	c, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	raw, err := c.Conn().PgConn().Conn().(syscall.Conn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.Control(func(fd uintptr) {
		for name, opt := range map[string]int{"receive": syscall.SO_RCVBUF, "send": syscall.SO_SNDBUF} {
			if n, err := syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, opt); err != nil || n != 2*store.SocketBuffer {
				t.Errorf("%s buffer of a database connection: %d (%v), want %d", name, n, err, 2*store.SocketBuffer)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
}

// hungServer starts a TCP listener that accepts each connection and never
// answers: a hung server, pooler or middlebox. It returns a connection
// string to it. Cleanup closes the listener and the accepted connections.
func hungServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu    sync.Mutex
		conns []net.Conn
	)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	return "postgres://nobody@" + ln.Addr().String() + "/none?sslmode=disable"
}

// within runs f and fails the test when f does not return within limit.
func within(t *testing.T, limit time.Duration, f func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- f() }()
	select {
	case err := <-done:
		return err
	case <-time.After(limit):
		t.Fatalf("no return within %v", limit)
		return nil
	}
}

// Spec 3.1.1: "At start, a process retries the first connection for 45
// seconds. After that, the process exits". Each attempt is bounded, so a
// server that accepts TCP and never answers cannot hold one attempt past the
// start window (pgxpool's own connect timeout is 2 minutes).
func TestOpenBoundsEachAttempt(t *testing.T) {
	connString := hungServer(t)
	const retry = 3 * time.Second
	start := time.Now()
	err := within(t, 20*time.Second, func() error {
		pool, err := store.Open(context.Background(), store.Options{
			ConnString: connString,
			MaxConns:   1,
			StartRetry: retry,
		})
		if pool != nil {
			pool.Close()
		}
		return err
	})
	if err == nil {
		t.Fatal("Open succeeded against a server that never answers")
	}
	// The window plus the minimum budget of the last attempt plus a margin.
	if d := time.Since(start); d < retry || d > retry+store.MinStartAttempt+2*time.Second {
		t.Fatalf("Open gave up after %v, want about the start window %v", d, retry)
	}
}

// Spec 3.1.1 and Spec 3.7.2 step 1: the migration connection has a connect
// bound, so a controller whose database never answers stops its start (and
// Kubernetes restarts it) instead of hanging with /readyz false.
func TestMigrateBoundsTheConnect(t *testing.T) {
	connString := hungServer(t)
	store.SetMigrateConnectTimeout(t, 2*time.Second)
	start := time.Now()
	err := within(t, 20*time.Second, func() error {
		_, err := store.Migrate(context.Background(), connString, "test")
		return err
	})
	if err == nil {
		t.Fatal("Migrate succeeded against a server that never answers")
	}
	if !strings.Contains(err.Error(), "connecting for the migration") {
		t.Fatalf("error = %v, want the connect error", err)
	}
	if d := time.Since(start); d > 2*time.Second+2*time.Second {
		t.Fatalf("Migrate gave up after %v, want about the connect bound", d)
	}
}
