package model

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// specDDL reads the DDL of Spec 3.2 from the specification in the repository.
func specDDL(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../docs/specification/03-data-model.md")
	if err != nil {
		t.Fatalf("read Spec 3.2: %v", err)
	}
	return string(b)
}

func strs[T ~string](list []T) []string {
	out := make([]string, len(list))
	for i, v := range list {
		out[i] = string(v)
	}
	return out
}

// TestCheckListsMatchSpec: each closed set has exactly the values and the
// order of its CHECK list in the DDL of Spec 3.2 (Spec 3.2.1; Spec 3.2.6
// column rule: the CHECK lists of job_attempt and job_history must have the
// values of Spec 5.9.2).
func TestCheckListsMatchSpec(t *testing.T) {
	ddl := specDDL(t)
	cases := []struct {
		name   string
		anchor string // text of the DDL up to the opening bracket of the list
		got    []string
	}{
		{"job.reason", "reason           text        NOT NULL CHECK (reason IN (", strs(Reasons)},
		{"job.state", "CHECK (state IN ('pending', 'claimed'", strs(JobStates)},
		{"job.size_class", "size_class       text        CHECK (size_class IN (", strs(SizeClasses)},
		{"job_attempt.outcome", "outcome       text        CHECK (outcome IN (", strs(Outcomes)},
		{"job_history.outcome", "outcome           text        NOT NULL CHECK (outcome IN (", strs(Outcomes)},
		{"job_history.termination", "termination       text        NOT NULL CHECK (termination IN (", strs(Terminations)},
		{"job_attempt.flags", "flags         text[]      NOT NULL DEFAULT '{}'\n        CHECK (flags <@ ARRAY[", strs(Flags)},
		{"job_history.flags", "flags             text[]      NOT NULL DEFAULT '{}'\n        CHECK (flags <@ ARRAY[", strs(Flags)},
		{"job_cancel.reason", "CHECK (reason IN ('user'", strs(CancelRequestReasons)},
		{"repo.status", "CHECK (status IN ('new'", strs(RepoStatuses)},
		{"repo.state", "CHECK (state IN ('installed'", strs(RepoStates)},
		{"repo.disabled_reason", "CHECK (disabled_reason IN (", strs(DisabledReasons)},
		{"platform.type", "CHECK (type IN ('github'", strs(PlatformKinds)},
		{"task.executor", "CHECK (executor IN (", strs(TaskExecutors)},
		{"task.type", "CHECK (type IN ('internal'", strs(TaskTypes)},
		{"task.state", "CHECK (state IN ('pending', 'running'))", strs(TaskStates)},
		{"task_history.result", "CHECK (result IN ('success', 'failed'", strs(TaskResults)},
		{"webhook_inbox.result", "CHECK (result IN ('mapped'", strs(InboxResults)},
		{"pool_check.state", "CHECK (state IN ('pending', 'running', 'passed'", strs(PoolCheckStates)},
	}
	quoted := regexp.MustCompile(`'([^']*)'`)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			i := strings.Index(ddl, c.anchor)
			if i < 0 {
				t.Fatalf("anchor %q not in Spec 3.2", c.anchor)
			}
			// The list starts after "IN (" or "ARRAY[" and ends at the first ")" or "]".
			rest := ddl[i:]
			open := strings.Index(rest, " IN (") + len(" IN (")
			if j := strings.Index(rest, "ARRAY["); j >= 0 && j < open {
				open = j + len("ARRAY[")
			}
			rest = rest[open:]
			var want []string
			for _, m := range quoted.FindAllStringSubmatch(rest[:strings.IndexAny(rest, ")]")], -1) {
				want = append(want, m[1])
			}
			if !slices.Equal(c.got, want) {
				t.Errorf("Go values %v, Spec 3.2 CHECK list %v", c.got, want)
			}
		})
	}
}

// TestValid: each listed value is valid; other strings, the empty string and
// a value in another letter case are not (Spec 3.2.1 closed sets).
func TestValid(t *testing.T) {
	type set struct {
		name   string
		values []string
		valid  func(string) bool
	}
	sets := []set{
		{"JobState", strs(JobStates), func(s string) bool { return JobState(s).Valid() }},
		{"Reason", strs(Reasons), func(s string) bool { return Reason(s).Valid() }},
		{"Outcome", strs(Outcomes), func(s string) bool { return Outcome(s).Valid() }},
		{"Flag", strs(Flags), func(s string) bool { return Flag(s).Valid() }},
		{"Termination", strs(Terminations), func(s string) bool { return Termination(s).Valid() }},
		{"CancelRequestReason", strs(CancelRequestReasons), func(s string) bool { return CancelRequestReason(s).Valid() }},
		{"CancelReason", strs(CancelReasons), func(s string) bool { return CancelReason(s).Valid() }},
		{"RepoStatus", strs(RepoStatuses), func(s string) bool { return RepoStatus(s).Valid() }},
		{"RepoState", strs(RepoStates), func(s string) bool { return RepoState(s).Valid() }},
		{"DisabledReason", strs(DisabledReasons), func(s string) bool { return DisabledReason(s).Valid() }},
		{"PlatformKind", strs(PlatformKinds), func(s string) bool { return PlatformKind(s).Valid() }},
		{"SizeClass", strs(SizeClasses), func(s string) bool { return SizeClass(s).Valid() }},
		{"TrustTier", strs(TrustTiers), func(s string) bool { return TrustTier(s).Valid() }},
		{"TaskAction", strs(TaskActions), func(s string) bool { return TaskAction(s).Valid() }},
		{"TaskType", strs(TaskTypes), func(s string) bool { return TaskType(s).Valid() }},
		{"TaskExecutor", strs(TaskExecutors), func(s string) bool { return TaskExecutor(s).Valid() }},
		{"TaskState", strs(TaskStates), func(s string) bool { return TaskState(s).Valid() }},
		{"TaskResult", strs(TaskResults), func(s string) bool { return TaskResult(s).Valid() }},
		{"PoolCheckState", strs(PoolCheckStates), func(s string) bool { return PoolCheckState(s).Valid() }},
		{"InboxResult", strs(InboxResults), func(s string) bool { return InboxResult(s).Valid() }},
		{"JobScheduler", strs(JobSchedulers), func(s string) bool { return JobScheduler(s).Valid() }},
	}
	for _, s := range sets {
		t.Run(s.name, func(t *testing.T) {
			seen := map[string]bool{}
			for _, v := range s.values {
				if seen[v] {
					t.Errorf("duplicate value %q", v)
				}
				seen[v] = true
				if !s.valid(v) {
					t.Errorf("%q not valid", v)
				}
				if up := strings.ToUpper(v); up != v && s.valid(up) {
					t.Errorf("%q valid in upper case", up)
				}
			}
			for _, bad := range []string{"", "x-not-a-value", " pending"} {
				if s.valid(bad) {
					t.Errorf("%q valid", bad)
				}
			}
		})
	}
}

// TestReasonPriorities: the 23 reasons and the numbers of Spec 4.6 (ADR-021, EE-033).
func TestReasonPriorities(t *testing.T) {
	if len(Reasons) != 23 {
		t.Fatalf("%d reasons, Spec 4.6 has 23", len(Reasons))
	}
	want := map[Reason]int{
		"api-request": 130, "web-ui": 130, "rebase-request": 120, "dependency-dashboard": 110,
		"onboarding-update": 100, "pr-update": 90, "remediate": 85, "closed-pr-rename": 80,
		"manual-pr-merge": 70, "repositories-added": 60, "repositories-added-sync": 60,
		"installed": 50, "unsuspend": 50, "main-commit": 40, "renovate-config-commit": 40,
		"automerge": 30, "package-api-request": 25, "manual-pr-close": 20, "hourly": 10,
		"schedule-hot": 10, "schedule-cold": 10, "schedule-capped": 10, "schedule-all": 10,
	}
	for _, r := range Reasons {
		if got := r.BasePriority(); got != want[r] {
			t.Errorf("%s: priority %d, want %d", r, got, want[r])
		}
	}
	if Reason("nope").BasePriority() != 0 {
		t.Error("unknown reason has a priority")
	}
}

// TestReasonMetricQueueType: the column "Metric queue type" of Spec 4.6 (EE-035).
func TestReasonMetricQueueType(t *testing.T) {
	cases := map[Reason]string{
		ReasonHourly: "schedule-hot", ReasonScheduleHot: "schedule-hot", ReasonScheduleCold: "schedule-cold",
		ReasonScheduleCapped: "schedule-capped", ReasonScheduleAll: "schedule-all",
		ReasonAPIRequest: "requested", ReasonAutomerge: "requested", ReasonRemediate: "requested",
		ReasonPackageAPIRequest: "requested",
	}
	for r, want := range cases {
		if got := r.MetricQueueType(); got != want {
			t.Errorf("%s: %q, want %q", r, got, want)
		}
	}
}

// TestEffectivePriority: the formula of Spec 4.6.
func TestEffectivePriority(t *testing.T) {
	cases := []struct {
		name   string
		r      Reason
		base   int
		offset int
		vuln   bool
		want   int
	}{
		{"base only", ReasonPRUpdate, 90, 0, false, 90},
		{"rule offset", ReasonPRUpdate, 90, -20, false, 70},
		{"boost on schedule-*", ReasonScheduleCold, 10, 0, true, 15},
		{"no boost on other reasons", ReasonAutomerge, 30, 0, true, 30},
		{"never below 0", ReasonScheduleAll, 10, -50, false, 0},
		{"override base", ReasonAutomerge, 95, 0, false, 95},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := EffectivePriority(c.r, c.base, c.offset, c.vuln); got != c.want {
				t.Errorf("got %d, want %d", got, c.want)
			}
		})
	}
}

// TestParse: the parse helpers accept the set values and refuse others with an error
// (Spec 4.6: an unknown reason in limits.jobPriorities stops the start).
func TestParse(t *testing.T) {
	if r, err := ParseReason("automerge"); err != nil || r != ReasonAutomerge {
		t.Errorf("ParseReason: %v %v", r, err)
	}
	if _, err := ParseReason("Automerge"); err == nil {
		t.Error("ParseReason accepts another case")
	}
	if _, err := ParseOutcome("worker-failure"); err == nil {
		t.Error("ParseOutcome accepts a termination value")
	}
	if k, err := ParsePlatformKind("bitbucket-server"); err != nil || k != PlatformBitbucketServer {
		t.Errorf("ParsePlatformKind: %v %v", k, err)
	}
	if _, err := ParsePlatformKind("gitea"); err == nil {
		t.Error("ParsePlatformKind accepts gitea (Spec 4.1.6)")
	}
	if c, err := ParseSizeClass("l"); err != nil || c != SizeL {
		t.Errorf("ParseSizeClass: %v %v", c, err)
	}
	if _, err := ParseSizeClass("xl"); err == nil {
		t.Error("ParseSizeClass accepts xl")
	}
}

// TestOutcomeTable: the columns of the table of Spec 5.9.2.
func TestOutcomeTable(t *testing.T) {
	cases := []struct {
		o       Outcome
		term    Termination
		errName string
		retries int
	}{
		{OutcomeSuccess, TerminationSuccess, "", 0},
		{OutcomeCLIError, TerminationCLIError, "", 0},
		{OutcomeUnknownError, TerminationUnknownError, "", 0},
		{OutcomeTimeout, TerminationTimeout, "", 0},
		{OutcomeKernelOutOfMemory, TerminationCLIError, "kernel-out-of-memory", 0},
		{OutcomeResourceLimit, TerminationCLIError, "resource-limit", 0},
		{OutcomeInfraFailure, TerminationWorkerFailure, "infra-failure", 1},
		{OutcomeAccessTokenError, TerminationAccessTokenError, "", 1},
		{OutcomeCancelled, TerminationPurged, "cancelled", 0},
		{OutcomePurged, TerminationPurged, "purged", 0},
	}
	if len(cases) != len(Outcomes) {
		t.Fatalf("table has %d rows, %d outcomes", len(cases), len(Outcomes))
	}
	for _, c := range cases {
		t.Run(string(c.o), func(t *testing.T) {
			if got := c.o.Termination(); got != c.term {
				t.Errorf("termination %q, want %q", got, c.term)
			}
			if got := c.o.ErrName(); got != c.errName {
				t.Errorf("err.name %q, want %q", got, c.errName)
			}
			if got := c.o.Retries(); got != c.retries {
				t.Errorf("retries %d, want %d", got, c.retries)
			}
		})
	}
	if Outcome("x").Termination() != "" {
		t.Error("unknown outcome has a termination")
	}
	// U-09: Plumbline never sets error-fetching-new-job.
	if Termination("error-fetching-new-job").Valid() {
		t.Error("error-fetching-new-job is valid")
	}
}

// TestRepoStatusEE: Spec 5.9.5 RepositoryStatus view of the internal values.
func TestRepoStatusEE(t *testing.T) {
	for _, s := range RepoStatuses {
		want := s
		switch s {
		case RepoStatusNew:
			want = RepoStatusUnknown
		case RepoStatusKernelOutOfMemory:
			want = RepoStatusResourceLimit
		}
		if got := s.EEStatus(); got != want {
			t.Errorf("%s: EE %s, want %s", s, got, want)
		}
	}
}

// TestJobStateActive: claimed, starting, running and finishing are active (ADR-004),
// and the EE ActiveJobStatus of Spec 5.9.5.
func TestJobStateActive(t *testing.T) {
	for _, s := range JobStates {
		wantActive := s != JobPending
		if s.Active() != wantActive {
			t.Errorf("%s: Active %v", s, s.Active())
		}
		wantEE := "running"
		if s == JobPending {
			wantEE = "pending"
		}
		if got := s.ActiveJobStatus(); got != wantEE {
			t.Errorf("%s: ActiveJobStatus %q, want %q", s, got, wantEE)
		}
	}
	if JobState("done").Active() {
		t.Error("unknown state is active")
	}
}

// TestJobID: the job ID is the lower-case canonical uuid (Spec 3.2.1, EE-096, Spec 5.1.7).
func TestJobID(t *testing.T) {
	id := NewJobID()
	if !id.Valid() {
		t.Fatalf("NewJobID %q not valid", id)
	}
	if id.UUID().String() != id.String() {
		t.Error("UUID round trip")
	}
	cases := []struct {
		in   string
		want JobID
		ok   bool
	}{
		{"0F8FAD5B-D9CB-469F-A165-70867728950E", "0f8fad5b-d9cb-469f-a165-70867728950e", true},
		{"0f8fad5b-d9cb-469f-a165-70867728950e", "0f8fad5b-d9cb-469f-a165-70867728950e", true},
		{"0f8fad5bd9cb469fa16570867728950e", "", false},
		{"{0f8fad5b-d9cb-469f-a165-70867728950e}", "", false},
		{"urn:uuid:0f8fad5b-d9cb-469f-a165-70867728950e", "", false},
		{"0f8fad5b-d9cb-469f-a165-70867728950z", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, err := ParseJobID(c.in)
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("ParseJobID(%q) = %q, %v", c.in, got, err)
		}
	}
	if JobID("0F8FAD5B-D9CB-469F-A165-70867728950E").Valid() {
		t.Error("upper-case ID is valid")
	}
	u := uuid.MustParse("0f8fad5b-d9cb-469f-a165-70867728950e")
	if JobIDFromUUID(u) != "0f8fad5b-d9cb-469f-a165-70867728950e" {
		t.Error("JobIDFromUUID")
	}
}

// TestValidRepoName: Spec 4.5.2 step 2 and the CHECK of repo.full_name (Spec 3.2.4).
func TestValidRepoName(t *testing.T) {
	cases := []struct {
		name   string
		nested bool
		want   bool
	}{
		{"coderpunch/h3xinfra-apps", false, true},
		{"Org.Name/repo_1", false, true},
		{"a/b/c", false, false},
		{"a/b/c", true, true},
		{"infrastructure/renovate/api", true, true},
		{"single", false, false},
		{"single", true, false},
		{"org/..", false, false},
		{"./repo", false, false},
		{"org/./repo", true, false},
		{"org/..x", false, true},
		{"org/re po", false, false},
		{"org//repo", true, false},
		{"/org/repo", true, false},
		{"org/repo/", true, false},
	}
	for _, c := range cases {
		if got := ValidRepoName(c.name, c.nested); got != c.want {
			t.Errorf("ValidRepoName(%q, %v) = %v", c.name, c.nested, got)
		}
	}
	if !PlatformGitLab.NestedRepoNames() || PlatformGitHub.NestedRepoNames() || PlatformBitbucketServer.NestedRepoNames() {
		t.Error("NestedRepoNames: only GitLab (Spec 4.5.2 step 2)")
	}
}

// TestValidNames: tenant IDs (Spec 9.2) and queue names (Spec 3.2.5).
func TestValidNames(t *testing.T) {
	for id, want := range map[string]bool{
		"coderpunch": true, "a": true, "a-1": true, "1a": false, "A": false, "": false,
		strings.Repeat("a", 32): true, strings.Repeat("a", 33): false,
	} {
		if ValidTenantID(id) != want {
			t.Errorf("ValidTenantID(%q) != %v", id, want)
		}
	}
	for name, want := range map[string]bool{
		"main": true, "fast_lane-2": true, "all": false, "null": false, "Main": false, "": false,
		strings.Repeat("q", 64): true, strings.Repeat("q", 65): false,
	} {
		if ValidQueueName(name) != want {
			t.Errorf("ValidQueueName(%q) != %v", name, want)
		}
	}
}

// TestCancelReasons: rule 2 of Spec 5.9.3 covers suspend and removed only.
func TestCancelReasons(t *testing.T) {
	for r, want := range map[CancelRequestReason]bool{
		CancelRequestUser: false, CancelRequestSuspend: true, CancelRequestRemoved: true,
	} {
		if r.System() != want {
			t.Errorf("%s: System %v", r, r.System())
		}
	}
}

// TestTrustTierLower: a rule can lower the trust tier, never raise it (Spec 9.2).
func TestTrustTierLower(t *testing.T) {
	cases := []struct{ a, b, want TrustTier }{
		{TrustTrusted, TrustTrusted, TrustTrusted},
		{TrustTrusted, TrustUntrusted, TrustUntrusted},
		{TrustUntrusted, TrustTrusted, TrustUntrusted},
		{TrustUntrusted, TrustUntrusted, TrustUntrusted},
	}
	for _, c := range cases {
		if got := c.a.Lower(c.b); got != c.want {
			t.Errorf("%s.Lower(%s) = %s", c.a, c.b, got)
		}
	}
}

// TestTaskActions: executor and initial priority of each action (Spec 4.10.2).
func TestTaskActions(t *testing.T) {
	cases := []struct {
		a    TaskAction
		exec TaskExecutor
		prio int
	}{
		{"app-sync", "controller", 80}, {"schedule-fire", "controller", 0}, {"purge", "api", 60},
		{"webhook-reconcile", "controller", 30}, {"rollup-repair", "controller", 20},
		{"retention", "controller", 10}, {"log-expire", "api", 10}, {"session-expire", "api", 10},
		{"ingest", "api", 90}, {"remediate-scan", "api", 50}, {"package-fanout", "api", 40},
		{"depot-kv-purge", "controller", 70},
	}
	if len(cases) != len(TaskActions) {
		t.Fatalf("%d cases, %d actions", len(cases), len(TaskActions))
	}
	pattern := regexp.MustCompile(`^[a-z][a-z-]{1,39}$`) // CHECK of task.action (Spec 3.2.7)
	for _, c := range cases {
		if !c.a.Valid() || c.a.Executor() != c.exec || c.a.Priority() != c.prio {
			t.Errorf("%s: valid %v executor %q priority %d", c.a, c.a.Valid(), c.a.Executor(), c.a.Priority())
		}
		if !pattern.MatchString(string(c.a)) {
			t.Errorf("%s does not match the CHECK of task.action", c.a)
		}
	}
	if TaskAction("inbox-map").Valid() {
		t.Error("inbox-map has no task row (Spec 4.10.2)")
	}
}

// TestSchedulers: names of Spec 3.2.8, reasons and status sets of Spec 4.4.1,
// rule names of Spec 4.4.7.
func TestSchedulers(t *testing.T) {
	for _, n := range SchedulerNames {
		if !n.Valid() || !n.Global() {
			t.Errorf("%s: Valid %v Global %v", n, n.Valid(), n.Global())
		}
	}
	names := map[JobScheduler]SchedulerName{"hot": "schedule-hot", "cold": "schedule-cold", "capped": "schedule-capped", "all": "schedule-all"}
	for s, want := range names {
		if s.Name() != want || string(s.Reason()) != string(want) || !s.Reason().Valid() {
			t.Errorf("%s: name %q reason %q", s, s.Name(), s.Reason())
		}
	}
	if JobScheduler("x").Name() != "" || JobScheduler("x").Reason() != "" {
		t.Error("unknown scheduler has a name")
	}
	selects := map[JobScheduler][]RepoStatus{
		"hot":    {"new", "activated"},
		"cold":   {"onboarded", "onboarding", "failed", "unknown"},
		"capped": {"resource-limit", "timeout", "kernel-out-of-memory"},
		"all":    RepoStatuses,
	}
	for s, want := range selects {
		for _, st := range RepoStatuses {
			if got := s.Selects(st); got != slices.Contains(want, st) {
				t.Errorf("%s selects %s: %v", s, st, got)
			}
		}
	}
	if !JobSchedulerAll.Selects(RepoStatusDisabled) {
		t.Error("ALL must select disabled (U-06)")
	}
	if got := JobSchedulerCold.RuleName("apps-hourly"); got != "cold-apps-hourly" || !got.Valid() || got.Global() {
		t.Errorf("RuleName: %q", got)
	}
	long := "a" + strings.Repeat("b", 30) // 31 characters: the longest rule name
	if got := JobSchedulerCapped.RuleName(long); got == "" || !got.Valid() {
		t.Errorf("RuleName of the longest rule %q: %q", long, got)
	}
	for _, bad := range []string{"", "Apps", "1apps", long + "c"} {
		if JobSchedulerHot.RuleName(bad) != "" {
			t.Errorf("RuleName accepts %q", bad)
		}
	}
	if SchedulerName("x").Valid() || SchedulerName("Schedule-hot").Valid() {
		t.Error("SchedulerName pattern")
	}
}

// TestPoolCheckGate: only passed opens the gate config-check (Spec 3.2.8, Spec 5.16).
func TestPoolCheckGate(t *testing.T) {
	for _, s := range PoolCheckStates {
		if s.GateOpen() != (s == PoolCheckPassed) {
			t.Errorf("%s: GateOpen %v", s, s.GateOpen())
		}
	}
}

// TestRepoStatusesForEE: the inverse of EEStatus for the status filter of
// getOrgRepos (Spec 7.3.5; Design choice: M3 Q-41). Each internal value is
// selected by exactly the EE value that EEStatus gives it.
func TestRepoStatusesForEE(t *testing.T) {
	ee := map[RepoStatus]bool{}
	for _, s := range RepoStatuses {
		ee[s.EEStatus()] = true
	}
	for e := range ee {
		list, ok := RepoStatusesForEE(string(e))
		if !ok {
			t.Fatalf("%s: not an EE value", e)
		}
		for _, s := range RepoStatuses {
			if got, want := contains(list, s), s.EEStatus() == e; got != want {
				t.Errorf("filter %s selects %s = %v, want %v", e, s, got, want)
			}
		}
	}
	for _, bad := range []string{"new", "kernel-out-of-memory", "", "Activated"} {
		if _, ok := RepoStatusesForEE(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
	if l, _ := RepoStatusesForEE("unknown"); len(l) != 2 || l[0] != RepoStatusNew {
		t.Errorf("unknown = %v", l)
	}
}
