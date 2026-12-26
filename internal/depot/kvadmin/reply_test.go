package kvadmin

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"
)

// scanServer is a Valkey with TLS for the tests of the replies: it accepts
// each user, and scan writes the reply of EVAL.
type scanServer struct {
	addr  string
	ca    *testCA
	conns atomic.Int64
	scan  atomic.Pointer[func(w io.Writer)]
}

func newScanServer(t *testing.T) *scanServer {
	t.Helper()
	s := &scanServer{ca: newTestCA(t, "CA")}
	ln, err := tls.Listen("tcp", "localhost:0", &tls.Config{Certificates: []tls.Certificate{s.ca.leaf(t, time.Now().Add(time.Hour))}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	s.addr = net.JoinHostPort("localhost", port)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.conns.Add(1)
			go s.serve(c)
		}
	}()
	return s
}

func (s *scanServer) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	r := bufio.NewReader(c)
	number := func() int {
		line, err := r.ReadString('\n')
		if err != nil {
			return -1
		}
		n, _ := strconv.Atoi(strings.TrimSpace(line[1:]))
		return n
	}
	for {
		args := make([]string, max(number(), 0))
		for i := range args {
			b := make([]byte, number()+2)
			if _, err := io.ReadFull(r, b); err != nil {
				return
			}
			args[i] = string(b[:len(b)-2])
		}
		switch {
		case len(args) == 0:
			return
		case args[0] == "HELLO":
			_, _ = io.WriteString(c, "%3\r\n$6\r\nserver\r\n$6\r\nvalkey\r\n$5\r\nproto\r\n:3\r\n$7\r\nmodules\r\n*0\r\n")
		case args[0] == "EVAL":
			(*s.scan.Load())(c)
		default:
			_, _ = io.WriteString(c, "+OK\r\n")
		}
	}
}

func (s *scanServer) client(t *testing.T) *Client {
	t.Helper()
	pool := x509.NewCertPool()
	pool.AddCert(s.ca.cert)
	c := New(Options{Address: s.addr, User: "admin", Password: "pw", RootCAs: func() (*x509.CertPool, error) { return pool, nil }})
	t.Cleanup(c.Close)
	return c
}

// names writes a reply of namesScript with n names of size bytes, the hash
// included.
func names(n, size int) func(io.Writer) {
	name := strings.Repeat("a", size)
	return func(w io.Writer) {
		b := bufio.NewWriter(w)
		_, _ = fmt.Fprintf(b, "*2\r\n$1\r\n0\r\n*%d\r\n", n)
		for range n {
			_, _ = fmt.Fprintf(b, "$%d\r\n", size)
			_, _ = b.WriteString(name)
			if _, err := b.WriteString("\r\n"); err != nil {
				return
			}
		}
		_ = b.Flush()
	}
}

// TestReplyTooLarge (Spec 6.5): the controller refuses a reply of more than 2
// MiB before it makes room for it, and does not send the command again. The
// next command gets a new connection. A reply below the limit gives all names.
func TestReplyTooLarge(t *testing.T) {
	s := newScanServer(t)
	c := s.client(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	for _, tc := range []struct {
		name string
		scan func(io.Writer)
	}{
		{"one name of 64 MiB", names(1, 64<<20)},
		{"3 names of 1 MiB", names(3, 1<<20)},
		{"200,000 short names", names(200_000, 1)},
		{"a count above all limits", func(w io.Writer) { _, _ = io.WriteString(w, "*2\r\n$1\r\n0\r\n*9000000000000000000\r\n") }},
		{"a length above all limits", func(w io.Writer) { _, _ = io.WriteString(w, "*2\r\n$1\r\n0\r\n*1\r\n$9000000000000000000\r\n") }},
	} {
		s.scan.Store(&tc.scan)
		before := s.conns.Load()
		var m0, m1 runtime.MemStats
		runtime.ReadMemStats(&m0)
		_, _, err := c.NamesPage(ctx, 0, "plb:a:*", PurgeBatch)
		runtime.ReadMemStats(&m1)
		if !errors.Is(err, ErrReplyTooLarge) {
			t.Errorf("%s: error %v, want ErrReplyTooLarge", tc.name, err)
		}
		if n := s.conns.Load() - before; n > 1 {
			t.Errorf("%s: %d connections; the command was sent again", tc.name, n)
		}
		if n := m1.TotalAlloc - m0.TotalAlloc; n > 5<<20 {
			t.Errorf("%s: %d bytes allocated", tc.name, n)
		}
	}
	ok := names(1000, 16+256)
	s.scan.Store(&ok)
	next, got, err := c.NamesPage(ctx, 0, "plb:a:*", PurgeBatch)
	if err != nil || next != 0 || len(got) != 1000 || got[999] != (Name{Start: strings.Repeat("a", 256), Hash: 0xaaaaaaaaaaaaaaaa}) {
		t.Errorf("after a refused reply: %d, %d names, %v", next, len(got), err)
	}
	// Each answer that is not the answer of the script is an error.
	for name, call := range map[string]func() error{
		"purge": func() error { _, _, err := c.PurgePage(ctx, 0, "plb:a:*", PurgeBatch); return err },
		"names": func() error { _, _, err := c.NamesPage(ctx, 0, "plb:a:*", PurgeBatch); return err },
	} {
		for _, bad := range []string{"+OK\r\n", "*0\r\n", "*1\r\n$1\r\n0\r\n", "*2\r\n$1\r\nx\r\n:1\r\n",
			"*2\r\n$1\r\n0\r\n$1\r\n1\r\n", "*2\r\n$1\r\n0\r\n*1\r\n$3\r\nabc\r\n"} {
			reply := func(w io.Writer) { _, _ = io.WriteString(w, bad) }
			s.scan.Store(&reply)
			if err := call(); err == nil {
				t.Errorf("%s: the answer %q gave no error", name, bad)
			}
		}
	}
}

// TestReplyConn: replyConn changes no reply below the limit, in whatever
// parts it comes, and counts each reply alone.
func TestReplyConn(t *testing.T) {
	replies := []string{
		"+OK\r\n", "-ERR no\r\n", ":12\r\n", "_\r\n", "#t\r\n", ",1.5\r\n", "(123456789012345678901234567890\r\n",
		"$-1\r\n", "*-1\r\n", "$0\r\n\r\n", "$5\r\na\r\nbc\r\n", "=8\r\ntxt:info\r\n", "!5\r\nERR x\r\n", "*0\r\n",
		"%2\r\n$1\r\na\r\n:1\r\n$1\r\nb\r\n*2\r\n:2\r\n:3\r\n", "~2\r\n:1\r\n:2\r\n", ">2\r\n+push\r\n:1\r\n",
		"|1\r\n+ttl\r\n:3600\r\n$1\r\nv\r\n", "*2\r\n$1\r\n7\r\n*2\r\n$3\r\nabc\r\n$-1\r\n",
		"$" + strconv.Itoa(3<<19) + "\r\n" + strings.Repeat("v", 3<<19) + "\r\n",
	}
	stream := strings.Join(replies, "") + strings.Join(replies, "")
	for name, r := range map[string]io.Reader{
		"whole": strings.NewReader(stream), "half": iotest.HalfReader(strings.NewReader(stream)),
		"bytes": iotest.OneByteReader(strings.NewReader(stream)),
	} {
		got, err := io.ReadAll(&replyConn{Conn: readConn{r: r}})
		if err != nil || string(got) != stream {
			t.Errorf("%s: %d of %d bytes, %v", name, len(got), len(stream), err)
		}
	}
	for _, bad := range []string{"$?\r\n", "$-2\r\n", "*x\r\n", "$\r\n"} {
		if _, err := io.ReadAll(&replyConn{Conn: readConn{r: strings.NewReader(bad)}}); err == nil {
			t.Errorf("the header %q was accepted", bad)
		}
	}
	// A line without an end counts too.
	r := &replyConn{Conn: readConn{r: io.MultiReader(strings.NewReader("-ERR "), endless{})}}
	if n, err := io.Copy(io.Discard, r); !errors.Is(err, ErrReplyTooLarge) || n > maxReplyBytes {
		t.Errorf("a line without an end: %d bytes, %v", n, err)
	}
	// The error stays: no later read gives a part of the refused reply.
	if n, err := r.Read(make([]byte, 10)); n != 0 || !errors.Is(err, ErrReplyTooLarge) {
		t.Errorf("read after the error: %d, %v", n, err)
	}
}

type readConn struct {
	net.Conn
	r io.Reader
}

func (c readConn) Read(p []byte) (int, error) { return c.r.Read(p) }

type endless struct{}

func (endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	return len(p), nil
}
