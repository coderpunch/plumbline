package kvadmin

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/coderpunch/plumbline/internal/metrics"
)

// InfoSections are the INFO sections that the controller reads (Spec
// 10.4.5): run_id is in server, used_memory and maxmemory in memory,
// evicted_keys, evicted_clients, rejected_connections, keyspace_hits and
// keyspace_misses in stats.
var InfoSections = []string{"server", "memory", "stats"}

// Info holds the values of one INFO read (Spec 6.7 step 1, Spec 10.4.5).
type Info struct {
	RunID string
	metrics.DepotKVInfo
}

// ParseInfo reads the answer of INFO server memory stats: lines
// "<field>:<value>", section headers "# <name>" and empty lines. Each field
// of Info must be present.
func ParseInfo(text string) (Info, error) {
	fields := map[string]string{}
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		fields[k] = v
	}
	var i Info
	i.RunID = fields["run_id"]
	if i.RunID == "" {
		return Info{}, errors.New("kvadmin: INFO has no run_id")
	}
	for name, dst := range map[string]*uint64{
		"used_memory":          &i.UsedMemory,
		"maxmemory":            &i.MaxMemory,
		"evicted_keys":         &i.EvictedKeys,
		"evicted_clients":      &i.EvictedClients,
		"rejected_connections": &i.RejectedConnections,
		"keyspace_hits":        &i.KeyspaceHits,
		"keyspace_misses":      &i.KeyspaceMisses,
	} {
		v, ok := fields[name]
		if !ok {
			return Info{}, fmt.Errorf("kvadmin: INFO has no %s", name)
		}
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return Info{}, fmt.Errorf("kvadmin: INFO %s: %w", name, err)
		}
		*dst = n
	}
	return i, nil
}
