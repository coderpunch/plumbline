package config

import (
	"fmt"
	"math"
	"net/url"
	"path"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // the binary embeds the zone database (Spec 4.4.4)

	"github.com/coderpunch/plumbline/internal/glob"
)

// validateTags applies the key rules of the struct tags (Spec 9.2): enum,
// pattern, min, max (for a quantity, on its Bytes value); the checks of
// the types URL, Path, Cron, Scheduler and OffOrCron. It walks the whole
// tree, the lists and maps too.
func validateTags(cfg *Config, devMode bool) []Problem {
	w := &tagWalker{devMode: devMode}
	w.walkStruct(reflect.ValueOf(cfg).Elem(), "")
	return w.problems
}

type tagWalker struct {
	devMode  bool
	problems []Problem
}

func (w *tagWalker) fail(path, format string, args ...any) {
	w.problems = append(w.problems, Problem{Path: path, Message: fmt.Sprintf(format, args...)})
}

func (w *tagWalker) walkStruct(v reflect.Value, base string) {
	t := v.Type()
	for i := range t.NumField() {
		f := t.Field(i)
		key := yamlKey(f)
		if !f.IsExported() || key == "" || key == "-" {
			continue
		}
		w.walkValue(v.Field(i), f.Tag, joinPath(base, key))
	}
}

func (w *tagWalker) walkValue(v reflect.Value, tag reflect.StructTag, p string) {
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return
		}
		w.walkValue(v.Elem(), tag, p)
		return
	}
	if tag.Get("optional") == "true" && v.IsZero() {
		return
	}
	switch v.Type() {
	case reflect.TypeOf(URL("")):
		if err := URL(v.String()).check(w.devMode); err != nil {
			w.fail(p, "%v", err)
		}
		return
	case reflect.TypeOf(Path("")):
		if err := Path(v.String()).check(); err != nil {
			w.fail(p, "%v", err)
		}
		return
	case reflect.TypeOf(Cron("")):
		if err := Cron(v.String()).check(); err != nil {
			w.fail(p, "%v", err)
		}
		return
	case reflect.TypeOf(Scheduler("")):
		if err := Scheduler(v.String()).check(); err != nil {
			w.fail(p, "must be off, always or a cron expression: %v", err)
		}
		return
	case reflect.TypeOf(OffOrCron("")):
		if err := OffOrCron(v.String()).check(); err != nil {
			w.fail(p, "%v", err)
		}
		return
	case quantityType:
		// A range tag of a quantity bounds its Bytes value (the byte caps
		// of Spec 7.5); the decoder checked the text.
		w.checkRange(p, tag, float64(Quantity(v.String()).Bytes()), false)
		return
	case renovateConfigType, durationType:
		if v.Type() == durationType {
			w.checkRange(p, tag, float64(v.Int()), true)
		}
		return
	}
	switch v.Kind() {
	case reflect.String:
		w.checkString(p, tag, v.String())
	case reflect.Int:
		w.checkRange(p, tag, float64(v.Int()), false)
	case reflect.Float64:
		w.checkRange(p, tag, v.Float(), false)
	case reflect.Slice:
		for i := range v.Len() {
			w.walkValue(v.Index(i), tag, fmt.Sprintf("%s[%d]", p, i))
		}
	case reflect.Map:
		keys := v.MapKeys()
		sortValues(keys)
		for _, k := range keys {
			w.walkValue(v.MapIndex(k), tag, joinPath(p, k.String()))
		}
	case reflect.Struct:
		w.walkStruct(v, p)
	}
}

func (w *tagWalker) checkString(p string, tag reflect.StructTag, s string) {
	if enum := tag.Get("enum"); enum != "" {
		values := strings.Split(enum, "|")
		if !contains(values, s) {
			w.fail(p, "must be one of %s, got %q", strings.Join(values, ", "), s)
			return
		}
	}
	if pat := tag.Get("pattern"); pat != "" {
		if !compiled(pat).MatchString(s) {
			w.fail(p, "%q does not match %s", s, pat)
		}
	}
}

func (w *tagWalker) checkRange(p string, tag reflect.StructTag, x float64, isDuration bool) {
	// The named check reports the range, with its own message (CHK-06 names
	// the token life); one fault gives one problem line (UT-01).
	if tag.Get("rangecheck") != "" {
		return
	}
	parse := func(s string) float64 {
		if isDuration {
			d, err := time.ParseDuration(s)
			if err != nil {
				panic("config: bad duration tag " + s)
			}
			return float64(d)
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			panic("config: bad range tag " + s)
		}
		return f
	}
	// Spec 9.1 strict numbers: both comparisons below are false for NaN, so
	// NaN is refused here explicitly (defence in depth; the decoders refuse it).
	if math.IsNaN(x) && (tag.Get("min") != "" || tag.Get("max") != "") {
		w.fail(p, "must be a decimal number, got NaN")
		return
	}
	if lo := tag.Get("min"); lo != "" && x < parse(lo) {
		w.fail(p, "must be %s or more, got %s", lo, formatNumber(x, isDuration))
	}
	if hi := tag.Get("max"); hi != "" && x > parse(hi) {
		w.fail(p, "must be %s or less, got %s", hi, formatNumber(x, isDuration))
	}
}

func formatNumber(x float64, isDuration bool) string {
	if isDuration {
		return time.Duration(x).String()
	}
	return strconv.FormatFloat(x, 'f', -1, 64)
}

var (
	patternMu    sync.Mutex
	patternCache = map[string]*regexp.Regexp{}
)

func compiled(pat string) *regexp.Regexp {
	patternMu.Lock()
	defer patternMu.Unlock()
	re, ok := patternCache[pat]
	if !ok {
		re = regexp.MustCompile(pat)
		patternCache[pat] = re
	}
	return re
}

func contains[T comparable](list []T, v T) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func sortValues(keys []reflect.Value) {
	sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
}

// applyDerived sets the defaults that depend on the role or on another key
// (Spec 9.2) and the time zone.
func (l *loader) applyDerived() {
	c := l.cfg
	if !c.IsSet("database.maxConnections") {
		c.Database.MaxConnections = roleMaxConnections[l.opts.Role]
	}
	if !c.IsSet("platform.webUrl") {
		if host, err := DeriveGitHost(string(c.Platform.Endpoint)); err == nil {
			c.Platform.WebURL = URL("https://" + host + "/")
		}
	}
	for i := range c.Pools {
		p := &c.Pools[i]
		base := fmt.Sprintf("pools[%d]", i)
		if !c.IsSet(base + ".class") {
			p.Class = c.Limits.DefaultClass
		}
		if !c.IsSet(base + ".maxConcurrentJobs") {
			p.MaxConcurrentJobs = c.Limits.ClusterMaxJobs
		}
		if !c.IsSet(base + ".jobTimeoutMinutes") {
			p.JobTimeoutMinutes = c.Limits.JobTimeoutMinutes
		}
	}
	// Design choice: the default is derived only from a ui.publicUrl that
	// passes the url check (Spec 9.2), so a bad ui.publicUrl gives one
	// problem line and no second line for a key the user did not set
	// (UT-01, Spec 13.2.5).
	if !c.IsSet("ui.github.redirectUri") && c.UI.PublicURL != "" && c.UI.PublicURL.check(c.Process.DevMode) == nil {
		c.UI.GitHub.RedirectURI = URL(strings.TrimRight(string(c.UI.PublicURL), "/") + "/oauth/github/callback")
	}
	loc, err := time.LoadLocation(c.TimeZone)
	if err != nil || c.TimeZone == "" || c.TimeZone == "Local" {
		l.add("timeZone", "%q is not an IANA time zone name (Spec 4.4.4)", c.TimeZone)
		loc = time.UTC
	}
	c.Location = loc
}

// validateKeys applies the rules of single keys and key groups of Spec 9.2
// that the tags cannot express. The rules across keys of Spec 9.8 are the
// CHK functions.
func (l *loader) validateKeys() {
	c := l.cfg
	// server.leaderLease (Spec 9.2, ADR-005).
	if ll := c.Server.LeaderLease; ll.RenewEvery*2 >= ll.TTL {
		l.add("server.leaderLease.renewEvery", "must be less than half of server.leaderLease.ttl (%s), got %s", ll.TTL, ll.RenewEvery)
	}
	// server.jobApiUrl is the base URL of the job API (Spec 5.2.5 key
	// job-api): the wrapper appends /job/v1/... to it (Spec 5.3.4) and the job
	// API matches these paths exactly (Spec 7.5). An empty path or "/" passes.
	if u, err := url.Parse(string(c.Server.JobAPIURL)); err == nil &&
		((u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "") {
		l.add("server.jobApiUrl", "must have no path, query or fragment (the base URL of the job API), got %q", c.Server.JobAPIURL)
	}
	// database.maxConnections: 1 or more when set; else the role default.
	if c.IsSet("database.maxConnections") && c.Database.MaxConnections < 1 {
		l.add("database.maxConnections", "must be 1 or more, got %d", c.Database.MaxConnections)
	}
	// database.iamAuth is M7 only (EE-093).
	if c.Database.IAMAuth {
		l.add("database.iamAuth", "true stops the start before M7 (EE-093)")
	}
	// sync.autodiscoverFilter (Spec 4.3.1).
	for i, p := range c.Sync.AutodiscoverFilter {
		if err := checkFilterPattern(p); err != nil {
			l.add(fmt.Sprintf("sync.autodiscoverFilter[%d]", i), "%v", err)
		}
	}
	// limits.diskUsage.filter (Spec 9.2, Spec 5.3.5, EE-068).
	for i, f := range c.Limits.DiskUsage.Filter {
		if err := CheckDiskFilter(f); err != nil {
			l.add(fmt.Sprintf("limits.diskUsage.filter[%d]", i), "%v", err)
		}
	}
	l.validateWebhook()
	// Queues (Spec 9.2 queues, Spec 9.6).
	seen := map[string]bool{}
	for i, q := range c.Queues {
		p := fmt.Sprintf("queues[%d].name", i)
		if q.Name == QueueMain || q.Name == QueueAll || q.Name == QueueNull {
			l.add(p, "%q is reserved; main always exists (Spec 9.2)", q.Name)
		}
		if seen[q.Name] {
			l.add(p, "duplicate queue name %q", q.Name)
		}
		seen[q.Name] = true
	}
	// Repository rules (Spec 9.2, Spec 4.3.1).
	for i, r := range c.RepositoryRules {
		base := fmt.Sprintf("repositoryRules[%d]", i)
		if len(r.Match) == 0 {
			l.add(base+".match", "must have at least one entry")
		}
		for j, m := range r.Match {
			if err := checkFilterPattern(m); err != nil {
				l.add(fmt.Sprintf("%s.match[%d]", base, j), "%v", err)
			} else if !isPatternEntry(m) && !isRepoName(m) {
				l.add(fmt.Sprintf("%s.match[%d]", base, j), "%q must be <org>/<repo> or a pattern", m)
			}
		}
	}
	// Tenants (Spec 9.2).
	for i, t := range c.Tenants {
		if len(t.Orgs) == 0 {
			l.add(fmt.Sprintf("tenants[%d].orgs", i), "must have at least one organization")
		}
		for j, o := range t.Orgs {
			if !isOrgName(o) {
				l.add(fmt.Sprintf("tenants[%d].orgs[%d]", i, j), "%q is not an organization name", o)
			}
		}
	}
	// Pools (Spec 9.2).
	for i, p := range c.Pools {
		if len(p.Queues) == 0 {
			l.add(fmt.Sprintf("pools[%d].queues", i), "must have at least one queue")
		}
		// A renovateConfig.dryRun is the CHK-09 fixed-key line (Spec 5.4.1);
		// no second line here (UT-01).
	}
	// depot.http.hosts (Spec 6.6).
	hostSeen := map[string]bool{}
	for i, h := range c.Depot.HTTP.Hosts {
		if hostSeen[h.Host] {
			l.add(fmt.Sprintf("depot.http.hosts[%d].host", i), "duplicate host %q", h.Host)
		}
		hostSeen[h.Host] = true
	}
	l.validateClasses()
	// api.keys (Spec 8.3).
	if k := c.API.Keys; k.DefaultLifetime > k.MaxLifetime {
		l.add("api.keys.defaultLifetime", "must not be more than api.keys.maxLifetime (%s)", k.MaxLifetime)
	}
	// ui.oidc.scopes must contain openid (Spec 9.2).
	if !contains(c.UI.OIDC.Scopes, "openid") {
		l.add("ui.oidc.scopes", "must contain openid")
	}
	// logStore (Spec 9.2, Spec 3.5).
	if c.LogStore.Type == "s3" && c.LogStore.S3.URL == "" {
		l.add("logStore.s3.url", "is required with logStore.type: s3")
	}
	// Warnings (Spec 9.8). Spec 6.7 "Switches": without the snapshots only
	// the low hold has no data; the secondary hold stays.
	if gh := c.RateLimits.GitHub; gh.HoldEnabled && !gh.MonitoringEnabled {
		l.warn("rateLimits.github.holdEnabled", "true with monitoringEnabled: false; the low hold has no data, the secondary hold stays")
	}
	// Design choice (Spec 9.8, Spec 4.11, Spec 13.4.7): the OSV remediate
	// scheduler comes in M5. Until then, remediate.enabled: true starts no
	// scan and no remediate job, so the start says so. The scheduler switch
	// still puts the remediate presets into the configuration check of each
	// pool (Spec 5.16.2 layer 5), and the warning says that too.
	if c.Schedulers.Remediate.Enabled {
		l.warn("schedulers.remediate.enabled", remediateSchedulerBeforeM5)
	}
	for i, t := range c.Tenants {
		if t.Remediate != nil && t.Remediate.Enabled != nil && *t.Remediate.Enabled {
			l.warn(fmt.Sprintf("tenants[%d].remediate.enabled", i), remediateTenantBeforeM5)
		}
	}
	l.warnRateBudgets()
	// Spec 6.6: until M5, each /mc/ path of depot-http gets 404; the loader
	// warns for depot.mergeConfidence.enabled: true (design choice: M2 Q-24).
	if c.Depot.MergeConfidence.Enabled {
		l.warn("depot.mergeConfidence.enabled", "true in a release before milestone M5: the Merge Confidence proxy comes in M5, and until then each /mc/ path of depot-http gets 404 (Spec 6.6, Spec 13.4.7)")
	}
	// Design choice: M3 Q-32. The typed event writers come together in M5;
	// until then no outbox row is written, so a configured sink gets no event.
	if len(c.Events.Sinks) > 0 {
		l.warn("events.sinks", "is not empty in a release before milestone M5: the event writers come in M5, and until then no event reaches a sink (Section 7.9, Section 13.4.7)")
	}
	// Design choice: M3 Q-12. The 5 package operations come in M5; until then
	// they have no route and get a plain 404.
	if c.API.BetaPackagesEnabled {
		l.warn("api.betaPackagesEnabled", "true in a release before milestone M5: the package operations come in M5, and until then they get 404 (Section 7.3.6, Section 13.4.7)")
	}
	declared := map[string]bool{}
	for _, q := range c.Queues {
		declared[q.Name] = true
	}
	for i, p := range c.Pools {
		for j, q := range p.Queues {
			if q != QueueMain && q != QueueAll && !declared[q] {
				l.warn(fmt.Sprintf("pools[%d].queues[%d]", i, j), "queue %q is not main, all or a declared queue; the API can make it later", q)
			}
		}
	}
}

// githubSecondaryConcurrency is the GitHub secondary limit of 100 concurrent
// requests (NFR-RATE-002, Spec 6.7).
const githubSecondaryConcurrency = 100

// warnRateBudgets gives the load warning of NFR-RATE-002 (Spec 6.7
// "Installation scope"): for an installation-scope concurrentRequestLimit
// budget B of api.github.com and C jobs of one installation, the sum of
// max(1, min(16, floor(B / n))) for n from 1 to C must stay at 100 or less.
// C is the largest tenant cap (Spec 9.8 warnings: "for n from 1 to the
// largest tenant cap"; Spec 6.7: "the tenant cap must stay at 9 or less"),
// not bounded by limits.clusterMaxJobs. Design choice: M2 Q-58 (a warning,
// not an error) and Q-50 (the floor of 1).
func (l *loader) warnRateBudgets() {
	c := l.cfg
	jobs := 0
	for _, t := range c.Tenants {
		jobs = max(jobs, t.MaxConcurrentJobs)
	}
	for i, b := range c.RateLimits.HostBudgets {
		if b.Scope != "installation" || b.Option != "concurrentRequestLimit" || MatchHostName(b.MatchHost) != "api.github.com" {
			continue
		}
		sum := 0
		for n := 1; n <= jobs; n++ {
			sum += max(1, min(16, int(b.Budget)/n))
		}
		if sum > githubSecondaryConcurrency {
			l.warn(fmt.Sprintf("rateLimits.hostBudgets[%d].budget", i),
				"with the budget %v and %d jobs of one installation, the jobs can hold %d concurrent requests, more than the GitHub secondary limit of %d (NFR-RATE-002, Spec 6.7); lower the budget or the tenant cap",
				b.Budget, jobs, sum, githubSecondaryConcurrency)
		}
	}
}

func (l *loader) validateWebhook() {
	w := l.cfg.Webhook
	// Plumbline does not offer the literal none (Spec 9.1 port table).
	for i, p := range w.BranchPrefixes {
		if strings.EqualFold(p, "none") {
			l.add(fmt.Sprintf("webhook.branchPrefixes[%d]", i), "the literal none is not offered; the prefixes extend renovate/ (Spec 4.5)")
		}
	}
	// The pattern rules of the prototype (prototype:internal/config/
	// config.go:L331-L339, Spec 4.5.3).
	for i, p := range w.PushExtraPatterns {
		k := fmt.Sprintf("webhook.pushExtraPatterns[%d]", i)
		if strings.Contains(p, "**") {
			l.add(k, "%q: ** is not supported; a pattern without / already matches at any depth", p)
		} else if _, err := path.Match(p, "probe"); err != nil {
			l.add(k, "%q is not a valid glob", p)
		}
	}
	if w.SkipSignatureVerification && !l.cfg.Process.DevMode {
		l.add("webhook.skipSignatureVerification", "true needs PLUMBLINE_DEV_MODE=true (EE-038)")
	}
}

func (l *loader) validateClasses() {
	for name, cl := range l.cfg.Limits.Classes {
		base := "limits.classes." + name
		if name != "s" && name != "m" && name != "l" {
			l.add(base, "unknown size class; the classes are s, m and l (Spec 5.6)")
			continue
		}
		for _, q := range []struct {
			key string
			v   Quantity
		}{
			{"cpuRequest", cl.CPURequest}, {"cpuLimit", cl.CPULimit}, {"memory", cl.Memory},
			{"tmp", cl.Tmp}, {"containerbase", cl.Containerbase},
			{"ephemeralRequest", cl.EphemeralRequest}, {"ephemeralLimit", cl.EphemeralLimit},
		} {
			if q.v == "" {
				l.add(base+"."+q.key, "is required")
			}
		}
		if cl.CPURequest.MilliValue() > cl.CPULimit.MilliValue() {
			l.add(base+".cpuRequest", "must not be more than cpuLimit")
		}
		if cl.EphemeralRequest.Bytes() > cl.EphemeralLimit.Bytes() {
			l.add(base+".ephemeralRequest", "must not be more than ephemeralLimit")
		}
		// The ephemeral limit is larger than the sum of the two sizeLimit
		// values (Spec 5.6.1).
		if cl.EphemeralLimit.Bytes() <= cl.Tmp.Bytes()+cl.Containerbase.Bytes() {
			l.add(base+".ephemeralLimit", "must be larger than tmp + containerbase (Spec 5.6.1)")
		}
		if int64(cl.NodeMaxMemoryMiB)*1024*1024 >= cl.Memory.Bytes() {
			l.add(base+".nodeMaxMemoryMiB", "must be less than memory (Spec 9.2)")
		}
		l.capClass(base, cl, JobClassCap, "the admission cap of a job Pod, class l of Spec 5.6.1")
		if name == "s" {
			// Spec 5.16: the configuration check Pod gets class s.
			l.capClass(base, cl, CheckClassCap, "the admission cap of a configuration check Pod (Spec 5.8.1)")
		}
		// The admission policy requires the init CPU limit (1, Spec 5.6.1)
		// at or below the CPU limit of the main container (Spec 5.8.1).
		if cl.CPULimit != "" && cl.CPULimit.MilliValue() < PrepareCPULimit.MilliValue() {
			l.add(base+".cpuLimit", "must be %s or more: the CPU limit of the init container prepare (Spec 5.6.1, Spec 5.8.1)", PrepareCPULimit)
		}
	}
	for _, name := range []string{"s", "m", "l"} {
		if _, ok := l.cfg.Limits.Classes[name]; !ok {
			l.add("limits.classes."+name, "is required")
		}
	}
}

// ClassCap holds the upper bounds of the admission policy for the values of
// a size class (Spec 5.8.1). The policy is Terraform code, so the bounds
// are fixed; a larger class needs a change of the policy (Spec 5.6.1,
// Spec 9.2).
type ClassCap struct {
	CPULimit, Memory, EphemeralLimit, Tmp, Containerbase Quantity
}

// The caps of Spec 5.8.1, and the fixed CPU limit of the init container
// prepare (Spec 5.6.1). Package jobpod builds the Pods with the same values.
var (
	// JobClassCap: "nothing above class l" for each container, and the
	// sizeLimit caps of the volumes tmp and containerbase.
	JobClassCap = ClassCap{CPULimit: "2", Memory: "8Gi", EphemeralLimit: "24Gi", Tmp: "18Gi", Containerbase: "4Gi"}
	// CheckClassCap: "the limits of class s at most" for a configuration
	// check Pod; the volume caps are those of every Pod.
	CheckClassCap = ClassCap{CPULimit: "1", Memory: "3Gi", EphemeralLimit: "8Gi", Tmp: "18Gi", Containerbase: "4Gi"}

	PrepareCPULimit Quantity = "1"
)

// capClass refuses each value of the class above the cap (Spec 9.2: "The
// admission policy caps each Pod at the l values"). The load thus stops a
// class that every Pod create would fail with an admission denial.
func (l *loader) capClass(base string, cl SizeClass, c ClassCap, what string) {
	for _, q := range []struct {
		key      string
		v, limit Quantity
		cpu      bool
	}{
		{"cpuLimit", cl.CPULimit, c.CPULimit, true}, {"memory", cl.Memory, c.Memory, false},
		{"ephemeralLimit", cl.EphemeralLimit, c.EphemeralLimit, false},
		{"tmp", cl.Tmp, c.Tmp, false}, {"containerbase", cl.Containerbase, c.Containerbase, false},
	} {
		over := q.v.Bytes() > q.limit.Bytes()
		if q.cpu {
			over = q.v.MilliValue() > q.limit.MilliValue()
		}
		if over {
			l.add(base+"."+q.key, "%s is above %s %s", q.v, what, q.limit)
		}
	}
}

var (
	orgNameRe  = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?$`)
	repoNameRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?/[A-Za-z0-9._-]+$`)
)

// Design choice: an organization name is a GitHub login form; a repository
// name is <org>/<repo> with the GitHub character set.
func isOrgName(s string) bool  { return orgNameRe.MatchString(s) }
func isRepoName(s string) bool { return repoNameRe.MatchString(s) }

// isPatternEntry reports a glob or a regular expression in the
// autodiscoverFilter format (Spec 4.3.1).
func isPatternEntry(s string) bool {
	return strings.HasPrefix(s, "!") || strings.HasPrefix(s, "/") || strings.ContainsAny(s, "*?[]{}")
}

// checkFilterPattern checks one pattern of the autodiscoverFilter format
// (Spec 4.3.1): a /RE2/ or /RE2/i value must compile, and each pattern must
// pass glob.Compile, the compiler of App Sync, the schedulers and the inbox
// (Spec 9.8: the load refuses what a later start would refuse).
func checkFilterPattern(p string) error {
	s := strings.TrimPrefix(p, "!")
	if s == "" {
		return fmt.Errorf("empty pattern")
	}
	if !strings.HasPrefix(s, "/") {
		_, err := glob.Compile(p)
		return err
	}
	body := strings.TrimPrefix(s, "/")
	switch {
	case strings.HasSuffix(body, "/i"):
		body = "(?i)" + strings.TrimSuffix(body, "/i")
	case strings.HasSuffix(body, "/"):
		body = strings.TrimSuffix(body, "/")
	default:
		return fmt.Errorf("%q: a regular expression must have the form /<regex>/ or /<regex>/i", p)
	}
	if _, err := regexp.Compile(body); err != nil {
		return fmt.Errorf("%q is not a valid RE2 expression: %v", p, err)
	}
	_, err := glob.Compile(p)
	return err
}

// remediateSchedulerBeforeM5 is the warning text for
// schedulers.remediate.enabled: true before M5 (Spec 9.8, Spec 5.16.2).
const remediateSchedulerBeforeM5 = "true starts no OSV scan and no remediate job in this release: the OSV remediate scheduler comes in milestone M5 (Section 4.11). " +
	"The remediate presets still enter the configuration check and the checksum of each pool (Section 5.16.2), so a preset that the check refuses stops the dispatch of each pool"

// remediateTenantBeforeM5 is the warning text for
// tenants[].remediate.enabled: true before M5 (Spec 9.8). The tenant switch
// changes no check configuration: the tenant preset enters the check through
// the scheduler switch only (Spec 5.16.2).
const remediateTenantBeforeM5 = "true has no effect in this release: the OSV remediate scheduler comes in milestone M5 (Section 4.11)"
