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
// baseConfig for clients without SNI or for all clients without SNIConfig;
// SNIConfig by server name, and a handshake with an unknown name fails when
// there is no baseConfig, as in EE. requestCert with rejectUnauthorized
// needs a client certificate; requestCert alone verifies an optional one.
// The default minimum is TLS 1.2 (design decision of Spec 11.8.2).
func ServerHTTPS(c *config.ServerHTTPSConfig) (*HTTPS, error) {
	if c == nil || (c.BaseConfig == nil && len(c.SNIConfig) == 0) {
		return nil, errors.New("server: the HTTPS configuration needs baseConfig or SNIConfig")
	}
	out := &HTTPS{}
	build := func(name string, o config.TLSServerOptions) (*tls.Config, error) {
		src, err := newCertSource(o.Cert, o.Key)
		if err != nil {
			return nil, fmt.Errorf("%s.%w", name, err)
		}
		out.Sources = append(out.Sources, src)
		tc := &tls.Config{
			GetCertificate: src.Certificate,
			MinVersion:     tlsVersion(o.MinVersion, tls.VersionTLS12),
			MaxVersion:     tlsVersion(o.MaxVersion, 0),
		}
		if o.CA != "" {
			v, err := parsePEMValue(o.CA)
			if err != nil {
				return nil, fmt.Errorf("%s.ca: %w", name, err)
			}
			pemCA, err := v.read()
			if err != nil {
				return nil, fmt.Errorf("%s.ca: %w", name, err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pemCA) {
				return nil, fmt.Errorf("%s.ca: no certificate in the value", name)
			}
			tc.ClientCAs = pool
		}
		switch {
		case o.RequestCert && o.RejectUnauthorized:
			tc.ClientAuth = tls.RequireAndVerifyClientCert
		case o.RequestCert:
			tc.ClientAuth = tls.VerifyClientCertIfGiven
		}
		return tc, nil
	}
	var base *tls.Config
	if c.BaseConfig != nil {
		b, err := build("baseConfig", *c.BaseConfig)
		if err != nil {
			return nil, err
		}
		base = b
	}
	sni := map[string]*tls.Config{}
	for name, o := range c.SNIConfig {
		tc, err := build("SNIConfig."+name, o)
		if err != nil {
			return nil, err
		}
		sni[strings.ToLower(name)] = tc
	}
	out.Config = &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
			if tc, ok := sni[strings.ToLower(h.ServerName)]; ok {
				return tc, nil
			}
			if base != nil {
				return base, nil
			}
			return nil, fmt.Errorf("server: unknown server name %q", h.ServerName)
		},
	}
	return out, nil
}

// ClientTLS builds the TLS of the outbound HTTPS of a role from
// ClientHttpsOptions (Spec 11.8.3, EE-208): ca adds certificates to the
// system roots, or replaces them with replaceSystemCAs; cert and key give a
// client certificate. Verification is always on (EE-235). nil gives the
// system roots.
func ClientTLS(c *config.ClientHTTPSConfig) (*tls.Config, error) {
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if c == nil {
		return tc, nil
	}
	if c.CA != "" {
		pool := x509.NewCertPool()
		if !c.ReplaceSystemCAs {
			sys, err := x509.SystemCertPool()
			if err != nil {
				return nil, fmt.Errorf("server: reading the system CAs: %w", err)
			}
			pool = sys
		}
		v, err := parsePEMValue(c.CA)
		if err != nil {
			return nil, fmt.Errorf("ca: %w", err)
		}
		data, err := v.read()
		if err != nil {
			return nil, fmt.Errorf("ca: %w", err)
		}
		if !pool.AppendCertsFromPEM(bytes.TrimSpace(data)) {
			return nil, errors.New("ca: no certificate in the value")
		}
		tc.RootCAs = pool
	}
	if c.Cert != "" {
		src, err := newCertSource(c.Cert, c.Key)
		if err != nil {
			return nil, err
		}
		if err := src.Err(); err != nil {
			return nil, err
		}
		tc.GetClientCertificate = src.ClientCertificate
	}
	return tc, nil
}

// ClientTimeout bounds one outbound call of a role.
//
// Design choice: the 30 s of the GitHub adapter (each attempt), also for the
// registry reads of the image check.
const ClientTimeout = 30 * time.Second

// HTTPClient returns the outbound client of a role with the TLS of
// ClientTLS. The proxy variables HTTP_PROXY, HTTPS_PROXY and NO_PROXY apply
// (Spec 9.3, EE-012).
func HTTPClient(c *config.ClientHTTPSConfig) (*http.Client, error) {
	tc, err := ClientTLS(c)
	if err != nil {
		return nil, err
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = tc
	return &http.Client{Transport: t, Timeout: ClientTimeout}, nil
}
