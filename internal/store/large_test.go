package store_test

import (
	"context"
	"crypto/tls"
	"errors"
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
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgtype"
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
// does not stay in the pool when the values of its large messages can keep
// more than 2 MiB together, whatever the statements, the types of the values
// and the direction are. The read buffer of a row counts with its size, and a
// byte of a statement counts 6 times. Messages of at most 8 KiB do not count.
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
	// params runs a statement with n parameters of size bytes each.
	params := func(n, size int) func() error {
		sql, args := lengths(n)
		for i := range args {
			args[i] = make([]byte, size)
		}
		return exec(sql, args...)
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
		{"5 rows, one after the other", times(5, scan(`SELECT 1, repeat('x', $1::int)::bytea`, 400<<10)), true},
		{"100 parameters of 16 KiB", times(100, exec(`SELECT length($1::bytea)`, make([]byte, 16<<10))), true},
		{"100 rows of 32 KiB", exec(`SELECT i, repeat('x', $1::int)::bytea FROM generate_series(1, 100) i`, 32<<10), true},
		{"40 parameters of 9 KiB", times(40, exec(`SELECT length($1::bytea)`, make([]byte, 9<<10))), true},
		{"300 rows of 9 KiB", exec(`SELECT i, repeat('x', $1::int)::bytea FROM generate_series(1, 300) i`, 9<<10), true},
		{"12 parameters in one statement", params(12, 85<<10), true},
		{"16 parameters in one statement", params(16, 63<<10), true},
		{"32 parameters in one statement", params(32, 31<<10), true},
		{"parameters above the limit", params(4, 88<<10), true},
		{"a row and a parameter", func() error {
			return errors.Join(scan(`SELECT 1, repeat('x', $1::int)::bytea`, mib-1024)(), params(1, 180<<10)())
		}, true},

		{"parameters below the limit", params(4, 85<<10), false},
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

// lengths gives a statement with n parameters of the type bytea and no row,
// and the list for its arguments.
func lengths(n int) (sql string, args []any) {
	sql = `SELECT 1 WHERE length($1::bytea)`
	for i := 2; i <= n; i++ {
		sql += ` + length($` + strconv.Itoa(i) + `::bytea)`
	}
	return sql + ` < 0`, make([]any, n)
}

// liveMiB is the memory of the live objects of the process.
func liveMiB() float64 {
	var m runtime.MemStats
	for range 3 { // the buffer pools of pgx keep a buffer for 2 collections
		runtime.GC()
	}
	runtime.ReadMemStats(&m)
	return float64(m.HeapAlloc) / mib
}

// idlePool is a pool whose connections all ran a statement, and the memory
// that the process has then.
type idlePool struct {
	pool   *pgxpool.Pool
	conns  int
	before float64
}

func newIdlePool(t *testing.T, url string, conns int) *idlePool {
	t.Helper()
	pool, err := store.Open(context.Background(), store.Options{ConnString: url, MaxConns: int32(conns)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	p := &idlePool{pool: pool, conns: conns}
	p.each(t, `SELECT 1`, func() []any { return nil })
	p.before = liveMiB()
	return p
}

// each runs a statement on all connections of the pool. They read their rows
// at the same time, so each row has its own buffer.
func (p *idlePool) each(t *testing.T, sql string, args func() []any) {
	t.Helper()
	ctx := context.Background()
	var conns []*pgxpool.Conn
	var rows []pgx.Rows
	for range p.conns {
		conn, err := p.pool.Acquire(ctx)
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

// check compares the largest memory that the idle connections kept with the
// limit of Spec 3.1.1 "Pool rules". The pool must still work.
func (p *idlePool) check(t *testing.T, most float64) {
	t.Helper()
	t.Logf("%d idle connections keep %.1f MiB, %.2f MiB each", p.conns, most, most/float64(p.conns))
	if most > 2.1*float64(p.conns) {
		t.Errorf("%d idle connections keep %.1f MiB, want at most 2 MiB each", p.conns, most)
	}
	p.each(t, `SELECT 1`, func() []any { return nil })
}

// TestIdlePoolKeepsNoLargeValue: the memory rule of Spec 3.1.1 "Pool rules".
// pgx keeps the last parameter and the last row for each position of a value
// in a statement. Here the statements of a connection leave their values at
// different positions. An idle connection still keeps at most 2 MiB, whatever
// the size of the values is (the read buffers of Spec 10.2.5).
func TestIdlePoolKeepsNoLargeValue(t *testing.T) {
	url := dbtest.New(t)
	for _, c := range []struct{ size, conns int }{
		{25 * mib, 2}, {mib, 16}, {mib/2 + 1, 16}, {mib/2 - 1024, 16}, {mib / 4, 16}, {mib/16 + 1, 16}, {9 << 10, 16},
	} {
		t.Run(strconv.Itoa(c.size), func(t *testing.T) {
			p, most := newIdlePool(t, url, c.conns), 0.0
			for n := 4; n > 0; n-- {
				p.each(t, `SELECT `+strings.Repeat(`1, `, n-1)+`repeat('x', `+strconv.Itoa(c.size)+`)::bytea`, func() []any { return nil })
				most = max(most, liveMiB()-p.before)
			}
			for n := 4; n > 0; n-- { // no row, so the rows from above stay
				sql := `SELECT 1 WHERE length($` + strconv.Itoa(n) + `::bytea) < 0`
				for i := 1; i < n; i++ {
					sql += ` AND $` + strconv.Itoa(i) + `::int = 0`
				}
				p.each(t, sql, func() []any {
					args := make([]any, n)
					for i := range args {
						args[i] = 1
					}
					args[n-1] = make([]byte, c.size)
					return args
				})
				most = max(most, liveMiB()-p.before)
			}
			p.check(t, most)
		})
	}
}

// growing gives the sizes of the parameters of one statement for which pgx
// keeps the most memory. pgx puts all parameters of a statement into one
// array. Here each parameter is just too long for the array of the parameters
// before it. All together they have at most total bytes.
func growing(t *testing.T, total int) (worst []int) {
	t.Helper()
	most := 0
	for first := 1; first < 8192; first += first/16 + 1 {
		var b pgx.ExtendedQueryBuilder
		sd := &pgconn.StatementDescription{}
		var args []any
		var sizes []int
		kept, start := 0, 0
		for next := first; start+next <= total; {
			sizes, args = append(sizes, next), append(args, make([]byte, next))
			sd.ParamOIDs = append(sd.ParamOIDs, pgtype.ByteaOID)
			if err := b.Build(pgtype.NewMap(), sd, args); err != nil {
				t.Fatal(err)
			}
			last := b.ParamValues[len(args)-1]
			kept, start, next = kept+start+cap(last), start+next, cap(last)-len(last)+1
		}
		if kept > most {
			most, worst = kept, sizes
		}
	}
	return worst
}

// TestIdlePoolKeepsNoParameterArrays: the memory rule of Spec 3.1.1 "Pool
// rules" for a statement with more than one parameter. pgx puts all parameters
// of a statement into one array, which grows in steps, and it keeps the old
// array of each parameter: up to 6 times the bytes of the statement. Each size
// is just below a limit: of 1 MiB, and of the 2 MiB with 6 times the bytes. So
// the statement with the smaller size leaves its arrays in the pool.
func TestIdlePoolKeepsNoParameterArrays(t *testing.T) {
	url := dbtest.New(t)
	const conns = 8
	for _, total := range []int{mib - 4096, 2*mib/6 - 4096} {
		equal := func(n int) (sizes []int) {
			for range n {
				sizes = append(sizes, total/n)
			}
			return sizes
		}
		for name, sizes := range map[string][]int{
			"1": equal(1), "4": equal(4), "12": equal(12), "16": equal(16), "32": equal(32), "growing": growing(t, total),
		} {
			t.Run(strconv.Itoa(total>>10)+" KiB/"+name, func(t *testing.T) {
				p := newIdlePool(t, url, conns)
				sql, _ := lengths(len(sizes))
				p.each(t, sql, func() (args []any) {
					for _, n := range sizes {
						args = append(args, make([]byte, n))
					}
					return args
				})
				p.check(t, liveMiB()-p.before)
			})
		}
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
