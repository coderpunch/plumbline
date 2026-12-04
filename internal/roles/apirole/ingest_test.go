package apirole

import (
	"log/slog"
	"slices"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/metrics"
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
	o, err := ingestOptions(d, nil, nil, am)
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
}
