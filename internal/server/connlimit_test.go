package server

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

// limitGroup is a group with one listener of role and a count of the
// refused connections.
type limitGroup struct {
	addr string
	mu   sync.Mutex
	n    map[string]int
	log  *lockedBuffer
}

func (g *limitGroup) refused(reason string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.n[reason]
}

func listenLimited(t *testing.T, role config.Role, name string, h http.Handler) *limitGroup {
	t.Helper()
	lg := &limitGroup{n: map[string]int{}, log: &lockedBuffer{}}
	g := NewGroup(slog.New(slog.NewJSONHandler(lg.log, nil)))
	g.LimitConns(role, func(listener, reason string) {
		lg.mu.Lock()
		defer lg.mu.Unlock()
		if listener != name {
			t.Errorf("a refusal of the listener %q, want %q", listener, name)
		}
		lg.n[reason]++
	})
	srv, err := New(role, name, "127.0.0.1:0", h, nil)
	if err != nil {
		t.Fatal(err)
	}
	addr, err := g.Listen(name, srv)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	lg.addr = addr.String()
	return lg
}

// dialFrom opens a connection from the address ip of the loopback network
// and sends one request. ok is false when the server closed it.
func dialFrom(t *testing.T, addr, ip string) (c net.Conn, ok bool) {
	t.Helper()
	d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(ip)}, Timeout: 5 * time.Second}
	c, err := d.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, ask(c)
}

// ask sends one request on c and reads the answer.
func ask(c net.Conn) bool {
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		return false
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode == http.StatusNotFound
}

// Spec 7.1 "Connection limits" (ADR-040): one client address holds at most
// PerAddress connections of the listener. The others are closed at once and
// counted, other addresses still connect, and a closed connection gives its
// place back.
func TestConnLimitPerAddress(t *testing.T) {
	g := listenLimited(t, config.RoleAPI, ListenerJobAPI, http.NotFoundHandler())
	l := listenerLimits[config.RoleAPI][ListenerJobAPI].Conns
	var conns []net.Conn
	for i := range l.PerAddress {
		c, ok := dialFrom(t, g.addr, "127.0.0.1")
		if !ok {
			t.Fatalf("connection %d of %d was refused", i+1, l.PerAddress)
		}
		conns = append(conns, c)
	}
	for range 3 {
		if _, ok := dialFrom(t, g.addr, "127.0.0.1"); ok {
			t.Fatalf("a connection above the %d of one address got an answer", l.PerAddress)
		}
	}
	if _, ok := dialFrom(t, g.addr, "127.0.0.2"); !ok {
		t.Error("another address was refused")
	}
	waitFor(t, func() bool { return g.refused("address") == 3 }) // the count comes after the close
	if n := g.refused("total"); n != 0 {
		t.Errorf("refused{total} = %d, want 0", n)
	}
	if n := strings.Count(g.log.String(), "above the connection limit"); n != 1 {
		t.Errorf("%d log lines for the refused connections of one minute, want 1", n)
	}
	for _, c := range conns { // the open ones still work
		if !ask(c) {
			t.Error("an open connection stopped after the refusals")
		}
	}
	_ = conns[0].Close()
	waitFor(t, func() bool { _, ok := dialFrom(t, g.addr, "127.0.0.1"); return ok })
}

// Spec 7.1 "Connection limits" (ADR-040): the listener holds at most Total
// connections. An address without an open connection still gets one (the
// probe of the kubelet, the first connection of another client), up to
// connReserve above Total.
func TestConnLimitTotal(t *testing.T) {
	g := listenLimited(t, config.RoleDepotHTTP, ListenerMetrics, http.NotFoundHandler())
	total := listenerLimits[config.RoleDepotHTTP][ListenerMetrics].Conns.Total
	var first net.Conn
	for i := range total {
		c, ok := dialFrom(t, g.addr, "127.0.0.1")
		if !ok {
			t.Fatalf("connection %d of %d was refused", i+1, total)
		}
		if first == nil {
			first = c
		}
	}
	if _, ok := dialFrom(t, g.addr, "127.0.0.1"); ok {
		t.Fatalf("a connection above the %d of the listener got an answer", total)
	}
	for i := range connReserve {
		ip := fmt.Sprintf("127.0.1.%d", i+1)
		if _, ok := dialFrom(t, g.addr, ip); !ok {
			t.Fatalf("the first connection of the address %s was refused", ip)
		}
		if _, ok := dialFrom(t, g.addr, ip); ok {
			t.Fatalf("a second connection of the address %s used the reserve", ip)
		}
	}
	if _, ok := dialFrom(t, g.addr, "127.0.2.1"); ok {
		t.Fatalf("a connection above the reserve of %d got an answer", connReserve)
	}
	waitFor(t, func() bool { return g.refused("total") == 1+connReserve+1 }) // the count comes after the close
	if n := g.refused("address"); n != 0 {
		t.Errorf("refused{address} = %d, want 0", n)
	}
	if !ask(first) {
		t.Error("an open connection stopped after the refusals")
	}
}

// Spec 7.1 "Connection limits" (ADR-040): the listeners api and https of a
// role count their connections together, so the memory sum of the role has
// one row for both.
func TestConnLimitTogether(t *testing.T) {
	for _, role := range []config.Role{config.RoleAPI, config.RoleWebhook} {
		n := map[string]int{}
		var mu sync.Mutex
		g := NewGroup(nil)
		g.LimitConns(role, func(listener, reason string) {
			mu.Lock()
			defer mu.Unlock()
			n[listener+" "+reason]++
		})
		addrs := map[string]string{}
		for _, name := range []string{ListenerAPI, ListenerHTTPS, ListenerMetrics} {
			srv, err := New(role, name, "127.0.0.1:0", http.NotFoundHandler(), nil)
			if err != nil {
				t.Fatal(err)
			}
			a, err := g.Listen(name, srv)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = srv.Close() })
			addrs[name] = a.String()
		}
		total := listenerLimits[role][ListenerAPI].Conns.Total
		var first net.Conn
		for i := range total {
			name := []string{ListenerAPI, ListenerHTTPS}[i%2]
			c, ok := dialFrom(t, addrs[name], "127.0.0.1")
			if !ok {
				t.Fatalf("%s: connection %d of %d (%s) was refused", role, i+1, total, name)
			}
			if first == nil {
				first = c
			}
		}
		for _, name := range []string{ListenerAPI, ListenerHTTPS} {
			if _, ok := dialFrom(t, addrs[name], "127.0.0.1"); ok {
				t.Errorf("%s: the listener %s got a connection above the common limit of %d", role, name, total)
			}
		}
		if _, ok := dialFrom(t, addrs[ListenerMetrics], "127.0.0.1"); !ok {
			t.Errorf("%s: the listener metrics must have its own count", role)
		}
		waitFor(t, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return n["api total"] == 1 && n["https total"] == 1 && len(n) == 2
		})
		_ = first.Close() // a place of api goes to https
		waitFor(t, func() bool { _, ok := dialFrom(t, addrs[ListenerHTTPS], "127.0.0.1"); return ok })
	}
}

// The limit gives a place back exactly one time for a connection, also when
// net/http closes it more than one time, and forgets the address.
func TestConnLimitRelease(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	count := newConnCount()
	l := newLimitListener(ln, "x", ListenerLimits{Conns: ConnLimit{Total: 2}, ReadBuffer: smallBuffer, WriteBuffer: bodyBuffer}, count, slog.New(slog.DiscardHandler), func(string, string) {})
	for range 3 {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		s, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := s.(interface{ CloseWrite() error }); !ok {
			t.Errorf("%T has no CloseWrite: net/http cannot end an answer before the close", s)
		}
		if _, ok := s.(io.ReaderFrom); !ok {
			t.Errorf("%T has no ReadFrom: net/http copies each file through the heap", s)
		}
		// The kernel gives the double value back (socket(7)).
		if in, out := socketBuffers(t, s); in != 2*smallBuffer || out != 2*bodyBuffer {
			t.Errorf("socket buffers %d and %d, want %d and %d", in, out, 2*smallBuffer, 2*bodyBuffer)
		}
		_ = s.Close()
		_ = s.Close()
		_ = c.Close()
	}
	if count.total != 0 || len(count.open) != 0 {
		t.Errorf("total %d, addresses %v after the close of each connection", count.total, count.open)
	}
	_ = ln.Close()
	if _, err := l.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("Accept after the close: %v", err)
	}
}

// The table of Spec 7.1 "Connection limits" and the code agree.
func TestConnLimitsMatchSpec(t *testing.T) {
	b, err := os.ReadFile("../../docs/specification/07-api-reporting-events.md")
	if err != nil {
		t.Fatal(err)
	}
	_, sec, ok := strings.Cut(string(b), "\n### Connection limits\n")
	if !ok {
		t.Fatal("no section Connection limits")
	}
	sec, _, _ = strings.Cut(sec, "\n### ")
	kib := func(n int) string { return fmt.Sprintf("%d KiB", n>>10) }
	var want, got []string
	for role, rows := range listenerLimits {
		name := string(role)
		if role != config.RoleDepotHTTP {
			name = "plumbline-" + name
		}
		for listener, l := range rows {
			per := "No limit"
			if l.Conns.PerAddress > 0 {
				per = strconv.Itoa(l.Conns.PerAddress)
			}
			total := strconv.Itoa(l.Conns.Total)
			if with := l.Conns.With; with != "" {
				total += " together with `" + with + "`"
				if rows[with].Conns.Total != l.Conns.Total || rows[with].Conns.PerAddress != l.Conns.PerAddress {
					t.Errorf("%s: the listeners %s and %s count together, so their limits must be equal", role, listener, with)
				}
			}
			want = append(want, strings.Join([]string{"`" + name + "`", "`" + listener + "`", kib(l.MaxHeaderBytes),
				total, per, kib(l.ReadBuffer) + ", " + kib(l.WriteBuffer)}, "|"))
		}
	}
	for _, line := range strings.Split(sec, "\n") {
		c := strings.Split(line, "|")
		if len(c) != 9 || !strings.Contains(line, "KiB") {
			continue
		}
		for i := range c {
			c[i] = strings.TrimSpace(c[i])
		}
		got = append(got, strings.Join(append(c[1:3:3], c[4:8]...), "|")) // without the port
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the table of Spec 7.1:\n%s\nthe code:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, s := range []string{fmt.Sprintf("up to %d connections above the limit", connReserve)} {
		if !strings.Contains(sec, s) {
			t.Errorf("Section 7.1 has no %q", s)
		}
	}
}

// A listener without a row in the table does not start, also when its
// server exists.
func TestListenNeedsLimits(t *testing.T) {
	g := NewGroup(nil)
	g.LimitConns(config.RoleController, func(string, string) {})
	srv, err := New(config.RoleAPI, ListenerAPI, "127.0.0.1:0", http.NotFoundHandler(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Listen(ListenerAPI, srv); err == nil {
		_ = srv.Close()
		t.Error("the listener api of the controller started")
	}
}

// Spec 7.1 "Connection limits": a request header above the limit gets 431
// and one below it is served, for each listener.
func TestHeaderLimit(t *testing.T) {
	for role, rows := range listenerLimits {
		for name, l := range rows {
			t.Run(string(role)+"/"+name, func(t *testing.T) {
				t.Parallel() // net/http waits 0.5 s after each 431
				srv, err := New(role, name, "", http.NotFoundHandler(), nil)
				if err != nil {
					t.Fatal(err)
				}
				ts := httptest.NewUnstartedServer(nil)
				ts.Config = srv
				ts.Start()
				defer ts.Close()
				// net/http reads 4 KiB more than MaxHeaderBytes before it refuses.
				for size, want := range map[int]int{l.MaxHeaderBytes - 512: http.StatusNotFound, l.MaxHeaderBytes + 5<<10: http.StatusRequestHeaderFieldsTooLarge} {
					req, _ := http.NewRequest(http.MethodGet, ts.URL, nil)
					req.Header.Set("X-Long", strings.Repeat("a", size))
					resp, err := http.DefaultTransport.RoundTrip(req)
					if err != nil {
						t.Fatalf("%d bytes: %v", size, err)
					}
					_ = resp.Body.Close()
					if resp.StatusCode != want {
						t.Errorf("a header of %d bytes: %d, want %d", size, resp.StatusCode, want)
					}
				}
			})
		}
	}
}

// connKiB is the live memory of one open connection at the worst input, by
// the header limit of its listener: a header of the largest size with the
// shortest fields, and the state of TLS after the largest ClientHello.
// TestHeaderMemory measures it, and
// Spec 10.2.5 has the sums (row "Open connections").
var connKiB = map[int]uint64{headerBytes: 315, uiHeaderBytes: 785}

// Spec 10.2.5 (ADR-040): the memory of a header of the largest size with
// the largest number of fields stays below connKiB, with TLS too.
func TestHeaderMemory(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile, _ := writeCert(t, dir, "tls", "localhost", time.Now().Add(time.Hour))
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		role     config.Role
		listener string
		tls      bool
	}{
		{config.RoleWebhook, ListenerAPI, false},
		{config.RoleDepotHTTP, ListenerMirror, true},
		{config.RoleAPI, ListenerAPI, false},
		{config.RoleAPI, ListenerHTTPS, true},
	} {
		t.Run(string(tc.role)+"/"+tc.listener, func(t *testing.T) {
			const n = 40
			limit := connKiB[listenerLimits[tc.role][tc.listener].MaxHeaderBytes]
			var in sync.WaitGroup
			in.Add(n)
			release := make(chan struct{})
			h := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				in.Done()
				<-release
			})
			g := NewGroup(nil)
			g.LimitConns(tc.role, func(string, string) { t.Error("a connection was refused") })
			srv, err := New(tc.role, tc.listener, "127.0.0.1:0", h, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.tls {
				srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}}
			}
			addr, err := g.Listen(tc.listener, srv)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = srv.Close() }()
			defer close(release)
			var head strings.Builder
			head.WriteString("GET / HTTP/1.1\r\nHost: x\r\n")
			for i := 0; head.Len() < listenerLimits[tc.role][tc.listener].MaxHeaderBytes+3<<10; i++ {
				fmt.Fprintf(&head, "%s:\n", fieldName(i))
			}
			head.WriteString("\r\n")
			live := func() uint64 {
				var m runtime.MemStats
				runtime.GC()
				runtime.GC()
				runtime.ReadMemStats(&m)
				return m.HeapAlloc
			}
			// The clients are in this process too, so the value is a little
			// too high: they hold their connection and the state of TLS.
			var clients []net.Conn
			client := &tls.Config{InsecureSkipVerify: true, NextProtos: longProtos(maxHandshakeBytes - 2<<10)} //nolint:gosec // the test measures memory
			dial := func() net.Conn {
				c, err := net.Dial("tcp", addr.String())
				if err != nil {
					t.Fatal(err)
				}
				if tc.tls {
					tc := tls.Client(c, client)
					if err := tc.Handshake(); err != nil {
						t.Fatal(err)
					}
					return tc
				}
				return c
			}
			base := live()
			for range n {
				c := dial()
				defer func() { _ = c.Close() }()
				if _, err := io.WriteString(c, head.String()); err != nil {
					t.Fatal(err)
				}
				clients = append(clients, c)
			}
			done := make(chan struct{})
			go func() { in.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(20 * time.Second):
				t.Fatal("not each request reached the handler: the header is above the limit")
			}
			each := (live() - base) / n >> 10
			if raceEnabled {
				limit += limit / 4 // the race detector makes each object larger
			}
			if each < 50 || each > limit {
				t.Errorf("%d KiB of live heap for each connection, want 50 to %d", each, limit)
			}
			t.Logf("%d bytes of header with the shortest fields, TLS %v: %d KiB for each connection", head.Len(), tc.tls, each)
			runtime.KeepAlive(clients)
		})
	}
}

// socketBuffers returns SO_RCVBUF and SO_SNDBUF of a connection.
func socketBuffers(t *testing.T, c net.Conn) (in, out int) {
	t.Helper()
	raw, err := c.(syscall.Conn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var e1, e2 error
	if err := raw.Control(func(fd uintptr) {
		in, e1 = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF)
		out, e2 = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_SNDBUF)
	}); err != nil || e1 != nil || e2 != nil {
		t.Fatal(err, e1, e2)
	}
	return in, out
}

// fieldName returns the i-th name of three letters.
func fieldName(i int) string {
	const l = "abcdefghijklmnopqrstuvwxyz"
	return string([]byte{l[i/676%26], l[i/26%26], l[i%26]})
}

// longProtos returns ALPN names that make a ClientHello about n bytes longer.
func longProtos(n int) []string {
	var out []string
	for ; n > 0; n -= 201 {
		out = append(out, strings.Repeat("x", 200))
	}
	return append(out, "http/1.1")
}

// Spec 7.1 "Connection limits": a client sends at most 16 KiB before the end
// of the TLS handshake. crypto/tls keeps the buffer of the largest message
// for the life of the connection. The limit covers the messages after the
// first ClientHello too.
func TestHandshakeLimit(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile, _ := writeCert(t, dir, "tls", "localhost", time.Now().Add(time.Hour))
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	chain := func(n int) []tls.Certificate {
		c := cert
		for size := len(cert.Certificate[0]); size < n; size += len(cert.Certificate[0]) {
			c.Certificate = append(slices.Clone(c.Certificate), cert.Certificate[0])
		}
		return []tls.Certificate{c}
	}
	// The client sends no key share for this curve, so the server asks for a
	// second ClientHello.
	retry := []tls.CurveID{tls.CurveP521}
	for _, tc := range []struct {
		name    string
		server  *tls.Config
		client  *tls.Config
		perHost bool // the listener gives a configuration for each client
		ok      bool
	}{
		{name: "ClientHello of 14 KiB", client: &tls.Config{NextProtos: longProtos(14 << 10)}, ok: true},
		{name: "ClientHello of 17 KiB", client: &tls.Config{NextProtos: longProtos(17 << 10)}},
		{name: "ClientHello of 60 KiB", client: &tls.Config{NextProtos: longProtos(60 << 10)}},
		{name: "ClientHello of 17 KiB, TLS 1.2", client: &tls.Config{NextProtos: longProtos(17 << 10), MaxVersion: tls.VersionTLS12}},
		{name: "ClientHello of 17 KiB, a configuration for each client", client: &tls.Config{NextProtos: longProtos(17 << 10)}, perHost: true},
		{name: "2 ClientHellos of 5 KiB", server: &tls.Config{CurvePreferences: retry}, client: &tls.Config{NextProtos: longProtos(5 << 10)}, ok: true},
		{name: "2 ClientHellos of 10 KiB", server: &tls.Config{CurvePreferences: retry}, client: &tls.Config{NextProtos: longProtos(10 << 10)}},
		{name: "2 ClientHellos of 10 KiB, a configuration for each client", server: &tls.Config{CurvePreferences: retry}, client: &tls.Config{NextProtos: longProtos(10 << 10)}, perHost: true},
		{name: "client certificate of 8 KiB", server: &tls.Config{ClientAuth: tls.RequestClientCert}, client: &tls.Config{Certificates: chain(8 << 10)}, ok: true},
		{name: "client certificate of 17 KiB", server: &tls.Config{ClientAuth: tls.RequestClientCert}, client: &tls.Config{Certificates: chain(17 << 10)}},
		{name: "client certificate of 17 KiB, TLS 1.2", server: &tls.Config{ClientAuth: tls.RequestClientCert}, client: &tls.Config{Certificates: chain(17 << 10), MaxVersion: tls.VersionTLS12}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewGroup(nil)
			g.LimitConns(config.RoleAPI, func(string, string) { t.Error("a connection was refused") })
			srv, err := New(config.RoleAPI, ListenerJobAPI, "127.0.0.1:0", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }), slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			if tc.server == nil {
				tc.server = &tls.Config{}
			}
			tc.server.Certificates = []tls.Certificate{cert}
			srv.TLSConfig = tc.server
			if tc.perHost {
				srv.TLSConfig = &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) { return tc.server, nil }}
			}
			addr, err := g.Listen(ListenerJobAPI, srv)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = srv.Close() }()
			// Two requests with a new connection each: the second one resumes
			// the session when the first one gave a ticket.
			tc.client.InsecureSkipVerify = true
			tc.client.ClientSessionCache = tls.NewLRUClientSessionCache(1)
			tr := &http.Transport{TLSClientConfig: tc.client, DisableKeepAlives: true}
			for i := range 2 {
				resp, err := (&http.Client{Transport: tr, Timeout: 10 * time.Second}).Get("https://" + addr.String() + "/")
				if err == nil {
					_ = resp.Body.Close()
				}
				if (err == nil) != tc.ok {
					t.Errorf("request %d: error %v, want an answer: %v", i+1, err, tc.ok)
				}
				if err == nil && resp.TLS.DidResume != (i == 1) {
					t.Errorf("request %d: resumed %v", i+1, resp.TLS.DidResume)
				}
			}
		})
	}
}

// Spec 7.1 "Connection limits": each listener with TLS speaks HTTP/1.1 only.
// With HTTP/2 one connection carries up to 250 requests with their headers,
// so the connection limit would not bound the memory.
func TestHTTP1Only(t *testing.T) {
	dir := t.TempDir()
	cert, key, _ := writeCert(t, dir, "tls", "localhost", time.Now().Add(time.Hour))
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	for _, next := range [][]string{nil, {"h2", "http/1.1"}} {
		var proto string
		srv, err := New(config.RoleAPI, ListenerJobAPI, "127.0.0.1:0", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { proto = r.Proto }), nil)
		if err != nil {
			t.Fatal(err)
		}
		srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{pair}, NextProtos: slices.Clone(next)}
		g := NewGroup(nil)
		g.LimitConns(config.RoleAPI, func(string, string) { t.Error("a connection was refused") })
		addr, err := g.Listen(ListenerJobAPI, srv)
		if err != nil {
			t.Fatal(err)
		}
		c, err := tls.Dial("tcp", addr.String(), &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2", "http/1.1"}}) //nolint:gosec // a test certificate
		if err != nil {
			t.Fatal(err)
		}
		if p := c.ConnectionState().NegotiatedProtocol; p != "http/1.1" {
			t.Errorf("NextProtos %v: the server chose %q, want http/1.1", next, p)
		}
		_ = c.Close()
		tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, ForceAttemptHTTP2: true} //nolint:gosec // a test certificate
		resp, err := (&http.Client{Transport: tr}).Get("https://" + addr.String() + "/")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if proto != "HTTP/1.1" {
			t.Errorf("NextProtos %v: a client with HTTP/2 got %s", next, proto)
		}
		tr.CloseIdleConnections()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
	}
}
