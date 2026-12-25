package apirole

import (
	"log/slog"
	"slices"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/platform/github"
	"github.com/coderpunch/plumbline/internal/roles/rolebase"
)

// TestIngestDatasourceLabels: Spec 10.4.1 ("A datasource label has only the
// datasource names of the pinned CLI") and Spec 10.4.4
// (plumbline_job_datasource_cache_total{datasource}). The api role gives the
// ingest the datasource names of the pinned CLI, so a known datasource such
// as npm keeps its label; a name that the CLI does not have is not in the
// list and the ingest counts it as other (internal/ingest TestLabelAllowlist).
func TestIngestDatasourceLabels(t *testing.T) {
	am, err := metrics.NewAPI(prometheus.NewRegistry(), metrics.APISets{})
	if err != nil {
		t.Fatal(err)
	}
	d := &rolebase.Deps{Config: config.Defaults(), Log: slog.New(slog.DiscardHandler), Replica: "plumbline-api-0"}
	links, err := github.NewLinkBuilder(github.DefaultEndpoint)
	if err != nil {
		t.Fatal(err)
	}
	outbox := events.NewOutbox(config.Events{Sinks: []string{events.SinkLog}, Typed: true})
	o, err := ingestOptions(d, nil, nil, links, am, outbox)
	if err != nil {
		t.Fatal(err)
	}
	for _, known := range []string{"npm", "docker", "github-tags", "maven"} {
		if !slices.Contains(o.Datasources, known) {
			t.Errorf("ingest datasources %v have no %s: its label would be other", o.Datasources, known)
		}
	}
	for _, unknown := range []string{"other", "ds0", "made-up.attacker.example", ""} {
		if slices.Contains(o.Datasources, unknown) {
			t.Errorf("ingest datasources have %q, which the pinned CLI does not have", unknown)
		}
	}
	if o.Metrics != am || o.Log == nil {
		t.Error("ingest options lost the metrics or the log")
	}
	// Spec 7.6 ingest steps 5 to 7 (M3): the report writer with the
	// configuration and the pull request links of the platform.
	if o.Reporter == nil || o.Config != d.Config || o.Links == nil {
		t.Errorf("ingest options without the M3 report writer: reporter %v config %v links %v", o.Reporter, o.Config, o.Links)
	}
	// Spec 7.6 steps 8 and 9 (M5, Spec 7.7 "Index writes", Spec 7.9): the
	// index writer and the event writer of the role, set before the report
	// writer is made.
	if o.Packages == nil || o.Events != outbox {
		t.Errorf("ingest options without the M5 writers: packages %v events %v", o.Packages, o.Events)
	}
}
