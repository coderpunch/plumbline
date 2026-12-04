package inbox

import (
	"testing"
	"time"
)

// TestRecheckJitter: the repeat of the checks at a start spreads the checks
// over the recheck time, so that they, and their second checks, do not all
// fall due at the same time (Spec 4.5.2, design choice of
// recheckRecentPushes).
func TestRecheckJitter(t *testing.T) {
	if got := recheckJitter(0); got != 0 {
		t.Errorf("recheckJitter(0) = %v, want 0", got)
	}
	const d = time.Minute
	seen := map[time.Duration]bool{}
	for range 100 {
		j := recheckJitter(d)
		if j < 0 || j >= d {
			t.Fatalf("recheckJitter(%v) = %v, want in [0, %v)", d, j, d)
		}
		seen[j] = true
	}
	if len(seen) < 2 {
		t.Errorf("recheckJitter gave the same delay 100 times: %v", seen)
	}
}
