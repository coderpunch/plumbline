package poolcheck

import (
	"fmt"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/platform"
)

// Checksums holds the pool checksum of Spec 5.16.2 for each pool of the
// YAML file. It implements dispatch.Checksums for the gate config-check. The
// values never change after the start of the process: "The controller
// computes the checksum of each pool at each start only" (Spec 5.16.2). It
// is safe for concurrent use.
type Checksums struct {
	sums map[string]string
}

var _ dispatch.Checksums = (*Checksums)(nil)

// Checksum implements dispatch.Checksums. ok is false for a pool that is not
// in the YAML file or whose checksum could not be computed: the gate
// config-check then holds the pool (Spec 5.16.7: no row holds the pool).
func (c *Checksums) Checksum(pool string) (string, bool) {
	if c == nil {
		return "", false
	}
	s, ok := c.sums[pool]
	return s, ok
}

// poolInput is what the check of one pool needs, computed at the start.
type poolInput struct {
	name     string
	image    string
	sum      string // the pool checksum, 64 lower-case hex characters
	checkCfg []byte // config.json of the check Secret: secret values are "redacted" (Spec 5.16.4)
}

// computePools computes the checksum and the check configuration of each
// pool with the builder (Spec 5.16.2). plat is the platform configuration of
// the adapter for the repository plumbline/config-check.
//
// Design choice: a pool whose checksum or check configuration cannot be
// built (for example a tenant file that cannot be read) is returned in
// failed and gets no checksum, so its gate config-check stays closed and
// the other pools continue. Spec 5.16 does not give this case.
func computePools(cfg *config.Config, b *jobconfig.Builder, plat platform.JobPlatformConfig) (pools []poolInput, failed map[string]error) {
	failed = map[string]error{}
	for _, p := range cfg.Pools {
		sum, err := b.PoolChecksum(p.Name, plat)
		if err != nil {
			failed[p.Name] = fmt.Errorf("pool checksum: %w", err)
			continue
		}
		conf, err := b.CheckSecretConfig(p.Name, plat)
		if err != nil {
			failed[p.Name] = fmt.Errorf("check configuration: %w", err)
			continue
		}
		pools = append(pools, poolInput{name: p.Name, image: p.Image, sum: sum, checkCfg: conf})
	}
	return pools, failed
}
