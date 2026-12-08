//go:build cluster

package cluster

import (
	"reflect"
	"strings"
	"testing"
)

// These tests check the counting rules of D2 and ET-07 on fixed data. They
// need no cluster: go test -tags cluster -run 'TestUpstreamFlights|TestSumBy|TestET07' ./test/cluster/

// TestUpstreamFlightsCountsRedirectHops: D2 (Spec 13.2.3) asks for one
// upstream request in each replica for ten clients, that is one flight.
// Spec 6.6: "A redirect hop counts under the entry host." Thus one flight
// of a GitHub release URL counts 302 and 200 under github.com; the test must
// count the final answers, not the hops.
func TestUpstreamFlightsCountsRedirectHops(t *testing.T) {
	tests := []struct {
		name          string
		byCode        map[string]float64
		answers, hops float64
	}{
		{"one flight, no redirect", map[string]float64{"200": 1}, 1, 0},
		{"one flight, GitHub release (302, 200)", map[string]float64{"302": 1, "200": 1}, 1, 1},
		{"one flight, osv-offline latest (302, 302, 200)", map[string]float64{"302": 2, "200": 1}, 1, 2},
		{"two flights with redirects", map[string]float64{"302": 2, "200": 2}, 2, 2},
		{"one failed flight", map[string]float64{"301": 1, "error": 1}, 1, 1},
		{"307 and 308 are hops", map[string]float64{"307": 1, "308": 1, "200": 1}, 1, 2},
		{"304 is an answer", map[string]float64{"304": 1}, 1, 0},
		{"no request", map[string]float64{}, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			answers, hops := upstreamFlights(tt.byCode)
			if answers != tt.answers || hops != tt.hops {
				t.Errorf("upstreamFlights(%v) = %v answers, %v hops; want %v, %v", tt.byCode, answers, hops, tt.answers, tt.hops)
			}
		})
	}
}

// TestSumByReadsExposition: the D2 and ET-07 counts come from the text
// exposition of /metrics of each replica (Spec 6.10).
func TestSumByReadsExposition(t *testing.T) {
	body := strings.Join([]string{
		`# HELP plumbline_depot_http_upstream_requests_total Upstream requests`,
		`# TYPE plumbline_depot_http_upstream_requests_total counter`,
		`plumbline_depot_http_upstream_requests_total{code="200",host="github.com"} 3`,
		`plumbline_depot_http_upstream_requests_total{code="302",host="github.com"} 5`,
		`plumbline_depot_http_upstream_requests_total{code="200",host="nodejs.org"} 7`,
		`plumbline_depot_http_upstream_requests_total_other{code="200",host="github.com"} 11`,
		`plumbline_depot_http_requests_total{host="github.com",result="hit"} 13`,
	}, "\n")
	ss := parseSeries(body, "plumbline_depot_http_upstream_requests_total")
	got := sumBy(ss, map[string]string{"host": "github.com"}, "code")
	if want := map[string]float64{"200": 3, "302": 5}; !reflect.DeepEqual(got, want) {
		t.Errorf("sumBy by code for github.com = %v, want %v", got, want)
	}
	if got := sumBy(ss, nil, ""); !reflect.DeepEqual(got, map[string]float64{"": 15}) {
		t.Errorf("sumBy of all = %v, want 15", got)
	}
}

// TestET07HTTPHits: ET-07 (Spec 13.2) asks for one hit of each client in the
// metrics: a tool install of Containerbase and the osv-offline download. The
// metric has only the labels host and result (Spec 6.10). The osv-offline
// file is on github.com and the client sends one request for it (Spec 6.6
// "Redirects": depot-http follows the hops; Spec 6.8: one download in each
// job). Containerbase reaches depot-http only through the URL_REPLACE hosts
// (Spec 6.8). A hit on another host never counts for one of the two clients.
func TestET07HTTPHits(t *testing.T) {
	replace := []string{"github.com", "containerbase.github.io", "nodejs.org"}
	tests := []struct {
		name      string
		delta     map[string]map[string]float64
		tool, osv bool
	}{
		{"tool on nodejs.org, osv hit",
			map[string]map[string]float64{"nodejs.org": {"hit": 2}, "github.com": {"hit": 1}}, true, true},
		{"tool on nodejs.org, osv miss",
			map[string]map[string]float64{"nodejs.org": {"hit": 2}, "github.com": {"miss": 1}}, true, false},
		{"only the index host gives hits: no osv hit",
			map[string]map[string]float64{"nodejs.org": {"hit": 1}}, true, false},
		{"tool and osv on github.com, both hit",
			map[string]map[string]float64{"github.com": {"hit": 1, "revalidated": 1}}, true, true},
		{"one github.com hit, no other host: only osv",
			map[string]map[string]float64{"github.com": {"hit": 1}}, false, true},
		{"a github.com miss: the osv hit cannot be told apart",
			map[string]map[string]float64{"github.com": {"hit": 3, "miss": 1}}, false, false},
		{"a github.com miss, tool hit on another replace host",
			map[string]map[string]float64{"github.com": {"hit": 3, "bypass": 1}, "containerbase.github.io": {"coalesced": 1}}, true, false},
		{"a host that is not a replace host is not a tool",
			map[string]map[string]float64{"osv-vulnerabilities.storage.googleapis.com": {"hit": 4}, "github.com": {"hit": 1}}, false, true},
		{"negative and stale are hits",
			map[string]map[string]float64{"nodejs.org": {"negative": 1}, "github.com": {"stale": 1}}, true, true},
		{"no request", map[string]map[string]float64{}, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool, osv, why := et07HTTPHits(tt.delta, replace)
			if tool != tt.tool || osv != tt.osv {
				t.Errorf("et07HTTPHits(%v) = tool %v, osv %v (%v); want %v, %v", tt.delta, tool, osv, why, tt.tool, tt.osv)
			}
			if (!tool || !osv) && len(why) == 0 {
				t.Errorf("et07HTTPHits(%v) gives no reason for a missing hit", tt.delta)
			}
		})
	}
}

// TestET07OSVDownload: Renovate logs "fetchVulnerabilities() -
// osvVulnerabilityAlerts=true" before it creates the osv-offline client, and
// "Unable to read vulnerability information" if the download or the read
// fails (renovate/lib/workers/repository/process/extract-update.ts). The
// osv-offline package logs no URL in the debug log.
func TestET07OSVDownload(t *testing.T) {
	ran := map[string]any{"msg": "fetchVulnerabilities() - osvVulnerabilityAlerts=true"}
	failed := map[string]any{"msg": "Unable to read vulnerability information"}
	other := map[string]any{"msg": "HTTP statistics"}
	tests := []struct {
		name        string
		lines       []map[string]any
		ran, failed bool
	}{
		{"download ran", []map[string]any{other, ran, ran}, true, false},
		{"download failed", []map[string]any{ran, failed}, true, true},
		{"osvVulnerabilityAlerts off", []map[string]any{other}, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, f := osvDownload(tt.lines)
			if r != tt.ran || f != tt.failed {
				t.Errorf("osvDownload = ran %v, failed %v; want %v, %v", r, f, tt.ran, tt.failed)
			}
		})
	}
}
