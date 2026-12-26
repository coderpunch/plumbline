package kvadmin

import (
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/metrics"
)

const infoText = "# Server\r\nredis_version:7.2.4\r\nvalkey_version:9.0.8\r\nrun_id:0123abcd\r\n\r\n" +
	"# Memory\r\nused_memory:1048576\r\nused_memory_human:1.00M\r\nmaxmemory:1073741824\r\n\r\n" +
	"# Stats\r\nevicted_keys:7\r\nevicted_clients:4\r\nrejected_connections:9\r\nkeyspace_hits:120\r\nkeyspace_misses:30\r\n"

// Spec 10.4.5, Spec 6.7 step 1: run_id, used_memory, maxmemory,
// evicted_keys, evicted_clients, rejected_connections, keyspace_hits and
// keyspace_misses of INFO server memory stats.
func TestParseInfo(t *testing.T) {
	got, err := ParseInfo(infoText)
	if err != nil {
		t.Fatal(err)
	}
	want := Info{RunID: "0123abcd", DepotKVInfo: metrics.DepotKVInfo{
		UsedMemory: 1048576, MaxMemory: 1073741824, EvictedKeys: 7,
		EvictedClients: 4, RejectedConnections: 9, KeyspaceHits: 120, KeyspaceMisses: 30}}
	if got != want {
		t.Errorf("ParseInfo = %+v, want %+v", got, want)
	}
	for _, field := range []string{"run_id:0123abcd", "used_memory:1048576", "maxmemory:", "evicted_keys:7",
		"evicted_clients:4", "rejected_connections:9", "keyspace_hits:120", "keyspace_misses:30"} {
		bad := strings.Replace(infoText, field, "x:1", 1)
		if _, err := ParseInfo(bad); err == nil {
			t.Errorf("INFO without %q parses", field)
		}
	}
	if _, err := ParseInfo(strings.Replace(infoText, "evicted_keys:7", "evicted_keys:-1", 1)); err == nil {
		t.Error("a negative counter parses")
	}
}
