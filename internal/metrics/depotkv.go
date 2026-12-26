package metrics

import (
	"slices"
	"sync"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
)

// DepotKVInfo holds the values of one Valkey INFO read (Spec 10.4.5, I-03):
// used_memory, maxmemory, evicted_keys, evicted_clients (connections that
// Valkey closed at maxmemory-clients), rejected_connections (at maxclients),
// keyspace_hits and keyspace_misses.
type DepotKVInfo struct {
	UsedMemory, MaxMemory, EvictedKeys, EvictedClients, RejectedConnections, KeyspaceHits, KeyspaceMisses uint64
}

// kvCounters exports the five Valkey counters of Spec 10.4.5
// (plumbline_depot_kv_evicted_keys_total, _evicted_clients_total,
// _rejected_connections_total, _keyspace_hits_total,
// _keyspace_misses_total) with the raw value of the last INFO read.
//
// Design choice: M2 Q-7. Valkey counts these values itself and sets them to
// 0 at a restart; a Prometheus counter that drops is a counter reset, so
// rate() stays correct. The collector has no series before the first read
// and after ResetDepotKV (Spec 10.4.5: no depot-kv series before the first
// INFO read).
type kvCounters struct {
	evicted, clients, rejected, hits, misses *prometheus.Desc

	mu   sync.Mutex
	info *DepotKVInfo
}

func (c *kvCounters) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.evicted
	ch <- c.clients
	ch <- c.rejected
	ch <- c.hits
	ch <- c.misses
}

func (c *kvCounters) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	info := c.info
	c.mu.Unlock()
	if info == nil {
		return
	}
	ch <- prometheus.MustNewConstMetric(c.evicted, prometheus.CounterValue, float64(info.EvictedKeys))
	ch <- prometheus.MustNewConstMetric(c.clients, prometheus.CounterValue, float64(info.EvictedClients))
	ch <- prometheus.MustNewConstMetric(c.rejected, prometheus.CounterValue, float64(info.RejectedConnections))
	ch <- prometheus.MustNewConstMetric(c.hits, prometheus.CounterValue, float64(info.KeyspaceHits))
	ch <- prometheus.MustNewConstMetric(c.misses, prometheus.CounterValue, float64(info.KeyspaceMisses))
}

func (c *kvCounters) set(i *DepotKVInfo) {
	c.mu.Lock()
	c.info = i
	c.mu.Unlock()
}

// SetDepotKVInfo records one INFO read that worked: plumbline_depot_kv_up
// is 1, the two memory gauges and the five counters get the values of the
// read (Spec 10.4.5).
func (m *Controller) SetDepotKVInfo(i DepotKVInfo) {
	m.DepotKVUp.WithLabelValues().Set(1)
	m.DepotKVUsedMemory.WithLabelValues().Set(float64(i.UsedMemory))
	m.DepotKVMaxMemory.WithLabelValues().Set(float64(i.MaxMemory))
	m.kv.set(&i)
}

// SetDepotKVDown records an INFO read that failed: plumbline_depot_kv_up is
// 0; the other depot-kv series keep the values of the last read that
// worked (Spec 10.4.5, Spec 10.5.1 PlumblineDepotKvDown).
func (m *Controller) SetDepotKVDown() {
	m.DepotKVUp.WithLabelValues().Set(0)
}

// ResetDepotKV removes every depot-kv gauge series and the five INFO
// counters at the end of a term, so the next term (or a standby) exports no
// depot-kv value before its first INFO read (Spec 10.4.5). LoseLease calls
// it. plumbline_depot_kv_restarts_total and the ACL operation counter keep
// their values (a counter never goes back).
func (m *Controller) ResetDepotKV() {
	m.DepotKVUp.Reset()
	m.DepotKVUsedMemory.Reset()
	m.DepotKVMaxMemory.Reset()
	m.DepotKVACLUsers.Reset()
	m.kv.set(nil)
}

// DisableDepotKV removes every plumbline_depot_kv_* series of the
// controller: with depot.kv.enabled false the controller opens no
// connection and exports no depot-kv series (Spec 10.4.5). The role calls it
// once, before the first TakeLease.
func (m *Controller) DisableDepotKV() {
	m.kvOff = true
	m.gate.cs = slices.DeleteFunc(m.gate.cs, func(c prometheus.Collector) bool {
		return c == m.DepotKVRestarts || c == prometheus.Collector(m.DepotKVACLOperations)
	})
}

// HostOther is the host label of plumbline_host_rule_value for a host
// outside the allowed set (Spec 10.4.1: a bounded label set).
const HostOther = "other"

// HostRuleHosts returns the allowed values of the label host of
// plumbline_host_rule_value: the hosts of the depot-http allowlist,
// api.github.com and github.com, and the host names of
// rateLimits.hostBudgets (config.MatchHostName). Design choice: M2 Q-52.
func HostRuleHosts(cfg *config.Config) []string {
	hosts := []string{"api.github.com", "github.com"}
	for _, h := range cfg.Depot.HTTP.Hosts {
		hosts = append(hosts, h.Host)
	}
	for _, b := range cfg.RateLimits.HostBudgets {
		hosts = append(hosts, config.MatchHostName(b.MatchHost))
	}
	slices.Sort(hosts)
	return slices.Compact(hosts)
}

// SetHostRuleHosts sets the allowed host label values of
// plumbline_host_rule_value (HostRuleHosts). The controller calls it at the
// start of the role.
func (m *Controller) SetHostRuleHosts(hosts []string) {
	set := make(map[string]bool, len(hosts))
	for _, h := range hosts {
		set[h] = true
	}
	m.hostMu.Lock()
	m.hostRuleHosts = set
	m.hostMu.Unlock()
}

// SetHostRuleValue sets plumbline_host_rule_value for the matchHost and
// option of one computed host rule (Spec 10.4.5, Spec 6.7). The label host is
// the host name of matchHost (https://crates.io/api/ gives crates.io), or
// HostOther for a host outside the allowed set. Design choice: M2 Q-52.
func (m *Controller) SetHostRuleValue(matchHost, option string, v float64) {
	host := config.MatchHostName(matchHost)
	m.hostMu.Lock()
	if !m.hostRuleHosts[host] {
		host = HostOther
	}
	m.hostMu.Unlock()
	m.HostRuleValue.WithLabelValues(host, option).Set(v)
}
