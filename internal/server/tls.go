package server

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

// reloadCheckEvery bounds how often a certificate source looks at its files.
//
// Design choice: Spec 11.8.5 says that the roles read a certificate file
// again when it changes; the source compares the modification time and the
// size of the files at most once a second, at a handshake.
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

type fileStamp struct {
	mod  time.Time
	size int64
}

func (v pemValue) stamp() (fileStamp, error) {
	if v.file == "" {
		return fileStamp{}, nil
	}
	fi, err := os.Stat(v.file)
	if err != nil {
		return fileStamp{}, err
	}
	return fileStamp{mod: fi.ModTime(), size: fi.Size()}, nil
}

func (v pemValue) read() ([]byte, error) {
	if v.file == "" {
		return v.data, nil
	}
	return os.ReadFile(v.file)
}

// caPool is the certificate pool of a ca value (Spec 11.8.2, Spec 11.8.3).
// A file value is read again when it changes (Spec 11.8.5 rule 3), at most
// once each reloadCheckEvery; a failed read keeps the last good pool.
// withSystem starts the pool from the system roots (ClientHttpsOptions
// without replaceSystemCAs).
type caPool struct {
	v          pemValue
	withSystem bool

	mu        sync.Mutex
	pool      *x509.CertPool
	stamp     fileStamp
	lastCheck time.Time
}

// newCAPool reads the value once; an error stops the start.
func newCAPool(value string, withSystem bool) (*caPool, error) {
	v, err := parsePEMValue(value)
	if err != nil {
		return nil, err
	}
	c := &caPool{v: v, withSystem: withSystem}
	if err := c.load(); err != nil {
		return nil, err
	}
	return c, nil
}

// load reads the value when its file changed. The caller holds c.mu or
// owns c alone.
func (c *caPool) load() error {
	c.lastCheck = time.Now()
	st, err := c.v.stamp()
	if err != nil {
		return err
	}
	if c.pool != nil && st == c.stamp {
		return nil
	}
	data, err := c.v.read()
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	if c.withSystem {
		sys, err := x509.SystemCertPool()
		if err != nil {
			return fmt.Errorf("reading the system CAs: %w", err)
		}
		pool = sys
	}
	if !pool.AppendCertsFromPEM(bytes.TrimSpace(data)) {
		return errors.New("no certificate in the value")
	}
	c.pool, c.stamp = pool, st
	return nil
}

// current returns the pool after a reload check.
func (c *caPool) current() *x509.CertPool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.v.file != "" && time.Since(c.lastCheck) >= reloadCheckEvery {
		_ = c.load() // a failed read keeps the last good pool
	}
	return c.pool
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
// caller holds no lock.
func (s *CertSource) load() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastCheck = time.Now()
	cs, cerr := s.cert.stamp()
	ks, kerr := s.key.stamp()
	if err := errors.Join(cerr, kerr); err != nil {
		s.err = err
		return
	}
	if s.current != nil && cs == s.stamps[0] && ks == s.stamps[1] {
		return
	}
	certPEM, err := s.cert.read()
	if err != nil {
		s.err = err
		return
	}
	keyPEM, err := s.key.read()
	if err != nil {
		s.err = err
		return
	}
	c, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		// Never the key bytes: the error of X509KeyPair names only the format.
		s.err = fmt.Errorf("loading the certificate: %w", err)
		return
	}
	s.current, s.stamps, s.err = &c, [2]fileStamp{cs, ks}, nil
	if c.Leaf != nil {
		s.notAfter = c.Leaf.NotAfter
	}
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
}

// ServerHTTPS builds the TLS of a ServerHttpsConfig (Spec 11.8.2):
// baseConfig serves the clients without SNI, or all clients when there is no
// SNIConfig. With SNIConfig, a name of SNIConfig gets its options and the
// listener refuses a handshake with an unknown name, as in EE (also when
// baseConfig exists). requestCert with rejectUnauthorized needs a client
// certificate; requestCert alone verifies an optional one. The client CA
// (ca) is read again when its file changes (Spec 11.8.5 rule 3). The
// default minimum is TLS 1.2 (design decision of Spec 11.8.2).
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
		out.Sources = append(out.Sources, src)
		so := &serverOptions{tc: &tls.Config{
			GetCertificate: src.Certificate,
			MinVersion:     tlsVersion(o.MinVersion, tls.VersionTLS12),
			MaxVersion:     tlsVersion(o.MaxVersion, 0),
		}}
		if o.CA != "" {
			ca, err := newCAPool(o.CA, false)
			if err != nil {
				return nil, fmt.Errorf("%s.ca: %w", name, err)
			}
			so.ca = ca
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
	for name, o := range c.SNIConfig {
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
	tc, _, err := clientTLS(c)
	return tc, err
}

// clientTLS is ClientTLS; it also returns the ca pool, or nil without ca.
func clientTLS(c *config.ClientHTTPSConfig) (*tls.Config, *caPool, error) {
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if c == nil {
		return tc, nil, nil
	}
	var ca *caPool
	if c.CA != "" {
		p, err := newCAPool(c.CA, !c.ReplaceSystemCAs)
		if err != nil {
			return nil, nil, fmt.Errorf("ca: %w", err)
		}
		ca = p
		tc.RootCAs = p.current()
	}
	if c.Cert != "" {
		src, err := newCertSource(c.Cert, c.Key)
		if err != nil {
			return nil, nil, err
		}
		if err := src.Err(); err != nil {
			return nil, nil, err
		}
		tc.GetClientCertificate = src.ClientCertificate
	}
	return tc, ca, nil
}

// ClientTimeout bounds one outbound call of a role.
//
// Design choice: the 30 s of the GitHub adapter (each attempt), also for the
// registry reads of the image check.
const ClientTimeout = 30 * time.Second

// HTTPClient returns the outbound client of a role with the TLS of
// ClientTLS. The proxy variables HTTP_PROXY, HTTPS_PROXY and NO_PROXY apply
// (Spec 9.3, EE-012).
//
// A ca file value is read again when it changes (Spec 11.8.5 rule 3): Go has
// no per-handshake hook for the roots of a client, so the client then uses a
// transport that it builds again with the new roots.
func HTTPClient(c *config.ClientHTTPSConfig) (*http.Client, error) {
	wrap, err := ReloadingTransport(c)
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
// it, and depot-http for its own upstream transport (Spec 6.6).
func ReloadingTransport(c *config.ClientHTTPSConfig) (func(base *http.Transport) http.RoundTripper, error) {
	tc, ca, err := clientTLS(c)
	if err != nil {
		return nil, err
	}
	return func(base *http.Transport) http.RoundTripper {
		base.TLSClientConfig = tc
		if ca == nil || ca.v.file == "" {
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
