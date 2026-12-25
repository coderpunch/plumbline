package roles_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/roles"
)

// eventsHMAC is the key of the sink http in the role tests (32 bytes or
// more, Spec 9.3).
var eventsHMAC = strings.Repeat("h", 40)

// m5API is the api section of the M5 role tests: the package operations on
// (Spec 7.1: master, System, Reporting, Packages).
const m5API = "api:\n  enabled: true\n  enableSystem: true\n  enableReporting: true\n  betaPackagesEnabled: true\n"

// TestAPIEventSinks is the M5 wiring of plumbline-api (Spec 7.9, Spec 10.4.4,
// Spec 7.7, Spec 4.10.2; M5 plan Section 1.11, C-12):
//   - the role starts with each sink set ([], [log], [http], [kafka]); the
//     publisher holds the lease events (plumbline_leader{lease="events"} 1)
//     while a sink is configured; with sinks [] it takes the lease once for
//     the cleanup, releases it, and the series stays 0;
//   - the M5 series exist from the start: plumbline_events_published_total
//     for each (stream, sink) pair of the configuration (Q-54),
//     plumbline_remediate_scans_total and plumbline_graphql_requests_total;
//   - the package GraphQL route answers through BuildAPI;
//   - the api task runner runs package-fanout and remediate-scan.
func TestAPIEventSinks(t *testing.T) {
	u := dbtest.New(t)
	recv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	t.Cleanup(recv.Close)
	for _, c := range []struct {
		sinks, extra string
		leader       string
		series, none []string
	}{
		{sinks: "[]", leader: "0",
			none: []string{`plumbline_events_published_total{`}},
		{sinks: "[log]", leader: "1",
			// Spec 10.5.2: the typed dropped series of each configured sink
			// exists with 0 too. A raw series line ends its labels with
			// stream="raw"} (the HELP text names stream="raw" in words).
			series: []string{`plumbline_events_published_total{sink="log",stream="typed"} 0`,
				`plumbline_events_dropped_total{sink="log",stream="typed"} 0`},
			none: []string{`plumbline_events_published_total{sink="kafka"`, `stream="raw"}`}},
		{sinks: "[http]", extra: "  http:\n    url: " + recv.URL + "/events\n", leader: "1",
			series: []string{`plumbline_events_published_total{sink="http",stream="typed"} 0`}},
		{sinks: "[kafka]", extra: "  rawStream: true\n  kafka:\n    producerGlobalConfig:\n      metadata.broker.list: 127.0.0.1:1\n", leader: "1",
			series: []string{`plumbline_events_published_total{sink="kafka",stream="typed"} 0`,
				`plumbline_events_published_total{sink="kafka",stream="raw"} 0`,
				`plumbline_events_dropped_total{sink="kafka",stream="raw"} 0`,
				`plumbline_events_dropped_total{sink="kafka",stream="typed"} 0`}},
	} {
		t.Run("sinks "+c.sinks, func(t *testing.T) {
			f := newFixture(t, m5API+"events:\n  sinks: "+c.sinks+"\n"+c.extra)
			f.env["PLUMBLINE_EVENTS_HTTP_HMAC_SECRET_FILE"] = writeFile(t, f.dir, "events-hmac", eventsHMAC)
			r := start(t, config.RoleAPI, roles.Deps{Config: f.load(t, config.RoleAPI), OpenPool: openAs(u, dbtest.RoleAPI, t),
				HTTPClient: recv.Client(), Replica: "api-" + strings.Trim(c.sinks, "[]")}, "api", "metrics", "job-api")
			waitBody(t, r.url("api", "/readyz"), 200, "ready")
			leader := fmt.Sprintf(`plumbline_leader{lease="events"} %s`, c.leader)
			m := waitBody(t, r.url("metrics", "/metrics"), 200, leader)
			if c.leader == "0" {
				// C-12: the cleanup-only publisher took the lease once and
				// released it; the series stays 0 after the cleanup.
				time.Sleep(2 * time.Second)
				m = waitBody(t, r.url("metrics", "/metrics"), 200, leader)
			}
			for _, want := range append([]string{`plumbline_remediate_scans_total{result="success"} 0`,
				`plumbline_remediate_scans_total{result="first-scan"} 0`,
				`plumbline_graphql_requests_total{endpoint="system",result="ok"} 0`}, c.series...) {
				if !strings.Contains(m, want) {
					t.Errorf("metrics have no %s; series of the metric:\n%s", want, seriesOf(m, want))
				}
			}
			for _, bad := range c.none {
				if strings.Contains(m, bad) {
					t.Errorf("metrics have %s", bad)
				}
			}
			if c.sinks != "[log]" {
				return
			}
			// The package GraphQL route through BuildAPI (Spec 7.7).
			req, err := http.NewRequest(http.MethodPost, r.url("api", "/system/v1beta1/packages/graphql"),
				strings.NewReader(`{"query":"{ searchPackages(first: 1) { nodes { packageName } } }"}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+strings.Repeat("a", 40))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/graphql-response+json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Errorf("POST /system/v1beta1/packages/graphql: %d", resp.StatusCode)
			}
			// The api task runner has the handlers of M5 (Spec 4.10.2).
			admin := dbtest.Conn(t, u)
			for _, q := range []string{
				`INSERT INTO plumbline.task (executor, type, action, reason, priority, payload) VALUES ('api', 'internal', 'package-fanout', 'test', 40, '{"repoIds":[],"requestedBy":"t"}')`,
				`INSERT INTO plumbline.task (executor, type, action, reason, priority) VALUES ('api', 'internal', 'remediate-scan', 'test', 50)`,
				`NOTIFY plumbline_tasks, 'api'`,
			} {
				if _, err := admin.Exec(context.Background(), q); err != nil {
					t.Fatal(err)
				}
			}
			for _, a := range []string{"package-fanout", "remediate-scan"} {
				waitBody(t, r.url("metrics", "/metrics"), 200, fmt.Sprintf(`plumbline_tasks_total{action=%q,result="success",type="internal"} 1`, a))
			}
		})
	}
}

// TestAPIBadKafkaKeyStopsStart is Spec 7.9 "Kafka sink" at the role level:
// a Kafka value that the configuration check passes but that does not load
// at the start (an ssl.ca.location file without a PEM certificate) stops the start
// of plumbline-api with an error that names the key.
func TestAPIBadKafkaKeyStopsStart(t *testing.T) {
	u := dbtest.New(t)
	ca := writeFile(t, t.TempDir(), "not-a-ca.pem", "not a certificate")
	f := newFixture(t, "api:\n  enabled: true\nevents:\n  sinks: [kafka]\n  kafka:\n    producerGlobalConfig:\n"+
		"      metadata.broker.list: 127.0.0.1:1\n      security.protocol: ssl\n      ssl.ca.location: "+ca+"\n")
	d := roles.Deps{Config: f.load(t, config.RoleAPI), OpenPool: openAs(u, dbtest.RoleAPI, t), Version: "1.0.0-test",
		Addr: func(string, int) string { return "127.0.0.1:0" }}
	d.Log = discardLog()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := roles.Run(ctx, config.RoleAPI, d)
	if err == nil || !strings.Contains(err.Error(), "ssl.ca.location") {
		t.Fatalf("start with an ssl.ca.location without a certificate: %v, want an error that names the key", err)
	}
}

// writeFile writes content to the file name in dir and returns its path.
func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func discardLog() *slog.Logger { return slog.New(slog.DiscardHandler) }
