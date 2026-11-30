package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// fakeFires is an in-memory leader.FireStore.
type fakeFires struct {
	mu       sync.Mutex
	rows     map[string]leader.FireRequest // name@fireAt
	states   map[model.SchedulerName]leader.SchedulerState
	others   map[string]bool // rows of another leader
	requests []leader.FireRequest
}

func newFakeFires() *fakeFires {
	return &fakeFires{rows: map[string]leader.FireRequest{}, states: map[model.SchedulerName]leader.SchedulerState{}, others: map[string]bool{}}
}

func key(n model.SchedulerName, at time.Time) string {
	return string(n) + "@" + at.UTC().Format(time.RFC3339)
}

func (f *fakeFires) RecordFire(_ context.Context, _ leader.Fence, r leader.FireRequest) (leader.FireResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := key(r.Name, r.FireAt)
	if _, ok := f.rows[k]; ok || f.others[k] {
		return leader.FireResult{}, nil
	}
	f.rows[k] = r
	f.requests = append(f.requests, r)
	return leader.FireResult{Recorded: true, TaskID: "task-" + k}, nil
}

func (f *fakeFires) FireExists(_ context.Context, n model.SchedulerName, at time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := key(n, at)
	_, ok := f.rows[k]
	return ok || f.others[k], nil
}

func (f *fakeFires) SyncSchedulerState(_ context.Context, _ leader.Fence, n model.SchedulerName, cron, tz string) (leader.SchedulerState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.states[n]
	if !ok || st.Cron != cron || st.TimeZone != tz {
		st.ConfiguredAt = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		if ok {
			st.ConfiguredAt = time.Now()
		}
	}
	st.Name, st.Cron, st.TimeZone = n, cron, tz
	f.states[n] = st
	return st, nil
}

// noFence is a Fencer that is never called by the cron checks.
type noFence struct{}

func (noFence) WithFence(context.Context, leader.Fence, func(pgx.Tx) error) error { return nil }

type noQueue struct{ queue.Queue }

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) Set(t time.Time) { c.mu.Lock(); c.now = t; c.mu.Unlock() }
func quiet() *slog.Logger        { return slog.New(slog.DiscardHandler) }
func hotOnly(v string) *config.Config {
	c := config.Defaults()
	c.Schedulers.Hot = config.Scheduler(v)
	return c
}

func newTestScheduler(t *testing.T, cfg *config.Config, fires leader.FireStore, c *clock, names ...model.SchedulerName) *Scheduler {
	t.Helper()
	all, err := Entries(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var entries []Entry
	for _, e := range all {
		for _, n := range names {
			if e.Name == n {
				entries = append(entries, e)
			}
		}
	}
	return newTestSchedulerOpts(t, Options{Config: cfg, Entries: entries, Fires: fires, Fencer: noFence{}, Queue: noQueue{},
		Log: quiet(), Now: c.Now, Jitter: func(time.Duration) time.Duration { return 0 }})
}

func newTestSchedulerOpts(t *testing.T, o Options) *Scheduler {
	t.Helper()
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

var fence = leader.Fence{Lease: leader.LeaseController, Holder: "pod/0123456789abcdef", Epoch: 1}

// TestFireOnTime: Spec 3.4.4: a fire that the leader records within one
// renewal interval has replay false; each fire is recorded one time; the
// next check of the same p does nothing; the task is schedule-fire of the
// controller with priority 0; next_fire_at is the next match.
func TestFireOnTime(t *testing.T) {
	ff := newFakeFires()
	c := &clock{now: utc("2026-11-29 10:00").Add(2 * time.Second)}
	s := newTestScheduler(t, hotOnly("0 * * * *"), ff, c, model.SchedulerHot)
	term, err := s.Start(context.Background(), fence)
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := term.Check(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(ff.requests) != 1 {
		t.Fatalf("fires: %+v", ff.requests)
	}
	r := ff.requests[0]
	if !r.FireAt.Equal(utc("2026-11-29 10:00")) || r.Replay || r.Action != model.TaskScheduleFire ||
		r.Executor != model.ExecutorController || r.Priority != 0 || r.DedupKey != "" || !r.NextFireAt.Equal(utc("2026-11-29 11:00")) {
		t.Errorf("fire request %+v", r)
	}
	c.Set(utc("2026-11-29 11:00").Add(500 * time.Millisecond))
	if err := term.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(ff.requests) != 2 || ff.requests[1].Replay {
		t.Errorf("second fire: %+v", ff.requests)
	}
}

// TestFireReplay: Spec 4.4.6 example: the HOT cron is 0 * * * *; the
// controller is down from 10:58 to 12:20. The new leader fires 12:00 one
// time at 12:20 with replay true (Spec 3.4.4), and skips 11:00.
func TestFireReplay(t *testing.T) {
	ff := newFakeFires()
	last := utc("2026-11-29 10:00")
	ff.states[model.SchedulerHot] = leader.SchedulerState{Cron: "0 * * * *", TimeZone: "UTC",
		ConfiguredAt: utc("2026-11-01 00:00"), LastScheduling: &last}
	c := &clock{now: utc("2026-11-29 12:20")}
	s := newTestScheduler(t, hotOnly("0 * * * *"), ff, c, model.SchedulerHot)
	term, err := s.Start(context.Background(), fence)
	if err != nil {
		t.Fatal(err)
	}
	if err := term.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(ff.requests) != 1 || !ff.requests[0].FireAt.Equal(utc("2026-11-29 12:00")) || !ff.requests[0].Replay {
		t.Fatalf("replay: %+v", ff.requests)
	}
	if _, ok := ff.rows[key(model.SchedulerHot, utc("2026-11-29 11:00"))]; ok {
		t.Error("the older missed fire 11:00 must not be replayed")
	}
}

// TestFireRecordRule: Spec 3.4.5: a fire before configured_at is skipped
// (a changed value gives no immediate run); a fire that another leader
// recorded is not repeated; off and always never fire.
func TestFireRecordRule(t *testing.T) {
	t.Run("changed value", func(t *testing.T) {
		ff := newFakeFires()
		ff.states[model.SchedulerHot] = leader.SchedulerState{Cron: "30 * * * *", TimeZone: "UTC"}
		c := &clock{now: utc("2026-11-29 10:00").Add(time.Second)}
		s := newTestScheduler(t, hotOnly("0 * * * *"), ff, c, model.SchedulerHot)
		term, err := s.Start(context.Background(), fence)
		if err != nil {
			t.Fatal(err)
		}
		if err := term.Check(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(ff.requests) != 0 {
			t.Fatalf("a fire before configured_at was recorded: %+v", ff.requests)
		}
		c.Set(utc("2026-11-29 11:00").Add(time.Second))
		ff.mu.Lock()
		st := ff.states[model.SchedulerHot]
		st.ConfiguredAt = utc("2026-11-29 10:00").Add(time.Second)
		ff.states[model.SchedulerHot] = st
		ff.mu.Unlock()
		term.state[model.SchedulerHot] = st
		if err := term.Check(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(ff.requests) != 1 {
			t.Errorf("the next fire after the change must run: %+v", ff.requests)
		}
	})
	t.Run("other leader", func(t *testing.T) {
		ff := newFakeFires()
		ff.others[key(model.SchedulerHot, utc("2026-11-29 10:00"))] = true
		c := &clock{now: utc("2026-11-29 10:00").Add(time.Second)}
		s := newTestScheduler(t, hotOnly("0 * * * *"), ff, c, model.SchedulerHot)
		term, _ := s.Start(context.Background(), fence)
		if err := term.Check(context.Background()); err != nil || len(ff.requests) != 0 {
			t.Errorf("fire of another leader repeated: %+v %v", ff.requests, err)
		}
	})
	for _, v := range []string{"off", "always"} {
		t.Run(v, func(t *testing.T) {
			ff := newFakeFires()
			c := &clock{now: utc("2026-11-29 10:00").Add(time.Second)}
			cfg := hotOnly(v)
			s := newTestScheduler(t, cfg, ff, c, model.SchedulerHot)
			if s.entries[0].Cron != nil {
				t.Fatal("no cron for off and always")
			}
			term, err := s.Start(context.Background(), fence)
			if v == "always" {
				// The start rule needs the database; noFence selects nothing.
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := term.Check(context.Background()); err != nil || len(ff.requests) != 0 {
				t.Errorf("%s fired: %+v", v, ff.requests)
			}
			if ff.states[model.SchedulerHot].Cron != v {
				t.Errorf("scheduler_state.cron = %q, want %q (Spec 4.4.8)", ff.states[model.SchedulerHot].Cron, v)
			}
		})
	}
}

// failingFires fails RecordFire fail times with an error that is not a
// fence error (a database timeout), then records as fakeFires does.
type failingFires struct {
	*fakeFires
	fail int
}

func (f *failingFires) RecordFire(ctx context.Context, fe leader.Fence, r leader.FireRequest) (leader.FireResult, error) {
	if f.fail > 0 {
		f.fail--
		return leader.FireResult{}, errors.New("timeout")
	}
	return f.fakeFires.RecordFire(ctx, fe, r)
}

// counterValue reads one counter series.
func counterValue(t *testing.T, c prometheus.Counter) float64 {
	t.Helper()
	var m dto.Metric
	if err := c.Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetCounter().GetValue()
}

// TestMissedFiresCountedOnce: Spec 3.4.5 and Spec 4.4.6: the leader logs
// older missed fires and skips them; plumbline_scheduler_fires_total
// counts each missed fire as one skip, also when RecordFire fails and the
// next checks repeat the fire (CONC-R1-03). A fire that is never recorded
// before the next cron match is counted as missed one time.
func TestMissedFiresCountedOnce(t *testing.T) {
	for _, tc := range []struct {
		name           string
		fail           int
		moveOn         bool // the clock reaches the next match before RecordFire succeeds
		skipped, fired float64
		wantFireAt     string
	}{
		{name: "same p", fail: 5, skipped: 2, fired: 1, wantFireAt: "2026-11-29 12:00"},
		{name: "p moves on", fail: 5, moveOn: true, skipped: 3, fired: 1, wantFireAt: "2026-11-29 13:00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ff := &failingFires{fakeFires: newFakeFires(), fail: tc.fail}
			last := utc("2026-11-29 09:00")
			ff.states[model.SchedulerHot] = leader.SchedulerState{Cron: "0 * * * *", TimeZone: "UTC",
				ConfiguredAt: utc("2026-11-01 00:00"), LastScheduling: &last}
			c := &clock{now: utc("2026-11-29 12:00").Add(2 * time.Second)}
			m, err := metrics.NewController(prometheus.NewRegistry())
			if err != nil {
				t.Fatal(err)
			}
			cfg := hotOnly("0 * * * *")
			all, err := Entries(cfg)
			if err != nil {
				t.Fatal(err)
			}
			var entries []Entry
			for _, e := range all {
				if e.Name == model.SchedulerHot {
					entries = append(entries, e)
				}
			}
			s := newTestSchedulerOpts(t, Options{Config: cfg, Entries: entries, Fires: ff, Fencer: noFence{}, Queue: noQueue{},
				Metrics: m, Log: quiet(), Now: c.Now, Jitter: func(time.Duration) time.Duration { return 0 }})
			term, err := s.Start(context.Background(), fence)
			if err != nil {
				t.Fatal(err)
			}
			for i := range tc.fail {
				if tc.moveOn && i == tc.fail-1 {
					c.Set(utc("2026-11-29 13:00").Add(time.Second))
				}
				if err := term.Check(context.Background()); err == nil {
					t.Fatalf("check %d: RecordFire error expected", i)
				}
			}
			if err := term.Check(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := term.Check(context.Background()); err != nil {
				t.Fatal(err)
			}
			hot := string(model.SchedulerHot)
			if got := counterValue(t, m.SchedulerFires.WithLabelValues(hot, ResultSkipped)); got != tc.skipped {
				t.Errorf("skipped = %v, want %v", got, tc.skipped)
			}
			if got := counterValue(t, m.SchedulerFires.WithLabelValues(hot, ResultFired)) +
				counterValue(t, m.SchedulerFires.WithLabelValues(hot, ResultReplayed)); got != tc.fired {
				t.Errorf("fired+replayed = %v, want %v", got, tc.fired)
			}
			if len(ff.requests) != 1 || !ff.requests[0].FireAt.Equal(utc(tc.wantFireAt)) {
				t.Errorf("recorded fires %+v, want one at %s", ff.requests, tc.wantFireAt)
			}
		})
	}
}

// TestFireTimeZone: Spec 4.4.4: the zone of timeZone applies to each cron;
// the fire time is stored in UTC.
func TestFireTimeZone(t *testing.T) {
	ff := newFakeFires()
	cfg := hotOnly("off")
	cfg.Schedulers.Cold = "10 0 * * *"
	cfg.TimeZone = "Europe/Berlin"
	cfg.Location, _ = time.LoadLocation("Europe/Berlin")
	c := &clock{now: utc("2026-11-28 23:10").Add(time.Second)}
	s := newTestScheduler(t, cfg, ff, c, model.SchedulerCold)
	term, err := s.Start(context.Background(), fence)
	if err != nil {
		t.Fatal(err)
	}
	if err := term.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(ff.requests) != 1 || !ff.requests[0].FireAt.Equal(utc("2026-11-28 23:10")) {
		t.Fatalf("Berlin 00:10 must fire at 23:10 UTC: %+v", ff.requests)
	}
	if ff.states[model.SchedulerCold].TimeZone != "Europe/Berlin" {
		t.Errorf("time_zone %q", ff.states[model.SchedulerCold].TimeZone)
	}
}

// TestEntries: the schedulers of M1 with their tasks (Spec 3.4.4, Spec
// 3.6.4, Spec 4.10.2) and the rule schedulers of Spec 4.4.7.
func TestEntries(t *testing.T) {
	cfg := config.Defaults()
	cfg.RepositoryRules = []config.RepositoryRule{{Name: "apps-hourly", Match: []string{"coderpunch/h3xinfra-apps"},
		Schedule: &config.RuleSchedule{Cold: "35 * * * *", All: "off"}}}
	es, err := Entries(cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := map[model.SchedulerName]struct {
		value    string
		action   model.TaskAction
		executor model.TaskExecutor
		prio     int
		key      string
	}{
		"schedule-hot":     {"0 * * * *", "schedule-fire", "controller", 0, ""},
		"schedule-cold":    {"10 0 * * *", "schedule-fire", "controller", 0, ""},
		"schedule-capped":  {"20 0 * * 0", "schedule-fire", "controller", 0, ""},
		"schedule-all":     {"30 0 1 * *", "schedule-fire", "controller", 0, ""},
		"cold-apps-hourly": {"35 * * * *", "schedule-fire", "controller", 0, ""},
		"all-apps-hourly":  {"off", "schedule-fire", "controller", 0, ""},
		"app-sync":         {"0 0,4,8,12,16,20 * * *", "app-sync", "controller", 80, "app-sync:all"},
		"history-cleanup":  {"0 0 * * *", "retention", "controller", 10, "retention"},
		"log-cleanup":      {"0 0 * * *", "log-expire", "api", 10, "log-expire"},
	}
	if len(es) != len(want) {
		t.Fatalf("entries: %+v", es)
	}
	for _, e := range es {
		w, ok := want[e.Name]
		if !ok || e.Value != w.value || e.Action != w.action || e.Executor != w.executor || e.Priority != w.prio || e.DedupKey != w.key {
			t.Errorf("entry %s = %+v, want %+v", e.Name, e, w)
		}
	}
	cfg.RepositoryRules[0].Name = ""
	if _, err := Entries(cfg); err == nil {
		t.Error("a rule with a schedule key needs a name (Spec 4.4.7)")
	}
}
