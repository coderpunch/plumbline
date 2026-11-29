package platform

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
)

// TestCheckAvailable: Spec 4.1.1, only github starts before M7; an unknown
// value stops the start (EE-002).
func TestCheckAvailable(t *testing.T) {
	cases := []struct {
		k            Kind
		ok, notAvail bool
	}{
		{KindGitHub, true, false},
		{KindGitLab, false, true},
		{KindBitbucketServer, false, true},
		{"gitea", false, false},
		{"", false, false},
	}
	for _, c := range cases {
		err := CheckAvailable(c.k)
		if (err == nil) != c.ok || errors.Is(err, ErrNotAvailable) != c.notAvail {
			t.Errorf("CheckAvailable(%q) = %v", c.k, err)
		}
	}
	if got := CheckAvailable(KindGitLab).Error(); got != `platform "gitlab": platform not available before M7` {
		t.Errorf("message %q", got)
	}
}

// TestRateLimitedError: the typed error of Spec 4.1.1 carries the reset time.
func TestRateLimitedError(t *testing.T) {
	reset := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	err := fmt.Errorf("list: %w", &RateLimitedError{Reset: reset})
	if !errors.Is(err, ErrRateLimited) {
		t.Fatal("errors.Is ErrRateLimited")
	}
	var rl *RateLimitedError
	if !errors.As(err, &rl) || !rl.Reset.Equal(reset) {
		t.Fatal("errors.As")
	}
	if errors.Is(err, ErrNotFound) {
		t.Error("matches ErrNotFound")
	}
}

// TestRateLimitSnapshotJSON: the snapshot keeps the GitHub body shape (Spec 6.7).
func TestRateLimitSnapshotJSON(t *testing.T) {
	body := `{"resources":{"core":{"limit":5000,"used":1,"remaining":4999,"reset":1764417600},` +
		`"graphql":{"limit":5000,"used":0,"remaining":5000,"reset":1764417600}},` +
		`"rate":{"limit":5000,"used":1,"remaining":4999,"reset":1764417600}}`
	var s RateLimitSnapshot
	if err := json.Unmarshal([]byte(body), &s); err != nil {
		t.Fatal(err)
	}
	if s.Resources["core"].Remaining != 4999 || s.Resources["graphql"].Limit != 5000 || s.Rate.Reset != 1764417600 {
		t.Errorf("decoded %+v", s)
	}
	out, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var back RateLimitSnapshot
	if err := json.Unmarshal(out, &back); err != nil || back.Resources["core"] != s.Resources["core"] {
		t.Errorf("round trip %s", out)
	}
}

func TestActionKindString(t *testing.T) {
	for k, want := range map[ActionKind]string{
		ActionEnqueue: "enqueue", ActionSync: "sync", ActionRemediateScan: "remediate-scan",
		ActionIgnore: "ignore", 0: "unknown",
	} {
		if k.String() != want {
			t.Errorf("%d: %q", int(k), k.String())
		}
	}
}
