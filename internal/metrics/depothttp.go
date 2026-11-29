package metrics

import "github.com/prometheus/client_golang/prometheus"

// DepotHTTP holds the metrics of depot-http (Spec 10.4.6, Spec 6.10).
type DepotHTTP struct {
	Requests                *prometheus.CounterVec   // host, result
	Bytes                   *prometheus.CounterVec   // host, result
	UpstreamRequests        *prometheus.CounterVec   // host, code
	UpstreamDuration        *prometheus.HistogramVec // host
	UpstreamInflight        *prometheus.GaugeVec     // host
	BudgetWait              *prometheus.HistogramVec // host
	CacheBytes              prometheus.Gauge
	CacheLimitBytes         prometheus.Gauge
	Evictions               prometheus.Counter
	Purges                  *prometheus.CounterVec // scope
	MCProxyRequests         *prometheus.CounterVec // path, code
	MCProxyCoalesced        prometheus.Counter
	MCProxyUpstreamDuration prometheus.Histogram
}

// NewDepotHTTP registers the metrics of depot-http on reg and makes the
// series of plumbline_depot_http_purges_total with 0 (Spec 10.4.1). The
// label host is an open set (Spec 10.4.1), so its counters start empty.
func NewDepotHTTP(reg prometheus.Registerer) (*DepotHTTP, error) {
	b := newBuilder(depotHTTPDefs)
	m := &DepotHTTP{
		Requests:                b.counterVec("plumbline_depot_http_requests_total"),
		Bytes:                   b.counterVec("plumbline_depot_http_bytes_total"),
		UpstreamRequests:        b.counterVec("plumbline_depot_http_upstream_requests_total"),
		UpstreamDuration:        b.histogramVec("plumbline_depot_http_upstream_duration_seconds"),
		UpstreamInflight:        b.gaugeVec("plumbline_depot_http_upstream_inflight"),
		BudgetWait:              b.histogramVec("plumbline_depot_http_budget_wait_seconds"),
		CacheBytes:              b.gauge("plumbline_depot_http_cache_bytes"),
		CacheLimitBytes:         b.gauge("plumbline_depot_http_cache_limit_bytes"),
		Evictions:               b.counter("plumbline_depot_http_evictions_total"),
		Purges:                  b.counterVec("plumbline_depot_http_purges_total"),
		MCProxyRequests:         b.counterVec("plumbline_mc_proxy_requests_total"),
		MCProxyCoalesced:        b.counter("plumbline_mc_proxy_coalesced_total"),
		MCProxyUpstreamDuration: b.histogram("plumbline_mc_proxy_upstream_duration_seconds"),
	}
	if err := b.register(reg); err != nil {
		return nil, err
	}
	ZeroInit(m.Purges, purgeScopes)
	return m, nil
}
