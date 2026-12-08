//go:build cluster

package cluster

import (
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// retryAfterLines are the CLI lines for an answer with a Retry-After header
// that name the URL in the message (renovate 45.3.2,
// dist/util/http/retry-after.js, wrapWithRetry): a retry, a delay above
// maxRetryAfter (the CLI gives up; Spec 6.6), and the third answer after
// two retries (maxRetries 2).
var retryAfterLines = []*regexp.Regexp{
	regexp.MustCompile(`^Retry-After: will retry (\S+) after \S+ seconds$`),
	regexp.MustCompile(`^Retry-After: delay \S+ seconds exceeds maxRetryAfter \S+ seconds for (\S+)$`),
	regexp.MustCompile(`^Retry-After: reached maximum retries \([0-9]+\) for (\S+)$`),
}

// retryAfterIgnored are the CLI lines for a Retry-After header that the CLI
// ignores; they name the URL in the field url (getRetryAfter of the same
// file).
var retryAfterIgnored = map[string]bool{
	"Retry-After: date in the past":   true,
	"Retry-After: unsupported format": true,
}

// retryAfterURL returns the URL of a log line for one answer with a
// Retry-After header. wrapWithRetry calls getRetryAfter once for each
// failed answer, and each answer gives exactly one of these lines; the
// "reached maximum retries" line is the third answer, not a repeat of the
// two "will retry" lines before it. Thus each line counts once.
func retryAfterURL(l map[string]any) (string, bool) {
	msg, _ := l["msg"].(string)
	if retryAfterIgnored[msg] {
		u, _ := l["url"].(string)
		return u, true
	}
	for _, re := range retryAfterLines {
		if m := re.FindStringSubmatch(msg); m != nil {
			return m[1], true
		}
	}
	return "", false
}

// limitAnswers counts the limit answers in the debug log of one job: the
// CLI lines "GitHub failure: secondary rate limit" (renovate/lib/util/http/
// github.ts, a secondary-limit 403) and the answers with a Retry-After
// header by host (retryAfterURL), also those after which the CLI gave up.
func limitAnswers(lines []map[string]any) (secondary int, retryAfter map[string]int) {
	retryAfter = map[string]int{}
	for _, l := range lines {
		msg, _ := l["msg"].(string)
		if msg == "GitHub failure: secondary rate limit" {
			secondary++
		}
		if raw, ok := retryAfterURL(l); ok {
			host := "unknown"
			if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
				host = u.Hostname()
			}
			retryAfter[host]++
		}
	}
	return secondary, retryAfter
}

// limitJobs gives the finished jobs of a time window with the CLI result
// (job_result.cli_result of the newest attempt; Spec 6.7 "Secondary limits":
// rate-limit-exceeded).
const limitJobs = `SELECT jh.id, r.full_name, coalesce(jr.cli_result, '')
  FROM job_history jh
  JOIN repo r ON r.id = jh.repo_id
  LEFT JOIN job_result jr ON jr.job_id = jh.id AND jr.attempt = jh.attempts
 WHERE jh.started_at >= $1 AND jh.started_at < $2
 ORDER BY jh.started_at`

// limitRecord reads the jobs of a window and their limit answers. It logs
// one line for each job with an answer and returns the sums.
func limitRecord(t *testing.T, k kube, a api, start, end time.Time) (jobs, rateLimited, secondary int, retryAfter map[string]int) {
	t.Helper()
	retryAfter = map[string]int{}
	for _, row := range k.psql(t, limitJobs, start.Format(time.RFC3339), end.Format(time.RFC3339)) {
		jobs++
		sec, ra := limitAnswers(a.debugLog(t, row[0]))
		if row[2] == "rate-limit-exceeded" {
			rateLimited++
		}
		secondary += sec
		for h, n := range ra {
			retryAfter[h] += n
		}
		if sec > 0 || len(ra) > 0 || row[2] == "rate-limit-exceeded" {
			t.Logf("job %s %s: cli_result %q, secondary-limit lines %d, Retry-After %v", row[0], row[1], row[2], sec, ra)
		}
	}
	return jobs, rateLimited, secondary, retryAfter
}

// mt09LimitHosts are hosts with a documented limit (NFR-RATE-003, r2 §4).
// Design choice: GitHub, Docker Hub and RubyGems.org (the example of
// NFR-RATE-003), plus each host name of rateLimits.hostBudgets of the
// deployed configuration.
var mt09LimitHosts = []string{"api.github.com", "github.com", "registry-1.docker.io", "auth.docker.io", "index.docker.io", "rubygems.org"}

// TestMT09SafeK checks one step of the safe-K measurement (MT-09,
// NFR-RATE-002, NFR-RATE-003, NFR-SCALE-004). The owner raises the tenant cap
// step by step from 1 to 6 during the normal schedules (Spec 6.10 "Safe
// K"). After each step of H3X_MT09_WINDOW (default 24h) at cap H3X_MT09_CAP,
// the test reads the jobs of the window: no job may have the CLI result
// rate-limit-exceeded or a secondary-limit line, and no job may get a
// Retry-After of a host with a documented limit. The highest cap whose step
// passes is the safe cap; the owner records it (Section 13.3.2).
func TestMT09SafeK(t *testing.T) {
	a, k := newAPI(t), newKube(t)
	v := need(t, envMT09Cap)
	capValue, err := strconv.Atoi(v[envMT09Cap])
	if err != nil || capValue < 1 || capValue > 6 {
		t.Fatalf("%s: %q is not a cap from 1 to 6", envMT09Cap, v[envMT09Cap])
	}
	win, err := time.ParseDuration(getenvDefault(envMT09Window, "24h"))
	if err != nil {
		t.Fatalf("%s: %v", envMT09Window, err)
	}
	_, cfg := k.deployedConfig(t, appsNS)
	var atCap []string
	for _, tn := range cfg.Tenants {
		if tn.MaxConcurrentJobs == capValue {
			atCap = append(atCap, tn.ID)
		}
	}
	if len(atCap) == 0 {
		t.Fatalf("no tenant of the deployed configuration has maxConcurrentJobs %d", capValue)
	}
	limited := map[string]bool{}
	for _, h := range mt09LimitHosts {
		limited[h] = true
	}
	for _, b := range cfg.RateLimits.HostBudgets {
		if u, err := url.Parse(b.MatchHost); err == nil && u.Hostname() != "" {
			limited[u.Hostname()] = true
		} else if b.MatchHost != "" {
			limited[strings.ToLower(b.MatchHost)] = true
		}
	}

	end := time.Now()
	jobs, rl, sec, ra := limitRecord(t, k, a, end.Add(-win), end)
	if jobs == 0 {
		t.Fatalf("no job started in the last %s", win)
	}
	if rl > 0 || sec > 0 {
		t.Errorf("cap %d: %d jobs with rate-limit-exceeded, %d secondary-limit lines", capValue, rl, sec)
	}
	hosts := make([]string, 0, len(ra))
	for h := range ra {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	for _, h := range hosts {
		if limited[h] {
			t.Errorf("cap %d: %d Retry-After answers of %s, a host with a documented limit", capValue, ra[h], h)
		} else {
			t.Logf("cap %d: %d Retry-After answers of %s (no documented limit)", capValue, ra[h], h)
		}
	}
	t.Logf("MT-09 record: cap %d (tenants %v), %d jobs in %s, rate-limit-exceeded %d, secondary-limit lines %d",
		capValue, atCap, jobs, win, rl, sec)
}
