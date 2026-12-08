// Package replicas finds the depot-http replicas and calls each of them
// (Spec 6.6 "Admin API and deletion", Spec 7.4 "Depot administration",
// ADR-027, ADR-036):
//
//   - Expected: the expected replica set, each StatefulSet ordinal
//     depot-http-0 to depot-http-(N-1), also a replica that is not ready.
//   - Client: the admin client of plumbline-api for port 8445. It calls the
//     replicas in parallel and gives the result of each replica.
//   - Prober: the /readyz checks of port 8443 of the dispatch gate
//     depot-http of the controller (Spec 6.7 "Dispatch gates of the depot").
//
// The package imports no database and no Kubernetes client. A replica
// without a DNS record fails at the dial, so it counts as failed.
package replicas

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/coderpunch/plumbline/internal/config"
)

// StatefulSet is the fixed prefix of the Pod names: the name of the
// StatefulSet of depot-http (Spec 6.6, ADR-019).
const StatefulSet = "depot-http"

// Replica is one member of the expected set.
type Replica struct {
	// Name is the Pod name, for example depot-http-0 (replicas[].replica of
	// Spec 7.4).
	Name string
	// Host is the DNS name of the Pod under the headless Service, for
	// example depot-http-0.depot-http-headless.plumbline.svc. It is also
	// the TLS server name (Spec 7.4, Spec 11.8.5 rule 6).
	Host string
}

// Set is the expected replica set with the two ports.
type Set struct {
	// Replicas are in the order of the Pod names (ordinal order).
	Replicas []Replica
	// AdminPort is the port of depot.http.adminUrl (Spec 6.6).
	AdminPort string
	// MirrorPort is the port of depot.http.url (Spec 6.6).
	MirrorPort string
}

// Expected returns the expected set of the configuration (Spec 6.6): the
// Pods depot-http-0 to depot-http-(N-1) with N = depot.http.replicas, under
// the headless Service depot.http.replicaService, in the namespace of the
// host of depot.http.adminUrl (its second DNS label). The admin port comes
// from depot.http.adminUrl, the mirror port from depot.http.url; a URL
// without a port has the port of its scheme.
//
// Design choice: M2 Q-23. The Pod host always ends in .svc, the form of the
// Pod names of the depot-http certificate (Spec 6.6), also when the
// adminUrl host ends in .svc.cluster.local.
func Expected(cfg *config.Config) (Set, error) {
	h := cfg.Depot.HTTP
	admin, err := url.Parse(string(h.AdminURL))
	if err != nil || admin.Hostname() == "" {
		return Set{}, fmt.Errorf("replicas: depot.http.adminUrl %q is not an absolute URL", string(h.AdminURL))
	}
	labels := strings.Split(admin.Hostname(), ".")
	if !validAdminHost(labels) {
		return Set{}, fmt.Errorf("replicas: the host %q of depot.http.adminUrl is not <service>.<namespace>.svc or <service>.<namespace>.svc.cluster.local (Spec 6.6)", admin.Hostname())
	}
	mirror, err := url.Parse(string(h.URL))
	if err != nil || mirror.Hostname() == "" {
		return Set{}, fmt.Errorf("replicas: depot.http.url %q is not an absolute URL", string(h.URL))
	}
	if h.Replicas < 1 {
		return Set{}, fmt.Errorf("replicas: depot.http.replicas is %d; it must be 1 or more", h.Replicas)
	}
	if h.ReplicaService == "" {
		return Set{}, errors.New("replicas: depot.http.replicaService is empty")
	}
	ns := labels[1]
	s := Set{AdminPort: portOf(admin), MirrorPort: portOf(mirror)}
	for i := range h.Replicas {
		name := StatefulSet + "-" + strconv.Itoa(i)
		s.Replicas = append(s.Replicas, Replica{Name: name, Host: name + "." + h.ReplicaService + "." + ns + ".svc"})
	}
	return s, nil
}

// validAdminHost checks the label form <service>.<namespace>.svc with an
// optional .cluster.local (CHK-23 checks the same at the start).
func validAdminHost(l []string) bool {
	switch {
	case len(l) == 3 && l[2] == "svc":
	case len(l) == 5 && l[2] == "svc" && l[3] == "cluster" && l[4] == "local":
	default:
		return false
	}
	return l[0] != "" && l[1] != ""
}

func portOf(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "http" {
		return "80"
	}
	return "443"
}

// DialFunc dials one address. It is a code-only test seam (never a
// configuration key, design choice M2 Q-35); nil is a net.Dialer.
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// CAFunc returns the CA pool that the client trusts. It is called for each
// fan-out and each probe round, so a new internal CA file needs no restart
// (Spec 11.8.5 rules 3 and 4).
type CAFunc func() (*x509.CertPool, error)

// FileCA returns a CAFunc that reads the PEM file path (server.internalCaFile)
// with readFile (nil: os.ReadFile). The pool holds only this file, never the
// system roots (Spec 11.8.5 rule 6).
func FileCA(path string, readFile func(string) ([]byte, error)) CAFunc {
	if readFile == nil {
		readFile = os.ReadFile
	}
	return func() (*x509.CertPool, error) {
		b, err := readFile(path)
		if err != nil {
			return nil, fmt.Errorf("replicas: reading the internal CA file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(b) {
			return nil, fmt.Errorf("replicas: the internal CA file %s has no PEM certificate", path)
		}
		return pool, nil
	}
}

// transport is one connection setup of a fan-out or a probe round: TLS
// with only the internal CA, the server name of the replica, TLS 1.2 or
// later (Spec 7.4, Spec 11.8.5 rule 6). It ignores the proxy variables:
// the replicas are in the cluster. Design choice: one transport for each
// call, closed after the call; the calls are rare.
func newTransport(pool *x509.CertPool, serverName string, dial DialFunc) *http.Transport {
	if dial == nil {
		d := &net.Dialer{}
		dial = d.DialContext
	}
	return &http.Transport{
		Proxy:       nil,
		DialContext: dial,
		TLSClientConfig: &tls.Config{
			RootCAs:    pool,
			ServerName: serverName,
			MinVersion: tls.VersionTLS12,
		},
		ForceAttemptHTTP2:      false,
		DisableKeepAlives:      true,
		MaxResponseHeaderBytes: 64 << 10,
	}
}

// replicaURL is https://<pod host>:<port><path>.
func replicaURL(r Replica, port, path string) string {
	return "https://" + net.JoinHostPort(r.Host, port) + path
}
