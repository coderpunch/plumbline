package config

import (
	"fmt"
	"math"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/coderpunch/plumbline/internal/depot/pathglob"
)

// The checks of the depot and the rate governance that M2 adds to Spec 9.8
// (CHK-22 to CHK-25, ADR-036). Design choice: M2 plan Section 2.4 and the
// decisions Q-3, Q-15, Q-23, Q-31, Q-32, Q-62 and Q-78.

// FractionalRequestsPerSecond is the release constant of Spec 6.7: false
// until the fractional test SP-19 of Spec 13.2 passes on the pinned CLI.
// While it is false, Plumbline writes only integer maxRequestsPerSecond
// values, and CHK-24 refuses a fractional budget of that option. The pull
// request that records the SP-19 pass sets it to true. Design choice: M2
// Q-48 (a release constant, no configuration key).
const FractionalRequestsPerSecond = false

// jobCommandRe is the form of one entry of depot.kv.jobCommands: a Valkey
// command, or a command and its subcommand joined by | (Spec 6.3: "+get",
// "+object|encoding").
var jobCommandRe = regexp.MustCompile(`^[a-z][a-z-]*(\|[a-z][a-z-]*)?$`)

// CHK-22: depot.kv.address is host:port, without a scheme (the controller
// and the job always use TLS, Spec 6.8). Each depot.kv.jobCommands entry is
// a command or command|subcommand, not all and no form of client; the list
// is not empty and contains get, the read command of the Renovate back end
// (Spec 6.3).
// Design choice: M2 Q-3 and Q-15.
func chk22(in *checkInput) []Problem {
	var out []Problem
	kv := in.cfg.Depot.KV
	if msg := checkHostPort(kv.Address); msg != "" {
		out = append(out, problem("depot.kv.address", "%s %s (Spec 6.8: the controller adds rediss:// itself)", shown(kv.Address), msg))
	}
	if len(kv.JobCommands) == 0 {
		return append(out, problem("depot.kv.jobCommands", "must not be empty; the job ACL user needs get (Spec 6.3)"))
	}
	for i, c := range kv.JobCommands {
		switch {
		case c == "all":
			out = append(out, problem(fmt.Sprintf("depot.kv.jobCommands[%d]", i), "all is refused; Plumbline grants single commands (Spec 6.3)"))
		case c == "client" || strings.HasPrefix(c, "client|"):
			out = append(out, problem(fmt.Sprintf("depot.kv.jobCommands[%d]", i), "client is refused; Valkey counts the names of a connection for no memory limit (Spec 6.2)"))
		case !jobCommandRe.MatchString(c):
			out = append(out, problem(fmt.Sprintf("depot.kv.jobCommands[%d]", i), "%q must be a lowercase command or command|subcommand (Spec 6.3)", c))
		}
	}
	if !contains(kv.JobCommands, "get") {
		out = append(out, problem("depot.kv.jobCommands", "must contain get, the read command of the Renovate back end (Spec 6.3)"))
	}
	return out
}

// portRe is the form of a port: decimal digits only (strconv.Atoi alone
// also accepts a sign).
var portRe = regexp.MustCompile(`^[0-9]{1,5}$`)

// checkHostPort returns "" for host:port with no scheme, a DNS name or an IP
// address as host and a port from 1 to 65535, else the reason. CHK-22,
// unlike CHK-23, allows an IP address (Spec 9.8). net.SplitHostPort has
// already removed the brackets of an IPv6 literal.
func checkHostPort(s string) string {
	if strings.Contains(s, "://") {
		return "must be host:port without a scheme"
	}
	host, port, err := net.SplitHostPort(s)
	if err != nil || host == "" {
		return "must be host:port"
	}
	if net.ParseIP(host) == nil && dnsNameProblem(strings.ToLower(host)) != "" {
		return "must have a DNS name or an IP address as host"
	}
	n, err := strconv.Atoi(port)
	if err != nil || !portRe.MatchString(port) || n < 1 || n > 65535 {
		return "must have a port from 1 to 65535"
	}
	return ""
}

// osvOfflinePath is the path of the OSV database on github.com that each job
// with depot.http gets as OSV_OFFLINE_DATABASE_URL (Spec 6.8).
const osvOfflinePath = "/renovatebot/osv-offline/releases/latest/download/osv-offline.zip"

// adminHostRe is the host form of depot.http.adminUrl: <service>.<namespace>.svc
// with an optional .cluster.local. The replica names are
// depot-http-<n>.<replicaService>.<namespace>.svc (Spec 6.6), so the
// namespace comes from this host. Design choice: M2 Q-23.
var adminHostRe = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?\.[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?\.svc(\.cluster\.local)?$`)

// CHK-23: depot.http. Each host and redirect target is a lowercase DNS
// name with no IP address and no port (Spec 6.6). Each rule path compiles
// as a path glob (Spec 6.6). forwardProxy.enabled: true is refused (Phase 2,
// Spec 6.11). depot.http.adminUrl has a <service>.<namespace>.svc host
// (Spec 9.8, Spec 6.6). With depot.http.enabled: no URL_REPLACE_<n>_TO
// value starts with the FROM value of a later pair (Spec 6.8); the OSV
// database path on github.com is allowed (Spec 6.8). Design choice: M2
// Q-23, Q-31, Q-32.
func chk23(in *checkInput) []Problem {
	var out []Problem
	h := in.cfg.Depot.HTTP
	for i, e := range h.Hosts {
		base := fmt.Sprintf("depot.http.hosts[%d]", i)
		// The pattern tag of host refuses upper case, a port and other
		// characters; CHK-23 adds the rules the pattern cannot state (one
		// line for one fault, UT-01).
		if hostPatternRe.MatchString(e.Host) {
			if msg := dnsNameProblem(e.Host); msg != "" {
				out = append(out, problem(base+".host", "%q %s (Spec 6.6)", e.Host, msg))
			}
		}
		for j, t := range e.RedirectTargets {
			if msg := dnsNameProblem(t); msg != "" {
				out = append(out, problem(fmt.Sprintf("%s.redirectTargets[%d]", base, j), "%s %s (Spec 6.6)", shown(t), msg))
			}
		}
		for j, r := range e.Rules {
			// The pattern tag refuses a path without the leading /.
			if !strings.HasPrefix(r.Path, "/") {
				continue
			}
			if _, err := pathglob.Compile(r.Path); err != nil {
				out = append(out, problem(fmt.Sprintf("%s.rules[%d].path", base, j), "%v (Spec 6.6)", err))
			}
		}
	}
	if h.ForwardProxy.Enabled {
		out = append(out, problem("depot.http.forwardProxy.enabled", "true is refused: the forward proxy is Phase 2 (Spec 6.11)"))
	}
	// Spec 9.8 CHK-23 states the host form of depot.http.adminUrl without
	// a condition (Spec 6.6), so it holds also with depot.http.enabled: false.
	if u, err := url.Parse(string(h.AdminURL)); err == nil && !adminHostRe.MatchString(u.Hostname()) {
		out = append(out, problem("depot.http.adminUrl", "the host %q must be <service>.<namespace>.svc or <service>.<namespace>.svc.cluster.local; the replicas are found in that namespace (Spec 6.6)", u.Hostname()))
	}
	out = append(out, remediateDepotProblems(in)...)
	// A switch that could not be decoded keeps the default true: the rules
	// "With depot.http.enabled: true" do not judge it (Spec 9.8 "Report").
	if !h.Enabled || in.undecided("depot.http.enabled") {
		return out
	}
	out = append(out, urlReplaceOrder(h)...)
	if allowlistJudged(in, "github.com") && !osvAllowed(h.Hosts) {
		out = append(out, problem("depot.http.hosts", "the entry github.com must allow the path %s: each job with depot.http gets it as OSV_OFFLINE_DATABASE_URL (Spec 6.8)", osvOfflinePath))
	}
	return out
}

// allowlistJudged reports whether the CHK-23 rules that look up the entry of
// host in depot.http.hosts and read its rules and otherPaths (hostAllows) can
// judge the list (Spec 9.8 "Report"). They cannot when a host of the list
// could not be decoded, or when the pattern tag or the DNS name rule of
// CHK-23 refuses it: the lookup then cannot say which entry has the host.
// The same holds when the host is listed twice (validateKeys has the line).
// They cannot either when, in the entry of host, the rules list, a rule path
// or otherPaths could not be decoded, or when its type or the glob of CHK-23
// refuses it: such a key keeps a value that says nothing about the value of
// the operator. Each of these faults has its own line. A value of another
// key (a rule class, a budget, a redirect target, or a key of another entry)
// does not change what the entry allows, so the rule keeps its line.
func allowlistJudged(in *checkInput, host string) bool {
	hosts, entry := in.cfg.Depot.HTTP.Hosts, -1
	for i, e := range hosts {
		if in.undecided(fmt.Sprintf("depot.http.hosts[%d].host", i)) || dnsNameProblem(e.Host) != "" {
			return false
		}
		if e.Host == host {
			if entry >= 0 {
				return false
			}
			entry = i
		}
	}
	if entry < 0 {
		return true // the host is not in the list
	}
	base := fmt.Sprintf("depot.http.hosts[%d]", entry)
	if in.undecided(base+".rules") || in.undecided(base+".otherPaths") || in.failed[base+".otherPaths"] {
		return false
	}
	for j, r := range hosts[entry].Rules {
		if _, err := pathglob.Compile(r.Path); err != nil || in.undecided(fmt.Sprintf("%s.rules[%d].path", base, j)) {
			return false
		}
	}
	return true
}

// hostPatternRe is the pattern tag of depot.http.hosts[].host (Spec 9.2).
var hostPatternRe = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)

// dnsNameProblem returns "" for a lowercase DNS name without a port and
// without an IP address, else the reason.
func dnsNameProblem(s string) string {
	if net.ParseIP(s) != nil {
		return "is an IP address; use a DNS name"
	}
	if !hostPatternRe.MatchString(s) {
		return "must be a lowercase DNS name without a port"
	}
	// The same limit as httpcache.ValidHost, which depot-http applies to
	// the allowlist at its start (Spec 6.6); keep the two rules the same.
	if len(s) > 253 {
		return "must be a DNS name of at most 253 characters"
	}
	for _, label := range strings.Split(s, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return "must be a lowercase DNS name: each label has 1 to 63 characters and no - at its ends"
		}
	}
	return ""
}

// urlReplaceOrder checks the order rule of Spec 6.8: "No TO value of the list
// starts with a FROM value of a later pair. Thus the order of the pairs has
// no effect." The pairs are those of the entries with replace: true, in
// the order of the list, as the job configuration writes them.
func urlReplaceOrder(h DepotHTTP) []Problem {
	base := strings.TrimSuffix(string(h.URL), "/")
	type pair struct {
		index    int
		from, to string
	}
	var pairs []pair
	for i, e := range h.Hosts {
		if e.Replace {
			pairs = append(pairs, pair{i, "https://" + e.Host + "/", base + "/m/" + e.Host + "/"})
		}
	}
	var out []Problem
	for a := range pairs {
		for b := a + 1; b < len(pairs); b++ {
			if strings.HasPrefix(pairs[a].to, pairs[b].from) {
				out = append(out, problem(fmt.Sprintf("depot.http.hosts[%d].host", pairs[b].index),
					"the URL_REPLACE FROM value %s is a prefix of the TO value %s of an earlier pair; Containerbase applies the pairs in order (Spec 6.8)",
					pairs[b].from, pairs[a].to))
			}
		}
	}
	return out
}

// osvAllowed reports whether the github.com entry allows osvOfflinePath: a
// rule matches the path, or otherPaths is pass (Spec 6.6).
func osvAllowed(hosts []DepotHost) bool { return hostAllows(hosts, "github.com", osvOfflinePath) }

// MatchHostName returns the host name of a matchHost value of a host rule
// or of rateLimits.hostBudgets: the lowercase host of a URL value (for
// example crates.io for https://crates.io/api/), else the lowercase value.
// CHK-24 and the host label of plumbline_host_rule_value (Spec 10.4.5) use
// it. Design choice: M2 Q-52.
func MatchHostName(matchHost string) string {
	if strings.Contains(matchHost, "://") {
		if u, err := url.Parse(matchHost); err == nil && u.Hostname() != "" {
			return strings.ToLower(u.Hostname())
		}
	}
	return strings.ToLower(matchHost)
}

// CHK-24: rateLimits.hostBudgets. Each budget is more than 0. Each pair of
// the host name of matchHost and option is unique. A concurrentRequestLimit
// entry has an integer budget and a bare host name as matchHost (Renovate:
// "Use an exact host for matchHost", Spec 6.7). No entry has an empty
// matchHost. A maxRequestsPerSecond entry has
// an integer budget while FractionalRequestsPerSecond is false (Spec 6.7).
// Design choice: M2 Q-52 and Q-62.
func chk24(in *checkInput) []Problem {
	var out []Problem
	seen := map[[2]string]int{}
	for i, b := range in.cfg.RateLimits.HostBudgets {
		base := fmt.Sprintf("rateLimits.hostBudgets[%d]", i)
		host := MatchHostName(b.MatchHost)
		key := [2]string{host, b.Option}
		if first, dup := seen[key]; dup {
			out = append(out, problem(base+".matchHost", "the host %s and the option %s are already in rateLimits.hostBudgets[%d]; each pair is unique", key[0], b.Option, first))
		} else {
			seen[key] = i
		}
		// The required tag accepts an empty string. Renovate applies a host
		// rule without a host to every host of the job (Spec 6.7).
		if host == "" {
			out = append(out, problem(base+".matchHost", "must name a host (Spec 6.7)"))
		}
		// The min tag refuses a negative budget; 0 passes it.
		if b.Budget == 0 {
			out = append(out, problem(base+".budget", "must be more than 0"))
		}
		integer := b.Budget == math.Trunc(b.Budget)
		switch b.Option {
		case "concurrentRequestLimit":
			if !integer {
				out = append(out, problem(base+".budget", "concurrentRequestLimit needs an integer budget, got %v", b.Budget))
			}
			// dnsNameProblem refuses a URL, a port, a path, a glob and upper
			// case; the empty value has its own line above.
			if host != "" && dnsNameProblem(b.MatchHost) != "" {
				out = append(out, problem(base+".matchHost", "concurrentRequestLimit needs an exact host, not %s (Spec 6.7)", shown(b.MatchHost)))
			}
		case "maxRequestsPerSecond":
			if !integer && !FractionalRequestsPerSecond {
				out = append(out, problem(base+".budget", "maxRequestsPerSecond needs an integer budget until the fractional test SP-19 passes on the pinned CLI, got %v (Spec 6.7)", b.Budget))
			}
		}
	}
	return out
}

// CHK-25: a queue that a pool with dryRun: full lists is not served by a
// pool without dryRun. A pool with all serves every queue. Else a job of
// that queue can run as a real run or as a dry run, by the pool that claims
// it first (Spec 9.2 pools[].dryRun). Design choice: M2 Q-78.
func chk25(in *checkInput) []Problem {
	var out []Problem
	pools := in.cfg.Pools
	for i, p := range pools {
		if p.DryRun == "" {
			continue
		}
		for j, q := range p.Queues {
			for _, n := range pools {
				if n.DryRun != "" || !(q == QueueAll || n.PoolServes(q)) {
					continue
				}
				out = append(out, problem(fmt.Sprintf("pools[%d].queues[%d]", i, j),
					"queue %q of the dry-run pool %q is also served by the pool %q without dryRun", q, p.Name, n.Name))
				break
			}
		}
	}
	return out
}
