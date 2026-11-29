package leader

import (
	"strings"
	"testing"
	"time"
)

// TestTimings: the initial values and the local step-down of Spec 3.4.1.
func TestTimings(t *testing.T) {
	d := DefaultTimings()
	if d.TTL != 15*time.Second || d.RenewEvery != 5*time.Second || d.TakeEvery != 5*time.Second || d.LockTimeout != 2*time.Second {
		t.Errorf("defaults %+v", d)
	}
	if d.StepDown() != 10*time.Second {
		t.Errorf("step-down %s, Spec 3.4.1 gives 10 s", d.StepDown())
	}
	if !d.Valid() {
		t.Error("defaults not valid")
	}
	bad := d
	bad.RenewEvery = d.TTL
	if bad.Valid() {
		t.Error("RenewEvery = TTL is valid")
	}
	bad = d
	bad.LockTimeout = 0
	if bad.Valid() {
		t.Error("zero lock timeout is valid")
	}
}

// TestHolder: "<pod name>/<16 random hex characters>", new for each call (Spec 3.4.1).
func TestHolder(t *testing.T) {
	a, err := NewHolder("plumbline-controller-0")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewHolder("plumbline-controller-0")
	if a == b {
		t.Error("two holders are equal")
	}
	if !ValidHolder(a) || !strings.HasPrefix(a, "plumbline-controller-0/") || len(a) != len("plumbline-controller-0/")+16 {
		t.Errorf("holder %q", a)
	}
	for _, pod := range []string{"", "a/b", "a b"} {
		if _, err := NewHolder(pod); err == nil {
			t.Errorf("NewHolder(%q) passes", pod)
		}
	}
	for _, h := range []string{"pod/0123456789abcdeF", "pod/0123456789abcde", "/0123456789abcdef"} {
		if ValidHolder(h) {
			t.Errorf("ValidHolder(%q)", h)
		}
	}
}

func TestLeaseNames(t *testing.T) {
	if !ValidLeaseName("controller") || !ValidLeaseName("events") || ValidLeaseName("api") {
		t.Error("lease names of Spec 3.2.8")
	}
}

// TestStartup: the start-up tasks run only at the first take of a process and
// only if no other holder's lease ended less than one TTL before (Spec 3.4.6).
func TestStartup(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	ttl := 15 * time.Second
	cases := []struct {
		name      string
		first     bool
		prev      time.Time
		want      bool
		wantRecnt bool
	}{
		{"fresh installation, -infinity", true, time.Time{}, true, false},
		{"cold start after a long stop", true, now.Add(-time.Hour), true, false},
		{"rolling update: release just before", true, now.Add(-time.Second), false, true},
		{"crash: lease expired 1 s ago", true, now.Add(-ttl + time.Second), false, true},
		{"exactly one TTL", true, now.Add(-ttl), false, true},
		{"not the first take", false, now.Add(-time.Hour), false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tk := Take{PreviousExpiry: c.prev, TakenAt: now}
			if got := tk.OtherHolderEndedRecently(ttl); got != c.wantRecnt {
				t.Errorf("OtherHolderEndedRecently %v", got)
			}
			if got := StartupAllowed(c.first, tk, ttl); got != c.want {
				t.Errorf("StartupAllowed %v", got)
			}
		})
	}
}

// TestFireRules: replay (Spec 3.4.4) and the missed-fire rule (Spec 3.4.5).
func TestFireRules(t *testing.T) {
	p := time.Date(2026, 11, 29, 0, 10, 0, 0, time.UTC)
	renew := 5 * time.Second
	if IsReplay(p, p.Add(time.Second), renew) || IsReplay(p, p.Add(renew), renew) {
		t.Error("a fire within one renewal interval is a replay")
	}
	if !IsReplay(p, p.Add(renew+time.Millisecond), renew) {
		t.Error("a late fire is not a replay")
	}
	if !ShouldRecord(p, p.Add(-time.Minute)) {
		t.Error("p after configured_at is not recorded")
	}
	if ShouldRecord(p, p.Add(time.Minute)) || ShouldRecord(p, p) {
		t.Error("p not after configured_at is recorded")
	}
}
