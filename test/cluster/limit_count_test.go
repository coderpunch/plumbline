//go:build cluster

package cluster

import (
	"reflect"
	"testing"
)

// These tests check the counting rules of MT-09, SP-06, D1 and SP-17 on
// fixed data. They need no cluster:
// go test -tags cluster -run 'TestLimitAnswers|TestD1SecondRequest|TestBotChanges' ./test/cluster/

// TestLimitAnswersCountsEachRetryAfterAnswer: MT-09 (Spec 13.2.10) asks for
// no Retry-After of a host with a documented limit, and SP-06 (Spec 13.2.4)
// records the Retry-After answers of cycle B. The pinned CLI logs one line
// for each answer with a Retry-After header (renovate 45.3.2,
// dist/util/http/retry-after.js, wrapWithRetry and getRetryAfter): "will
// retry" only when it retries; "delay <n> seconds exceeds maxRetryAfter"
// when it gives up on a long delay (Spec 6.6: maxRetryAfter 60 s); "reached
// maximum retries" for the third answer after two retries; "date in the
// past" and "unsupported format" (with the field url) for a header that it
// ignores. Each line is a separate answer, so each line counts once under
// the host of its URL.
func TestLimitAnswersCountsEachRetryAfterAnswer(t *testing.T) {
	msg := func(s string) map[string]any { return map[string]any{"msg": s} }
	tests := []struct {
		name       string
		lines      []map[string]any
		secondary  int
		retryAfter map[string]int
	}{
		{"a retry",
			[]map[string]any{msg("Retry-After: will retry https://rubygems.org/api/v1/versions/rails.json after 3 seconds")},
			0, map[string]int{"rubygems.org": 1}},
		{"a long delay: the CLI gives up without a retry",
			[]map[string]any{msg("Retry-After: delay 21600 seconds exceeds maxRetryAfter 60 seconds for https://registry-1.docker.io/v2/library/node/tags/list?n=10000")},
			0, map[string]int{"registry-1.docker.io": 1}},
		{"two retries and the third answer",
			[]map[string]any{
				msg("Retry-After: will retry https://index.docker.io/v2/library/node/tags/list after 5 seconds"),
				msg("Retry-After: will retry https://index.docker.io/v2/library/node/tags/list after 5 seconds"),
				msg("Retry-After: reached maximum retries (2) for https://index.docker.io/v2/library/node/tags/list"),
			},
			0, map[string]int{"index.docker.io": 3}},
		{"a header that the CLI ignores names the URL in a field",
			[]map[string]any{
				{"msg": "Retry-After: date in the past", "url": "https://rubygems.org/api/v1/gems/rake.json", "retryAfter": "Wed, 21 Oct 2015 07:28:00 GMT"},
				{"msg": "Retry-After: unsupported format", "url": "https://api.github.com/repos/a/b/tags", "retryAfter": "soon"},
			},
			0, map[string]int{"rubygems.org": 1, "api.github.com": 1}},
		{"a 5xx is no Retry-After answer",
			[]map[string]any{{"msg": "Retry-After: unexpected status code 503", "url": "https://rubygems.org/x"}},
			0, map[string]int{}},
		{"a secondary-limit 403 and a retry of GitHub",
			[]map[string]any{
				msg("GitHub failure: secondary rate limit"),
				msg("Retry-After: will retry https://api.github.com/graphql after 60 seconds"),
			},
			1, map[string]int{"api.github.com": 1}},
		{"other lines", []map[string]any{msg("HTTP statistics"), {"level": 20}}, 0, map[string]int{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sec, ra := limitAnswers(tt.lines)
			if sec != tt.secondary || !reflect.DeepEqual(ra, tt.retryAfter) {
				t.Errorf("limitAnswers = %d, %v; want %d, %v", sec, ra, tt.secondary, tt.retryAfter)
			}
		})
	}
}

// TestD1SecondRequest: D1 (Spec 13.2.3) asks that the request of the second
// job is a hit. The test reads plumbline_depot_http_requests_total and the
// upstream final answers of the D1 host on each replica before and after
// the second job, and a HEAD of the original URL on each replica before and
// after it (a HEAD miss is not stored, Spec 6.6). The second request is a
// hit when a replica that held the entry after the first job counts a hit
// result. Else it may be a miss only on a replica that held no entry: that
// replica fetched and then holds the entry ("two times at most", Spec 6.6).
func TestD1SecondRequest(t *testing.T) {
	type rep = d1Replica
	tests := []struct {
		name string
		rs   map[string]d1Replica
		ok   bool
	}{
		{"hit on the replica with the entry",
			map[string]rep{"r0": {had: true, results: map[string]float64{"hit": 1}, hitAfter: true}, "r1": {}}, true},
		{"revalidated on the replica with the entry",
			map[string]rep{"r0": {had: true, results: map[string]float64{"revalidated": 1}, finals: 1, hitAfter: true}}, true},
		{"miss on the other replica, which fetched and stored",
			map[string]rep{"r0": {had: true, hitAfter: true}, "r1": {results: map[string]float64{"miss": 1}, finals: 1, hitAfter: true}}, true},
		{"miss on the replica with the entry: another key",
			map[string]rep{"r0": {had: true, results: map[string]float64{"miss": 1}, finals: 1, hitAfter: true}, "r1": {}}, false},
		{"a hit only on a replica without the entry is not the D1 request",
			map[string]rep{"r0": {had: true, hitAfter: true}, "r1": {results: map[string]float64{"hit": 2}, hitAfter: false}}, false},
		{"miss on the other replica without an upstream fetch",
			map[string]rep{"r0": {had: true, hitAfter: true}, "r1": {results: map[string]float64{"miss": 1}, hitAfter: true}}, false},
		{"miss on the other replica that stores no entry under the original URL",
			map[string]rep{"r0": {had: true, hitAfter: true}, "r1": {results: map[string]float64{"miss": 1}, finals: 1}}, false},
		{"an error on the other replica",
			map[string]rep{"r0": {had: true, hitAfter: true}, "r1": {results: map[string]float64{"error": 1}, finals: 1}}, false},
		{"the second job sent no request of the host",
			map[string]rep{"r0": {had: true, hitAfter: true}, "r1": {}}, false},
		{"the first job stored no entry",
			map[string]rep{"r0": {results: map[string]float64{"miss": 1}, finals: 1, hitAfter: true}, "r1": {}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			how, why := d1SecondRequest(tt.rs)
			if (len(why) == 0) != tt.ok {
				t.Errorf("d1SecondRequest(%v) = %q, %v; want ok %v", tt.rs, how, why, tt.ok)
			}
			if tt.ok && how == "" {
				t.Errorf("d1SecondRequest(%v) gives no record", tt.rs)
			}
		})
	}
}

// TestBotChanges: SP-17 (Spec 13.2.4) asks that the repository shows no
// branch, pull request, issue or status of the Plumbline bot after a job of
// a dryRun: full pool. The sandbox repository can hold bot objects of
// earlier runs, so the test compares two snapshots, and a write to an
// existing bot object counts as well as a new one: a push to a bot branch
// or to the default branch, an edit or a comment of a bot pull request or
// issue (updated_at, comments, state), a commit status or a check run of
// the bot on the head of a bot branch or of the default branch.
func TestBotChanges(t *testing.T) {
	base := func() botState {
		return botState{
			defaultBranch: "main",
			branches:      map[string]string{"main": "m1", "renovate/foo": "f1", "feature": "x1"},
			botBranches:   map[string]bool{"renovate/foo": true},
			items: map[int]botItem{
				7: {pr: true, state: "open", updatedAt: "2026-12-01T10:00:00Z", comments: 1},
				3: {state: "open", updatedAt: "2026-11-30T10:00:00Z", comments: 0}, // the Dependency Dashboard
			},
			statuses: map[string]int{"m1": 0, "f1": 2},
			checks:   map[string][]string{"m1": nil, "f1": {"11 completed success 2026-12-01T10:00:00Z"}},
		}
	}
	tests := []struct {
		name   string
		change func(s *botState)
		want   int
	}{
		{"no write", func(s *botState) {}, 0},
		{"a new bot branch", func(s *botState) { s.branches["renovate/bar"] = "b1"; s.botBranches["renovate/bar"] = true }, 1},
		{"a push to an existing bot branch", func(s *botState) { s.branches["renovate/foo"] = "f2"; s.statuses["f2"] = 0 }, 1},
		{"a deleted bot branch", func(s *botState) { delete(s.branches, "renovate/foo"); delete(s.botBranches, "renovate/foo") }, 1},
		{"a push to the default branch", func(s *botState) { s.branches["main"] = "m2"; s.statuses["m2"] = 0 }, 1},
		{"a push to another branch is no bot write", func(s *botState) { s.branches["feature"] = "x2" }, 0},
		{"a new pull request", func(s *botState) { s.items[8] = botItem{pr: true, state: "open", updatedAt: "2026-12-04T10:00:00Z"} }, 1},
		{"an edit of a bot pull request", func(s *botState) {
			it := s.items[7]
			it.updatedAt = "2026-12-04T10:00:00Z"
			s.items[7] = it
		}, 1},
		{"a comment on the Dependency Dashboard", func(s *botState) {
			it := s.items[3]
			it.comments, it.updatedAt = 1, "2026-12-04T10:00:00Z"
			s.items[3] = it
		}, 1},
		{"a closed bot pull request", func(s *botState) {
			it := s.items[7]
			it.state = "closed"
			s.items[7] = it
		}, 1},
		{"a status on the head of a bot branch", func(s *botState) { s.statuses["f1"] = 3 }, 1},
		{"a status on the head of the default branch", func(s *botState) { s.statuses["m1"] = 1 }, 1},
		{"an updated check run", func(s *botState) { s.checks["f1"] = []string{"11 completed failure 2026-12-04T10:00:00Z"} }, 1},
		{"a new check run", func(s *botState) { s.checks["m1"] = []string{"12 queued  "} }, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			after := base()
			tt.change(&after)
			if got := botChanges(base(), after); len(got) != tt.want {
				t.Errorf("botChanges = %q, want %d changes", got, tt.want)
			}
		})
	}
}
