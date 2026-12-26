package metrics

import (
	"fmt"
	"runtime"
	"slices"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/coderpunch/plumbline/internal/model"
)

// Info is the identity of a role for plumbline_build_info and
// plumbline_config_info (Spec 10.4.2).
type Info struct {
	Role         string // one of Roles
	Version      string
	Revision     string
	ConfigSHA256 string // SHA-256 of the configuration file that the role read at start (Spec 12.2.6)
}

// Common holds the metrics of all roles (Spec 10.4.2). The vectors with the
// label role are curried with the role of the process, so a caller gives
// only the other labels, in the order of the catalogue.
type Common struct {
	HTTPRequests           *prometheus.CounterVec // listener, route, method, code
	HTTPRequestDuration    prometheus.ObserverVec // listener, route, method
	HTTPConnectionsRefused *prometheus.CounterVec // listener, reason
	DBPoolConnections      *prometheus.GaugeVec   // state
	DBErrors               *prometheus.CounterVec // kind
	SchemaVersion          prometheus.Gauge
	TLSCertExpiry          *prometheus.GaugeVec   // endpoint
	JobsEnqueued           *prometheus.CounterVec // reason, result
	GitHubRequests         *prometheus.CounterVec // endpoint, code
	Leader                 *prometheus.GaugeVec   // lease
}

// NewCommon registers the metrics of all roles on reg, with the Go runtime
// and process collectors of client_golang (Spec 10.4.1, EE-199). It sets
// plumbline_build_info and plumbline_config_info to 1 and makes the counter
// series of the fixed label sets with 0 (Spec 10.4.1).
func NewCommon(reg prometheus.Registerer, info Info) (*Common, error) {
	if !slices.Contains(Roles, info.Role) {
		return nil, fmt.Errorf("metrics: unknown role %q", info.Role)
	}
	b := newBuilder(commonDefs)
	role := prometheus.Labels{"role": info.Role}
	build := b.gaugeVec("plumbline_build_info")
	config := b.gaugeVec("plumbline_config_info")
	dbPool := b.gaugeVec("plumbline_db_pool_connections")
	dbErrors := b.counterVec("plumbline_db_errors_total")
	schema := b.gaugeVec("plumbline_schema_version")
	enqueued := b.counterVec("plumbline_jobs_enqueued_total")
	m := &Common{
		HTTPRequests:           b.counterVec("plumbline_http_requests_total").MustCurryWith(role),
		HTTPRequestDuration:    b.histogramVec("plumbline_http_request_duration_seconds").MustCurryWith(role),
		HTTPConnectionsRefused: b.counterVec("plumbline_http_connections_refused_total").MustCurryWith(role),
		DBPoolConnections:      dbPool.MustCurryWith(role),
		DBErrors:               dbErrors.MustCurryWith(role),
		SchemaVersion:          schema.WithLabelValues(info.Role),
		TLSCertExpiry:          b.gaugeVec("plumbline_tls_certificate_expiry_timestamp_seconds").MustCurryWith(role),
		JobsEnqueued:           enqueued.MustCurryWith(role),
		GitHubRequests:         b.counterVec("plumbline_github_requests_total").MustCurryWith(role),
		Leader:                 b.gaugeVec("plumbline_leader"),
	}
	database := info.Role != roleDepotHTTP
	if !database {
		// Design choice: M2 Q-33. depot-http has no database connection
		// (Spec 9.3), so it registers no db_*, schema_version and
		// jobs_enqueued series; the fields stay usable but are not exported.
		noDB := []prometheus.Collector{dbPool, dbErrors, schema, enqueued}
		b.cs = slices.DeleteFunc(b.cs, func(c prometheus.Collector) bool { return slices.Contains(noDB, c) })
	}
	b.add(collectors.NewGoCollector())
	b.add(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	if err := b.register(reg); err != nil {
		return nil, err
	}
	build.WithLabelValues(info.Role, info.Version, info.Revision, runtime.Version()).Set(1)
	config.WithLabelValues(info.Role, info.ConfigSHA256).Set(1)
	if database {
		ZeroInit(m.DBErrors, dbErrorKinds)
		ZeroInit(m.JobsEnqueued, strs(model.Reasons), enqueueResults)
	}
	return m, nil
}

// InitListener makes the series of the refused connections of a listener with
// the value 0 (Spec 10.4.1). A role calls it for each listener that it starts.
func (m *Common) InitListener(listener string) {
	ZeroInit(m.HTTPConnectionsRefused, []string{listener}, refusedReasons)
}

// roleDepotHTTP is the value of the label role of depot-http (Roles).
const roleDepotHTTP = "depot-http"

// SetLeader sets plumbline_leader of the lease to 1 while this replica holds
// it, else to 0 (Spec 10.4.2).
func (m *Common) SetLeader(lease string, held bool) {
	v := 0.0
	if held {
		v = 1
	}
	m.Leader.WithLabelValues(lease).Set(v)
}
