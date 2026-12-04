// Package governance is the GitHub rate governance of the controller leader
// (Spec 6.7, EE-013, FR-GOV-003 to FR-GOV-005): the GET /rate_limit
// snapshot of each organization, the dispatch hold of an organization while
// core or graphql is low, the secondary hold after a CLI result
// rate-limit-exceeded, and the measurement line "rate-limit delta" of
// Spec 6.10 step 2.
//
// The Governor lives for one leader term. It refreshes a snapshot at three
// times only (Spec 6.7 "The refresh has these rules"): at dispatch, for
// the organizations with a due pending entry and a stale snapshot
// (dispatch.RateGovernor); after each job end, without a wait
// (lifecycle.Governance); and each 5 min for each held organization
// (HoldLoop). A failed GET /rate_limit keeps the last snapshot and never
// blocks the dispatch (Spec 6.9).
package governance

import (
	"time"

	"github.com/coderpunch/plumbline/internal/platform"
)

// Snapshot is the body of GET /rate_limit (Spec 6.7): resources and rate as
// GitHub returns them.
type Snapshot = platform.RateLimitSnapshot

// The reasons of a hold (Spec 6.7: low-core, low-graphql or secondary).
const (
	ReasonLowCore    = "low-core"
	ReasonLowGraphQL = "low-graphql"
	ReasonSecondary  = "secondary"
)

// CLIRateLimitExceeded is the cli_result of a job that hit a GitHub
// secondary limit (Spec 6.7: PLATFORM_RATE_LIMIT_EXCEEDED of
// renovate/lib/constants/error-messages.ts:L16).
const CLIRateLimitExceeded = "rate-limit-exceeded"

// HoldUntil returns the end of the hold for one snapshot, or the zero time.
// Spec 6.7, verbatim.
func HoldUntil(s Snapshot, lowPercent int, now time.Time) (time.Time, string) {
	var until time.Time
	reason := ""
	for _, name := range []string{"core", "graphql"} {
		r, ok := s.Resources[name]
		if !ok || r.Limit <= 0 {
			continue
		}
		if r.Remaining*100 <= lowPercent*r.Limit {
			if t := time.Unix(r.Reset, 0); t.After(until) {
				until, reason = t, "low-"+name
			}
		}
	}
	if !until.After(now) {
		return time.Time{}, ""
	}
	return until, reason
}
