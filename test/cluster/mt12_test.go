//go:build cluster

package cluster

import (
	"strconv"
	"strings"
	"testing"
)

// mt12Sizes gives the stored repository cache generations of the named
// repositories (Spec 3.2.10, repo_cache).
const mt12Sizes = `SELECT r.full_name, c.generation, c.raw_size_bytes, c.size_bytes, c.job_id, c.created_at
  FROM repo_cache c
  JOIN repo r ON r.id = c.repo_id
 WHERE r.full_name_lower = ANY (string_to_array(lower($1), ','))
 ORDER BY r.full_name, c.generation`

// TestMT12RepoCacheSizes records the repository cache size of each moved
// repository (MT-12, FR-DEPOT-004). Run it after the first normal runs after
// each move of Spec 12.9.4: a dry run writes no cache file (Spec 6.2). Each
// raw size (repo_cache.raw_size_bytes) must be below depot.state.maxBytes of
// the deployed configuration (initial 32 MiB, Spec 7.5). A repository
// without a row stored no cache: its wrapper log line "over the size cap"
// shows a file above the cap. The owner sets the final cap from the largest
// value. The SQL runs with psql on the primary instance of plumbline-pg
// (kubectl exec, Spec 10.10).
func TestMT12RepoCacheSizes(t *testing.T) {
	k := newKube(t)
	repos := list(need(t, envMT12Repos)[envMT12Repos])
	_, cfg := k.deployedConfig(t, appsNS)
	limit := cfg.Depot.State.MaxBytes.Bytes()
	const mib = 1 << 20

	largest := map[string]int64{}
	t.Logf("%-32s %10s %16s %16s %-36s %s", "repository", "generation", "raw size (MiB)", "stored (MiB)", "job", "created")
	for _, row := range k.psql(t, mt12Sizes, strings.Join(repos, ",")) {
		if len(row) != 6 {
			t.Fatalf("psql row %q", row)
		}
		raw, err1 := strconv.ParseInt(row[2], 10, 64)
		stored, err2 := strconv.ParseInt(row[3], 10, 64)
		if err1 != nil || err2 != nil {
			t.Fatalf("psql row %q", row)
		}
		t.Logf("%-32s %10s %16.2f %16.2f %-36s %s", row[0], row[1], float64(raw)/mib, float64(stored)/mib, row[4], row[5])
		key := strings.ToLower(row[0])
		largest[key] = max(largest[key], raw)
		if raw >= limit {
			t.Errorf("%s generation %s: raw size %d is not below depot.state.maxBytes %d", row[0], row[1], raw, limit)
		}
	}
	for _, r := range repos {
		if _, ok := largest[strings.ToLower(r)]; !ok {
			t.Errorf("%s has no stored repository cache: check its normal runs and the wrapper line \"over the size cap\"", r)
		}
	}
	top := int64(0)
	for _, v := range largest {
		top = max(top, v)
	}
	t.Logf("MT-12 record: largest raw size %.2f MiB of %d repositories; depot.state.maxBytes %.2f MiB", float64(top)/mib, len(largest), float64(limit)/mib)
}
