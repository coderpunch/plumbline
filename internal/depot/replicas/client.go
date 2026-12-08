package replicas

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/depot/depotwire"
)

// CallTimeout is the timeout of the call to one replica (Spec 7.4: 10 s, a
// constant of the code; design decision ADR-036).
const CallTimeout = 10 * time.Second

// maxAnswerBytes bounds the body of one admin answer. Design choice: the
// stats answer has one entry for each allowlist host; 4 MiB is far above
// it, and a larger body is an invalid answer.
const maxAnswerBytes = 4 << 20

// Options are the settings of a Client.
type Options struct {
	Set Set
	// Token is line 1 of depot.http.adminTokenFile (Spec 6.6, ADR-034).
	Token string
	// RootCAs gives the internal CA (Spec 11.8.5 rule 6).
	RootCAs CAFunc
	// Dial is the test seam of the connection; nil is a net.Dialer.
	Dial DialFunc
	// Timeout is the timeout of one replica call; 0 is CallTimeout. Only
	// tests set it.
	Timeout time.Duration
}

// ConfigOptions returns the Options of the configuration of the role api:
// the expected set (Expected), line 1 of the admin token that the loader
// read (Secrets.DepotHTTPAdminToken, Spec 9.3) and the CA file
// server.internalCaFile, read with readFile (nil: os.ReadFile) at each call.
func ConfigOptions(cfg *config.Config, readFile func(string) ([]byte, error)) (Options, error) {
	set, err := Expected(cfg)
	if err != nil {
		return Options{}, err
	}
	lines := cfg.Secrets.DepotHTTPAdminToken.Lines()
	if len(lines) == 0 || strings.TrimSpace(lines[0]) == "" {
		return Options{}, errors.New("replicas: the admin token (depot.http.adminTokenFile) is not loaded")
	}
	ca := FileCA(string(cfg.Server.InternalCAFile), readFile)
	if _, err := ca(); err != nil {
		return Options{}, err
	}
	return Options{Set: set, Token: strings.TrimSpace(lines[0]), RootCAs: ca}, nil
}

// Client is the admin client of plumbline-api for port 8445 of each replica
// (Spec 7.4 "Depot administration").
type Client struct {
	o Options
}

// NewClient returns a Client. It does no I/O.
func NewClient(o Options) *Client {
	if o.Timeout <= 0 {
		o.Timeout = CallTimeout
	}
	return &Client{o: o}
}

// Replicas returns the expected set of the client.
func (c *Client) Replicas() []Replica { return append([]Replica(nil), c.o.Set.Replicas...) }

// Stats calls GET /admin/v1/stats on each replica in parallel. results has
// one entry for each replica in the order of the Pod names. total is the
// sum of the answers: total.Hosts sums each host, total.Total sums the
// totals (Spec 7.4). ok is true when each replica answered.
func (c *Client) Stats(ctx context.Context) (total depotwire.Stats, results []depotwire.ReplicaResult, ok bool) {
	results, ok = c.fanOut(ctx, func(ctx context.Context, t *http.Transport, r Replica) (depotwire.ReplicaResult, error) {
		var s depotwire.Stats
		if err := c.call(ctx, t, r, http.MethodGet, depotwire.PathStats, nil, decodeStats(&s)); err != nil {
			return depotwire.ReplicaResult{}, err
		}
		return depotwire.ReplicaResult{Stats: &s}, nil
	})
	total = depotwire.Stats{Hosts: map[string]depotwire.Counts{}}
	for _, res := range results {
		if res.Stats == nil {
			continue
		}
		for h, n := range res.Stats.Hosts {
			sum := total.Hosts[h]
			sum.Add(n)
			total.Hosts[h] = sum
		}
		total.Total.Add(res.Stats.Total)
	}
	return total, results, ok
}

// Purge calls POST /admin/v1/purge with req on each replica in parallel.
// deleted is the sum of the replicas that answered (Spec 7.4; the failed
// audit row of Spec 8.3 needs it too). ok is true when each replica
// answered.
func (c *Client) Purge(ctx context.Context, req depotwire.PurgeRequest) (deleted int64, results []depotwire.ReplicaResult, ok bool) {
	body, err := json.Marshal(req)
	if err != nil {
		// A PurgeRequest of two strings always marshals.
		panic(err)
	}
	results, ok = c.fanOut(ctx, func(ctx context.Context, t *http.Transport, r Replica) (depotwire.ReplicaResult, error) {
		var n int64
		if err := c.call(ctx, t, r, http.MethodPost, depotwire.PathPurge, body, decodePurge(&n)); err != nil {
			return depotwire.ReplicaResult{}, err
		}
		return depotwire.ReplicaResult{Deleted: &n}, nil
	})
	for _, res := range results {
		if res.Deleted != nil {
			deleted += *res.Deleted
		}
	}
	return deleted, results, ok
}

// fanOut runs one call for each replica in parallel, each with the
// timeout of the client (Spec 7.4), and classifies each error.
func (c *Client) fanOut(ctx context.Context, one func(context.Context, *http.Transport, Replica) (depotwire.ReplicaResult, error)) ([]depotwire.ReplicaResult, bool) {
	reps := c.o.Set.Replicas
	results := make([]depotwire.ReplicaResult, len(reps))
	var pool *x509.CertPool
	var caErr error
	if c.o.RootCAs != nil {
		pool, caErr = c.o.RootCAs()
	} else {
		caErr = errors.New("replicas: no internal CA")
	}
	var wg sync.WaitGroup
	for i, r := range reps {
		wg.Go(func() {
			res := depotwire.ReplicaResult{}
			var err error
			if caErr != nil {
				// No trusted CA: no TLS connection is possible.
				err = &unreachableError{caErr}
			} else {
				t := newTransport(pool, r.Host, c.o.Dial)
				cctx, cancel := context.WithTimeout(ctx, c.o.Timeout)
				res, err = one(cctx, t, r)
				cancel()
				t.CloseIdleConnections()
			}
			if err != nil {
				res = depotwire.ReplicaResult{Error: Classify(err)}
			}
			res.Replica = r.Name
			results[i] = res
		})
	}
	wg.Wait()
	ok := true
	for _, res := range results {
		if res.Error != "" {
			ok = false
		}
	}
	return results, ok
}

// statusError is an answer with a status other than 200.
type statusError struct{ code int }

func (e *statusError) Error() string { return fmt.Sprintf("replica answered %d", e.code) }

// invalidAnswer is a 200 answer whose body does not decode.
type invalidAnswer struct{ err error }

func (e *invalidAnswer) Error() string { return "invalid answer: " + e.err.Error() }

// unreachableError is a failure before any connection.
type unreachableError struct{ err error }

func (e *unreachableError) Error() string { return e.err.Error() }

// Classify maps the error of one replica call to replicas[].error (Spec
// 7.4): a timeout gives timeout; a status other than 200 gives
// status-<code>; a 200 whose body does not decode gives invalid-answer;
// a refused connection, a DNS failure, a TLS failure and every other
// transport error give unreachable.
func Classify(err error) string {
	var se *statusError
	var ia *invalidAnswer
	var ne net.Error
	switch {
	case errors.As(err, &se):
		return depotwire.StatusError(se.code)
	case errors.As(err, &ia):
		return depotwire.ErrInvalidAnswer
	case errors.Is(err, context.DeadlineExceeded):
		return depotwire.ErrTimeout
	case isTLSError(err):
		return depotwire.ErrUnreachable
	case errors.As(err, &ne) && ne.Timeout():
		return depotwire.ErrTimeout
	}
	return depotwire.ErrUnreachable
}

// isTLSError reports a failed certificate check or handshake.
func isTLSError(err error) bool {
	var (
		ue  x509.UnknownAuthorityError
		he  x509.HostnameError
		ce  x509.CertificateInvalidError
		rh  tls.RecordHeaderError
		ae  tls.AlertError
		cve *tls.CertificateVerificationError
	)
	return errors.As(err, &ue) || errors.As(err, &he) || errors.As(err, &ce) || errors.As(err, &rh) ||
		errors.As(err, &ae) || errors.As(err, &cve)
}

// call sends one admin call with the bearer token and decodes a 200 answer.
func (c *Client) call(ctx context.Context, t *http.Transport, r Replica, method, path string, body []byte, decode func([]byte) error) error {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, replicaURL(r, c.o.Set.AdminPort, path), rd)
	if err != nil {
		return &unreachableError{err}
	}
	req.Header.Set("Authorization", "Bearer "+c.o.Token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := t.RoundTrip(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAnswerBytes))
		return &statusError{code: resp.StatusCode}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes+1))
	if err != nil {
		return err // a timeout while the body streams is a timeout
	}
	if len(b) > maxAnswerBytes {
		return &invalidAnswer{errors.New("the answer is above the size limit")}
	}
	if err := decode(b); err != nil {
		return &invalidAnswer{err}
	}
	return nil
}

// decodeStats decodes the stats answer of Spec 6.6. Both keys must be
// present. Design choice: an unknown key is allowed, so that a newer
// depot-http can add a field.
func decodeStats(out *depotwire.Stats) func([]byte) error {
	return func(b []byte) error {
		var v struct {
			Hosts *map[string]depotwire.Counts `json:"hosts"`
			Total *depotwire.Counts            `json:"total"`
		}
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		if v.Hosts == nil || v.Total == nil {
			return errors.New("the stats answer needs hosts and total")
		}
		out.Hosts, out.Total = *v.Hosts, *v.Total
		if out.Hosts == nil {
			out.Hosts = map[string]depotwire.Counts{}
		}
		return nil
	}
}

// decodePurge decodes {"deleted": n} of Spec 6.6; the key must be present
// and not negative.
func decodePurge(out *int64) func([]byte) error {
	return func(b []byte) error {
		var v struct {
			Deleted *int64 `json:"deleted"`
		}
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		if v.Deleted == nil || *v.Deleted < 0 {
			return errors.New("the purge answer needs deleted")
		}
		*out = *v.Deleted
		return nil
	}
}
