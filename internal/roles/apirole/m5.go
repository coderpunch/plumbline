package apirole

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/depot/replicas"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/events/kafkacfg"
	"github.com/coderpunch/plumbline/internal/events/publisher"
	"github.com/coderpunch/plumbline/internal/events/sinks/httpsink"
	"github.com/coderpunch/plumbline/internal/events/sinks/kafkasink"
	"github.com/coderpunch/plumbline/internal/events/sinks/logsink"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/pkgapi"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/remediate/osv"
	"github.com/coderpunch/plumbline/internal/remediate/scan"
	"github.com/coderpunch/plumbline/internal/roles/rolebase"
	"github.com/coderpunch/plumbline/internal/server"
)

// packageEngine is the GraphQL engine of the three GraphQL package
// operations (Spec 7.7) on the package index store, with the limits of
// api.graphql (Spec 9.2) and plumbline_graphql_requests_total (Spec 10.4).
func packageEngine(cfg *config.Config, pool *pgxpool.Pool, store pkgindex.Store, am *metrics.API, log *slog.Logger) (pkgindex.GraphQL, error) {
	o := pkgapi.Options{
		Store: store, Acquire: pkgapi.PoolAcquire(pool), MaxDepth: cfg.API.GraphQL.MaxDepth,
		MaxCost: cfg.API.GraphQL.MaxCost, Log: log.With("component", "pkgapi"),
	}
	if am != nil {
		o.Requests = am.GraphQLRequests
	}
	gql, err := pkgapi.New(o)
	if err != nil {
		return nil, fmt.Errorf("the GraphQL package API: %w", err)
	}
	return gql, nil
}

// buildSinks builds the sinks of events.sinks (Spec 7.9): log on the stdout
// of the role through the redaction writer (Spec 10.6), http with the HMAC
// key and the client HTTPS options of the role (Spec 11.8.3), kafka with the
// options of kafkacfg. A sink that does not build stops the start: for
// example a bad Kafka key or a key file that does not parse.
func buildSinks(d *rolebase.Deps, cfg *config.Config, client *http.Client) ([]events.Sink, error) {
	out := make([]events.Sink, 0, len(cfg.Events.Sinks))
	for _, name := range cfg.Events.Sinks {
		switch name {
		case events.SinkLog:
			var w io.Writer = os.Stdout
			if d.Redactor != nil {
				w = d.Redactor
			}
			out = append(out, logsink.New(logsink.Options{
				Out: w, Role: string(config.RoleAPI), Version: d.Version, Replica: d.Replica, Now: d.Now,
			}))
		case events.SinkHTTP:
			s, err := httpsink.New(httpsink.Options{
				URL: string(cfg.Events.HTTP.URL), Secret: cfg.Secrets.EventsHTTPHMACSecret,
				BatchMaxEvents: cfg.Events.HTTP.BatchMaxEvents, Timeout: cfg.Events.HTTP.Timeout,
				Client: client, DevMode: cfg.Process.DevMode, Log: d.Log.With("component", "events", "sink", name),
				Now: d.Now,
			})
			if err != nil {
				return nil, fmt.Errorf("the event sink http: %w", err)
			}
			out = append(out, s)
		case events.SinkKafka:
			opts, err := kafkacfg.Build(cfg.Events.Kafka, cfg.Secrets.Kafka, kafkacfg.Options{ClientHTTPS: cfg.Process.ClientHTTPS,
				ReadFile: d.ReadFile, Log: d.Log.With("component", "events", "sink", name)})
			if err != nil {
				return nil, fmt.Errorf("the event sink kafka: %w", err)
			}
			s, err := kafkasink.New(kafkasink.Options{Opts: opts, KeyCandidates: cfg.Events.Kafka.PartitionKeyCandidates})
			if err != nil {
				return nil, fmt.Errorf("the event sink kafka: %w", err)
			}
			out = append(out, s)
		default:
			return nil, fmt.Errorf("unknown event sink %q (Spec 7.9)", name)
		}
	}
	if d.WrapSink != nil {
		for i, s := range out {
			out[i] = d.WrapSink(s)
		}
	}
	return out, nil
}

// newPublisher builds the publisher of the lease events (Spec 3.4.7, Spec
// 7.9). With events.sinks [] it still takes the lease one time, runs the
// cleanup of the sinks that are no longer configured and releases the
// lease; plumbline_leader{lease="events"} then stays 0 (C-12).
func newPublisher(d *rolebase.Deps, cfg *config.Config, pool *pgxpool.Pool, sinks []events.Sink, am *metrics.API,
	common *metrics.Common) (*publisher.Publisher, error) {
	holder, err := leader.NewHolder(d.Replica)
	if err != nil {
		return nil, err
	}
	o := publisher.Options{
		Store: &publisher.PGStore{Pool: pool}, Sinks: sinks, Events: cfg.Events,
		Lease: leader.NewStore(pool), Holder: holder, Timings: leaseTimings(cfg),
		Metrics: am, Log: d.Log.With("component", "events"),
	}
	if common != nil {
		o.SetLeader = func(held bool) { common.SetLeader(leader.LeaseEvents, held) }
	}
	return publisher.New(o)
}

// leaseTimings are the timings of the leases of Spec 3.4.1: the TTL and the
// renew period of server.leaderLease, the same for both leases.
func leaseTimings(cfg *config.Config) leader.Timings {
	return leader.Timings{
		TTL: cfg.Server.LeaderLease.TTL, RenewEvery: cfg.Server.LeaderLease.RenewEvery,
		TakeEvery: leader.DefaultTakeEvery, LockTimeout: leader.DefaultLockTimeout,
	}
}

// remediateParts are the inputs of the remediate-scan handler.
type remediateParts struct {
	pool         *pgxpool.Pool
	queue        scan.Enqueuer
	store        pkgindex.Store
	am           *metrics.API
	jobsEnqueued *prometheus.CounterVec
	readFile     func(string) ([]byte, error)
	dial         func(ctx context.Context, network, addr string) (net.Conn, error)
	spoolDir     string // "" gives scan.DefaultSpoolDir
	log          *slog.Logger
}

// remediateHandler is the handler of the api task remediate-scan (Spec
// 4.11.3, Design choice: M5 C-6 "RM-8"). It reads the OSV export of each
// ecosystem through the mirror path of depot-http (port 8443) with a client
// that trusts only the internal CA (Spec 11.8.5 rule 6, rule I10). With
// depot.http.enabled false the configuration check refuses the remediate
// scheduler (Spec 9.8), so a task that still runs fails at the fetch.
func remediateHandler(cfg *config.Config, p remediateParts) (*scan.Handler, error) {
	var f scan.Fetcher = noDepotFetcher{}
	if cfg.Depot.HTTP.Enabled {
		f = scan.HTTPFetcher{Client: mirrorClient(cfg, p.readFile, p.dial), BaseURL: string(cfg.Depot.HTTP.URL)}
	}
	spool := p.spoolDir
	if spool == "" {
		spool = scan.DefaultSpoolDir
	}
	return scan.New(scan.Options{
		Pool: p.pool, Queue: p.queue, Config: cfg, Fetch: f, Store: p.store, SpoolDir: spool,
		Metrics: p.am, JobsEnqueued: p.jobsEnqueued, Log: p.log.With("component", "remediate"),
	})
}

// errNoDepot is the error of a fetch with depot.http.enabled false.
var errNoDepot = errors.New("remediate-scan: depot.http.enabled is false; the scan reads the OSV export only through depot-http (Spec 4.11.3)")

// noDepotFetcher fails each fetch (depot-http is off).
type noDepotFetcher struct{}

func (noDepotFetcher) Fetch(context.Context, string) (io.ReadCloser, int64, error) {
	return nil, 0, errNoDepot
}

// Timeouts of the mirror client of the remediate scan.
//
// Design choice: the connect and handshake bounds of the other in-cluster
// clients (10 s). depot-http writes a 200 to a temporary file and answers
// only after the full body is on disk (Spec 6.6 step 7, ADR-030), so on a
// miss or a changed revalidation the answer header of an OSV export comes
// only after the whole upstream download. The header wait therefore covers
// the connect and header timeouts of depot-http plus the transfer of
// remediateArchiveMaxBytes at a minimum rate of 1 MiB/s, and a margin of
// 30 s (Spec 6.6: "Make sure that the clients of ... osv-offline wait long
// enough"). It stays bounded, so a hung depot-http fails the scan even while
// the task lease (Spec 4.10.3) renews. The body has no total bound: the
// scan task has its lease and the archive cap.
const (
	mirrorConnectTimeout   = 10 * time.Second
	mirrorHandshakeTimeout = 10 * time.Second
	mirrorHeaderMargin     = 30 * time.Second
	mirrorMinRate          = 1 << 20 // bytes per second
)

// mirrorHeaderTimeout is the answer header wait of the mirror client.
func mirrorHeaderTimeout(h config.DepotHTTP) time.Duration {
	transfer := time.Duration(osv.MaxArchiveBytes/mirrorMinRate) * time.Second
	return h.UpstreamConnectTimeout + h.UpstreamHeaderTimeout + transfer + mirrorHeaderMargin
}

// mirrorClient is the client of plumbline-api for port 8443 of depot-http
// (Spec 6.6, rule I10): TLS 1.2 or later with only the internal CA of
// server.internalCaFile (replicas.FileCA), read again at each request
// (Spec 11.8.5), no proxy (depot-http is in the cluster) and no redirects.
func mirrorClient(cfg *config.Config, readFile func(string) ([]byte, error), dial func(ctx context.Context, network, addr string) (net.Conn, error)) *http.Client {
	if dial == nil {
		dial = (&net.Dialer{Timeout: mirrorConnectTimeout}).DialContext
	}
	t := &caTransport{
		ca: replicas.FileCA(string(cfg.Server.InternalCAFile), readFile),
		base: &http.Transport{
			Proxy: nil, DialContext: dial, TLSHandshakeTimeout: mirrorHandshakeTimeout,
			ResponseHeaderTimeout:  mirrorHeaderTimeout(cfg.Depot.HTTP),
			MaxResponseHeaderBytes: server.MaxResponseHeaderBytes,
			ForceAttemptHTTP2:      true,
		},
	}
	return &http.Client{
		Transport: t,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse // a mirror answer is never a redirect to follow
		},
	}
}

// caTransport is a round tripper that trusts only the CA pool of ca. It
// calls ca at each request and builds a new transport when the pool
// changes.
type caTransport struct {
	ca   replicas.CAFunc
	base *http.Transport

	mu   sync.Mutex
	pool *x509.CertPool
	cur  *http.Transport
}

func (t *caTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rt, err := t.transport()
	if err != nil {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, err
	}
	return rt.RoundTrip(r)
}

func (t *caTransport) transport() (*http.Transport, error) {
	pool, err := t.ca()
	if err != nil {
		return nil, fmt.Errorf("mirror client: %w", err)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cur != nil && pool.Equal(t.pool) {
		return t.cur, nil
	}
	next := t.base.Clone()
	next.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	if t.cur != nil {
		t.cur.CloseIdleConnections()
	}
	t.pool, t.cur = pool, next
	return next, nil
}

// eventsClient is the outbound client of the http sink: the client HTTPS
// options of the role (Spec 11.8.3, Design choice: M5 Q-58).
func eventsClient(cfg *config.Config, given *http.Client, log *slog.Logger) (*http.Client, error) {
	if given != nil {
		return given, nil
	}
	return server.HTTPClient(cfg.Process.ClientHTTPS, log)
}
