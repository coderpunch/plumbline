package controllerrole

import (
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/platform"
)

// TestDispatchOptionsGovernor: Spec 6.7 "At dispatch" (FR-GOV-003; IT-14
// checks the run path). With rateLimits.github.monitoringEnabled the
// dispatcher of the term gets the term governor and the stale organizations
// of the snapshots older than staleAfter, so it reads GET /rate_limit
// before a claim. With monitoringEnabled false it gets neither.
func TestDispatchOptionsGovernor(t *testing.T) {
	for _, monitoring := range []bool{true, false} {
		c, _ := newBotController(t, &fakeDisc{}, platform.Bot{Login: "plumbline[bot]"})
		c.cfg.RateLimits.GitHub.MonitoringEnabled = monitoring
		c.cfg.RateLimits.GitHub.StaleAfter = 7 * time.Minute
		opts := c.dispatchOptions(c.checks.Checksums())
		if !monitoring {
			if opts.Governor != nil || opts.StaleOrgs != nil {
				t.Errorf("monitoringEnabled false: Governor %v, StaleOrgs %v, want both nil", opts.Governor, opts.StaleOrgs)
			}
			continue
		}
		if g, ok := opts.Governor.(*termGovernor); !ok || g != &c.gov {
			t.Errorf("monitoringEnabled true: Governor %T %v, want the term governor of the controller", opts.Governor, opts.Governor)
		}
		s, ok := opts.StaleOrgs.(dispatch.PGState)
		if !ok || s.StaleAfter != 7*time.Minute {
			t.Errorf("monitoringEnabled true: StaleOrgs %T %+v, want PGState with StaleAfter 7m", opts.StaleOrgs, opts.StaleOrgs)
		}
	}
}
