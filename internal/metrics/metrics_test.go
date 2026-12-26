package metrics

import (
	"bufio"
	"math"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/model"
)

const specFile = "../../docs/specification/10-operations.md"

// specRow is one row of a metric table of Spec 10.4.2 to Spec 10.4.6.
type specRow struct {
	section string
	name    string
	typ     string // counter, gauge, histogram, summary
	labels  []string
	meaning string
}

var (
	sectionRe = regexp.MustCompile(`^### (10\.4\.\d)`)
	linkRe    = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	sizeRe    = regexp.MustCompile(`^(\d+)(Mi|Gi)$`)
	quantRe   = regexp.MustCompile(`Quantiles ([0-9., ]+[0-9])`)
)

// cleanHelp is the help text of a "Meaning" cell: the text without the
// Markdown marks (links become their text, backticks go away).
func cleanHelp(s string) string {
	return strings.ReplaceAll(linkRe.ReplaceAllString(s, "$1"), "`", "")
}

// parseSpec reads the metric tables and the bucket table of Spec 10.4.
func parseSpec(t *testing.T) (rows []specRow, buckets map[string][]float64) {
	t.Helper()
	f, err := os.Open(specFile)
	if err != nil {
		t.Fatalf("open the specification: %v", err)
	}
	defer f.Close()
	buckets = map[string][]float64{}
	section := ""
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if m := sectionRe.FindStringSubmatch(line); m != nil {
			section = m[1]
			continue
		}
		if strings.HasPrefix(line, "## 10.5") {
			break
		}
		if section == "" || !strings.HasPrefix(line, "| `plumbline_") {
			continue
		}
		cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), " | ")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		if section == "10.4.7" { // the bucket table
			vals := parseBuckets(t, cells[1])
			for _, n := range regexp.MustCompile("`([a-z_]+)`").FindAllStringSubmatch(cells[0], -1) {
				buckets[n[1]] = vals
			}
			continue
		}
		if len(cells) < 4 {
			t.Fatalf("short row in %s: %q", section, line)
		}
		r := specRow{section: section, name: strings.Trim(cells[0], "`"), typ: strings.Fields(cells[1])[0], meaning: cells[3]}
		if cells[2] != "—" {
			for _, l := range strings.Split(cells[2], ",") {
				r.labels = append(r.labels, strings.Trim(strings.TrimSpace(l), "`"))
			}
		}
		rows = append(rows, r)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return rows, buckets
}

func parseBuckets(t *testing.T, cell string) []float64 {
	t.Helper()
	var out []float64
	for _, v := range strings.Split(cell, ",") {
		v = strings.TrimSpace(v)
		if m := sizeRe.FindStringSubmatch(v); m != nil {
			n, _ := strconv.ParseFloat(m[1], 64)
			unit := float64(1 << 20)
			if m[2] == "Gi" {
				unit = 1 << 30
			}
			out = append(out, n*unit)
			continue
		}
		n, err := strconv.ParseFloat(v, 64)
		if err != nil {
			t.Fatalf("bucket %q: %v", v, err)
		}
		out = append(out, n)
	}
	return out
}

// notExported reports whether the row says that version 1 does not export
// the metric (plumbline_job_peak_memory_bytes, Spec 10.4.4).
func (r specRow) notExported() bool { return strings.HasPrefix(r.meaning, "Not exported in version 1") }

// roleSections maps each role to the tables of its metrics (Spec 10.4).
var roleSections = map[string][]string{
	"webhook":    {"10.4.2", "10.4.3"},
	"api":        {"10.4.2", "10.4.4"},
	"controller": {"10.4.2", "10.4.5"},
	"depot-http": {"10.4.2", "10.4.6"},
}

// buildRole makes the metrics of a role on a new registry, as a leader for
// the controller, and creates one series of each vector, so that each
// metric of the role shows in Gather.
func buildRole(t *testing.T, role string) *prometheus.Registry {
	t.Helper()
	reg := prometheus.NewPedanticRegistry()
	c, err := NewCommon(reg, Info{Role: role, Version: "1.0.0", Revision: "abc", ConfigSHA256: "00"})
	if err != nil {
		t.Fatal(err)
	}
	touch(t, c)
	var m any
	switch role {
	case "webhook":
		m, err = NewWebhook(reg, []string{"github"}, []string{"push"})
	case "api":
		m, err = NewAPI(reg, APISets{Sinks: []string{"webhook"}})
	case "controller":
		var ctl *Controller
		ctl, err = NewController(reg)
		if err == nil {
			ctl.TakeLease(1, LeaderSets{Pools: []string{"default"}})
			// The three INFO counters have series only after a read (M2 Q-7).
			ctl.SetDepotKVInfo(DepotKVInfo{})
		}
		m = ctl
	case "depot-http":
		m, err = NewDepotHTTP(reg)
	}
	if err != nil {
		t.Fatal(err)
	}
	touch(t, m)
	return reg
}

// touch creates one series of each vector field of the struct m: it calls
// GetMetricWithLabelValues with the first label count that the vector takes.
func touch(t *testing.T, m any) {
	t.Helper()
	v := reflect.ValueOf(m).Elem()
	for i := range v.NumField() {
		if !v.Type().Field(i).IsExported() {
			continue
		}
		meth := v.Field(i).MethodByName("GetMetricWithLabelValues")
		if !meth.IsValid() {
			continue
		}
		ok := false
		for n := 0; n <= 6 && !ok; n++ {
			args := make([]reflect.Value, n)
			for j := range args {
				args[j] = reflect.ValueOf("x")
			}
			ok = meth.Call(args)[1].IsNil()
		}
		if !ok {
			t.Fatalf("field %s: no label count fits", v.Type().Field(i).Name)
		}
	}
}

func gather(t *testing.T, g prometheus.Gatherer) map[string]*dto.MetricFamily {
	t.Helper()
	mfs, err := g.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	out := map[string]*dto.MetricFamily{}
	for _, mf := range mfs {
		out[mf.GetName()] = mf
	}
	return out
}

var dtoType = map[string]dto.MetricType{
	"counter": dto.MetricType_COUNTER, "gauge": dto.MetricType_GAUGE,
	"histogram": dto.MetricType_HISTOGRAM, "summary": dto.MetricType_SUMMARY,
}

// TestCatalogueMatchesSpec: each row of the tables of Spec 10.4.2 to Spec
// 10.4.6 exists in the registry of its role with its type, labels, help
// text and buckets (Spec 10.4.7), and a role exports no other plumbline_
// metric (UT-21). It parses the specification file, so it fails when the
// code and the specification differ.
func TestCatalogueMatchesSpec(t *testing.T) {
	rows, buckets := parseSpec(t)
	names := map[string]bool{}
	for _, r := range rows {
		names[r.name] = true
	}
	// Spec 10.4: 107 metric names; plumbline_events_dropped_total,
	// plumbline_tasks_total, plumbline_task_duration_seconds and the two
	// retention metrics (D-14) are in two tables (Spec 10.4.4 and Spec 10.4.5).
	if len(names) != 107 || len(rows) != 112 {
		t.Fatalf("parsed %d names in %d rows, want 107 in 112", len(names), len(rows))
	}
	for role, sections := range roleSections {
		t.Run(role, func(t *testing.T) {
			mfs := gather(t, buildRole(t, role))
			want := map[string]bool{}
			for _, r := range rows {
				if !slices.Contains(sections, r.section) {
					continue
				}
				if role == "depot-http" && slices.Contains(noDatabaseSeries, r.name) {
					if _, ok := mfs[r.name]; ok {
						t.Errorf("%s: exported by depot-http, which has no database (M2 Q-33)", r.name)
					}
					continue
				}
				mf, ok := mfs[r.name]
				if r.notExported() {
					if ok {
						t.Errorf("%s: exported, but Spec %s says version 1 does not export it", r.name, r.section)
					}
					continue
				}
				want[r.name] = true
				if !ok {
					t.Errorf("%s (Spec %s): missing", r.name, r.section)
					continue
				}
				checkFamily(t, r, mf, buckets)
			}
			hasGo, hasProcess := false, false
			for name := range mfs {
				switch {
				case strings.HasPrefix(name, "go_"):
					hasGo = true
				case strings.HasPrefix(name, "process_"):
					hasProcess = true
				case !want[name]:
					t.Errorf("%s: not in the catalogue of the role", name)
				}
			}
			if !hasGo || !hasProcess {
				t.Errorf("go_* = %v, process_* = %v, want both (Spec 10.4.1, EE-199)", hasGo, hasProcess)
			}
		})
	}
}

// noDatabaseSeries are the metrics of Spec 10.4.2 that depot-http does not
// export, because it has no database connection (design choice: M2 Q-33).
var noDatabaseSeries = []string{"plumbline_db_pool_connections", "plumbline_db_errors_total",
	"plumbline_schema_version", "plumbline_jobs_enqueued_total"}

// TestDefsInSpecOrder: the defs of each table have the rows of the table in
// the same order, with the labels in the order of the catalogue, which is
// the order of the label values for WithLabelValues (UT-21).
func TestDefsInSpecOrder(t *testing.T) {
	rows, _ := parseSpec(t)
	tables := map[string][]def{
		"10.4.2": commonDefs, "10.4.3": webhookDefs, "10.4.4": apiDefs,
		"10.4.5": controllerDefs, "10.4.6": depotHTTPDefs,
	}
	for section, defs := range tables {
		var want []string
		for _, r := range rows {
			if r.section == section && !r.notExported() {
				want = append(want, r.name+" "+strings.Join(r.labels, ","))
			}
		}
		var got []string
		for _, d := range defs {
			got = append(got, d.name+" "+strings.Join(d.labels, ","))
		}
		if !slices.Equal(got, want) {
			t.Errorf("Spec %s:\n got %q\nwant %q", section, got, want)
		}
	}
}

func checkFamily(t *testing.T, r specRow, mf *dto.MetricFamily, buckets map[string][]float64) {
	t.Helper()
	if got, want := mf.GetType(), dtoType[r.typ]; got != want {
		t.Errorf("%s: type %v, want %v", r.name, got, want)
	}
	if got, want := mf.GetHelp(), cleanHelp(r.meaning); got != want {
		t.Errorf("%s: help\n got %q\nwant %q", r.name, got, want)
	}
	m := mf.GetMetric()[0]
	var got []string
	for _, lp := range m.GetLabel() {
		got = append(got, lp.GetName())
	}
	want := slices.Clone(r.labels)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s: labels %v, want %v", r.name, got, want)
	}
	switch r.typ {
	case "histogram":
		want, ok := buckets[r.name]
		if !ok {
			want = prometheus.DefBuckets // "All other duration histograms" (Spec 10.4.7)
		}
		var got []float64
		for _, b := range m.GetHistogram().GetBucket() {
			if !math.IsInf(b.GetUpperBound(), 1) {
				got = append(got, b.GetUpperBound())
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: buckets %v, want %v", r.name, got, want)
		}
	case "summary":
		q := quantRe.FindStringSubmatch(r.meaning)
		if q == nil {
			t.Fatalf("%s: no quantiles in the meaning", r.name)
		}
		var want, got []float64
		for _, s := range strings.Split(q[1], ",") {
			v, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
			want = append(want, v)
		}
		for _, qq := range m.GetSummary().GetQuantile() {
			got = append(got, qq.GetQuantile())
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: quantiles %v, want %v", r.name, got, want)
		}
	}
}

// series returns the series of a family whose labels contain sel.
func series(mfs map[string]*dto.MetricFamily, name string, sel map[string]string) []*dto.Metric {
	var out []*dto.Metric
	for _, m := range mfs[name].GetMetric() {
		match := true
		for k, v := range sel {
			found := false
			for _, lp := range m.GetLabel() {
				if lp.GetName() == k && lp.GetValue() == v {
					found = true
				}
			}
			match = match && found
		}
		if match {
			out = append(out, m)
		}
	}
	return out
}

func metricValue(m *dto.Metric) float64 {
	switch {
	case m.GetCounter() != nil:
		return m.GetCounter().GetValue()
	case m.GetGauge() != nil:
		return m.GetGauge().GetValue()
	}
	return math.NaN()
}

// zeroCase is one counter series that must exist with a value.
type zeroCase struct {
	name  string
	sel   map[string]string
	count int     // number of matching series
	value float64 // value of each of them
}

func checkZero(t *testing.T, mfs map[string]*dto.MetricFamily, cases []zeroCase) {
	t.Helper()
	for _, c := range cases {
		got := series(mfs, c.name, c.sel)
		if len(got) != c.count {
			t.Errorf("%s%v: %d series, want %d", c.name, c.sel, len(got), c.count)
			continue
		}
		for _, m := range got {
			if v := metricValue(m); v != c.value {
				t.Errorf("%s%v: value %v, want %v", c.name, c.sel, v, c.value)
			}
		}
	}
}

// TestZeroInitFromRoleStart: each counter with a fixed label set exists with
// 0 from the start of the role (Spec 10.4.1). The cases include the counters
// of the first-event alerts PlumblineJobApiAuthFailures, PlumblineEventsDropped
// (raw stream) and PlumblineSuspectPush (Spec 10.5.2).
func TestZeroInitFromRoleStart(t *testing.T) {
	nReasons := len(model.Reasons)
	tests := []struct {
		role  string
		cases []zeroCase
	}{
		{"webhook", []zeroCase{
			{"plumbline_db_errors_total", map[string]string{"role": "webhook"}, 3, 0},
			{"plumbline_jobs_enqueued_total", nil, nReasons * 3, 0},
			{"plumbline_webhook_deliveries_total", map[string]string{"platform": "github"}, 2 * 6, 0},
			{"plumbline_webhook_deliveries_total", map[string]string{"event": "push", "result": "bad-signature"}, 1, 0},
		}},
		{"api", []zeroCase{
			{"plumbline_auth_requests_total", map[string]string{"scheme": "job-token"}, 3, 0},
			{"plumbline_auth_requests_total", nil, 5 * 3, 0},
			{"plumbline_suspect_push_total", nil, 1, 0},
			// M5 Q-54: only the valid (stream, sink) pairs: typed x the
			// typed sinks, raw x kafka with the raw stream on (Spec
			// 10.4.7). Spec 10.5.2: the api counts typed poison drops, so
			// typed x each configured sink exists with 0 too.
			{"plumbline_events_dropped_total", map[string]string{"stream": "raw", "sink": "kafka"}, 1, 0},
			{"plumbline_events_dropped_total", map[string]string{"stream": "typed", "sink": "kafka"}, 1, 0},
			{"plumbline_events_dropped_total", map[string]string{"stream": "typed", "sink": "webhook"}, 1, 0},
			{"plumbline_events_dropped_total", map[string]string{"stream": "raw", "sink": "webhook"}, 0, 0},
			{"plumbline_events_dropped_total", nil, 3, 0},
			{"plumbline_events_published_total", map[string]string{"stream": "typed"}, 2, 0},
			{"plumbline_events_published_total", map[string]string{"stream": "raw", "sink": "kafka"}, 1, 0},
			{"plumbline_events_published_total", map[string]string{"stream": "raw", "sink": "webhook"}, 0, 0},
			// D-12: type x action of the executor api x result.
			{"plumbline_tasks_total", map[string]string{"result": "retried"}, 2 * 6, 0},
			{"plumbline_tasks_total", map[string]string{"type": "internal", "action": "ingest", "result": "failed"}, 1, 0},
			{"plumbline_tasks_total", map[string]string{"action": "app-sync"}, 0, 0},
			{"plumbline_tasks_total", nil, 2 * 6 * 4, 0},
			{"plumbline_ingest_total", nil, 4 * 7, 0},
			{"plumbline_ingest_bytes_total", nil, 4, 0},
			{"plumbline_repo_cache_requests_total", nil, 2, 0},
			{"plumbline_job_disk_warnings_total", nil, 3, 0},
			{"plumbline_rbac_cache_requests_total", nil, 4, 0},
			{"plumbline_graphql_requests_total", nil, 12, 0},
			// M5 Q-79: success, first-scan and failed in each api replica.
			{"plumbline_remediate_scans_total", map[string]string{"result": "success"}, 1, 0},
			{"plumbline_remediate_scans_total", map[string]string{"result": "first-scan"}, 1, 0},
			{"plumbline_remediate_scans_total", nil, 3, 0},
			// D-14 (Spec 10.4.4): the targets of the cleanups of plumbline-api.
			{"plumbline_retention_deleted_total", nil, 4, 0},
			{"plumbline_retention_deleted_total", map[string]string{"target": "log"}, 1, 0},
			{"plumbline_retention_deleted_total", map[string]string{"target": "job_history"}, 0, 0},
		}},
		{"depot-http", []zeroCase{
			{"plumbline_depot_http_purges_total", nil, 2, 0},
			{"plumbline_depot_http_evictions_total", nil, 1, 0},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.role, func(t *testing.T) {
			reg := prometheus.NewPedanticRegistry()
			if _, err := NewCommon(reg, Info{Role: tc.role}); err != nil {
				t.Fatal(err)
			}
			var err error
			switch tc.role {
			case "webhook":
				_, err = NewWebhook(reg, []string{"github"}, []string{"push", "installation"})
			case "api":
				_, err = NewAPI(reg, APISets{Sinks: []string{"kafka", "webhook"}, RawStream: true,
					RetentionTargets: []string{"ui_session", "api_key", "webhook_inbox", "log"}})
			case "depot-http":
				_, err = NewDepotHTTP(reg)
			}
			if err != nil {
				t.Fatal(err)
			}
			checkZero(t, gather(t, reg), tc.cases)
		})
	}
}

// TestControllerLease: a standby exports only the metrics of all roles,
// plumbline_leader and plumbline_token_operations_total (Spec 10.4.5, D-13).
// Each lease take makes the leader series of the counters with fixed label
// sets with 0 (Spec 10.4.1), including the counters of the first-event
// alerts PlumblineJobInfraFailuresRepeated, PlumblineJobPodCreateDenied and
// PlumblineEventsDropped (typed stream) of Spec 10.5.2.
func TestControllerLease(t *testing.T) {
	reg := prometheus.NewPedanticRegistry()
	c, err := NewCommon(reg, Info{Role: "controller"})
	if err != nil {
		t.Fatal(err)
	}
	ctl, err := NewController(reg)
	if err != nil {
		t.Fatal(err)
	}
	c.SetLeader(leaseController, false)
	leaderOnly := func(mfs map[string]*dto.MetricFamily) []string {
		var out []string
		for _, d := range controllerDefs {
			if _, ok := mfs[d.name]; ok && d.name != "plumbline_token_operations_total" {
				out = append(out, d.name)
			}
		}
		return out
	}
	mfs := gather(t, reg)
	if got := leaderOnly(mfs); len(got) != 0 {
		t.Fatalf("standby exports %v", got)
	}
	if _, ok := mfs["plumbline_leader"]; !ok {
		t.Fatal("standby does not export plumbline_leader")
	}
	// D-13 (Spec 10.4.5): the token operations of the process are no leader
	// series; their series exist with 0 from the start of the role, so the
	// first event fires PlumblineTokenRevokeFailed (Spec 10.5.2).
	checkZero(t, mfs, []zeroCase{
		{"plumbline_token_operations_total", map[string]string{"op": "revoke", "result": "error"}, 1, 0},
		{"plumbline_token_operations_total", nil, 6, 0},
	})

	sets := LeaderSets{
		Pools:            []string{"default", "untrusted"},
		Schedulers:       strs(model.SchedulerNames),
		Sinks:            []string{"kafka"},
		RawStream:        true,
		RetentionTargets: []string{"job_history", "log"},
	}
	ctl.TakeLease(7, sets)
	c.SetLeader(leaseController, true)
	ctl.JobsActive.WithLabelValues("default", "running").Set(3)
	mfs = gather(t, reg)
	nPools := len(sets.Pools)
	checkZero(t, mfs, []zeroCase{
		{"plumbline_leader", map[string]string{"lease": "controller"}, 1, 1},
		{"plumbline_leader_epoch", map[string]string{"lease": "controller"}, 1, 7},
		{"plumbline_leader_changes_total", map[string]string{"lease": "controller"}, 1, 1},
		{"plumbline_repo_infra_failure_repeats_total", nil, nPools, 0},
		{"plumbline_dispatch_total", map[string]string{"result": "create-failed"}, nPools, 0},
		{"plumbline_dispatch_total", nil, nPools * 4, 0},
		{"plumbline_token_operations_total", map[string]string{"op": "revoke", "result": "error"}, 1, 0},
		{"plumbline_token_operations_total", nil, 6, 0},
		{"plumbline_events_dropped_total", map[string]string{"stream": "typed", "sink": "kafka"}, 1, 0},
		// M5 Q-40, C-16: the raw chunks with raw_pending that the cleanup
		// deletes count for raw x kafka while the raw stream is on.
		{"plumbline_events_dropped_total", map[string]string{"stream": "raw", "sink": "kafka"}, 1, 0},
		{"plumbline_jobs_total", nil, nPools * len(model.Reasons) * len(model.Outcomes), 0},
		{"plumbline_job_flags_total", nil, 4, 0},
		{"plumbline_job_retries_total", nil, nPools * 2, 0},
		{"plumbline_scheduler_fires_total", nil, len(model.SchedulerNames) * 4, 0},
		{"plumbline_log_capture_errors_total", nil, 2, 0},
		{"plumbline_depot_kv_acl_operations_total", nil, 6, 0},
		{"plumbline_retention_deleted_total", nil, 2, 0},
		// M2 Q-7: the INFO counters have no series before the first read.
		{"plumbline_depot_kv_evicted_keys_total", nil, 0, 0},
		{"plumbline_depot_kv_evicted_clients_total", nil, 0, 0},
		{"plumbline_depot_kv_rejected_connections_total", nil, 0, 0},
		{"plumbline_depot_kv_restarts_total", nil, 1, 0},
		{"plumbline_jobs_active", nil, 1, 3},
		// D-2 and D-3 (Spec 10.4.5): the task results of the controller and
		// the counter of the alert PlumblineWrapperInputRefused (Spec 10.5.2).
		// D-12: type x action of the executor controller x result.
		{"plumbline_tasks_total", map[string]string{"result": "retried"}, 2 * 6, 0},
		{"plumbline_tasks_total", map[string]string{"type": "internal", "action": "retention", "result": "failed"}, 1, 0},
		{"plumbline_tasks_total", map[string]string{"action": "ingest"}, 0, 0},
		{"plumbline_tasks_total", nil, 2 * 6 * 4, 0},
		{"plumbline_job_wrapper_input_refused_total", nil, nPools, 0},
		{"plumbline_job_wrapper_input_refused_total", map[string]string{"pool": "untrusted"}, 1, 0},
	})

	// A counter keeps its value over a lease loss and a new take; the gauges
	// of the leader view are cleared (Design choice in NewController).
	ctl.TokenOperations.WithLabelValues("revoke", "error").Inc()
	ctl.LoseLease()
	c.SetLeader(leaseController, false)
	mfs = gather(t, reg)
	if got := leaderOnly(mfs); len(got) != 0 {
		t.Fatalf("after the lease loss the replica exports %v", got)
	}
	// D-13 (Spec 10.4.5): a revoke that goes on after the lease loss still
	// counts, and the replica exports it without the lease.
	ctl.TokenOperations.WithLabelValues("revoke", "ok").Inc()
	checkZero(t, gather(t, reg), []zeroCase{
		{"plumbline_token_operations_total", map[string]string{"op": "revoke", "result": "error"}, 1, 1},
		{"plumbline_token_operations_total", map[string]string{"op": "revoke", "result": "ok"}, 1, 1},
	})
	ctl.TakeLease(9, sets)
	checkZero(t, gather(t, reg), []zeroCase{
		{"plumbline_leader_epoch", nil, 1, 9},
		{"plumbline_leader_changes_total", nil, 1, 2},
		{"plumbline_token_operations_total", map[string]string{"op": "revoke", "result": "error"}, 1, 1},
		{"plumbline_jobs_active", nil, 0, 0},
	})
}

// TestZeroInit: the product of the value sets, an empty set, and an
// existing value that stays (Spec 10.4.1).
func TestZeroInit(t *testing.T) {
	tests := []struct {
		name string
		sets [][]string
		want int
	}{
		{"product", [][]string{{"a", "b"}, {"x", "y", "z"}}, 6},
		{"one set", [][]string{{"a"}, {"x"}}, 1},
		{"empty set", [][]string{{"a", "b"}, nil}, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			reg := prometheus.NewPedanticRegistry()
			v := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "c_total", Help: "h"}, []string{"l1", "l2"})
			reg.MustRegister(v)
			ZeroInit(v, tc.sets...)
			if got := len(series(gather(t, reg), "c_total", nil)); got != tc.want {
				t.Errorf("%d series, want %d", got, tc.want)
			}
		})
	}
	reg := prometheus.NewPedanticRegistry()
	v := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "c_total", Help: "h"}, []string{"l"})
	reg.MustRegister(v)
	v.WithLabelValues("a").Add(5)
	ZeroInit(v, []string{"a", "b"})
	checkZero(t, gather(t, reg), []zeroCase{
		{"c_total", map[string]string{"l": "a"}, 1, 5},
		{"c_total", map[string]string{"l": "b"}, 1, 0},
	})
}

// TestCommonInfo: plumbline_build_info and plumbline_config_info are 1 with
// the labels of the role (Spec 10.4.2), and an unknown role is refused
// (Spec 10.4.7).
func TestCommonInfo(t *testing.T) {
	reg := prometheus.NewPedanticRegistry()
	if _, err := NewCommon(reg, Info{Role: "api", Version: "1.2.3", Revision: "deadbeef", ConfigSHA256: "abc"}); err != nil {
		t.Fatal(err)
	}
	mfs := gather(t, reg)
	checkZero(t, mfs, []zeroCase{
		{"plumbline_build_info", map[string]string{"role": "api", "version": "1.2.3", "revision": "deadbeef"}, 1, 1},
		{"plumbline_config_info", map[string]string{"role": "api", "config_sha256": "abc"}, 1, 1},
	})
	if _, err := NewCommon(prometheus.NewRegistry(), Info{Role: "worker"}); err == nil {
		t.Error("unknown role accepted")
	}
	if _, err := NewCommon(reg, Info{Role: "api"}); err == nil {
		t.Error("second registration on the same registry accepted")
	}
}

// TestSetConfigCheckState: one series for each pool and state; the series
// of the current state is 1 (Spec 10.4.5).
func TestSetConfigCheckState(t *testing.T) {
	reg := prometheus.NewPedanticRegistry()
	ctl, err := NewController(reg)
	if err != nil {
		t.Fatal(err)
	}
	ctl.TakeLease(1, LeaderSets{})
	ctl.SetConfigCheckState("default", "running")
	ctl.SetConfigCheckState("default", "failed")
	mfs := gather(t, reg)
	if got := len(series(mfs, "plumbline_config_check_state", map[string]string{"pool": "default"})); got != 5 {
		t.Fatalf("%d series, want 5", got)
	}
	for _, s := range configCheckStates {
		want := 0.0
		if s == "failed" {
			want = 1
		}
		checkZero(t, mfs, []zeroCase{{"plumbline_config_check_state", map[string]string{"pool": "default", "state": s}, 1, want}})
	}
}

// TestDepotKVGaugesUnset: Spec 10.4.5 plumbline_depot_kv_up ("1 if the last
// INFO read worked") and Spec 10.5.1 PlumblineDepotKvDown
// (max(plumbline_depot_kv_up) < 1): the leader exports no depot-kv gauge
// series before the first INFO read, so the alert does not fire without
// depot-kv (M1, Spec 13.4.3); after a Set the series exists.
func TestDepotKVGaugesUnset(t *testing.T) {
	reg := prometheus.NewPedanticRegistry()
	ctl, err := NewController(reg)
	if err != nil {
		t.Fatal(err)
	}
	ctl.TakeLease(1, LeaderSets{})
	gauges := []string{"plumbline_depot_kv_up", "plumbline_depot_kv_used_memory_bytes",
		"plumbline_depot_kv_maxmemory_bytes", "plumbline_depot_kv_acl_users"}
	mfs := gather(t, reg)
	for _, name := range gauges {
		if _, ok := mfs[name]; ok {
			t.Errorf("%s has a series before the first INFO read", name)
		}
	}
	ctl.DepotKVUp.WithLabelValues().Set(1)
	checkZero(t, gather(t, reg), []zeroCase{{"plumbline_depot_kv_up", nil, 1, 1}})
}

// TestDepotKVInfo: Spec 10.4.5 and M2 Q-7: an INFO read sets
// plumbline_depot_kv_up to 1, the memory gauges and the three counters to
// the raw Valkey values; a failed read sets up to 0 and keeps the other
// series; ResetDepotKV (term end, also at LoseLease) removes every depot-kv
// series except the restart and ACL operation counters. A Valkey restart
// (lower values) is a counter reset for Prometheus.
func TestDepotKVInfo(t *testing.T) {
	reg := prometheus.NewPedanticRegistry()
	ctl, err := NewController(reg)
	if err != nil {
		t.Fatal(err)
	}
	ctl.TakeLease(1, LeaderSets{})
	ctl.SetDepotKVInfo(DepotKVInfo{UsedMemory: 100, MaxMemory: 1000, EvictedKeys: 7,
		EvictedClients: 4, RejectedConnections: 11, KeyspaceHits: 40, KeyspaceMisses: 9})
	checkZero(t, gather(t, reg), []zeroCase{
		{"plumbline_depot_kv_up", nil, 1, 1},
		{"plumbline_depot_kv_used_memory_bytes", nil, 1, 100},
		{"plumbline_depot_kv_maxmemory_bytes", nil, 1, 1000},
		{"plumbline_depot_kv_evicted_keys_total", nil, 1, 7},
		{"plumbline_depot_kv_evicted_clients_total", nil, 1, 4},
		{"plumbline_depot_kv_rejected_connections_total", nil, 1, 11},
		{"plumbline_depot_kv_keyspace_hits_total", nil, 1, 40},
		{"plumbline_depot_kv_keyspace_misses_total", nil, 1, 9},
	})
	mfs := gather(t, reg)
	for _, name := range []string{"plumbline_depot_kv_evicted_clients_total", "plumbline_depot_kv_rejected_connections_total",
		"plumbline_depot_kv_keyspace_hits_total"} {
		if got := mfs[name].GetType(); got != dto.MetricType_COUNTER {
			t.Errorf("%s has the type %v, want counter", name, got)
		}
	}
	ctl.SetDepotKVDown()
	checkZero(t, gather(t, reg), []zeroCase{
		{"plumbline_depot_kv_up", nil, 1, 0},
		{"plumbline_depot_kv_used_memory_bytes", nil, 1, 100},
		{"plumbline_depot_kv_evicted_keys_total", nil, 1, 7},
	})
	ctl.SetDepotKVInfo(DepotKVInfo{KeyspaceHits: 2})
	checkZero(t, gather(t, reg), []zeroCase{{"plumbline_depot_kv_keyspace_hits_total", nil, 1, 2}})
	ctl.DepotKVACLUsers.WithLabelValues().Set(3)
	ctl.ResetDepotKV()
	checkZero(t, gather(t, reg), []zeroCase{
		{"plumbline_depot_kv_up", nil, 0, 0},
		{"plumbline_depot_kv_used_memory_bytes", nil, 0, 0},
		{"plumbline_depot_kv_maxmemory_bytes", nil, 0, 0},
		{"plumbline_depot_kv_acl_users", nil, 0, 0},
		{"plumbline_depot_kv_evicted_keys_total", nil, 0, 0},
		{"plumbline_depot_kv_evicted_clients_total", nil, 0, 0},
		{"plumbline_depot_kv_rejected_connections_total", nil, 0, 0},
		{"plumbline_depot_kv_keyspace_hits_total", nil, 0, 0},
		{"plumbline_depot_kv_keyspace_misses_total", nil, 0, 0},
		{"plumbline_depot_kv_restarts_total", nil, 1, 0},
	})
	ctl.SetDepotKVInfo(DepotKVInfo{EvictedKeys: 1})
	ctl.LoseLease()
	ctl.TakeLease(2, LeaderSets{})
	checkZero(t, gather(t, reg), []zeroCase{{"plumbline_depot_kv_evicted_keys_total", nil, 0, 0}, {"plumbline_depot_kv_up", nil, 0, 0}})
}

// TestDepotKVDisabled: Spec 10.4.5: with depot.kv.enabled false the
// controller exports no plumbline_depot_kv_* series, also not the restart
// and ACL operation counters that a term with depot-kv makes at the take.
func TestDepotKVDisabled(t *testing.T) {
	reg := prometheus.NewPedanticRegistry()
	ctl, err := NewController(reg)
	if err != nil {
		t.Fatal(err)
	}
	ctl.DisableDepotKV()
	ctl.TakeLease(1, LeaderSets{})
	for name := range gather(t, reg) {
		if strings.HasPrefix(name, "plumbline_depot_kv_") {
			t.Errorf("%s is exported with depot.kv.enabled false", name)
		}
	}
	if _, ok := gather(t, reg)["plumbline_leader_epoch"]; !ok {
		t.Error("the other leader series are missing")
	}
}

// TestHostRuleValueLabel: Spec 10.4.5 plumbline_host_rule_value and M2 Q-52:
// the label host is the host name of matchHost; the allowed set is the
// depot-http allowlist, api.github.com, github.com and the host names of
// rateLimits.hostBudgets; any other host is "other" (Spec 10.4.1: a bounded
// label set).
func TestHostRuleValueLabel(t *testing.T) {
	cfg := &config.Config{}
	cfg.Depot.HTTP.Hosts = []config.DepotHost{{Host: "nodejs.org"}, {Host: "github.com"}}
	cfg.RateLimits.HostBudgets = []config.HostBudget{{MatchHost: "https://crates.io/api/"}, {MatchHost: "RubyGems.org"}}
	hosts := HostRuleHosts(cfg)
	if want := []string{"api.github.com", "crates.io", "github.com", "nodejs.org", "rubygems.org"}; !slices.Equal(hosts, want) {
		t.Fatalf("HostRuleHosts = %v, want %v", hosts, want)
	}
	reg := prometheus.NewPedanticRegistry()
	ctl, err := NewController(reg)
	if err != nil {
		t.Fatal(err)
	}
	ctl.TakeLease(1, LeaderSets{})
	ctl.SetHostRuleHosts(hosts)
	ctl.SetHostRuleValue("api.github.com", "concurrentRequestLimit", 16)
	ctl.SetHostRuleValue("https://crates.io/api/", "maxRequestsPerSecond", 1)
	ctl.SetHostRuleValue("registry.example.org", "maxRequestsPerSecond", 3)
	checkZero(t, gather(t, reg), []zeroCase{
		{"plumbline_host_rule_value", map[string]string{"host": "api.github.com", "option": "concurrentRequestLimit"}, 1, 16},
		{"plumbline_host_rule_value", map[string]string{"host": "crates.io", "option": "maxRequestsPerSecond"}, 1, 1},
		{"plumbline_host_rule_value", map[string]string{"host": "other", "option": "maxRequestsPerSecond"}, 1, 3},
	})
	if n := len(series(gather(t, reg), "plumbline_host_rule_value", nil)); n != 3 {
		t.Errorf("%d series of plumbline_host_rule_value, want 3", n)
	}
}

// TestM3ZeroInit: the M3 producers write series that exist with 0 from the
// start of the role or the lease take (Spec 10.4.1; M3 plan Section 2.2): the
// auth schemes api-key and platform-token, the RBAC caches (identity and
// scope x hit and miss, C-16), plumbline_tasks_total{action="rollup-repair"}
// of the controller and plumbline_scheduler_fires_total{scheduler="rollup-repair"}.
func TestM3ZeroInit(t *testing.T) {
	reg := prometheus.NewPedanticRegistry()
	if _, err := NewCommon(reg, Info{Role: "api"}); err != nil {
		t.Fatal(err)
	}
	if _, err := NewAPI(reg, APISets{}); err != nil {
		t.Fatal(err)
	}
	checkZero(t, gather(t, reg), []zeroCase{
		{"plumbline_auth_requests_total", map[string]string{"scheme": "api-key"}, 3, 0},
		{"plumbline_auth_requests_total", map[string]string{"scheme": "platform-token"}, 3, 0},
		{"plumbline_rbac_cache_requests_total", map[string]string{"cache": "identity"}, 2, 0},
		{"plumbline_rbac_cache_requests_total", map[string]string{"cache": "scope"}, 2, 0},
	})

	reg = prometheus.NewPedanticRegistry()
	ctl, err := NewController(reg)
	if err != nil {
		t.Fatal(err)
	}
	ctl.TakeLease(1, LeaderSets{Pools: []string{"default"}, Schedulers: strs(model.SchedulerNames)})
	checkZero(t, gather(t, reg), []zeroCase{
		{"plumbline_tasks_total", map[string]string{"type": "internal", "action": "rollup-repair", "result": "success"}, 1, 0},
		{"plumbline_scheduler_fires_total", map[string]string{"scheduler": "rollup-repair"}, len(schedulerResults), 0},
	})
}

// TestEventsZeroInitWithoutRawStream is M5 Q-54: without the raw stream no
// raw series exists in the api role or in the controller; the typed series
// follow the sinks that take typed events.
func TestEventsZeroInitWithoutRawStream(t *testing.T) {
	reg := prometheus.NewPedanticRegistry()
	if _, err := NewAPI(reg, APISets{Sinks: []string{"log", "http"}}); err != nil {
		t.Fatal(err)
	}
	checkZero(t, gather(t, reg), []zeroCase{
		{"plumbline_events_published_total", map[string]string{"stream": "typed"}, 2, 0},
		{"plumbline_events_published_total", map[string]string{"stream": "raw"}, 0, 0},
		// Spec 10.5.2, 10.4.7: typed x each configured sink with 0, so
		// the first poison drop of the api fires PlumblineEventsDropped.
		{"plumbline_events_dropped_total", map[string]string{"stream": "typed", "sink": "log"}, 1, 0},
		{"plumbline_events_dropped_total", map[string]string{"stream": "typed", "sink": "http"}, 1, 0},
		{"plumbline_events_dropped_total", map[string]string{"stream": "raw"}, 0, 0},
		{"plumbline_events_dropped_total", nil, 2, 0},
	})
	reg = prometheus.NewPedanticRegistry()
	ctl, err := NewController(reg)
	if err != nil {
		t.Fatal(err)
	}
	ctl.TakeLease(1, LeaderSets{Sinks: []string{"http"}})
	checkZero(t, gather(t, reg), []zeroCase{
		{"plumbline_events_dropped_total", map[string]string{"stream": "typed", "sink": "http"}, 1, 0},
		{"plumbline_events_dropped_total", map[string]string{"stream": "raw"}, 0, 0},
	})
}
