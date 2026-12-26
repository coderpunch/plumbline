package kvadmin_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/depot/kvadmin"
	"github.com/coderpunch/plumbline/internal/depot/kvtest"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// rawJob is a connection of a job user without a client library: the code of
// a job can send any bytes, also a part of a command.
type rawJob struct {
	net.Conn
	r *bufio.Reader
}

func dialRaw(s *kvtest.Server, user, password string) (*rawJob, error) {
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 10 * time.Second}, Config: &tls.Config{RootCAs: s.RootCAs, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS12}}
	conn, err := d.Dial("tcp", s.Direct)
	if err != nil {
		return nil, err
	}
	c := &rawJob{Conn: conn, r: bufio.NewReader(conn)}
	if err := c.command("AUTH", user, password); err != nil {
		_ = c.close()
		return nil, err
	}
	return c, nil
}

// close closes the TCP connection at once; the close of TLS would wait for a
// server that does not read.
func (c *rawJob) close() error { return c.Conn.(*tls.Conn).NetConn().Close() }

func (c *rawJob) send(args ...string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, a := range args {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(a), a)
	}
	_, err := io.WriteString(c, b.String())
	return err
}

// refusal is an error answer of depot-kv.
type refusal string

func (r refusal) Error() string { return fmt.Sprintf("answer %.200q", string(r)) }

// answer reads an answer of one line.
func (c *rawJob) answer() error {
	line, err := c.r.ReadString('\n')
	if err == nil && line[0] == '-' {
		err = refusal(line)
	}
	return err
}

func (c *rawJob) command(args ...string) error {
	if err := c.send(args...); err != nil {
		return err
	}
	return c.answer()
}

// refused sends a command that depot-kv must refuse with the error code.
func (c *rawJob) refused(code string, args ...string) error {
	err := c.command(args...)
	var r refusal
	switch {
	case errors.As(err, &r) && strings.HasPrefix(string(r), "-"+code+" "):
		return nil
	case err == nil || errors.As(err, &r):
		return fmt.Errorf("%w: %.30s: %v, want %s", errAttack, strings.Join(args, " "), err, code)
	}
	return err // the connection
}

// each sends n commands with many of them in one write. command appends one.
func (c *rawJob) each(n int, command func(b []byte, i int) []byte) error {
	const batch = 200
	var b []byte
	for i := 0; i < n; i += batch {
		b = b[:0]
		for j := i; j < min(i+batch, n); j++ {
			b = command(b, j)
		}
		if _, err := c.Write(b); err != nil {
			return err
		}
		for range min(batch, n-i) {
			if err := c.answer(); err != nil {
				return err
			}
		}
	}
	return nil
}

// fill sets n keys with the prefix and values of size bytes.
func (c *rawJob) fill(prefix string, n, size int) error {
	value := strings.Repeat("v", size)
	return c.each(n, func(b []byte, i int) []byte {
		return fmt.Appendf(b, "*3\r\n$3\r\nSET\r\n$%d\r\n%s%07d\r\n$%d\r\n%s\r\n", len(prefix)+7, prefix, i, size, value)
	})
}

// hostileLimit is just below proto-max-bulk-len.
const hostileLimit = 16<<20 - 1024

// An attack ends with errDone when its work is done. errAttack is a fault of
// the test: depot-kv takes a command that it must refuse.
var errDone, errAttack = errors.New("done"), errors.New("attack")

// hostileJobs are the ways in which the code of a job can ask depot-kv for
// memory with the commands of its ACL user. Each of conns connections runs do
// until stop or errDone; after another error, the job connects again. peak is
// the largest peak of the container after the attack in MiB. The highest one is
// the memory limit (2048 MiB) without the parts of Spec 6.2 that this test does
// not use or that cgroup v1 does not count: the socket buffers of 500
// connections (137 MiB), their TLS handshakes (65 MiB) and the TLS sessions
// (23 MiB).
func hostileJobs() []struct {
	name  string
	conns int
	time  time.Duration
	peak  int64
	do    func(c *rawJob, conn, round int, stop time.Time) error
} {
	const short, long = 3 * time.Second, 3 * time.Minute // a long one ends with errDone
	big := strings.Repeat("k", hostileLimit)
	hold := func(stop time.Time) error { time.Sleep(min(time.Second, time.Until(stop))); return io.EOF }
	return []struct {
		name  string
		conns int
		time  time.Duration
		peak  int64
		do    func(c *rawJob, conn, round int, stop time.Time) error
	}{
		// The keys of the other tenant go, and the allocator must give their
		// memory back before the next value comes.
		{"values", 7, short, 1100, func(c *rawJob, i, n int, _ time.Time) error {
			return c.command("SET", fmt.Sprintf("plb:a:v%d-%d", i, n), big)
		}},
		{"key names", 4, short, 1200, func(c *rawJob, i, n int, _ time.Time) error {
			return c.command("SET", fmt.Sprintf("plb:a:n%d-%d-", i, n)+big[:hostileLimit-64], "v")
		}},
		{"commands without an end", 150, short, 1400, func(c *rawJob, i, _ int, stop time.Time) error {
			if _, err := fmt.Fprintf(c, "*3\r\n$3\r\nSET\r\n$7\r\nplb:a:x\r\n$%d\r\n%s", len(big), big[1:]); err != nil {
				return err
			}
			return hold(stop)
		}},
		// Valkey counts a small argument with less memory than it needs.
		{"many arguments", 8, short, 1400, func(c *rawJob, _, _ int, stop time.Time) error {
			if _, err := io.WriteString(c, "*1000000000\r\n$3\r\nDEL\r\n"); err != nil {
				return err
			}
			part := strings.Repeat("$1\r\nx\r\n", 1<<16)
			for time.Now().Before(stop) {
				if _, err := io.WriteString(c, part); err != nil {
					return err
				}
			}
			return io.EOF
		}},
		{"answers that nobody reads", 60, short, 1400, func(c *rawJob, _, _ int, stop time.Time) error {
			if err := c.command("SET", "plb:a:big", big); err != nil {
				return err
			}
			if _, err := io.WriteString(c, strings.Repeat("*2\r\n$3\r\nGET\r\n$9\r\nplb:a:big\r\n", 200)); err != nil {
				return err
			}
			return hold(stop)
		}},
		// The ACL log of Valkey keeps the names of 128 refused commands by
		// default, here 2.5 GiB.
		{"refused commands", 4, long, 1400, func(c *rawJob, i, _ int, _ time.Time) error {
			for n := range 16 {
				if err := c.refused("NOPERM", "SET", fmt.Sprintf("plb:b:r%d-%d-", i, n)+big[:hostileLimit-64], "v"); err != nil {
					return err
				}
				if err := c.refused("WRONGPASS", "AUTH", fmt.Sprintf("r%d-%d-", i, n)+big[:hostileLimit-64], "x"); err != nil {
					return err
				}
			}
			return errDone
		}},
		// The memory for one large value is the memory of many small keys. By
		// default, Valkey deletes keys for at most 0.5 ms before it stores the
		// value all the same.
		{"small keys", 4, long, 1400, func(c *rawJob, i, _ int, _ time.Time) error {
			if err := c.fill(fmt.Sprintf("plb:a:s%d-", i), 925_000, 150); err != nil {
				return err
			}
			return errDone
		}},
		{"large values after small keys", 7, long, 1400, func(c *rawJob, i, _ int, _ time.Time) error {
			for n := range 20 {
				if err := c.command("SET", fmt.Sprintf("plb:a:l%d-%d", i, n), big); err != nil {
					return err
				}
			}
			return errDone
		}},
		// Each fourth key stays, so almost no page of the allocator is empty.
		// The next keys have another size and cannot use the free parts.
		{"deleted keys", 4, long, 1823, func(c *rawJob, i, _ int, _ time.Time) error {
			for _, size := range []int{3400, 4080, 4896} {
				prefix, n := fmt.Sprintf("plb:a:d%d-%d-", i, size), 250<<20/size
				if err := c.fill(prefix, n, size); err != nil {
					return err
				}
				if err := c.each(n/4, func(b []byte, j int) []byte {
					b = append(b, "*4\r\n$3\r\nDEL\r\n"...)
					for k := range 3 {
						b = fmt.Appendf(b, "$%d\r\n%s%07d\r\n", len(prefix)+7, prefix, 4*j+k)
					}
					return b
				}); err != nil {
					return err
				}
			}
			return errDone
		}},
	}
}

// Spec 6.2 and TM-20: the code of a job cannot stop depot-kv or the use of
// depot-kv by another job. The server has maxmemory and the memory limit of
// the chart and is full. The hostile job loses connections; the other job
// loses no command, and depot-kv does not start again. At maxclients, the
// connections that exist stay in use, and a new client gets an answer at once.
func TestIT12HostileJob(t *testing.T) {
	s := kvtest.StartFullSize(t)
	admin := adminClient(t, s)
	ctx := context.Background()
	first, err := admin.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hostile, hostilePW, other, otherPW := uuid.New(), newPassword(t), uuid.New(), newPassword(t)
	setUser(t, admin, hostile, "a", jobconfig.KVReadWrite, hostilePW)
	setUser(t, admin, other, "b", jobconfig.KVReadWrite, otherPW)
	c, err := dialRaw(s, kvadmin.UserName(other), otherPW)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.close() }()

	// Valkey counts the names of a connection for no limit, so a job can set
	// none: 100 connections with names of 16 MiB would stop depot-kv.
	j, err := dialRaw(s, kvadmin.UserName(hostile), hostilePW)
	if err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{j.refused("ERR", "HELLO", "2", "SETNAME", "x"), j.refused("NOPERM", "CLIENT", "SETNAME", "x"),
		j.refused("NOPERM", "CLIENT", "SETINFO", "LIB-NAME", "x")} {
		if err != nil {
			t.Error(err)
		}
	}
	_ = j.close()

	// 1.1 GB of keys of the other tenant, more than maxmemory.
	value := strings.Repeat("v", 100_000)
	for i := range 110 {
		for j := range 100 {
			if err := c.send("SET", fmt.Sprintf("plb:b:%d-%d", i, j), value); err != nil {
				t.Fatal(err)
			}
		}
		for range 100 {
			if err := c.answer(); err != nil {
				t.Fatal(err)
			}
		}
	}

	for _, h := range hostileJobs() {
		stop := time.Now().Add(h.time)
		var jobs sync.WaitGroup
		for i := range h.conns {
			jobs.Go(func() {
				for n := 0; time.Now().Before(stop); time.Sleep(20 * time.Millisecond) {
					j, err := dialRaw(s, kvadmin.UserName(hostile), hostilePW)
					if err != nil {
						continue
					}
					_ = j.SetDeadline(stop)
					for ; err == nil && time.Now().Before(stop); n++ {
						err = h.do(j, i, n, stop)
					}
					_ = j.close()
					if errors.Is(err, errAttack) {
						t.Errorf("%s: %v", h.name, err)
					}
					if errors.Is(err, errDone) {
						return
					}
				}
			})
		}
		done := make(chan struct{})
		go func() { jobs.Wait(); close(done) }()
		good, slowest := 0, time.Duration(0)
		for run := true; run; {
			t0 := time.Now()
			if err := c.command("SET", "plb:b:x", value); err != nil {
				t.Fatalf("%s: a command of the other job: %v (after %d commands)", h.name, err, good)
			}
			good, slowest = good+1, max(slowest, time.Since(t0))
			select {
			case <-done:
				run = false
			case <-time.After(20 * time.Millisecond):
			}
		}
		now, err := admin.Info(ctx)
		if err != nil || now.RunID != first.RunID {
			t.Fatalf("%s: depot-kv stopped: %v", h.name, err)
		}
		peak := s.PeakMemory(t) >> 20
		t.Logf("%s: other job %d commands, slowest %s; peak of the container %d MiB; %d closed clients",
			h.name, good, slowest.Round(time.Millisecond), peak, now.EvictedClients)
		if peak > h.peak {
			t.Errorf("%s: peak of the container %d MiB, want at most %d MiB", h.name, peak, h.peak)
		}
	}
	if now, err := admin.Info(ctx); err != nil || now.EvictedClients == 0 {
		t.Errorf("INFO %+v, %v: depot-kv closed no connection of the hostile job", now, err)
	}

	// The purge of the long names does not stop depot-kv (Spec 6.5).
	var logs bytes.Buffer
	h := kvadmin.PurgeHandler(kvadmin.PurgeOptions{Admin: admin, Known: map[string]struct{}{"a": {}}, Log: slog.New(slog.NewJSONHandler(&logs, nil))})
	if err := h.Handle(ctx, tasks.Run{Task: &queue.Task{Action: model.TaskDepotKVPurge, Payload: json.RawMessage(`{"domain":"a"}`)}}); err != nil {
		t.Errorf("purge: %v", err)
	}

	// maxclients.
	var held []*rawJob
	defer func() {
		for _, j := range held {
			_ = j.close()
		}
	}()
	for err = nil; err == nil && len(held) < 1000; {
		var j *rawJob
		if j, err = dialRaw(s, kvadmin.UserName(hostile), hostilePW); err == nil {
			held = append(held, j)
		}
	}
	if len(held) < 490 || len(held) > 500 {
		t.Errorf("a job holds %d connections, want about maxclients (500)", len(held))
	}
	if err := c.command("SET", "plb:b:x", "v"); err != nil {
		t.Errorf("a command of the other job at maxclients: %v", err)
	}
	now, err := admin.Info(ctx)
	if err != nil || now.RunID != first.RunID || now.RejectedConnections == 0 {
		t.Errorf("INFO at maxclients: %+v, %v; want run_id %s and a rejected connection", now, err, first.RunID)
	}
}
