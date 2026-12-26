package logstore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
)

// lossyConn is a database connection that ends when lost is set: pgx reads
// its end, as after a crash of the server.
type lossyConn struct {
	net.Conn
	lost atomic.Bool
}

func (c *lossyConn) Read(b []byte) (int, error) {
	if c.lost.Load() {
		return 0, io.EOF
	}
	return c.Conn.Read(b)
}

// lossyPool is a pool of one connection. The connection ends at the
// statement in which left falls to 0. The next statement gets a new one.
type lossyPool struct {
	*pgxpool.Pool
	conn *lossyConn
	left int
}

func newLossyPool(t *testing.T, env *logstoretest.Env) *lossyPool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(dbtest.URLAs(t, env.URL, dbtest.RoleAPI))
	if err != nil {
		t.Fatal(err)
	}
	p := &lossyPool{}
	dial := cfg.ConnConfig.DialFunc
	cfg.MaxConns = 1
	cfg.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		p.conn = &lossyConn{Conn: c}
		return p.conn, err
	}
	cfg.ConnConfig.Tracer = p
	if p.Pool, err = pgxpool.NewWithConfig(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func (p *lossyPool) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	if p.left--; p.left == 0 {
		p.conn.lost.Store(true)
	}
	return ctx
}

func (*lossyPool) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestReadLostConnection checks Spec 3.5.5: a log is complete only when its
// reader ends without an error. The reader loses its connection at each of
// its statements: before the first part, between two parts, and where it
// asks for a part after the last one.
func TestReadLostConnection(t *testing.T) {
	env := logstoretest.New(t)
	ctx := context.Background()
	pool := newLossyPool(t, env)
	stores, err := NewStores(config.LogStore{}, pool)
	if err != nil {
		t.Fatal(err)
	}
	reader := NewReader(pool, stores, 30)

	debug := env.ActiveJob(t, "coderpunch/lost-debug")
	body := noise(2*PartSize + 1000)
	if _, err := NewArtifacts(stores, 30, nil).Put(ctx, env.API, PutRequest{JobID: debug.ID, Attempt: 1, RepoID: debug.RepoID,
		Kind: KindDebugLog, LogKey: debug.LogKey, Body: bytes.NewReader(body), Max: 128 << 20}); err != nil {
		t.Fatal(err)
	}
	stdout := env.ActiveJob(t, "coderpunch/lost-stdout")
	w, err := NewChunkWriter(ChunkWriterConfig{JobID: stdout.ID, Attempt: 1})
	if err != nil {
		t.Fatal(err)
	}
	var lines []byte
	for _, line := range []string{"first", "second", "third"} {
		w.WriteLine(time.Now(), []byte(line))
		c, _ := w.Flush()
		storeChunk(t, env, c)
		lines = append(lines, line+"\n"...)
	}

	for _, c := range []struct {
		source string
		job    logstoretest.Job
		want   []byte
	}{{SourceDebugLog, debug, body}, {SourceStdout, stdout, lines}} {
		// Each log has 3 parts. The statement 5 does not come.
		for lost := 1; lost <= 5; lost++ {
			jl, err := reader.Open(ctx, c.job.ID)
			if err != nil {
				t.Fatal(err)
			}
			pool.left = lost
			got, err := io.ReadAll(jl.Body)
			pool.left = 0
			if (err == nil) != (lost == 5) || !bytes.HasPrefix(c.want, got) || err == nil && len(got) != len(c.want) {
				t.Errorf("%s, the connection ends at statement %d: %d of %d bytes, %v", c.source, lost, len(got), len(c.want), err)
			}
			_ = jl.Body.Close()
		}
	}
}

// TestReadRefusedConnection checks Spec 3.5.5 with a server that takes a
// connection and closes it before the TLS handshake, as a proxy does while
// the database is down. The error of pgx then wraps io.EOF, and the callers
// of a reader find the end of the log with errors.Is.
func TestReadRefusedConnection(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = io.ReadFull(c, make([]byte, 8)) // the request for TLS
			_ = c.Close()
		}
	}()
	pool, err := pgxpool.New(t.Context(), "postgres://user@"+l.Addr().String()+"/db?sslmode=require")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	rc, err := OpenChunks(t.Context(), pool, uuid.New(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if _, err := rc.Read(make([]byte, 1)); err == nil || errors.Is(err, io.EOF) {
		t.Errorf("a connection that ends before the TLS handshake looks like the end of the log: %v", err)
	}
}
