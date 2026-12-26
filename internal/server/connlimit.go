package server

import (
	"crypto/tls"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/metrics"
)

// ListenerLimits bound the memory that the open connections of one listener
// hold (Spec 7.1 "Connection limits").
type ListenerLimits struct {
	// MaxHeaderBytes bounds the request line and the header fields of one
	// request. A longer header gets 431.
	MaxHeaderBytes int
	Conns          ConnLimit
	// ReadBuffer and WriteBuffer are the socket buffers of a connection. The
	// kernel uses up to two times the value, and it counts this memory for
	// the container. Without a value it lets a buffer grow to 4 MiB and more
	// for a client that does not read.
	ReadBuffer, WriteBuffer int
}

// Sizes of the request header (Spec 7.1). GitHub, the wrapper of a job,
// Containerbase, Renovate and Prometheus send less than 4 KiB. Only the Web
// UI gets more: an ID token of a gateway and the session cookies of a browser
// take up to about 20 KiB. net/http reads 4 KiB more than the limit before it
// refuses a header.
const (
	uiHeaderBytes = 32 << 10
	headerBytes   = 8 << 10
)

// Sizes of the socket buffers (Spec 7.1). The larger values are for the
// direction of the large bodies: uploads and webhooks in, downloads and
// pages out. The clients are in the cluster, with a round trip below 1 ms,
// so 32 KiB do not slow a download (measured over a veth pair: 640 MiB in
// 2.5 s). The webhook role and depot-http have many connections and a small
// container, so they use streamBuffer.
const (
	smallBuffer  = 16 << 10
	streamBuffer = 32 << 10
	bodyBuffer   = 64 << 10
)

// listenerLimits is the table of Spec 7.1 "Connection limits".
var listenerLimits = map[config.Role]map[string]ListenerLimits{
	config.RoleWebhook: {
		ListenerAPI:     {headerBytes, ConnLimit{Total: 128}, streamBuffer, smallBuffer},
		ListenerHTTPS:   {headerBytes, ConnLimit{Total: 128, With: ListenerAPI}, streamBuffer, smallBuffer},
		ListenerMetrics: {headerBytes, ConnLimit{Total: 16}, smallBuffer, bodyBuffer},
	},
	config.RoleAPI: {
		ListenerAPI:     {uiHeaderBytes, ConnLimit{Total: 128}, bodyBuffer, bodyBuffer},
		ListenerHTTPS:   {uiHeaderBytes, ConnLimit{Total: 128, With: ListenerAPI}, bodyBuffer, bodyBuffer},
		ListenerJobAPI:  {headerBytes, ConnLimit{Total: 128, PerAddress: 16}, bodyBuffer, bodyBuffer},
		ListenerMetrics: {headerBytes, ConnLimit{Total: 16}, smallBuffer, bodyBuffer},
	},
	config.RoleController: {
		ListenerMetrics: {headerBytes, ConnLimit{Total: 16}, smallBuffer, bodyBuffer},
	},
	config.RoleDepotHTTP: {
		ListenerMirror:  {headerBytes, ConnLimit{Total: 256, PerAddress: 64}, smallBuffer, streamBuffer},
		ListenerAdmin:   {headerBytes, ConnLimit{Total: 32}, smallBuffer, bodyBuffer},
		ListenerMetrics: {headerBytes, ConnLimit{Total: 16}, smallBuffer, bodyBuffer},
	},
}

// ListenerLimitsFor returns the row of the table of Spec 7.1 "Connection
// limits" for one listener of role. A listener without a row does not start.
func ListenerLimitsFor(role config.Role, listener string) (ListenerLimits, error) {
	l, ok := listenerLimits[role][listener]
	if !ok {
		return ListenerLimits{}, fmt.Errorf("server: no connection limits for the listener %q of the role %q", listener, role)
	}
	return l, nil
}

// ConnLimit bounds the open connections of one listener (Spec 7.1
// "Connection limits", ADR-040). The server holds the header of a request in
// memory before a handler can refuse it, and a header of many short fields
// takes about 25 times its size, so only the number of the connections
// bounds that memory.
type ConnLimit struct {
	// Total is the largest number of open connections. A client address
	// without an open connection still gets one, up to connReserve above
	// Total: a flood from a few addresses does not stop the probes of the
	// kubelet or the first connection of another client.
	Total int
	// PerAddress is the largest number of open connections of one client
	// address. 0 is no limit: one address of a gateway carries the
	// connections of all clients.
	PerAddress int
	// With is a listener of the same role whose connections count together
	// with the ones of this listener; both have the same Total. The
	// listeners api and https serve the same routes to the same clients.
	With string
}

// connCount is the number of the open connections of a listener, or of two
// listeners that count together (ConnLimit.With).
type connCount struct {
	mu    sync.Mutex
	total int
	open  map[netip.Addr]int
}

func newConnCount() *connCount { return &connCount{open: map[netip.Addr]int{}} }

// connReserve is the number of connections above ConnLimit.Total for client
// addresses without an open connection.
const connReserve = 16

// refusedLogEvery is the shortest time between two log lines about refused
// connections of one listener: a flood must not fill the log.
const refusedLogEvery = time.Minute

// limitListener is a TCP listener with a ConnLimit. It closes a connection
// above the limit at once: a connection that waits in the backlog of the
// kernel would also stop the connections behind it, and a client sees a
// closed connection sooner than a time limit.
type limitListener struct {
	net.Listener
	name   string
	limits ListenerLimits
	log    *slog.Logger
	// refused counts a refused connection.
	refused func(listener, reason string)
	// logged is the time of the last log line about a refused connection;
	// only Accept uses it.
	logged time.Time

	count *connCount
}

func newLimitListener(ln net.Listener, name string, limits ListenerLimits, count *connCount, log *slog.Logger, refused func(listener, reason string)) *limitListener {
	return &limitListener{Listener: ln, name: name, limits: limits, count: count, log: log, refused: refused}
}

// Accept returns the next connection inside the limit.
func (l *limitListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		a := clientAddr(c)
		if reason := l.count.admit(a, l.limits.Conns); reason != "" {
			_ = c.Close()
			l.refused(l.name, reason)
			if time.Since(l.logged) >= refusedLogEvery {
				l.logged = time.Now()
				l.log.Warn("a connection above the connection limit was closed (Spec 7.1)", "listener", l.name,
					"reason", reason, "address", a.String(), "total", l.limits.Conns.Total, "per_address", l.limits.Conns.PerAddress)
			}
			continue
		}
		release := sync.OnceFunc(func() { l.count.release(a) })
		if tcp, ok := c.(*net.TCPConn); ok {
			// An error means that the client is gone; the first read tells it.
			_ = tcp.SetReadBuffer(l.limits.ReadBuffer)
			_ = tcp.SetWriteBuffer(l.limits.WriteBuffer)
			return &limitTCPConn{TCPConn: tcp, release: release}, nil
		}
		return &limitConn{Conn: c, release: release}, nil
	}
}

// admit counts a new connection of a, or returns the reason of its refusal.
func (c *connCount) admit(a netip.Addr, limit ConnLimit) (refused string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.open[a]
	switch {
	case limit.PerAddress > 0 && n >= limit.PerAddress:
		return metrics.RefusedAddress
	case c.total >= limit.Total && (n > 0 || c.total >= limit.Total+connReserve):
		return metrics.RefusedTotal
	}
	c.open[a] = n + 1
	c.total++
	return ""
}

func (c *connCount) release(a netip.Addr) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.total--
	if c.open[a]--; c.open[a] <= 0 {
		delete(c.open, a)
	}
}

// clientAddr returns the address of the client without its port; an IPv4
// address in the IPv6 form is the same client.
func clientAddr(c net.Conn) netip.Addr {
	if t, ok := c.RemoteAddr().(*net.TCPAddr); ok {
		return t.AddrPort().Addr().Unmap().WithZone("")
	}
	return netip.Addr{}
}

// limitTCPConn releases its place in the limit at the close. It keeps the
// methods of *net.TCPConn that net/http uses: ReadFrom (sendfile) and
// CloseWrite.
type limitTCPConn struct {
	*net.TCPConn
	release func()
	// read is the number of the received bytes, for limitHandshake. Only the
	// goroutine that reads the connection uses it.
	read int64
}

func (c *limitTCPConn) Read(b []byte) (int, error) {
	n, err := c.TCPConn.Read(b)
	c.read += int64(n)
	return n, err
}

func (c *limitTCPConn) Close() error {
	defer c.release()
	return c.TCPConn.Close()
}

// maxHandshakeBytes is the largest number of bytes that a client may send up
// to the end of the TLS handshake (Spec 7.1). crypto/tls reads a ClientHello
// of up to 64 KiB and a client certificate of up to 256 KiB, and it keeps the
// buffer of the largest message for the life of the connection. A genuine
// client sends about 2 KiB, or less than 10 KiB with a client certificate.
const maxHandshakeBytes = 16 << 10

// limitHandshake returns tc with a check of maxHandshakeBytes for the
// connections of a limitListener. The first check is after the ClientHello.
// The second one is at the end of the handshake, because a second ClientHello
// (after a HelloRetryRequest) or a client certificate can follow.
func limitHandshake(tc *tls.Config) *tls.Config {
	tc = tc.Clone()
	// net/http sets it for the config of the server, but not for the copy that
	// a connection gets below.
	tc.NextProtos = []string{"http/1.1"}
	next := tc.GetConfigForClient
	tc.GetConfigForClient = func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		c, ok := h.Conn.(*limitTCPConn)
		if !ok {
			return nil, fmt.Errorf("server: a connection of the type %T has no limit", h.Conn)
		}
		check := func(tls.ConnectionState) error {
			if c.read > maxHandshakeBytes {
				return fmt.Errorf("server: the client sent more than %d bytes before the end of the TLS handshake", maxHandshakeBytes)
			}
			return nil
		}
		if err := check(tls.ConnectionState{}); err != nil {
			return nil, err
		}
		cfg := tc
		if next != nil {
			var err error
			if cfg, err = next(h); err != nil {
				return nil, err
			}
		}
		cfg = cfg.Clone()
		cfg.VerifyConnection = check
		return cfg, nil
	}
	return tc
}

// limitConn is limitTCPConn for another connection type.
type limitConn struct {
	net.Conn
	release func()
}

func (c *limitConn) Close() error {
	defer c.release()
	return c.Conn.Close()
}
