package store_test

import (
	"context"
	"crypto/tls"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/store"
)

const mib = 1 << 20

func openPool(t *testing.T, maxConns int32) *pgxpool.Pool {
	t.Helper()
	pool, err := store.Open(context.Background(), store.Options{ConnString: dbtest.New(t), MaxConns: maxConns})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func backendPID(t *testing.T, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (pid int) {
	t.Helper()
	if err := q.QueryRow(context.Background(), `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return pid
}

// TestLargeMessageClosesConnection: Spec 3.1.1 "Pool rules". A connection
// does not stay in the pool when its large messages had more than 1 MiB
// together, whatever the statements, the types of the values and the
// direction are. Messages of at most 8 KiB do not count.
func TestLargeMessageClosesConnection(t *testing.T) {
	ctx := context.Background()
	pool := openPool(t, 1)
	text := strings.Repeat("x", 2*mib)
	list := make([]string, 4096)
	for i := range list {
		list[i] = text[:512]
	}
	exec := func(sql string, args ...any) func() error {
		return func() error {
			_, err := pool.Exec(ctx, sql, args...)
			return err
		}
	}
	scan := func(sql string, args ...any) func() error {
		return func() error {
			var id int
			var v []byte
			return pool.QueryRow(ctx, sql, args...).Scan(&id, &v)
		}
	}
	batch := func() error {
		var b pgx.Batch
		b.Queue(`SELECT 1`)
		b.Queue(`SELECT length($1::bytea)`, make([]byte, 2*mib))
		b.Queue(`SELECT $1::int, $2::int`, 1, 2)
		return pool.SendBatch(ctx, &b).Close()
	}
	times := func(n int, run func() error) func() error {
		return func() error {
			for range n {
				if err := run(); err != nil {
					return err
				}
			}
			return nil
		}
	}
	for _, c := range []struct {
		name   string
		run    func() error
		closes bool
	}{
		{"parameter bytea", exec(`SELECT length($1::bytea)`, make([]byte, 25*mib)), true},
		{"parameter text", exec(`SELECT length($1::text)`, text), true},
		{"parameter jsonb", exec(`SELECT $1::jsonb IS NULL`, []string{text}), true},
		{"parameter list of small texts", exec(`SELECT cardinality($1::text[])`, list), true},
		{"parameters, large all together", exec(`SELECT length($1::text) + length($2::text) + length($3::text)`, text[:mib/2], text[:mib/2], text[:mib/2]), true},
		{"text of the statement", exec(`SELECT length('` + text + `')`), true},
		{"batch", batch, true},
		{"row", scan(`SELECT 1, repeat('x', $1::int)::bytea`, 25*mib), true},
		{"first of more rows", exec(`SELECT i, repeat('x', $1::int / i)::bytea FROM generate_series(1, 2000) i`, 2*mib), true},

		{"3 parameters, one after the other", times(3, exec(`SELECT length($1::bytea)`, make([]byte, 400<<10))), true},
		{"3 rows, one after the other", times(3, scan(`SELECT 1, repeat('x', $1::int)::bytea`, 400<<10)), true},
		{"100 parameters of 16 KiB", times(100, exec(`SELECT length($1::bytea)`, make([]byte, 16<<10))), true},
		{"100 rows of 32 KiB", exec(`SELECT i, repeat('x', $1::int)::bytea FROM generate_series(1, 100) i`, 32<<10), true},

		{"parameter below the limit", exec(`SELECT length($1::bytea), $2::text, $3::int`, make([]byte, mib-1024), text[:128], 7), false},
		{"row below the limit", scan(`SELECT 1, repeat('x', $1::int)::bytea`, mib-1024), false},
		{"many small rows", exec(`SELECT i, repeat('x', $1::int)::bytea FROM generate_series(1, 4000) i`, 1024), false},
		{"many small parameters", times(200, exec(`SELECT length($1::bytea)`, make([]byte, 7<<10))), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			pool.Reset() // a new connection for each case
			before := backendPID(t, pool)
			if err := c.run(); err != nil {
				t.Fatal(err)
			}
			if closed := backendPID(t, pool) != before; closed != c.closes {
				t.Errorf("connection closed at its release: %v, want %v", closed, c.closes)
			}
		})
	}
}

// TestIdlePoolKeepsNoLargeValue: the memory rule of Spec 3.1.1 "Pool rules".
// pgx keeps the last parameter and the last row for each position of a value
// in a statement. Here the statements of a connection leave their values at
// different positions. An idle connection still keeps at most 2 MiB, whatever
// the size of the values is (the read buffers of Spec 10.2.5).
func TestIdlePoolKeepsNoLargeValue(t *testing.T) {
	ctx := context.Background()
	url := dbtest.New(t)
	live := func() float64 {
		var m runtime.MemStats
		for range 3 { // the buffer pools of pgx keep a buffer for 2 collections
			runtime.GC()
		}
		runtime.ReadMemStats(&m)
		return float64(m.HeapAlloc) / mib
	}
	for _, c := range []struct{ size, conns int }{
		{25 * mib, 2}, {mib, 16}, {mib/2 + 1, 16}, {mib/2 - 1024, 16}, {mib / 4, 16}, {mib/16 + 1, 16}, {9 << 10, 16},
	} {
		t.Run(strconv.Itoa(c.size), func(t *testing.T) {
			pool, err := store.Open(ctx, store.Options{ConnString: url, MaxConns: int32(c.conns)})
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			// each runs a statement on all connections of the pool. They read
			// their rows at the same time, so each row has its own buffer.
			each := func(sql string, args func() []any) {
				t.Helper()
				var conns []*pgxpool.Conn
				var rows []pgx.Rows
				for range c.conns {
					conn, err := pool.Acquire(ctx)
					if err != nil {
						t.Fatal(err)
					}
					r, err := conn.Query(ctx, sql, args()...)
					if err != nil {
						t.Fatal(err)
					}
					r.Next()
					conns, rows = append(conns, conn), append(rows, r)
				}
				for i, r := range rows {
					if r.Close(); r.Err() != nil {
						t.Fatal(r.Err())
					}
					conns[i].Release()
				}
			}
			none := func() []any { return nil }
			each(`SELECT 1`, none)
			before, most := live(), 0.0
			for n := 4; n > 0; n-- {
				each(`SELECT `+strings.Repeat(`1, `, n-1)+`repeat('x', `+strconv.Itoa(c.size)+`)::bytea`, none)
				most = max(most, live()-before)
			}
			for n := 4; n > 0; n-- { // no row, so the rows from above stay
				sql := `SELECT 1 WHERE length($` + strconv.Itoa(n) + `::bytea) < 0`
				for i := 1; i < n; i++ {
					sql += ` AND $` + strconv.Itoa(i) + `::int = 0`
				}
				each(sql, func() []any {
					args := make([]any, n)
					for i := range args {
						args[i] = 1
					}
					args[n-1] = make([]byte, c.size)
					return args
				})
				most = max(most, live()-before)
			}
			t.Logf("%d idle connections keep %.1f MiB, %.2f MiB each", c.conns, most, most/float64(c.conns))
			if most > 2.1*float64(c.conns) {
				t.Errorf("%d idle connections keep %.1f MiB, want at most 2 MiB each", c.conns, most)
			}
			each(`SELECT 1`, none) // the pool still works
		})
	}
}

// TestLargeMessageKeepsSession: a large message has no effect before the
// release. An advisory lock stays held, and the connection outside the pool
// for LISTEN, which uses the settings of the pool (Spec 3.1.1), stays open.
func TestLargeMessageKeepsSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool := openPool(t, 2)
	large := make([]byte, 2*mib)

	c, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	pid := backendPID(t, c)
	if _, err := c.Exec(ctx, `SELECT pg_advisory_lock(4711)`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `SELECT length($1::bytea)`, large); err != nil {
		t.Fatal(err)
	}
	var got bool
	if err := pool.QueryRow(ctx, `SELECT pg_try_advisory_lock(4711)`).Scan(&got); err != nil || got {
		t.Errorf("another session got the lock: %v (%v)", got, err)
	}
	if err := c.QueryRow(ctx, `SELECT pg_advisory_unlock(4711)`).Scan(&got); err != nil || !got {
		t.Errorf("the lock was not held any more: %v (%v)", got, err)
	}
	if now := backendPID(t, c); now != pid {
		t.Errorf("the connection changed from %d to %d before its release", pid, now)
	}

	cfg := pool.Config()
	if err := cfg.BeforeConnect(ctx, cfg.ConnConfig); err != nil {
		t.Fatal(err)
	}
	l, err := pgx.ConnectConfig(ctx, cfg.ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close(context.Background()) }()
	if _, err := l.Exec(ctx, `LISTEN large_test`); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Exec(ctx, `SELECT length($1::bytea)`, large); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `SELECT pg_notify('large_test', $1), length($2::bytea)`, "hello", large); err != nil {
		t.Fatal(err)
	}
	if n, err := l.WaitForNotification(ctx); err != nil || n.Payload != "hello" {
		t.Errorf("notification %v (%v)", n, err)
	}
}

// TestSerialStatementsShareConnection: a caller that runs one statement
// after the other gets the same connection each time. An AfterRelease hook of
// pgxpool breaks this: it gives each connection back in the background.
func TestSerialStatementsShareConnection(t *testing.T) {
	pool := openPool(t, 4)
	pids := map[int]bool{}
	for range 300 {
		pids[backendPID(t, pool)] = true
	}
	if len(pids) != 1 {
		t.Errorf("300 statements, one after the other, used %d connections, want 1", len(pids))
	}
}

// rowServer is a PostgreSQL server that accepts only TLS. It answers a
// statement that is a number with one row of that many bytes, and each other
// statement with no row. conns counts the connections.
func rowServer(t *testing.T, cert tls.Certificate) (addr string, conns *atomic.Int64) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	conns = new(atomic.Int64)
	serve := func(c net.Conn) {
		defer c.Close()
		if m, err := pgproto3.NewBackend(c, c).ReceiveStartupMessage(); err != nil {
			return
		} else if _, ok := m.(*pgproto3.SSLRequest); !ok {
			return
		}
		_, _ = c.Write([]byte{'S'})
		c = tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}})
		b := pgproto3.NewBackend(c, c)
		if _, err := b.ReceiveStartupMessage(); err != nil {
			return
		}
		conns.Add(1)
		b.Send(&pgproto3.AuthenticationOk{})
		b.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		for b.Flush() == nil {
			m, err := b.Receive()
			q, ok := m.(*pgproto3.Query)
			if err != nil || !ok {
				return
			}
			if n, err := strconv.Atoi(q.String); err == nil {
				b.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{{Name: []byte("v"), DataTypeOID: 17, DataTypeSize: -1, TypeModifier: -1}}})
				b.Send(&pgproto3.DataRow{Values: [][]byte{make([]byte, n)}})
				b.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})
			} else {
				b.Send(&pgproto3.EmptyQueryResponse{})
			}
			b.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		}
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
	return ln.Addr().String(), conns
}

// TestLargeMessageTLS: the rule of a large message sees the messages, not the
// records of TLS, which have at most 16 KiB (Spec 3.1.1 "Pool rules").
func TestLargeMessageTLS(t *testing.T) {
	ctx := context.Background()
	ca := newTestCA(t, "plumbline-ca")
	file := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(file, ca.pem, 0o600); err != nil {
		t.Fatal(err)
	}
	addr, conns := rowServer(t, ca.leaf(t))
	host, port, _ := net.SplitHostPort(addr)
	pool, err := store.Open(ctx, store.Options{MaxConns: 1, ConnString: "host=" + host + " port=" + port +
		" user=plumbline_api dbname=plumbline default_query_exec_mode=simple_protocol sslmode=verify-full sslrootcert=" + file})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	want := int64(1)
	for _, c := range []struct {
		name, sql string
		closes    bool
	}{
		{"small row", "1024", false},
		{"row of 1 MiB", "1040000", false},
		{"row of 2 MiB", "2097152", true},
		{"statement of 2 MiB", "--" + strings.Repeat("x", 2*mib), true},
		{"small statement", "-- x", false},
	} {
		if _, err := pool.Exec(ctx, c.sql); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if c.closes {
			want++
		}
		if err := pool.Ping(ctx); err != nil {
			t.Fatal(err)
		}
		if n := conns.Load(); n != want {
			t.Errorf("%s: %d connections, want %d", c.name, n, want)
			want = n
		}
	}
}
