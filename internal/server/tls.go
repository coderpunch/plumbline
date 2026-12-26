package server

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

// reloadCheckEvery bounds how often a certificate source looks at its files.
//
// Design choice: Spec 11.8.5 says that the roles read a certificate file
// again when it changes; the source compares the modification time, the
// size and the inode of the files (Spec 11.8.2) at most once a second, at a
// handshake.
const reloadCheckEvery = time.Second

// pemValue is one cert, key or ca value of Spec 11.8.2: a file
// (file://<absolute path>, or a plain path) that the source reads again
// when it changes, or fixed data (PEM text or base64://).
type pemValue struct {
	file string
	data []byte
}

// parsePEMValue reads the value forms of Spec 11.8.2. The error never holds
// the value.
func parsePEMValue(v string) (pemValue, error) {
	switch {
	case strings.HasPrefix(v, "file://"):
		return pemValue{file: strings.TrimPrefix(v, "file://")}, nil
	case strings.HasPrefix(v, "base64://"):
		b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(v, "base64://"))
		if err != nil {
			return pemValue{}, errors.New("the base64:// value is not valid base64")
		}
		return pemValue{data: b}, nil
	case strings.Contains(v, "-----BEGIN "):
		return pemValue{data: []byte(v)}, nil
	}
	return pemValue{}, errors.New("must be PEM data, a file:// value or a base64:// value")
}

// fileStamp identifies one version of a file: the modification time, the
// size and the inode (Spec 11.8.2: "A role finds a change by the
// modification time, the size and the inode of the file, because a
// Kubernetes Secret changes by a symbolic link swap"). os.Stat follows the
// link, so a swap gives the inode of the new file even when the time and the
// size are equal (a renewed ECDSA certificate has the same size).
type fileStamp struct {
	mod   time.Time
	size  int64
	inode uint64
}

func (v pemValue) stamp() (fileStamp, error) {
	if v.file == "" {
		return fileStamp{}, nil
	}
	fi, err := os.Stat(v.file)
	if err != nil {
		return fileStamp{}, err
	}
	return fileStamp{mod: fi.ModTime(), size: fi.Size(), inode: inode(fi)}, nil
}

// inode returns the inode number of fi, or 0 on a system without one. It
// reads the field Ino of the system stat value by reflection, so that the
// package builds on each GOOS without build tags.
func inode(fi os.FileInfo) uint64 {
	v := reflect.ValueOf(fi.Sys())
	if v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return 0
	}
	if f := v.FieldByName("Ino"); f.IsValid() && f.CanUint() {
		return f.Uint()
	}
	return 0
}

// name is the file of the value for an error, or "the inline value". It
// never gives the data.
func (v pemValue) name() string {
	if v.file == "" {
		return "the inline value"
	}
	return v.file
}

func (v pemValue) read() ([]byte, error) {
	if v.file == "" {
		return v.data, nil
	}
	return os.ReadFile(v.file)
}

// caPool is the certificate pool of a ca value (Spec 11.8.2, Spec 11.8.3):
// one value or an array of values. A file value is read again when it
// changes (Spec 11.8.5 rule 3), at most once each reloadCheckEvery; a failed
// read keeps the last good pool. withSystem starts the pool from the system
// roots (ClientHttpsOptions without replaceSystemCAs).
type caPool struct {
	vs         []pemValue
	withSystem bool
	// option names the ca value in the log line, for example baseConfig.ca.
	option string

	mu        sync.Mutex
	pool      *x509.CertPool
	stamps    []fileStamp
	lastCheck time.Time
	// log gets the error of a failed reload while the pool stays the last
	// good one (Spec 11.8.2); logged is the last logged error text, so that
	// the check of each second logs a lasting error once, as CertSource does.
	log    *slog.Logger
	logged string
}

// newCAPool reads the values once; an error stops the start and names the
// value (ca, or ca[i] for an array).
func newCAPool(values []string, withSystem bool, option string) (*caPool, error) {
	c := &caPool{withSystem: withSystem, option: option}
	for i, value := range values {
		v, err := parsePEMValue(value)
		if err != nil {
			return nil, fmt.Errorf("%s%w", caIndex(len(values), i), err)
		}
		c.vs = append(c.vs, v)
	}
	if err := c.load(); err != nil {
		return nil, err
	}
	return c, nil
}

func caIndex(n, i int) string {
	if n == 1 {
		return ""
	}
	return fmt.Sprintf("[%d]: ", i)
}

// hasFile tells whether a value is a file, which can change.
func (c *caPool) hasFile() bool {
	return slices.ContainsFunc(c.vs, func(v pemValue) bool { return v.file != "" })
}

// load reads the values when a file changed. The caller holds c.mu or
// owns c alone.
func (c *caPool) load() error {
	c.lastCheck = time.Now()
	stamps := make([]fileStamp, len(c.vs))
	for i, v := range c.vs {
		st, err := v.stamp()
		if err != nil {
			return fmt.Errorf("%s%w", caIndex(len(c.vs), i), err)
		}
		stamps[i] = st
	}
	if c.pool != nil && slices.Equal(stamps, c.stamps) {
		return nil
	}
	pool := x509.NewCertPool()
	if c.withSystem {
		sys, err := x509.SystemCertPool()
		if err != nil {
			return fmt.Errorf("reading the system CAs: %w", err)
		}
		pool = sys
	}
	for i, v := range c.vs {
		data, err := v.read()
		if err != nil {
			return fmt.Errorf("%s%w", caIndex(len(c.vs), i), err)
		}
		if !pool.AppendCertsFromPEM(bytes.TrimSpace(data)) {
			return fmt.Errorf("%sno certificate in %s", caIndex(len(c.vs), i), v.name())
		}
	}
	c.pool, c.stamps = pool, stamps
	return nil
}

// setLog makes the pool log a failed reload; nil logs nothing.
func (c *caPool) setLog(log *slog.Logger) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log = log
}

// current returns the pool after a reload check. A failed reload keeps the
// last good pool and logs the error at level error (Spec 11.8.2: "if the
// new file does not load, the listener keeps the last good certificate and
// logs the error"): each new error text once, with the file names and never
// the data; a good load clears it.
func (c *caPool) current() *x509.CertPool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hasFile() && time.Since(c.lastCheck) >= reloadCheckEvery {
		if err := c.load(); err != nil {
			if c.log != nil && err.Error() != c.logged {
				c.logged = err.Error()
				c.log.Error("a CA file did not load; the role keeps the last good CA pool (Spec 11.8.2)",
					"error", err.Error(), "option", c.option, "ca_files", c.files())
			}
		} else {
			c.logged = ""
		}
	}
	return c.pool
}

// files returns the names of the file values, for the log line.
func (c *caPool) files() []string {
	var out []string
	for _, v := range c.vs {
		if v.file != "" {
			out = append(out, v.file)
		}
	}
	return out
}

// CertSource holds one certificate and its key and loads them again when a
// file changes (Spec 11.8.5 rule 3): a cert-manager renewal needs no
// restart. A source whose load failed keeps the last good certificate and
// tries again at the next check.
type CertSource struct {
	cert, key pemValue

	mu        sync.Mutex
	current   *tls.Certificate
	notAfter  time.Time
	stamps    [2]fileStamp
	lastCheck time.Time
	err       error
	// log gets the error of a failed reload while the source keeps the last
	// good certificate (Spec 11.8.2); logged is the last logged error text,
	// so that the check of each second logs a lasting error once.
	log    *slog.Logger
	logged string
}

// LogReloadErrors makes the source log a failed reload at level error
// (Spec 11.8.2: "if the new file does not load, the listener keeps the last
// good certificate and logs the error"). Each new error text is logged
// once; a good load clears it.
func (s *CertSource) LogReloadErrors(log *slog.Logger) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = log
}

// NewCertFiles returns the source of a certificate file and a key file, for
// example server.jobApiCertFile and server.jobApiKeyFile (Spec 9.2). It
// loads them at once; a failed load does not stop the start (Err tells it,
// and the source tries again at each handshake).
func NewCertFiles(certFile, keyFile string) *CertSource {
	s := &CertSource{cert: pemValue{file: certFile}, key: pemValue{file: keyFile}}
	s.load()
	return s
}

func newCertSource(cert, key string) (*CertSource, error) {
	c, err := parsePEMValue(cert)
	if err != nil {
		return nil, fmt.Errorf("cert: %w", err)
	}
	k, err := parsePEMValue(key)
	if err != nil {
		return nil, fmt.Errorf("key: %w", err)
	}
	s := &CertSource{cert: c, key: k}
	s.load()
	return s, nil
}

// load reads both values when a file changed since the last load. The
// caller holds no lock. Each error names the file (Spec 11.8.2), never the
// data.
func (s *CertSource) load() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastCheck = time.Now()
	if err := s.loadLocked(); err != nil {
		s.err = err
		if s.current != nil && s.log != nil && err.Error() != s.logged {
			s.logged = err.Error()
			s.log.Error("a certificate file did not load; the listener keeps the last good certificate (Spec 11.8.2)",
				"error", err.Error(), "cert_file", s.cert.name(), "key_file", s.key.name())
		}
		return
	}
	s.err, s.logged = nil, ""
}

func (s *CertSource) loadLocked() error {
	cs, cerr := s.cert.stamp()
	ks, kerr := s.key.stamp()
	if err := errors.Join(cerr, kerr); err != nil {
		return err // the os error names the file
	}
	if s.current != nil && cs == s.stamps[0] && ks == s.stamps[1] {
		return nil
	}
	certPEM, err := s.cert.read()
	if err != nil {
		return err
	}
	keyPEM, err := s.key.read()
	if err != nil {
		return err
	}
	c, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		// Never the key bytes: the error of X509KeyPair names only the format.
		return fmt.Errorf("loading the certificate %s with the key %s: %w", s.cert.name(), s.key.name(), err)
	}
	s.current, s.stamps = &c, [2]fileStamp{cs, ks}
	if c.Leaf != nil {
		s.notAfter = c.Leaf.NotAfter
	}
	return nil
}

func (s *CertSource) maybeReload() {
	s.mu.Lock()
	due := time.Since(s.lastCheck) >= reloadCheckEvery
	s.mu.Unlock()
	if due {
		s.load()
	}
}

// Certificate returns the current certificate; it reloads changed files
// first. It is the GetCertificate of a tls.Config.
func (s *CertSource) Certificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	s.maybeReload()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current == nil {
		return nil, fmt.Errorf("server: no certificate loaded: %w", s.err)
	}
	return s.current, nil
}

// ClientCertificate is the GetClientCertificate of a client tls.Config.
func (s *CertSource) ClientCertificate(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
	return s.Certificate(nil)
}

// Err returns nil while a certificate is loaded, else the load error.
// plumbline-api is not ready while the certificate of port 8444 did not load
// (Spec 7.10).
func (s *CertSource) Err() error {
	s.maybeReload()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current == nil {
		if s.err == nil {
			return errors.New("server: no certificate loaded")
		}
		return s.err
	}
	return nil
}

// NotAfter returns the expiry of the current certificate, for
// plumbline_tls_certificate_expiry_timestamp_seconds (Spec 11.8.5 rule 5).
// It is the zero time without a certificate.
func (s *CertSource) NotAfter() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.notAfter
}

// JobAPITLS is the TLS of port 8444: always TLS with a certificate of the
// internal CA (Spec 7.1, Q14, EE-209). TLS 1.2 is the minimum.
func JobAPITLS(src *CertSource) *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: src.Certificate}
}

func tlsVersion(v string, def uint16) uint16 {
	switch v {
	case "TLSv1.2":
		return tls.VersionTLS12
	case "TLSv1.3":
		return tls.VersionTLS13
	}
	return def
}

// HTTPS is the TLS of the optional HTTPS listener (Spec 11.8.2, EE-206): the
// accepted subset of ServerHttpsConfig. Sources lists the certificate
// sources, for the expiry metric.
type HTTPS struct {
	Config  *tls.Config
	Sources []*CertSource
	// cas are the client CA pools of the entries with a ca value.
	cas []*caPool
}

// LogReloadErrors makes the certificate sources and the client CA pools of
// the listener log a failed reload at level error while they keep the last
// good file (Spec 11.8.2). Each new error text is logged once.
func (h *HTTPS) LogReloadErrors(log *slog.Logger) {
	for _, src := range h.Sources {
		src.LogReloadErrors(log)
	}
	for _, ca := range h.cas {
		ca.setLog(log)
	}
}

// ServerHTTPS builds the TLS of a ServerHttpsConfig (Spec 11.8.2):
// baseConfig serves the clients without SNI, or all clients when there is no
// SNIConfig. With SNIConfig, a name of SNIConfig gets its options and the
// listener refuses a handshake with an unknown name, as in EE (also when
// baseConfig exists). requestCert with rejectUnauthorized needs a client
// certificate; requestCert alone verifies an optional one (rejectUnauthorized
// alone has no effect). The client CA (ca, one value or an array) is read
// again when its file changes (Spec 11.8.5 rule 3). The default minimum is
// TLS 1.2 (design decision of Spec 11.8.2).
//
// A certificate or key that does not load stops the start, and the error
// names the file (Spec 11.8.2). Sources lists the certificates in the order
// of the endpoint labels of Spec 10.4.2: baseConfig first, then SNIConfig in
// the byte order of the server names.
func ServerHTTPS(c *config.ServerHTTPSConfig) (*HTTPS, error) {
	if c == nil || (c.BaseConfig == nil && len(c.SNIConfig) == 0) {
		return nil, errors.New("server: the HTTPS configuration needs baseConfig or SNIConfig")
	}
	out := &HTTPS{}
	build := func(name string, o config.TLSServerOptions) (*serverOptions, error) {
		src, err := newCertSource(o.Cert, o.Key)
		if err != nil {
			return nil, fmt.Errorf("%s.%w", name, err)
		}
		if err := src.Err(); err != nil {
			return nil, fmt.Errorf("%s: the certificate does not load: %w", name, err)
		}
		out.Sources = append(out.Sources, src)
		so := &serverOptions{tc: &tls.Config{
			GetCertificate: src.Certificate,
			MinVersion:     tlsVersion(o.MinVersion, tls.VersionTLS12),
			MaxVersion:     tlsVersion(o.MaxVersion, 0),
		}}
		if len(o.CA) > 0 {
			ca, err := newCAPool(o.CA, false, name+".ca")
			if err != nil {
				return nil, fmt.Errorf("%s.ca: %w", name, err)
			}
			so.ca = ca
			out.cas = append(out.cas, ca)
			so.tc.ClientCAs = ca.current()
		}
		switch {
		case o.RequestCert && o.RejectUnauthorized:
			so.tc.ClientAuth = tls.RequireAndVerifyClientCert
		case o.RequestCert:
			so.tc.ClientAuth = tls.VerifyClientCertIfGiven
		}
		return so, nil
	}
	var base *serverOptions
	if c.BaseConfig != nil {
		b, err := build("baseConfig", *c.BaseConfig)
		if err != nil {
			return nil, err
		}
		base = b
	}
	sni := map[string]*serverOptions{}
	names := make([]string, 0, len(c.SNIConfig))
	for name := range c.SNIConfig {
		names = append(names, name)
	}
	sort.Strings(names) // byte order (Spec 10.4.2)
	for _, name := range names {
		o := c.SNIConfig[name]
		so, err := build("SNIConfig."+name, o)
		if err != nil {
			return nil, err
		}
		sni[strings.ToLower(name)] = so
	}
	out.Config = &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
			var so *serverOptions
			switch {
			case h.ServerName == "":
				so = base
			case sni[strings.ToLower(h.ServerName)] != nil:
				so = sni[strings.ToLower(h.ServerName)]
			case len(sni) == 0:
				so = base
			}
			if so == nil {
				if h.ServerName == "" {
					return nil, errors.New("server: a client without SNI and no baseConfig")
				}
				return nil, fmt.Errorf("server: unknown server name %q", h.ServerName)
			}
			return so.config(), nil
		},
	}
	return out, nil
}

// serverOptions is one entry of a ServerHttpsConfig: its TLS and its
// client CA pool, if any.
type serverOptions struct {
	tc *tls.Config
	ca *caPool
}

// config returns the TLS of the handshake: with a ca value a copy with the
// current client CA pool.
func (s *serverOptions) config() *tls.Config {
	if s.ca == nil {
		return s.tc
	}
	tc := s.tc.Clone()
	tc.ClientCAs = s.ca.current()
	return tc
}

// ClientTLS builds the TLS of the outbound HTTPS of a role from
// ClientHttpsOptions (Spec 11.8.3, EE-208): ca adds certificates to the
// system roots, or replaces them with replaceSystemCAs; cert and key give a
// client certificate. Verification is always on (EE-235). nil gives the
// system roots.
func ClientTLS(c *config.ClientHTTPSConfig) (*tls.Config, error) {
	tc, _, err := clientTLS(c, nil)
	return tc, err
}

// clientTLS is ClientTLS; it also returns the ca pool, or nil without ca.
// The pool logs a failed reload with log (nil logs nothing).
func clientTLS(c *config.ClientHTTPSConfig, log *slog.Logger) (*tls.Config, *caPool, error) {
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if c == nil {
		return tc, nil, nil
	}
	var ca *caPool
	if len(c.CA) > 0 {
		p, err := newCAPool(c.CA, !c.ReplaceSystemCAs, "ca")
		if err != nil {
			return nil, nil, fmt.Errorf("ca: %w", err)
		}
		p.setLog(log)
		ca = p
		tc.RootCAs = p.current()
	}
	if c.Cert != "" {
		src, err := ClientCertSource(c)
		if err != nil {
			return nil, nil, err
		}
		tc.GetClientCertificate = src.ClientCertificate
	}
	return tc, ca, nil
}

// ClientRoots reads the ca value of the client HTTPS options c once (an
// error stops the start) and returns a function that gives the current roots
// of ClientTLS(c): nil (the system roots) without a ca value, else the ca
// pool. A ca file value is read again when it changes (Spec 11.8.5 rule 3),
// at most once each reloadCheckEvery; each change gives a new pool, so a
// caller can compare the pointers. A file that does not load keeps the last
// good pool, and log gets the error (Spec 11.8.2; nil logs nothing). An
// outbound TLS client that is not an http.Client, such as the kafka sink,
// calls it at each dial (Spec 7.9 "Kafka option rules", Trust).
func ClientRoots(c *config.ClientHTTPSConfig, log *slog.Logger) (func() *x509.CertPool, error) {
	if c == nil || len(c.CA) == 0 {
		return func() *x509.CertPool { return nil }, nil
	}
	p, err := newCAPool(c.CA, !c.ReplaceSystemCAs, "ca")
	if err != nil {
		return nil, fmt.Errorf("ca: %w", err)
	}
	p.setLog(log)
	return p.current, nil
}

// ClientCertSource returns the source of the client certificate of the
// client HTTPS options (Spec 11.8.3), or nil without cert. A certificate
// that does not load stops the start; the error names the file. The roles
// report it as the endpoint "client" of
// plumbline_tls_certificate_expiry_timestamp_seconds (Spec 10.4.2).
func ClientCertSource(c *config.ClientHTTPSConfig) (*CertSource, error) {
	if c == nil || c.Cert == "" {
		return nil, nil
	}
	src, err := newCertSource(c.Cert, c.Key)
	if err != nil {
		return nil, err
	}
	if err := src.Err(); err != nil {
		return nil, fmt.Errorf("the client certificate does not load: %w", err)
	}
	return src, nil
}

// ClientTimeout bounds one outbound call of a role.
//
// Design choice: the 30 s of the GitHub adapter (each attempt), also for the
// registry reads of the image check.
const ClientTimeout = 30 * time.Second

// MaxResponseHeaderBytes is the limit of the header of one answer that a
// role reads as a client (Spec 7.1 "Connection limits", initial 64 KiB). The
// default of net/http is 10 MiB, and a header of many short fields needs
// about twelve times its length in memory: the server of an http sink or of
// the log store must not choose how much memory a role needs.
const MaxResponseHeaderBytes = 64 << 10

// HTTPClient returns the outbound client of a role with the TLS of
// ClientTLS. The proxy variables HTTP_PROXY, HTTPS_PROXY and NO_PROXY apply
// (Spec 9.3, EE-012).
//
// A ca file value is read again when it changes (Spec 11.8.5 rule 3): Go has
// no per-handshake hook for the roots of a client, so the client then uses a
// transport that it builds again with the new roots. A file that does not
// load keeps the last good roots, and log gets the error (Spec 11.8.2; nil
// logs nothing).
func HTTPClient(c *config.ClientHTTPSConfig, log *slog.Logger) (*http.Client, error) {
	wrap, err := ReloadingTransport(c, log)
	if err != nil {
		return nil, err
	}
	return &http.Client{Transport: wrap(http.DefaultTransport.(*http.Transport).Clone()), Timeout: ClientTimeout}, nil
}

// ReloadingTransport reads the client HTTPS options c once (an error stops
// the start) and returns a function that sets the TLS of ClientTLS(c) on a
// base transport and returns its round tripper. With a ca file value the
// round tripper builds a new transport from base with the new roots when the
// file changes (Spec 11.8.5 rule 3); the other fields of base (dialer, proxy,
// timeouts) stay. Without a ca file value it is base itself. HTTPClient uses
// it, and depot-http for its own upstream transport (Spec 6.6). A ca file
// that does not load keeps the last good roots, and log gets the error
// (Spec 11.8.2; nil logs nothing). A base without a limit for the header of
// an answer gets MaxResponseHeaderBytes.
func ReloadingTransport(c *config.ClientHTTPSConfig, log *slog.Logger) (func(base *http.Transport) http.RoundTripper, error) {
	tc, ca, err := clientTLS(c, log)
	if err != nil {
		return nil, err
	}
	return func(base *http.Transport) http.RoundTripper {
		base.TLSClientConfig = tc
		if base.MaxResponseHeaderBytes == 0 {
			base.MaxResponseHeaderBytes = MaxResponseHeaderBytes
		}
		if ca == nil || !ca.hasFile() {
			return base
		}
		return &reloadTransport{ca: ca, cur: base, roots: tc.RootCAs}
	}, nil
}

// reloadTransport is the transport of a client whose ca is a file: it
// builds a new transport with the current roots when the file changed, and
// closes the idle connections of the old one. Verification stays on
// (EE-235).
type reloadTransport struct {
	ca *caPool

	mu    sync.Mutex
	cur   *http.Transport
	roots *x509.CertPool
}

func (r *reloadTransport) transport() *http.Transport {
	roots := r.ca.current()
	r.mu.Lock()
	defer r.mu.Unlock()
	if roots != r.roots {
		old := r.cur
		t := old.Clone()
		t.TLSClientConfig = old.TLSClientConfig.Clone()
		t.TLSClientConfig.RootCAs = roots
		r.cur, r.roots = t, roots
		old.CloseIdleConnections()
	}
	return r.cur
}

// RoundTrip implements http.RoundTripper.
func (r *reloadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return r.transport().RoundTrip(req)
}

// CloseIdleConnections lets http.Client.CloseIdleConnections reach the
// current transport.
func (r *reloadTransport) CloseIdleConnections() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cur.CloseIdleConnections()
}
