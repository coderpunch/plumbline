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
	HTTPRequests        *prometheus.CounterVec // listener, route, method, code
	HTTPRequestDuration prometheus.ObserverVec // listener, route, method
	DBPoolConnections   *prometheus.GaugeVec   // state
	DBErrors            *prometheus.CounterVec // kind
	SchemaVersion       prometheus.Gauge
	TLSCertExpiry       *prometheus.GaugeVec   // endpoint
	JobsEnqueued        *prometheus.CounterVec // reason, result
	GitHubRequests      *prometheus.CounterVec // endpoint, code
	Leader              *prometheus.GaugeVec   // lease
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
	m := &Common{
		HTTPRequests:        b.counterVec("plumbline_http_requests_total").MustCurryWith(role),
		HTTPRequestDuration: b.histogramVec("plumbline_http_request_duration_seconds").MustCurryWith(role),
		DBPoolConnections:   b.gaugeVec("plumbline_db_pool_connections").MustCurryWith(role),
		DBErrors:            b.counterVec("plumbline_db_errors_total").MustCurryWith(role),
		SchemaVersion:       b.gaugeVec("plumbline_schema_version").WithLabelValues(info.Role),
		TLSCertExpiry:       b.gaugeVec("plumbline_tls_certificate_expiry_timestamp_seconds").MustCurryWith(role),
		JobsEnqueued:        b.counterVec("plumbline_jobs_enqueued_total").MustCurryWith(role),
		GitHubRequests:      b.counterVec("plumbline_github_requests_total").MustCurryWith(role),
		Leader:              b.gaugeVec("plumbline_leader"),
	}
	b.add(collectors.NewGoCollector())
	b.add(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	if err := b.register(reg); err != nil {
		return nil, err
	}
	build.WithLabelValues(info.Role, info.Version, info.Revision, runtime.Version()).Set(1)
	config.WithLabelValues(info.Role, info.ConfigSHA256).Set(1)
	ZeroInit(m.DBErrors, dbErrorKinds)
	ZeroInit(m.JobsEnqueued, strs(model.Reasons), enqueueResults)
	return m, nil
}

// SetLeader sets plumbline_leader of the lease to 1 while this replica holds
// it, else to 0 (Spec 10.4.2).
func (m *Common) SetLeader(lease string, held bool) {
	v := 0.0
	if held {
		v = 1
	}
	m.Leader.WithLabelValues(lease).Set(v)
}
