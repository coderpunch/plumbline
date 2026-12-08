package kvadmin

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/valkey-io/valkey-go"

	"github.com/coderpunch/plumbline/internal/config"
)

// Admin is the admin connection of the controller to depot-kv (Spec 6.2):
// exactly the commands of the admin ACL line, ACL SETUSER, ACL DELUSER, ACL
// USERS, INFO, SCAN and UNLINK. *Client implements it with valkey-go; Fake
// implements it in memory for the tests.
type Admin interface {
	// Info sends INFO server memory stats and parses the answer.
	Info(ctx context.Context) (Info, error)
	// SetUser sends ACL SETUSER <user> <rules...>.
	SetUser(ctx context.Context, user string, rules []string) error
	// DelUser sends ACL DELUSER <user>. A missing user is no error
	// (Spec 6.3).
	DelUser(ctx context.Context, user string) error
	// Users sends ACL USERS.
	Users(ctx context.Context) ([]string, error)
	// Scan sends SCAN <cursor> MATCH <match> COUNT <count>.
	Scan(ctx context.Context, cursor uint64, match string, count int64) (next uint64, keys []string, err error)
	// Unlink sends UNLINK <keys...> and returns the count of deleted keys.
	Unlink(ctx context.Context, keys []string) (int64, error)
}

// Options are the settings of the admin connection.
type Options struct {
	// Address is depot.kv.address: host:port without a scheme (CHK-22).
	// The connection always uses TLS (Spec 9.2).
	Address string
	// User and Password are depot.kv.adminUser and the content of
	// depot.kv.adminPasswordFile (Spec 6.2).
	User     string
	Password string
	// RootCAs returns the CA pool of server.internalCaFile (Q14, ADR-027).
	// The Client calls it for each new connection (FileCA reads the file
	// again), so a changed CA file needs no restart of the controller
	// (Spec 11.8.5 rule 3 and the CA change steps 3 to 5).
	RootCAs CAFunc
	// DialTimeout bounds one connect; 0 gives DefaultDialTimeout.
	DialTimeout time.Duration
}

// DefaultDialTimeout is the connect timeout of the admin connection.
// Design choice: Spec 6.7 gives no value; one connect must end well inside
// one INFO interval (initial 30 s).
const DefaultDialTimeout = 5 * time.Second

// CAFunc returns the CA pool that the admin connection trusts.
type CAFunc func() (*x509.CertPool, error)

// FileCA returns a CAFunc that reads the PEM file path
// (server.internalCaFile) with readFile (nil: os.ReadFile) at each call. The
// pool holds only this file, never the system roots (Spec 11.8.5 rule 6).
func FileCA(path string, readFile func(string) ([]byte, error)) CAFunc {
	if readFile == nil {
		readFile = os.ReadFile
	}
	return func() (*x509.CertPool, error) {
		pem, err := readFile(path)
		if err != nil {
			return nil, fmt.Errorf("kvadmin: reading server.internalCaFile: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(bytes.TrimSpace(pem)) {
			return nil, fmt.Errorf("kvadmin: server.internalCaFile %s has no PEM certificate", path)
		}
		return pool, nil
	}
}

// ConfigOptions returns the Options of the configuration: depot.kv.address,
// depot.kv.adminUser, the admin password that the loader read
// (Secrets.ValkeyAdminPassword, Spec 9.3) and the CA file
// server.internalCaFile, read with readFile (nil: os.ReadFile). It reads the
// CA file once to fail at start on a bad file; the Client reads it again
// for each connection.
func ConfigOptions(cfg *config.Config, readFile func(string) ([]byte, error)) (Options, error) {
	ca := FileCA(string(cfg.Server.InternalCAFile), readFile)
	if _, err := ca(); err != nil {
		return Options{}, err
	}
	if cfg.Secrets.ValkeyAdminPassword.IsZero() {
		return Options{}, errors.New("kvadmin: the admin password (depot.kv.adminPasswordFile) is not loaded")
	}
	return Options{
		Address:  cfg.Depot.KV.Address,
		User:     cfg.Depot.KV.AdminUser,
		Password: cfg.Secrets.ValkeyAdminPassword.Value(),
		RootCAs:  ca,
	}, nil
}

// Client is the Admin of a real Valkey (valkey-go, Spec 2.7). It connects on
// first use, so a depot-kv that is down at the start of a term is a failed
// INFO read, not a start error (fail open, Spec 6.9); after the first
// connect valkey-go connects again by itself.
//
// The client options keep the connection inside the admin ACL line of Spec
// 6.2 (test IT-12, design choice M2 Q-9): ForceSingleClient (no CLUSTER
// probe), DisableCache (no CLIENT TRACKING). The connect sends HELLO with
// AUTH, which needs no grant (Spec 6.2), and CLIENT SETINFO, which the
// admin line grants.
type Client struct {
	o Options

	mu   sync.Mutex
	c    valkey.Client
	dial *connect // the connect in progress; nil when none runs
	gen  uint64   // Close increments it; a connect of an older gen is dropped

	// newClient is valkey.NewClient; tests replace it.
	newClient func(valkey.ClientOption) (valkey.Client, error)

	notAfter atomic.Int64 // Unix seconds of the server certificate; 0: none seen
}

// connect is one connect attempt that concurrent callers share.
type connect struct {
	done chan struct{} // closed when the attempt ends
	cl   valkey.Client
	err  error
}

// New returns a Client. It does no I/O.
func New(o Options) *Client { return &Client{o: o, newClient: valkey.NewClient} }

// PeerNotAfter returns the expiry of the certificate that depot-kv sent at
// the last TLS handshake, for plumbline_tls_certificate_expiry_timestamp_seconds
// {endpoint="depot-kv"} (Spec 10.4.2). ok is false before the first handshake.
func (c *Client) PeerNotAfter() (time.Time, bool) {
	s := c.notAfter.Load()
	if s == 0 {
		return time.Time{}, false
	}
	return time.Unix(s, 0), true
}

// Close closes the connection. A connect in progress closes its client when
// it ends.
func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	if c.c != nil {
		c.c.Close()
		c.c = nil
	}
}

// conn returns the connection, and connects first when there is none.
//
// Design choice (Spec 5.1.5 step 4, Spec 6.9 fail open): the connect runs
// outside the lock, once for all concurrent callers, and each caller waits
// only until its own context ends. So the call timeouts of the lifecycle
// and of the Monitor bound the wait for a depot-kv that does not answer;
// callers do not queue for one connect each.
func (c *Client) conn(ctx context.Context) (valkey.Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("kvadmin: connecting to %s: %w", c.o.Address, err)
	}
	c.mu.Lock()
	if c.c != nil {
		cl := c.c
		c.mu.Unlock()
		return cl, nil
	}
	a := c.dial
	if a == nil {
		a = &connect{done: make(chan struct{})}
		c.dial = a
		go c.connect(a, c.gen, c.newClient)
	}
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("kvadmin: connecting to %s: %w", c.o.Address, ctx.Err())
	case <-a.done:
		return a.cl, a.err
	}
}

// connect runs one connect attempt a. The dial timeout bounds it.
func (c *Client) connect(a *connect, gen uint64, newClient func(valkey.ClientOption) (valkey.Client, error)) {
	cl, err := c.newConn(newClient)
	c.mu.Lock()
	c.dial = nil
	switch {
	case err != nil:
	case gen != c.gen:
		// Close ran during the connect.
		cl.Close()
		cl, err = nil, fmt.Errorf("kvadmin: connecting to %s: the client was closed", c.o.Address)
	default:
		c.c = cl
	}
	a.cl, a.err = cl, err
	c.mu.Unlock()
	close(a.done)
}

func (c *Client) newConn(newClient func(valkey.ClientOption) (valkey.Client, error)) (valkey.Client, error) {
	host, _, err := net.SplitHostPort(c.o.Address)
	if err != nil {
		return nil, fmt.Errorf("kvadmin: depot.kv.address: %w", err)
	}
	timeout := c.o.DialTimeout
	if timeout <= 0 {
		timeout = DefaultDialTimeout
	}
	cl, err := newClient(valkey.ClientOption{
		InitAddress:       []string{c.o.Address},
		Username:          c.o.User,
		Password:          c.o.Password,
		ForceSingleClient: true,
		DisableCache:      true,
		Dialer:            net.Dialer{Timeout: timeout},
		// Each connect and each reconnect of valkey-go dials here, with the
		// CA file read again (Spec 11.8.5 rule 3).
		DialCtxFn: func(ctx context.Context, dst string, d *net.Dialer, _ *tls.Config) (net.Conn, error) {
			return c.dialTLS(ctx, dst, d, host)
		},
		ConnWriteTimeout: timeout,
	})
	if err != nil {
		return nil, fmt.Errorf("kvadmin: connecting to %s: %w", c.o.Address, err)
	}
	return cl, nil
}

// dialTLS dials dst with TLS: the internal CA as it is now in the CA file,
// the server name host, TLS 1.2 or later (Spec 9.2, Spec 11.8.5). The
// timeout of d bounds the connect and the handshake together.
func (c *Client) dialTLS(ctx context.Context, dst string, d *net.Dialer, host string) (net.Conn, error) {
	if c.o.RootCAs == nil {
		return nil, errors.New("kvadmin: no CA for the admin connection")
	}
	pool, err := c.o.RootCAs()
	if err != nil {
		return nil, err
	}
	td := &tls.Dialer{NetDialer: d, Config: &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    pool,
		ServerName: host,
		// VerifyConnection runs after the normal chain and name check.
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) > 0 {
				c.notAfter.Store(cs.PeerCertificates[0].NotAfter.Unix())
			}
			return nil
		},
	}}
	return td.DialContext(ctx, "tcp", dst)
}

func (c *Client) Info(ctx context.Context) (Info, error) {
	cl, err := c.conn(ctx)
	if err != nil {
		return Info{}, err
	}
	text, err := cl.Do(ctx, cl.B().Info().Section(InfoSections...).Build()).ToString()
	if err != nil {
		return Info{}, fmt.Errorf("kvadmin: INFO: %w", err)
	}
	return ParseInfo(text)
}

func (c *Client) SetUser(ctx context.Context, user string, rules []string) error {
	cl, err := c.conn(ctx)
	if err != nil {
		return err
	}
	if err := cl.Do(ctx, cl.B().AclSetuser().Username(user).Rule(rules...).Build()).Error(); err != nil {
		return redact(fmt.Errorf("kvadmin: ACL SETUSER %s: %w", user, err))
	}
	return nil
}

func (c *Client) DelUser(ctx context.Context, user string) error {
	cl, err := c.conn(ctx)
	if err != nil {
		return err
	}
	if err := cl.Do(ctx, cl.B().AclDeluser().Username(user).Build()).Error(); err != nil {
		return fmt.Errorf("kvadmin: ACL DELUSER %s: %w", user, err)
	}
	return nil
}

func (c *Client) Users(ctx context.Context) ([]string, error) {
	cl, err := c.conn(ctx)
	if err != nil {
		return nil, err
	}
	users, err := cl.Do(ctx, cl.B().AclUsers().Build()).AsStrSlice()
	if err != nil {
		return nil, fmt.Errorf("kvadmin: ACL USERS: %w", err)
	}
	return users, nil
}

func (c *Client) Scan(ctx context.Context, cursor uint64, match string, count int64) (uint64, []string, error) {
	cl, err := c.conn(ctx)
	if err != nil {
		return 0, nil, err
	}
	e, err := cl.Do(ctx, cl.B().Scan().Cursor(cursor).Match(match).Count(count).Build()).AsScanEntry()
	if err != nil {
		return 0, nil, fmt.Errorf("kvadmin: SCAN: %w", err)
	}
	return e.Cursor, e.Elements, nil
}

func (c *Client) Unlink(ctx context.Context, keys []string) (int64, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	cl, err := c.conn(ctx)
	if err != nil {
		return 0, err
	}
	n, err := cl.Do(ctx, cl.B().Unlink().Key(keys...).Build()).AsInt64()
	if err != nil {
		return 0, fmt.Errorf("kvadmin: UNLINK: %w", err)
	}
	return n, nil
}
