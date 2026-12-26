package webhook

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/metrics"
)

// pipeListener gives a server connections in memory, so a test can use the
// time of testing/synctest.
type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	close func()
}

func newPipeListener() *pipeListener {
	l := &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
	l.close = sync.OnceFunc(func() { close(l.done) })
	return l
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}
func (l *pipeListener) Close() error   { l.close(); return nil }
func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{} }

// slowDB begins a transaction after wait, with an error. cut counts the
// transactions whose context ended before. conns, if it is not nil, has one
// place for each connection of the pool.
type slowDB struct {
	countDB
	wait  time.Duration
	cut   atomic.Int64
	conns chan struct{}
}

func (d *slowDB) Begin(ctx context.Context) (pgx.Tx, error) {
	d.begins.Add(1)
	if d.conns != nil {
		d.conns <- struct{}{}
		defer func() { <-d.conns }()
	}
	select {
	case <-ctx.Done():
		d.cut.Add(1)
	case <-time.After(d.wait):
	}
	return nil, errors.New("no database")
}

// answer is the end of one request of slowEnv.send. The code is 0 if the
// server gave no answer.
type answer struct {
	code       int
	retryAfter string
	closes     bool          // the server closes the connection
	after      time.Duration // since the start of the test
}

// slowEnv is the server of the role (Spec 7.1) with the intake, in memory.
type slowEnv struct {
	ln      *pipeListener
	db      *slowDB
	metrics *metrics.Webhook
	start   time.Time
}

// slowTest runs f with a slowEnv in the time of testing/synctest.
func slowTest(t *testing.T, f func(t *testing.T, e *slowEnv)) {
	synctest.Test(t, func(t *testing.T) {
		e := &slowEnv{ln: newPipeListener(), db: &slowDB{}, start: time.Now()}
		e.metrics, _ = metrics.NewWebhook(prometheus.NewRegistry(), []string{"github"}, MetricEvents)
		h, err := New(Options{Verifier: testVerifier{}, DB: e.db, Platform: "github", Deliveries: e.metrics.Deliveries})
		if err != nil {
			t.Fatal(err)
		}
		srv := NewServer("", Mux(h, nil), nil)
		go func() { _ = srv.Serve(e.ln) }()
		defer time.Sleep(time.Second) // net/http waits 500 ms before it closes a connection
		defer srv.Close()
		f(t, e)
	})
}

// send opens a connection and sends the header of a signed delivery with the
// Content-Length of body. It sends the first n bytes of body at once, and the
// rest after pause; with pause 0 it never sends the rest.
func (e *slowEnv) send(body []byte, n int, pause time.Duration) <-chan answer {
	client, server := net.Pipe()
	e.ln.conns <- server
	go func() {
		fmt.Fprintf(client, "POST /webhook HTTP/1.1\r\nHost: x\r\n%s: d\r\n%s: push\r\n%s: %s\r\nContent-Length: %d\r\n\r\n",
			headerDelivery, headerEvent, headerSignature, sign(body), len(body))
		if _, err := client.Write(body[:n]); err != nil || pause == 0 {
			return
		}
		time.Sleep(pause)
		_, _ = client.Write(body[n:])
	}()
	got := make(chan answer, 1)
	go func() {
		defer client.Close()
		a := answer{}
		if res, err := http.ReadResponse(bufio.NewReader(client), nil); err == nil {
			_, _ = io.Copy(io.Discard, res.Body)
			a = answer{code: res.StatusCode, retryAfter: res.Header.Get("Retry-After"), closes: res.Close}
		}
		a.after = time.Since(e.start)
		got <- a
	}()
	return got
}

// deliver sends a complete delivery of n bytes and waits for its answer. An
// answer 503 without Retry-After comes from slowDB: the delivery reached the
// insert.
func (e *slowEnv) deliver(n int) answer {
	return <-e.send(make([]byte, n), n, 0)
}

// TestSlowClients: Spec 4.5.1 step 1 and Spec 11.5.1 TM-03. A client without
// the secret can declare a body and send only a part of it. It then holds its
// connection until the read deadline of 10 s, but no part of the body budget,
// so 100 such clients do not stop the deliveries of GitHub.
func TestSlowClients(t *testing.T) {
	slowTest(t, func(t *testing.T, e *slowEnv) {
		large := make([]byte, 1<<20)
		var slow []<-chan answer
		for range 100 {
			slow = append(slow, e.send(large, 1, 0))
		}
		synctest.Wait()
		for _, n := range []int{20 << 10, 200 << 10, 1 << 20, 3 << 20} {
			before := e.db.begins.Load()
			if a := e.deliver(n); a.code != http.StatusServiceUnavailable || a.retryAfter != "" || e.db.begins.Load() != before+1 {
				t.Errorf("delivery of %d bytes during the slow requests: answer %+v, want the one of the insert", n, a)
			}
		}
		if d := time.Since(e.start); d != 0 {
			t.Errorf("the deliveries waited %v", d)
		}
		for _, c := range slow {
			if a := <-c; a != (answer{code: http.StatusBadRequest, closes: true, after: 10 * time.Second}) {
				t.Fatalf("slow request: %+v, want status 400 after 10 s and a closed connection", a)
			}
		}
		if n := counterValue(t, e.metrics.Deliveries.WithLabelValues("github", "push", ResultBadRequest)); n != 100 {
			t.Errorf("bad-request counted %v, want 100", n)
		}
	})
}

// TestSlowClientsInBudget: Spec 4.5.1 step 1, the rest of the risk. A slow
// client that sent more than the first 64 KiB holds its part of the budget
// until the read deadline of 10 s. Deliveries of up to 64 KiB go on.
func TestSlowClientsInBudget(t *testing.T) {
	slowTest(t, func(t *testing.T, e *slowEnv) {
		var slow []<-chan answer
		for range smallBudget / smallBody {
			slow = append(slow, e.send(make([]byte, smallBody), 65<<10, 0))
		}
		for range 2 {
			slow = append(slow, e.send(make([]byte, MaxBodyBytes), 65<<10, 0))
		}
		synctest.Wait()
		if a := e.deliver(60 << 10); a.code != http.StatusServiceUnavailable || a.retryAfter != "" || a.after != 0 {
			t.Errorf("delivery of 60 KiB: %+v, want the answer of the insert at once", a)
		}
		for i, n := range []int{100 << 10, 3 << 20} {
			begin := time.Since(e.start)
			if a := e.deliver(n); a.code != http.StatusServiceUnavailable || a.retryAfter != "5" || a.after-begin != 2*time.Second {
				t.Errorf("delivery %d of %d bytes: %+v, want 503 with Retry-After 5 after 2 s", i, n, a)
			}
		}
		for _, c := range slow {
			if a := <-c; a.code != http.StatusBadRequest || a.after != 10*time.Second {
				t.Fatalf("slow request: %+v, want status 400 after 10 s", a)
			}
		}
		for _, n := range []int{100 << 10, 3 << 20} {
			if a := e.deliver(n); a.retryAfter != "" {
				t.Errorf("delivery of %d bytes after the slow requests: %+v, want the answer of the insert", n, a)
			}
		}
	})
}

// TestBurst: Spec 4.5.1 step 1. A change of many repositories makes GitHub send
// many deliveries at the same moment. Each one waits for its bytes of the body
// budget, so none is refused: as many as there are connections (Spec 7.1),
// with 4 connections to the database.
func TestBurst(t *testing.T) {
	for _, n := range []int{100 << 10, 1 << 20} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			slowTest(t, func(t *testing.T, e *slowEnv) {
				e.db.wait, e.db.conns = 40*time.Millisecond, make(chan struct{}, 4)
				body := make([]byte, n)
				var burst []<-chan answer
				for range 128 {
					burst = append(burst, e.send(body, n, 0))
				}
				refused := 0
				for _, c := range burst {
					if a := <-c; a.code != http.StatusServiceUnavailable || a.retryAfter != "" {
						refused++
					}
				}
				if refused != 0 {
					t.Errorf("%d of %d deliveries did not reach the insert", refused, len(burst))
				}
			})
		})
	}
}

// TestReadDeadlineEndsWithBody: the read deadline of Spec 7.1 is for the
// body only. A body that arrives just in time gets the full time of the
// insert.
func TestReadDeadlineEndsWithBody(t *testing.T) {
	for _, n := range []int{10, 1 << 20} {
		slowTest(t, func(t *testing.T, e *slowEnv) {
			e.db.wait = 4 * time.Second
			a := <-e.send(bytes.Repeat([]byte("x"), n), 1, 9*time.Second)
			if a.code != http.StatusServiceUnavailable || a.after != 13*time.Second || e.db.cut.Load() != 0 {
				t.Errorf("body of %d bytes in 9 s, insert of 4 s: %+v, %d inserts cut; want the answer of the insert after 13 s", n, a, e.db.cut.Load())
			}
		})
	}
}
