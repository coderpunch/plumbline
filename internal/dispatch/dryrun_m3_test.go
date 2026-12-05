package dispatch

import (
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
)

// TestPoolFilterDryRun: the claim filter of a pool with dryRun: full carries
// the flag that the claim writes to job_attempt.dry_run (Design choice: M3
// Q-57).
func TestPoolFilterDryRun(t *testing.T) {
	if f := poolFilter(config.Pool{Name: "d", Queues: []string{"dry"}, DryRun: "full"}); !f.DryRun {
		t.Error("dryRun: full gives DryRun false")
	}
	if f := poolFilter(config.Pool{Name: "p", Queues: []string{"main"}}); f.DryRun {
		t.Error("a normal pool gives DryRun true")
	}
}
