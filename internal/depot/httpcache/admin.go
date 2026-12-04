package httpcache

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coderpunch/plumbline/internal/depot/depotwire"
	"github.com/coderpunch/plumbline/internal/metrics"
)

// hostStats are the hit, miss and error counts of each host since the
// start (Spec 6.6 "Admin API and deletion"). hit counts the results hit,
// revalidated, coalesced, negative and stale, as the hit ratio of Spec
// 6.10; miss counts miss; error counts error.
type hostStats struct {
	mu    sync.Mutex
	hosts map[string]*depotwire.Counts
}

func newHostStats() *hostStats { return &hostStats{hosts: map[string]*depotwire.Counts{}} }

func (s *hostStats) add(host, result string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.hosts[host]
	if c == nil {
		c = &depotwire.Counts{}
		s.hosts[host] = c
	}
	switch result {
	case ResultHit, ResultRevalidated, ResultCoalesced, ResultNegative, ResultStale:
		c.Hit++
	case ResultMiss:
		c.Miss++
	case ResultError:
		c.Error++
	}
}

// hostLabels gives the value of the label host: a host of the allowlist,
// at most MaxHostLabels distinct values, else other (Spec 6.10, Spec
// 10.4.1).
type hostLabels struct {
	allow *Allowlist
	mu    sync.Mutex
	seen  map[string]bool
}

func newHostLabels(a *Allowlist) *hostLabels { return &hostLabels{allow: a, seen: map[string]bool{}} }

func (l *hostLabels) label(host string) string {
	if l.allow.Lookup(host) == nil {
		return HostOther
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seen[host] {
		return host
	}
	if len(l.seen) >= MaxHostLabels {
		return HostOther
	}
	l.seen[host] = true
	return host
}

// Stats returns the answer of GET /admin/v1/stats (Spec 6.6): the entry
// count and the stored bytes of each host from the store, the counts since
// the start, and their sum in total.
func (h *Handler) Stats() depotwire.Stats {
	use, _ := h.o.Store.Usage()
	out := depotwire.Stats{Hosts: map[string]depotwire.Counts{}}
	h.stats.mu.Lock()
	for host, c := range h.stats.hosts {
		out.Hosts[host] = *c
	}
	h.stats.mu.Unlock()
	for host, u := range use {
		c := out.Hosts[host]
		c.Entries, c.Bytes = u.Entries, u.Bytes
		out.Hosts[host] = c
	}
	for _, c := range out.Hosts {
		out.Total.Add(c)
	}
	return out
}

// AdminOptions configure the admin API of port 8445.
type AdminOptions struct {
	Handler *Handler
	// Tokens are the lines of depot.http.adminTokenFile: depot-http accepts
	// each line (Spec 6.6, ADR-034).
	Tokens  []string
	Metrics *metrics.DepotHTTP
	Log     *slog.Logger
	// Ready reports whether the store index is loaded (DiskStore.Loaded).
	// Until then each admin call with a valid token gets 503 not-ready: a
	// purge deletes only the entries of the index, and the stats count
	// only them (Spec 6.6 "Admin API and deletion", "Storage and
	// eviction"). Nil: always ready.
	Ready func() bool
}

// Admin serves port 8445: GET /admin/v1/stats and POST /admin/v1/purge
// with Authorization: Bearer <admin token> (Spec 6.6 "Admin API and
// deletion").
type Admin struct {
	h      *Handler
	tokens [][]byte
	m      *metrics.DepotHTTP
	log    *slog.Logger
	ready  func() bool
}

// NewAdmin returns the admin handler. Empty token lines are ignored; without
// a token each call gets 401.
func NewAdmin(o AdminOptions) (*Admin, error) {
	if o.Handler == nil {
		return nil, errors.New("httpcache: the admin API needs the handler")
	}
	a := &Admin{h: o.Handler, m: o.Metrics, log: o.Log, ready: o.Ready}
	if a.m == nil {
		a.m = o.Handler.m
	}
	if a.log == nil {
		a.log = slog.New(slog.DiscardHandler)
	}
	for _, t := range o.Tokens {
		if t = strings.TrimSpace(t); t != "" {
			a.tokens = append(a.tokens, []byte(t))
		}
	}
	return a, nil
}

// The route labels of port 8445.
const (
	RouteAdminStats = depotwire.PathStats
	RouteAdminPurge = depotwire.PathPurge
)

// ServeHTTP checks the token first, then the index load (AdminOptions.Ready),
// then the path and the method. It sets Request.Pattern to the route
// (server.PatternRoute).
//
// Spec 6.6 "Admin API and deletion" (review finding m2r4-http-DH-R4-01):
// the admin listener starts before the index load, and the headless Service
// publishes the replicas that are not ready. A purge during the load would
// answer 200 {"deleted":0} for an entry that the load indexes again, so the
// call gets 503 not-ready; the extension API counts the replica as failed
// (depot-partial) and the caller sends the call again.
func (a *Admin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case depotwire.PathStats:
		r.Pattern = RouteAdminStats
	case depotwire.PathPurge:
		r.Pattern = RouteAdminPurge
	}
	if !a.authorized(r.Header.Get("Authorization")) {
		writeError(w, CodeUnauthorized, 0)
		return
	}
	if a.ready != nil && !a.ready() {
		writeError(w, CodeNotReady, 0)
		return
	}
	switch r.URL.Path {
	case depotwire.PathStats:
		if r.Method != http.MethodGet {
			writeError(w, CodeMethodNotAllowed, 0)
			return
		}
		writeJSON(w, a.h.Stats())
	case depotwire.PathPurge:
		if r.Method != http.MethodPost {
			writeError(w, CodeMethodNotAllowed, 0)
			return
		}
		a.purge(w, r)
	default:
		http.NotFound(w, r)
	}
}

// authorized compares the bearer token with each line in constant time
// (Spec 11: constant-time compare for secrets).
func (a *Admin) authorized(header string) bool {
	tok, ok := strings.CutPrefix(header, "Bearer ")
	if !ok || tok == "" {
		return false
	}
	got := []byte(tok)
	match := 0
	for _, t := range a.tokens {
		match |= subtle.ConstantTimeCompare(got, t)
	}
	return match == 1
}

// purge deletes the entries of one URL (each varyHash variant) or of one
// host (Spec 6.6). The body has exactly one of the keys url and host; an
// unknown key, both keys or no key gives 400 invalid-body. The host does not
// have to be on the current allowlist (ADR-036).
func (a *Admin) purge(w http.ResponseWriter, r *http.Request) {
	scope, value, ok := decodePurge(r.Body)
	if !ok {
		writeError(w, CodeInvalidBody, 0)
		return
	}
	var (
		n   int
		err error
	)
	ctx := r.Context()
	switch scope {
	case "url":
		normalized, _, perr := NormalizeURL(value)
		if perr != nil {
			writeError(w, CodeInvalidBody, 0)
			return
		}
		n, err = a.h.o.Store.DeleteURL(ctx, normalized)
		value = hostOfURL(normalized)
	case "host":
		if !ValidHost(value) {
			writeError(w, CodeInvalidBody, 0)
			return
		}
		n, err = a.h.o.Store.DeleteHost(ctx, value)
	}
	if err != nil {
		writeError(w, CodeUpstreamError, 0)
		return
	}
	a.m.Purges.WithLabelValues(scope).Inc()
	a.log.Info("depot-http purge", "scope", scope, "host", value, "deleted", n)
	writeJSON(w, depotwire.PurgeResponse{Deleted: int64(n)})
}

// decodePurge reads the purge body strictly: one JSON object with exactly
// one key, url or host, whose value is a non-empty string, and nothing after
// it (Design choice: M2 Q-30).
func decodePurge(body io.Reader) (scope, value string, ok bool) {
	b, err := io.ReadAll(io.LimitReader(body, depotwire.MaxPurgeBody+1))
	if err != nil || len(b) > depotwire.MaxPurgeBody {
		return "", "", false
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	var m map[string]json.RawMessage
	if err := dec.Decode(&m); err != nil || len(m) != 1 {
		return "", "", false
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", "", false
	}
	for k, raw := range m {
		if k != "url" && k != "host" {
			return "", "", false
		}
		if err := json.Unmarshal(raw, &value); err != nil || value == "" {
			return "", "", false
		}
		scope = k
	}
	return scope, value, true
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteDeadline is the write deadline of depot-http for each write (Spec
// 7.1: 60 s, initial).
const WriteDeadline = 60 * time.Second

// PerWriteDeadline sets the write deadline of Spec 7.1 for depot-http: it
// moves the deadline to d after the time of each write, through
// http.ResponseController. No deadline runs before the first write, so a
// wait in the budget queue and a long body are legal (ADR-030).
func PerWriteDeadline(d time.Duration, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(&deadlineWriter{ResponseWriter: w, rc: http.NewResponseController(w), d: d}, r)
	})
}

type deadlineWriter struct {
	http.ResponseWriter
	rc *http.ResponseController
	d  time.Duration
}

func (w *deadlineWriter) Write(p []byte) (int, error) {
	_ = w.rc.SetWriteDeadline(time.Now().Add(w.d))
	return w.ResponseWriter.Write(p)
}

func (w *deadlineWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
