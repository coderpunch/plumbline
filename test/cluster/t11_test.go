//go:build cluster

package cluster

import (
	"fmt"
	"sort"
	"strings"
	"testing"
)

// installTimes returns the time of each install-tool command of a debug log,
// by "<tool> <version>". Design choice: the CLI logs "Executing command" with
// the field command before each command and "exec completed" (or "rawExec
// err") with durationMs after it. Each install-tool command runs alone, one
// after the other (renovate/lib/util/exec/index.ts, function exec;
// renovate/lib/util/exec/containerbase.ts: `install-tool <tool> <version>`).
// Thus the next line of the two gives the time of the command.
func installTimes(lines []map[string]any) map[string]float64 {
	out := map[string]float64{}
	pending := ""
	for _, l := range lines {
		msg, _ := l["msg"].(string)
		switch msg {
		case "Executing command":
			cmd, _ := l["command"].(string)
			pending = ""
			if rest, ok := strings.CutPrefix(cmd, "install-tool "); ok {
				pending = rest
			}
		case "exec completed", "rawExec err":
			if ms, ok := num(l["durationMs"]); ok && pending != "" {
				out[pending] += ms
			}
			pending = ""
		}
	}
	return out
}

// TestT11InstallToolCost records the time of install-tool in each job, with
// and without depot-http (T11, NFR-RATE-004). The jobs come from the
// dry-run stage (Spec 12.9.3): H3X_T11_DEPOT_JOBS ran in the pool measure,
// H3X_T11_NODEPOT_JOBS in the pool measure-nodepot (cycle Z of MT-08). The
// test reads the debug log of each job (Spec 7.3.4). T11 is a measurement:
// the test fails only if a group has no install-tool command at all. The
// owner records the start cost of each job (Spec 5.15).
func TestT11InstallToolCost(t *testing.T) {
	a := newAPI(t)
	v := need(t, envT11DepotJobs, envT11NoDepot)
	groups := []struct{ name, jobs string }{{"depot-http", v[envT11DepotJobs]}, {"no depot", v[envT11NoDepot]}}

	// mean[group][tool] is the mean time of one install of the tool.
	mean := map[string]map[string][2]float64{}
	for _, g := range groups {
		mean[g.name] = map[string][2]float64{}
		total := 0
		for _, id := range list(g.jobs) {
			times := installTimes(a.debugLog(t, id))
			sum := 0.0
			for tool, ms := range times {
				sum += ms
				m := mean[g.name][tool]
				mean[g.name][tool] = [2]float64{m[0] + ms, m[1] + 1}
			}
			total += len(times)
			t.Logf("%-10s job %s: %d install-tool commands, %.1f s", g.name, id, len(times), sum/1000)
		}
		if total == 0 {
			t.Errorf("group %s: no install-tool command in the debug logs", g.name)
		}
	}

	tools := map[string]bool{}
	for _, m := range mean {
		for tool := range m {
			tools[tool] = true
		}
	}
	names := make([]string, 0, len(tools))
	for tool := range tools {
		names = append(names, tool)
	}
	sort.Strings(names)
	t.Logf("%-40s %18s %18s", "install-tool", "depot-http (s)", "no depot (s)")
	for _, tool := range names {
		cell := func(g string) string {
			m, ok := mean[g][tool]
			if !ok {
				return "-"
			}
			return fmt.Sprintf("%.1f", m[0]/m[1]/1000)
		}
		t.Logf("%-40s %18s %18s", tool, cell("depot-http"), cell("no depot"))
	}
}
