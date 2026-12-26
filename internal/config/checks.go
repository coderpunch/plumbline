package config

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/coderpunch/plumbline/internal/platform"
)

// Check is one rule across keys of Spec 9.8 ("Rules across keys").
type Check struct {
	ID string
	// Roles are the roles that run the check; nil is every role and the
	// check mode. The check mode (RoleCheck) runs the parts of a check that
	// need no secret file and no process environment.
	Roles []Role
	Run   func(in *checkInput) []Problem
}

// checkInput is what a check reads. files holds the content of the secret
// files of the role that CHK-03 read, by path. failed holds the key paths
// that already have a problem from the decoder or the type checks, so a
// check can give no second line for the same fault (UT-01). loader.report
// does this for each value that no check can judge. A check that reads a
// value of another key asks undecided first (loader.undecided): such a key
// keeps a default that no rule judges. A check that looks for a name in
// another list asks unread first (loader.unread), or one of the two flags
// for the names of queues and of tenants[].orgs (Spec 9.8 "Report").
type checkInput struct {
	cfg       *Config
	role      Role
	env       env
	readFile  func(string) ([]byte, error)
	skipFiles bool
	schema    StructureChecker
	files     map[string]string
	failed    map[string]bool
	unread    func(list string) bool
	undecided func(path string) bool
	// queueNamesUnread: loader.queueNamesUnread. tenantOrgsUnread:
	// loader.tenantOrgsUnread.
	queueNamesUnread, tenantOrgsUnread bool
}

func (in *checkInput) devMode() bool { return in.cfg.Process.DevMode }

// apiFiles reports whether CHK-03 reads the secret files of the api role: it
// then has the line of a key with an empty path, and no other check repeats
// it (UT-01).
func (in *checkInput) apiFiles() bool { return in.role == RoleAPI && !in.skipFiles }

// Checks are CHK-01 to CHK-26 of Spec 9.8, in order (CHK-26: ADR-037,
// M3 Q-76, Q-78). Load runs each check
// for its roles and collects all problems into one list.
var Checks = []Check{
	{ID: "CHK-01", Run: chk01},
	{ID: "CHK-02", Run: chk02},
	{ID: "CHK-03", Roles: Roles, Run: chk03},
	{ID: "CHK-04", Roles: []Role{RoleAPI}, Run: chk04},
	{ID: "CHK-05", Roles: []Role{RoleWebhook}, Run: chk05},
	{ID: "CHK-06", Run: chk06},
	{ID: "CHK-07", Run: chk07},
	{ID: "CHK-08", Run: chk08},
	{ID: "CHK-09", Run: chk09},
	{ID: "CHK-10", Run: chk10},
	{ID: "CHK-11", Run: chk11},
	{ID: "CHK-12", Run: chk12},
	{ID: "CHK-13", Run: chk13},
	{ID: "CHK-14", Roles: []Role{RoleWebhook, RoleAPI, RoleCheck}, Run: chk14},
	{ID: "CHK-15", Run: chk15},
	{ID: "CHK-16", Run: chk16},
	{ID: "CHK-17", Roles: Roles, Run: chk17},
	{ID: "CHK-18", Run: chk18},
	{ID: "CHK-19", Run: chk19},
	{ID: "CHK-20", Run: chk20},
	{ID: "CHK-21", Roles: []Role{RoleController}, Run: chk21},
	{ID: "CHK-22", Run: chk22},
	{ID: "CHK-23", Run: chk23},
	{ID: "CHK-24", Run: chk24},
	{ID: "CHK-25", Run: chk25},
	{ID: "CHK-26", Roles: []Role{RoleAPI, RoleCheck}, Run: chk26},
}

func (l *loader) runChecks() {
	in := &checkInput{
		cfg:              l.cfg,
		role:             l.opts.Role,
		env:              l.env,
		readFile:         l.opts.ReadFile,
		skipFiles:        l.opts.SkipSecretFiles,
		schema:           l.opts.RenovateSchema,
		files:            map[string]string{},
		failed:           map[string]bool{},
		unread:           l.unread,
		undecided:        l.undecided,
		queueNamesUnread: l.queueNamesUnread(),
		tenantOrgsUnread: l.tenantOrgsUnread(),
	}
	for _, p := range l.problems {
		if !p.Warning && p.Path != "" {
			in.failed[p.Path] = true
		}
	}
	l.loadHTTPSConfigs()
	for _, c := range Checks {
		if c.Roles != nil && !contains(c.Roles, in.role) {
			continue
		}
		for _, p := range c.Run(in) {
			p.Message = c.ID + ": " + p.Message
			l.report(p)
		}
	}
}

func problem(path, format string, args ...any) Problem {
	return Problem{Path: path, Message: fmt.Sprintf(format, args...)}
}

// CHK-01: schemaVersion is 1.
func chk01(in *checkInput) []Problem {
	if !in.cfg.IsSet("schemaVersion") {
		return []Problem{problem("schemaVersion", "is required and must be 1")}
	}
	if in.cfg.SchemaVersion != 1 {
		return []Problem{problem("schemaVersion", "must be 1, got %d", in.cfg.SchemaVersion)}
	}
	return nil
}

// CHK-02: platform.type is github before M7 (OD-2): gitlab and
// bitbucket-server get the error "platform not available before M7" of Spec
// 4.1.1 (platform.CheckAvailable). platform.endpoint ends with /.
func chk02(in *checkInput) []Problem {
	var out []Problem
	if err := platform.CheckAvailable(platform.Kind(in.cfg.Platform.Type)); err != nil {
		out = append(out, problem("platform.type", "%v", err))
	}
	if !strings.HasSuffix(string(in.cfg.Platform.Endpoint), "/") {
		out = append(out, problem("platform.endpoint", "must end with / (EE-002), got %q", in.cfg.Platform.Endpoint))
	}
	// github.appId is required for github (Spec 9.2) in the roles that use
	// the section github (Spec 9.1). (Design choice: the webhook and
	// depot-http roles do not need it.)
	if in.cfg.Platform.Type == "github" && in.cfg.GitHub.AppID == 0 &&
		(in.role == RoleAPI || in.role == RoleController || in.role == RoleCheck) {
		out = append(out, problem("github.appId", "is required for platform.type github"))
	}
	return out
}

// secretFile is one secret file that a role needs (Spec 9.3).
type secretFile struct {
	key  string // the YAML key
	path Path
	// optional: an absent file is no problem (api.serverSecretFile, Spec 8.2).
	optional bool
}

// roleSecretFiles lists the secret files of the role (Spec 9.3, "Secret
// files"; ADR-013). The tenant files and the Merge Confidence key are read
// by CHK-03 and CHK-16 themselves. A switch that could not be decoded keeps
// its default, and no file is asked for by that default (Spec 9.8
// "Report"): platform.type, depot.kv.enabled and depot.http.enabled have a
// default that asks for a file.
func roleSecretFiles(c *Config, role Role, undecided func(string) bool) []secretFile {
	var out []secretFile
	add := func(key string, p Path) { out = append(out, secretFile{key: key, path: p}) }
	switch role {
	case RoleController:
		if c.Platform.Type == "github" && !undecided("platform.type") {
			add("github.appKeyFile", c.GitHub.AppKeyFile)
		}
		if c.Depot.KV.Enabled && !undecided("depot.kv.enabled") {
			add("depot.kv.adminPasswordFile", c.Depot.KV.AdminPasswordFile)
		}
		for _, f := range []secretFile{
			{key: "github.githubComTokenFile", path: c.GitHub.GitHubComTokenFile},
			{key: "gitlab.patFile", path: c.GitLab.PATFile},
			{key: "bitbucket.patFile", path: c.Bitbucket.PATFile},
			{key: "webhook.adminTokenFile", path: c.Webhook.AdminTokenFile},
		} {
			if f.path != "" {
				out = append(out, f)
			}
		}
	case RoleWebhook:
		add("webhook.secretFile", c.Webhook.SecretFile)
	case RoleAPI:
		out = append(out, secretFile{key: "api.serverSecretFile", path: c.API.ServerSecretFile, optional: true})
		if len(c.UI.SignInModes) > 0 {
			add("ui.sessionKeyFile", c.UI.SessionKeyFile)
			add("ui.encryptionKeyFile", c.UI.EncryptionKeyFile)
		}
		if contains(c.UI.SignInModes, "oidc") {
			add("ui.oidc.clientSecretFile", c.UI.OIDC.ClientSecretFile)
		}
		if contains(c.UI.SignInModes, "github") || (len(c.UI.SignInModes) > 0 && c.UI.GitHub.ClientID != "") {
			add("ui.github.clientSecretFile", c.UI.GitHub.ClientSecretFile)
		}
		if c.Depot.HTTP.Enabled && !undecided("depot.http.enabled") {
			add("depot.http.adminTokenFile", c.Depot.HTTP.AdminTokenFile)
		}
		// Design choice: M3 Q-75. The api role builds the s3 store and reads
		// the S3 key files whenever logStore.s3.url is set, so that old logs
		// stay readable after a change of logStore.type. The files are
		// required for type s3 and optional otherwise.
		if c.LogStore.S3.URL != "" {
			optional := c.LogStore.Type != "s3"
			out = append(out,
				secretFile{key: "logStore.s3.accessKeyIdFile", path: c.LogStore.S3.AccessKeyIDFile, optional: optional},
				secretFile{key: "logStore.s3.secretAccessKeyFile", path: c.LogStore.S3.SecretAccessKeyFile, optional: optional})
		}
		if contains(c.Events.Sinks, "http") {
			add("events.http.hmacSecretFile", c.Events.HTTP.HMACSecretFile)
		}
		if contains(c.Events.Sinks, "kafka") {
			// Spec 7.9, Spec 9.3 "Kafka files": each file:// value is read
			// once at start; CHK-03 checks that each ssl.*.location path is
			// readable (M5 Q-48). A value of a bad form is CHK-15's.
			for _, km := range kafkaMaps(c.Events.Kafka) {
				for _, name := range sortedKeys(km.m) {
					key, ok := LookupKafkaKey(km.topic, name)
					if !ok {
						continue
					}
					v := km.m[name]
					switch {
					case key.Location && path.IsAbs(v):
						add(km.path+"."+name, Path(v))
					case !key.Location && strings.HasPrefix(v, kafkaFilePrefix) && path.IsAbs(strings.TrimPrefix(v, kafkaFilePrefix)):
						add(km.path+"."+name, Path(strings.TrimPrefix(v, kafkaFilePrefix)))
					}
				}
			}
		}
	case RoleDepotHTTP:
		add("depot.http.adminTokenFile", c.Depot.HTTP.AdminTokenFile)
	}
	return out
}

// CHK-03: the role has each secret file that it needs (Spec 9.3). The file
// is not empty. The controller also reads the tenant files.
func chk03(in *checkInput) []Problem {
	if in.skipFiles {
		return nil
	}
	var out []Problem
	c := in.cfg
	for _, f := range roleSecretFiles(c, in.role, in.undecided) {
		s, err := readSecretFile(in.readFile, string(f.path))
		if err != nil {
			if f.optional && isNotExist(in.readFile, string(f.path)) {
				continue
			}
			out = append(out, problem(f.key, "the role %s needs this secret file: %v", in.role, err))
			continue
		}
		in.files[string(f.path)] = s
	}
	sec := &c.Secrets
	if s, ok := in.files[string(c.GitHub.AppKeyFile)]; ok && in.role == RoleController {
		key, err := ParsePrivateKey([]byte(s))
		if err != nil {
			out = append(out, problem("github.appKeyFile", "%v", err))
		}
		sec.GitHubAppKey = key
	}
	get := func(p Path) Secret { return NewSecret(in.files[string(p)]) }
	switch in.role {
	case RoleController:
		sec.ValkeyAdminPassword = get(c.Depot.KV.AdminPasswordFile)
		sec.GitHubComToken = get(c.GitHub.GitHubComTokenFile)
		sec.GitLabPAT = get(c.GitLab.PATFile)
		sec.BitbucketPAT = get(c.Bitbucket.PATFile)
		sec.WebhookAdminToken = get(c.Webhook.AdminTokenFile)
		sec.Tenants = map[string]*TenantSecrets{}
		for i, t := range c.Tenants {
			ts, ps := ReadTenantSecrets(t, fmt.Sprintf("tenants[%d]", i), in.readFile)
			out = append(out, ps...)
			sec.Tenants[t.ID] = ts
		}
		sec.RuleHostRules = map[int][]HostRule{}
		for i, r := range c.RepositoryRules {
			for j, p := range r.HostRulesFiles {
				rules, err := readRuleHostRules(p, in.readFile)
				if err != nil {
					out = append(out, problem(fmt.Sprintf("repositoryRules[%d].hostRulesFiles[%d]", i, j), "%v", err))
					continue
				}
				sec.RuleHostRules[i] = append(sec.RuleHostRules[i], rules...)
			}
		}
	case RoleAPI:
		sec.OIDCClientSecret = get(c.UI.OIDC.ClientSecretFile)
		sec.GitHubOAuthClientSecret = get(c.UI.GitHub.ClientSecretFile)
		sec.DepotHTTPAdminToken = get(c.Depot.HTTP.AdminTokenFile)
		sec.S3AccessKeyID = get(c.LogStore.S3.AccessKeyIDFile)
		sec.S3SecretAccessKey = get(c.LogStore.S3.SecretAccessKeyFile)
		sec.EventsHTTPHMACSecret = get(c.Events.HTTP.HMACSecretFile)
		if contains(c.Events.Sinks, "kafka") {
			sec.Kafka = resolveKafkaMaps(c.Events.Kafka, in.files, in.failed)
		}
	case RoleDepotHTTP:
		sec.DepotHTTPAdminToken = get(c.Depot.HTTP.AdminTokenFile)
	}
	// depot-http admin token: one or two lines of 32 bytes or more (Spec 9.3,
	// ADR-034).
	if s, ok := in.files[string(c.Depot.HTTP.AdminTokenFile)]; ok && (in.role == RoleAPI || in.role == RoleDepotHTTP) {
		if msg := checkSecretLines(s, 2, 32); msg != "" {
			out = append(out, problem("depot.http.adminTokenFile", "%s", msg))
		}
	}
	return out
}

func isNotExist(readFile func(string) ([]byte, error), path string) bool {
	_, err := readFile(path)
	return errors.Is(err, fs.ErrNotExist)
}

// checkSecretLines checks a file of up to maxLines lines, each of minBytes
// bytes or more. It returns "" or a message without the content.
func checkSecretLines(s string, maxLines, minBytes int) string {
	lines, err := splitSecretLines(s, maxLines)
	if err != nil {
		return err.Error()
	}
	for i, l := range lines {
		if len(l) < minBytes {
			return fmt.Sprintf("line %d has %d bytes; each line needs %d bytes or more", i+1, len(l), minBytes)
		}
	}
	return ""
}

// ServerSecretMinBytes is the length rule of the server API secret (Spec 8.2).
const ServerSecretMinBytes = 32

// serverSecretDefaults are the public values that stop the start (Spec 8.2):
// the EE chart default, the EE webhook secret default and the OpenAPI example.
var serverSecretDefaults = []string{"abc123", "renovate", "renovate-api-secret"}

// CheckServerSecret applies the start checks of Spec 8.2 to one line of the
// server API secret file. CHK-04 uses it at start (ST-04), and the REST
// scheme of internal/restapi/auth uses it again, so that a weak value can
// never authenticate. The error never holds the value.
func CheckServerSecret(line string) error {
	if contains(serverSecretDefaults, line) {
		return errors.New("is a known default value of Spec 8.2")
	}
	if len(line) < ServerSecretMinBytes {
		return fmt.Errorf("has %d bytes; each secret needs %d bytes or more", len(line), ServerSecretMinBytes)
	}
	return nil
}

// CHK-04: api.serverSecretFile, if present: one or two lines; each line 32
// bytes or more; not abc123, renovate or renovate-api-secret (Spec 8.2).
func chk04(in *checkInput) []Problem {
	s, ok := in.files[string(in.cfg.API.ServerSecretFile)]
	if !ok {
		return nil
	}
	lines, err := splitSecretLines(s, 2)
	if err != nil {
		return []Problem{problem("api.serverSecretFile", "%v", err)}
	}
	var out []Problem
	for i, l := range lines {
		if err := CheckServerSecret(l); err != nil {
			out = append(out, problem("api.serverSecretFile", "line %d %v", i+1, err))
		}
	}
	if len(out) == 0 {
		in.cfg.Secrets.APIServerSecret = NewSecret(strings.Join(lines, "\n"))
	}
	return out
}

// CHK-05: webhook.secretFile: 32 bytes or more; not renovate (EE-038).
func chk05(in *checkInput) []Problem {
	s, ok := in.files[string(in.cfg.Webhook.SecretFile)]
	if !ok {
		return nil
	}
	switch {
	case s == "renovate":
		return []Problem{problem("webhook.secretFile", "the EE default renovate stops the start (EE-038)")}
	case len(s) < 32:
		return []Problem{problem("webhook.secretFile", "has %d bytes; the webhook secret needs 32 bytes or more", len(s))}
	}
	in.cfg.Secrets.WebhookSecret = NewSecret(s)
	return nil
}

const timeoutMessage = "must be from 1 to 50 minutes, got %d: the job token lives 1 hour, and 3600 s - %d s maxPending - 300 s margin bounds the timeout (ADR-008, Q9, Spec 5.6.3)"

// Token life arithmetic of Spec 5.6.3 (ADR-008).
const (
	jobTokenLifeSeconds   = 3600
	jobTokenMarginSeconds = 300
)

// CHK-06: limits.jobTimeoutMinutes, pools[].jobTimeoutMinutes and
// repositoryRules[].jobTimeoutMinutes from 1 to 50.
//
// Design choice: CHK-06 also refuses a limits.maxPending for which
// maxPending + 60 x the largest jobTimeoutMinutes + the 300 s margin is more
// than the token life of 3600 s. With such a value, check 4 of Spec 5.5.2
// refuses every minted token (the GitHub client requires a token life of
// activeDeadlineSeconds + maxPending), and no job can start. Spec 5.6.3
// gives the bound for the default maxPending only.
func chk06(in *checkInput) []Problem {
	var out []Problem
	ok := func(n int) bool { return n >= 1 && n <= 50 }
	c := in.cfg
	pending := int64(math.Ceil(c.Limits.MaxPending.Seconds()))
	longest, longestPath := 0, ""
	check := func(path string, n int) {
		if !ok(n) {
			out = append(out, problem(path, timeoutMessage, n, pending))
			return
		}
		if n > longest {
			longest, longestPath = n, path
		}
	}
	check("limits.jobTimeoutMinutes", c.Limits.JobTimeoutMinutes)
	for i, p := range c.Pools {
		if c.IsSet(fmt.Sprintf("pools[%d].jobTimeoutMinutes", i)) {
			check(fmt.Sprintf("pools[%d].jobTimeoutMinutes", i), p.JobTimeoutMinutes)
		}
	}
	for i, r := range c.RepositoryRules {
		if r.JobTimeoutMinutes != nil {
			check(fmt.Sprintf("repositoryRules[%d].jobTimeoutMinutes", i), *r.JobTimeoutMinutes)
		}
	}
	if total := pending + int64(longest)*60 + jobTokenMarginSeconds; longest > 0 && total > jobTokenLifeSeconds {
		out = append(out, problem("limits.maxPending",
			"%d s maxPending + %d s job timeout (%s) + %d s margin = %d s is more than the token life of %d s; check 4 of Spec 5.5.2 would refuse every job token (ADR-008, Spec 5.6.3)",
			pending, longest*60, longestPath, jobTokenMarginSeconds, total, jobTokenLifeSeconds))
	}
	return out
}

// CHK-07: each organization in one tenant only. Each tenant, pool and rule
// name unique. Each key of schedulers.remediate.orgs is an organization of
// some tenants[].orgs (ADR-039). Each tenants[].presetRepositories list has at most 5 values
// of the form <owner>/<repo>, and each <owner> is in orgs of the same
// tenant (Spec 5.5.8).
//
// Design choice: organization names compare without case, as GitHub logins.
func chk07(in *checkInput) []Problem {
	var out []Problem
	c := in.cfg
	orgTenant := map[string]string{}
	ids := map[string]bool{}
	for i, t := range c.Tenants {
		if ids[t.ID] {
			out = append(out, problem(fmt.Sprintf("tenants[%d].id", i), "duplicate tenant id %q", t.ID))
		}
		ids[t.ID] = true
		for j, o := range t.Orgs {
			k := strings.ToLower(o)
			if prev, dup := orgTenant[k]; dup {
				out = append(out, problem(fmt.Sprintf("tenants[%d].orgs[%d]", i, j), "organization %q is already in tenant %q; an organization is in one tenant only", o, prev))
				continue
			}
			orgTenant[k] = t.ID
		}
		if len(t.PresetRepositories) > 5 {
			out = append(out, problem(fmt.Sprintf("tenants[%d].presetRepositories", i), "has %d values; at most 5", len(t.PresetRepositories)))
		}
		// The owner lookup gives no line while an organization of the tenant
		// could not be decoded or is refused (Spec 9.8 "Report").
		orgsUnread := in.unread(fmt.Sprintf("tenants[%d].orgs", i)) || orgRefused(t.Orgs)
		for j, r := range t.PresetRepositories {
			p := fmt.Sprintf("tenants[%d].presetRepositories[%d]", i, j)
			owner, _, _ := strings.Cut(r, "/")
			switch {
			case !isRepoName(r):
				out = append(out, problem(p, "%q must have the form <owner>/<repo>", r))
			case !containsFold(t.Orgs, owner) && !orgsUnread:
				out = append(out, problem(p, "the owner %q is not in orgs of the tenant", owner))
			}
		}
	}
	pools := map[string]bool{}
	for i, p := range c.Pools {
		if pools[p.Name] {
			out = append(out, problem(fmt.Sprintf("pools[%d].name", i), "duplicate pool name %q", p.Name))
		}
		pools[p.Name] = true
	}
	rules := map[string]bool{}
	for i, r := range c.RepositoryRules {
		if r.Name == "" {
			continue
		}
		if rules[r.Name] {
			out = append(out, problem(fmt.Sprintf("repositoryRules[%d].name", i), "duplicate rule name %q", r.Name))
		}
		rules[r.Name] = true
	}
	return append(out, remediateOrgsProblems(in)...)
}

func containsFold(list []string, v string) bool {
	for _, x := range list {
		if strings.EqualFold(x, v) {
			return true
		}
	}
	return false
}

// The admission patterns of the job image (Spec 5.8.1).
var (
	jobImageRe  = regexp.MustCompile(`^ghcr\.io/coderpunch/plumbline-job:[0-9]+\.[0-9]+\.[0-9]+@sha256:[0-9a-f]{64}$`)
	fullImageRe = regexp.MustCompile(`^ghcr\.io/coderpunch/plumbline-job:[0-9]+\.[0-9]+\.[0-9]+-full@sha256:[0-9a-f]{64}$`)
)

// CHK-08: each pools[].image matches the digest pattern. Each pools[].env
// name is on the allowlist and is not a refused RENOVATE_X_* name
// (Spec 9.2).
func chk08(in *checkInput) []Problem {
	var out []Problem
	for i, p := range in.cfg.Pools {
		re := jobImageRe
		if p.ImageVariant == "full" {
			re = fullImageRe
		}
		if !re.MatchString(p.Image) {
			out = append(out, problem(fmt.Sprintf("pools[%d].image", i), "%q does not match the admission pattern %s (Spec 5.8)", p.Image, re))
		}
		for _, name := range sortedKeys(p.Env) {
			if err := CheckJobEnvName(name, true); err != nil {
				out = append(out, problem(fmt.Sprintf("pools[%d].env.%s", i, name), "%v", err))
			} else if hasLineBreak(p.Env[name]) {
				out = append(out, problem(fmt.Sprintf("pools[%d].env.%s", i, name), lineBreakMessage))
			}
		}
		if op := p.OutboundProxy; op != nil {
			for _, v := range []struct{ key, value string }{
				{"httpProxy", op.HTTPProxy}, {"httpsProxy", op.HTTPSProxy}, {"noProxy", op.NoProxy},
			} {
				if hasLineBreak(v.value) {
					out = append(out, problem(fmt.Sprintf("pools[%d].outboundProxy.%s", i, v.key), lineBreakMessage))
				}
			}
		}
	}
	return out
}

// Design choice: CHK-08 also refuses a line break in a value that goes to
// the env key of the job Secret (pools[].env, pools[].outboundProxy), as
// the job configuration builder refuses it at each dispatch (Spec 5.2.5).
const lineBreakMessage = "the value contains a line break; a line of the env key of the job Secret cannot hold one (Spec 5.2.5)"

func hasLineBreak(s string) bool { return strings.ContainsAny(s, "\r\n") }

// CHK-09: each renovateConfig and each preset passes the checks of
// Spec 9.5: the structure check (when the schema is given) and the policy.
// No remediate preset has force.osvVulnerabilityAlerts: false (ADR-039).
func chk09(in *checkInput) []Problem {
	var out []Problem
	for _, l := range in.cfg.renovateLayers() {
		out = append(out, CheckLayerPolicy(l.layer, l.path, l.cfg)...)
		if in.schema != nil && l.cfg != nil {
			for _, msg := range in.schema(l.layer, l.path, l.cfg) {
				out = append(out, problem(l.path, "%s", msg))
			}
		}
	}
	return append(out, remediatePresetProblems(in.cfg)...)
}

// queueNameRe is the pattern tag of queues[].name (Spec 9.2); a test keeps
// the two equal.
var queueNameRe = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

// neverDeclared reports whether no entry of queues can declare the queue q:
// main, all and null are reserved, and a declared name matches the pattern
// of queues[].name (Spec 9.2). A rule that refuses such a queue keeps its
// line also when a name of queues could not be decoded, because no value of
// that name makes q a declared queue (Spec 9.8 "Report": only the lookup of
// the name gives no line).
func neverDeclared(q string) bool {
	return q == QueueMain || q == QueueAll || q == QueueNull || !queueNameRe.MatchString(q)
}

// queueNamesUnread reports whether a name of the queues section could not be
// decoded or does not match the pattern of queues[].name (Spec 9.2): a rule
// that looks for a name in queues then gives no line for the name (Spec 9.8
// "Report"). The other keys of an entry hold no name, so a value of them
// that could not be decoded hides no line.
func (l *loader) queueNamesUnread() bool {
	if l.undecided("queues") {
		return true
	}
	for i, q := range l.cfg.Queues {
		if l.undecided(fmt.Sprintf("queues[%d].name", i)) || !queueNameRe.MatchString(q.Name) {
			return true
		}
	}
	return false
}

// tenantOrgsUnread reports whether an organization of tenants[].orgs could
// not be decoded or is not an organization name (Spec 9.2): a rule that
// looks for an organization in the tenants then gives no line for it (Spec
// 9.8 "Report"). The other keys of a tenant hold no organization.
func (l *loader) tenantOrgsUnread() bool {
	if l.undecided("tenants") {
		return true
	}
	for i, t := range l.cfg.Tenants {
		if l.undecided(fmt.Sprintf("tenants[%d].orgs", i)) || orgRefused(t.Orgs) {
			return true
		}
	}
	return false
}

// orgRefused reports whether orgs holds a value that is not an organization
// name; validateKeys gives its line (Spec 9.2).
func orgRefused(orgs []string) bool {
	return slices.ContainsFunc(orgs, func(o string) bool { return !isOrgName(o) })
}

// CHK-10: an exec pool does not have depot.kv: rw. Its queues list has only
// queues of the queues section, not main and not all (TM-23).
func chk10(in *checkInput) []Problem {
	var out []Problem
	declared := map[string]bool{}
	for _, q := range in.cfg.Queues {
		declared[q.Name] = true
	}
	for i, p := range in.cfg.Pools {
		if !p.IsExecPool() {
			continue
		}
		if p.Depot.KV == "rw" {
			out = append(out, problem(fmt.Sprintf("pools[%d].depot.kv", i), "an exec pool must set ro or off (ADR-009, Q6)"))
		}
		for j, q := range p.Queues {
			if neverDeclared(q) || (!declared[q] && !in.queueNamesUnread) {
				out = append(out, problem(fmt.Sprintf("pools[%d].queues[%d]", i, j), "an exec pool can list only queues of the queues section, not main and not all; got %q (TM-23)", q))
			}
		}
	}
	return out
}

// CHK-11: ui.signInModes: gateway alone; the keys of each mode set;
// ui.publicUrl with https://. With a mode, ui.sessionKeyFile has one line
// and ui.encryptionKeyFile has one or two lines, each of 64 hexadecimal
// characters.
func chk11(in *checkInput) []Problem {
	u := in.cfg.UI
	if len(u.SignInModes) == 0 {
		return nil
	}
	var out []Problem
	seen := map[string]bool{}
	for i, m := range u.SignInModes {
		if seen[m] {
			out = append(out, problem(fmt.Sprintf("ui.signInModes[%d]", i), "duplicate mode %q", m))
		}
		seen[m] = true
	}
	if seen["gateway"] && len(u.SignInModes) > 1 {
		out = append(out, problem("ui.signInModes", "gateway must be the only mode (Spec 8.5)"))
	}
	need := func(key, v string) {
		if v == "" {
			out = append(out, problem(key, "is required with the sign-in mode of the key"))
		}
	}
	needFile := func(key string, p Path) {
		if !in.apiFiles() {
			need(key, string(p))
		}
	}
	if seen["oidc"] {
		need("ui.oidc.issuerUrl", string(u.OIDC.IssuerURL))
		need("ui.oidc.clientId", u.OIDC.ClientID)
		needFile("ui.oidc.clientSecretFile", u.OIDC.ClientSecretFile)
	}
	if seen["github"] {
		need("ui.github.clientId", u.GitHub.ClientID)
		needFile("ui.github.clientSecretFile", u.GitHub.ClientSecretFile)
	}
	if seen["gateway"] {
		need("ui.gateway.issuerUrl", string(u.Gateway.IssuerURL))
		need("ui.gateway.audience", u.Gateway.Audience)
		need("ui.gateway.idTokenHeader", u.Gateway.IDTokenHeader)
		// UI paths ignore the Authorization header (Spec 8.1), and in that
		// header Envoy sends "Bearer <token>", not the raw token (Spec 8.5).
		if strings.EqualFold(u.Gateway.IDTokenHeader, "Authorization") {
			out = append(out, problem("ui.gateway.idTokenHeader", "must not be Authorization: UI paths ignore the Authorization header (Spec 8.1), and Envoy sends a Bearer value there, not the raw token (Spec 8.5)"))
		}
	}
	// The rule "ui.publicUrl with https://" is the url check of Spec 9.2
	// (http:// only with PLUMBLINE_DEV_MODE=true), which runs for each key
	// before the CHK rules; a second line here would repeat it (UT-01: one
	// problem line).
	if u.PublicURL == "" {
		out = append(out, problem("ui.publicUrl", "is required with a sign-in mode"))
	} else if msg := originProblem(string(u.PublicURL)); msg != "" {
		out = append(out, problem("ui.publicUrl", "%s", msg))
	}
	if seen["gateway"] {
		if msg := signOutPathProblem(u.Gateway.SignOutPath, in.devMode()); msg != "" {
			out = append(out, problem("ui.gateway.signOutPath", "%s", msg))
		}
	}
	if !in.apiFiles() {
		return out
	}
	if s, ok := in.files[string(u.SessionKeyFile)]; ok {
		if msg := checkHexKeyLines(s, 1); msg != "" {
			out = append(out, problem("ui.sessionKeyFile", "%s", msg))
		} else {
			in.cfg.Secrets.SessionKey = NewSecret(s)
		}
	}
	if s, ok := in.files[string(u.EncryptionKeyFile)]; ok {
		if msg := checkHexKeyLines(s, 2); msg != "" {
			out = append(out, problem("ui.encryptionKeyFile", "%s", msg))
		} else {
			in.cfg.Secrets.EncryptionKey = NewSecret(strings.ReplaceAll(s, "\r\n", "\n"))
		}
	}
	return out
}

// originProblem is the CHK-11 rule "ui.publicUrl is an origin": the path
// is empty or /, and the value has no query and no fragment. The scheme
// rule is the url check of Spec 9.2. Design choice: M4 Q-37 (the redirect
// URIs and the CSP origins are built from the origin).
func originProblem(v string) string {
	pu, err := url.Parse(v)
	if err != nil {
		// The url check of Spec 9.2 already gives the problem line.
		return ""
	}
	if (pu.Path != "" && pu.Path != "/") || pu.RawPath != "" || pu.RawQuery != "" || pu.ForceQuery ||
		pu.Fragment != "" || strings.Contains(v, "#") {
		return fmt.Sprintf("must be an origin (scheme and host, an optional port), without a path, a query or a fragment; got %q", v)
	}
	return ""
}

// signOutPathProblem is the CHK-11 rule for ui.gateway.signOutPath: an
// absolute path that starts with / (not //), or an https:// URL with a
// host; http:// only with PLUMBLINE_DEV_MODE (Spec 8.5, Spec 8.7: the CSP
// form-action adds the origin of an absolute URL). Design choice: M4 plan
// Section 2.4.
func signOutPathProblem(v string, devMode bool) string {
	const want = "must be an absolute path that starts with / or an https:// URL"
	if strings.ContainsAny(v, "\\ \t\r\n") {
		return fmt.Sprintf("%s; got %s", want, shown(v))
	}
	if strings.HasPrefix(v, "/") && !strings.HasPrefix(v, "//") {
		if pu, err := url.Parse(v); err == nil && pu.Scheme == "" && pu.Host == "" {
			return ""
		}
		return fmt.Sprintf("%s; got %s", want, shown(v))
	}
	pu, err := url.Parse(v)
	switch {
	case err != nil || pu.Host == "" || pu.User != nil:
		return fmt.Sprintf("%s; got %s", want, shown(v))
	case pu.Scheme == "https", pu.Scheme == "http" && devMode:
		return ""
	}
	return fmt.Sprintf("%s (http:// only with PLUMBLINE_DEV_MODE=true); got %s", want, shown(v))
}

func checkHexKeyLines(s string, maxLines int) string {
	lines, err := splitSecretLines(s, maxLines)
	if err != nil {
		return err.Error()
	}
	for i, l := range lines {
		if !hex64Re.MatchString(l) {
			return fmt.Sprintf("line %d must be 64 hexadecimal characters (openssl rand -hex 32)", i+1)
		}
	}
	return ""
}

// cspSourceRe is the character set of a CSP source list: printable ASCII
// without ; and , (Spec 8.7, "a character outside the CSP source grammar").
var cspSourceRe = regexp.MustCompile(`^[\x21-\x2B\x2D-\x3A\x3C-\x7E]+( [\x21-\x2B\x2D-\x3A\x3C-\x7E]+)*$`)

// CHK-12: ui.csp.* values without *, 'unsafe-inline' or 'unsafe-eval'
// (Spec 8.7).
func chk12(in *checkInput) []Problem {
	var out []Problem
	csp := in.cfg.UI.CSP
	for _, f := range []struct{ key, v string }{
		{"ui.csp.formAction", csp.FormAction}, {"ui.csp.connectSrc", csp.ConnectSrc}, {"ui.csp.imgSrc", csp.ImgSrc},
	} {
		// CSP keyword sources are ASCII case-insensitive (CSP3 2.3.1):
		// 'UNSAFE-INLINE' is the same keyword as 'unsafe-inline'.
		l := strings.ToLower(f.v)
		switch {
		case strings.Contains(f.v, "*"):
			out = append(out, problem(f.key, "must not contain *"))
		case strings.Contains(l, "'unsafe-inline'"), strings.Contains(l, "'unsafe-eval'"):
			out = append(out, problem(f.key, "must not contain 'unsafe-inline' or 'unsafe-eval'"))
		case !cspSourceRe.MatchString(f.v):
			out = append(out, problem(f.key, "%s is not a CSP source list (space-separated sources, no ; or ,)", shown(f.v)))
		}
	}
	// Design choice: M4 Q-38. form-action 'none' with another source is
	// not valid CSP, and alone it blocks the sign-in and sign-out forms.
	// The keyword is compared without regard to case, as above.
	if len(in.cfg.UI.SignInModes) > 0 && slices.Contains(strings.Fields(strings.ToLower(csp.FormAction)), "'none'") {
		out = append(out, problem("ui.csp.formAction", "must not contain 'none' while ui.signInModes is not empty (the sign-in and sign-out forms post to the UI)"))
	}
	// Design choice: M4 Q-65. The About page puts the CLI version into the
	// link template (Spec 8.6).
	if t := in.cfg.UI.CLIDocsURLTemplate; !strings.HasPrefix(t, "https://") || !strings.Contains(t, "{version}") {
		out = append(out, problem("ui.cliDocsUrlTemplate", "must start with https:// and contain {version}; got %s", shown(t)))
	}
	return out
}

// CHK-13: rbac.oidcGroups values are admin, operator or viewer. The
// rbac.cacheTtl values are below the maximum (1h and 8h).
func chk13(in *checkInput) []Problem {
	var out []Problem
	r := in.cfg.RBAC
	for _, g := range sortedKeys(r.OIDCGroups) {
		switch r.OIDCGroups[g] {
		case "admin", "operator", "viewer":
		default:
			out = append(out, problem("rbac.oidcGroups."+g, "must be admin, operator or viewer, got %q", r.OIDCGroups[g]))
		}
	}
	if r.CacheTTL.RBAC > time.Hour {
		out = append(out, problem("rbac.cacheTtl.rbac", "must be 1h or less, got %s (EE-175)", r.CacheTTL.RBAC))
	}
	if r.CacheTTL.RBACIdentity > 8*time.Hour {
		out = append(out, problem("rbac.cacheTtl.rbacIdentity", "must be 8h or less, got %s (U-54)", r.CacheTTL.RBACIdentity))
	}
	return out
}

// CHK-14: server.httpDisabled: true needs an HTTPS configuration. The check
// runs in the roles with the public listener, webhook and api (Spec 9.2
// server.httpDisabled), because Spec 9.3 gives PLUMBLINE_SERVER_HTTPS_CONFIG
// to these roles only; the controller and depot-http do not get it.
//
// Design choice: the check mode has no process environment of the roles
// (Spec 9.8), so it cannot see PLUMBLINE_SERVER_HTTPS_CONFIG. Without
// server.httpsConfigFile it gives a warning, not an error, so a correct file
// that uses the environment form passes `plumbline config check`.
//
// Spec 9.8 CHK-14, Spec 10.1.4 (EE-207), Spec 11.8.2: with
// server.httpDisabled the kubelet probes of webhook and api use the port
// https by the Pod IP, so they send no SNI name and no client certificate.
// The parsed HTTPS configuration then needs a baseConfig, and that
// baseConfig must not set both requestCert and rejectUnauthorized (Spec
// 11.8.2: a client certificate is necessary), else the Pod never gets
// ready. An SNIConfig entry can still require a client certificate.
func chk14(in *checkInput) []Problem {
	if !in.cfg.Server.HTTPDisabled {
		return nil
	}
	if sc := in.cfg.Process.ServerHTTPS; sc != nil {
		switch {
		case sc.BaseConfig == nil:
			return []Problem{problem("server.httpDisabled", "true sends the probes to the port https, and the kubelet probes send no SNI name: the HTTPS configuration needs baseConfig (Spec 10.1.4, EE-207)")}
		case sc.BaseConfig.RequestCert && sc.BaseConfig.RejectUnauthorized:
			return []Problem{problem("server.httpDisabled", "true sends the probes to the port https, and the kubelet probes send no client certificate: baseConfig must not set both requestCert and rejectUnauthorized; require the client certificate in SNIConfig entries (Spec 10.1.4, Spec 11.8.2)")}
		}
		return nil
	}
	if in.cfg.Server.HTTPSConfigFile != "" {
		return nil
	}
	if in.role == RoleCheck {
		p := problem("server.httpDisabled", "true needs an HTTPS configuration in the webhook and api roles: server.httpsConfigFile is not set, so %s must be set for both roles (EE-207)", EnvServerHTTPSConfig)
		p.Warning = true
		return []Problem{p}
	}
	if _, inEnv := in.env.lookup(EnvServerHTTPSConfig); inEnv {
		return nil
	}
	return []Problem{problem("server.httpDisabled", "true needs an HTTPS configuration: server.httpsConfigFile or %s (EE-207)", EnvServerHTTPSConfig)}
}

// CHK-17: PGSSLMODE is verify-full or verify-ca (other values only with
// PLUMBLINE_DEV_MODE=true). The environment has no PGPASSWORD.
func chk17(in *checkInput) []Problem {
	return databaseEnvProblems(in.env, in.role.HasDatabase(), in.devMode())
}

// CheckDatabaseEnv applies the rule of CHK-17 to a process that connects to
// PostgreSQL without a role configuration: the command plumbline migrate
// (Spec 3.7.2 runs the same steps; Spec 3.1.1 and Spec 9.3: PGSSLMODE
// verify-full or verify-ca, except with PLUMBLINE_DEV_MODE=true; no
// PGPASSWORD). A value of PLUMBLINE_DEV_MODE other than true or false is a
// problem too (Spec 9.8 booleans).
func CheckDatabaseEnv(getenv func(string) string, environ []string) []Problem {
	e := newEnv(getenv, environ)
	var out []Problem
	dev := false
	if raw, ok := e.lookup(EnvDevMode); ok {
		b, err := parseStrictBool(raw)
		if err != nil {
			out = append(out, problem(EnvDevMode, "%v", err))
		}
		dev = b
	}
	for _, p := range databaseEnvProblems(e, true, dev) {
		p.Message = "CHK-17: " + p.Message // the message of the role start
		out = append(out, p)
	}
	return out
}

// databaseEnvProblems is the one copy of the CHK-17 rule. checkSSL is false
// for a role without a database connection.
func databaseEnvProblems(e env, checkSSL, devMode bool) []Problem {
	var out []Problem
	if _, ok := e.lookup(envPGPassword); ok {
		out = append(out, problem(envPGPassword, "PGPASSWORD holds a secret and stops the start; use PGPASSFILE (Spec 9.3)"))
	}
	if !checkSSL || devMode {
		return out
	}
	mode, _ := e.lookup(envPGSSLMode)
	if mode != "verify-full" && mode != "verify-ca" {
		out = append(out, problem(envPGSSLMode, "must be verify-full or verify-ca, got %q (Spec 9.2 database)", mode))
	}
	return out
}

// jobReasons are the 23 job reasons of ADR-021 (Spec 4.6, the EE JobReason
// enum). Design choice: a copy of the list of the model package (Spec 4.6),
// because this package does not import the model package.
var jobReasons = []string{
	"automerge", "manual-pr-merge", "rebase-request", "dependency-dashboard",
	"onboarding-update", "main-commit", "renovate-config-commit", "pr-update",
	"manual-pr-close", "closed-pr-rename", "hourly", "schedule-all", "schedule-capped",
	"schedule-cold", "schedule-hot", "installed", "unsuspend", "repositories-added",
	"repositories-added-sync", "remediate", "api-request", "web-ui", "package-api-request",
}

// maxJobPriority is the largest value of limits.jobPriorities.
//
// Design choice: Spec 9.2 gives map<string,int> and no range. job.priority
// is a PostgreSQL integer (Spec 3.2), and the effective priority of Spec 4.6
// adds up to 50 (priorityOffset) and 5 (the remediate boost) to the base, so
// a larger value fails each enqueue for its reason. The range 0 to 1000000
// keeps the sum far inside the integer. A negative value is refused, because
// Spec 4.6 clamps the effective priority to 0 and the table has no
// negative base.
const maxJobPriority = 1000000

// CHK-18: limits.jobPriorities keys are job reasons of ADR-021. Each value is
// from 0 to maxJobPriority (the tag rangecheck of the field gives the range
// to the schema files).
func chk18(in *checkInput) []Problem {
	var out []Problem
	for _, k := range sortedKeys(in.cfg.Limits.JobPriorities) {
		if !contains(jobReasons, k) {
			out = append(out, problem("limits.jobPriorities."+k, "unknown job reason (ADR-021, Spec 4.6)"))
		}
		if v := in.cfg.Limits.JobPriorities[k]; v < 0 || v > maxJobPriority {
			out = append(out, problem("limits.jobPriorities."+k,
				"must be from 0 to %d, got %d: job.priority is a PostgreSQL integer, and the priority offset and the remediate boost add to the value (Spec 4.6)",
				maxJobPriority, v))
		}
	}
	return out
}

// CHK-19: assignments use declared queues, or main for a repository. A
// queue that no entry can declare is refused whatever the queues section
// holds (EE-052, EE-053; neverDeclared); only the lookup of a declared name
// waits for the names of queues (Spec 9.8 "Report").
func chk19(in *checkInput) []Problem {
	var out []Problem
	declared := map[string]bool{}
	for _, q := range in.cfg.Queues {
		declared[q.Name] = true
	}
	a := in.cfg.Assignments
	// The primary key of queue_assignment is (scope, target) with a
	// lower-case target (Spec 3.2.5), so two keys that differ only in case
	// name the same row.
	for _, m := range []struct {
		path string
		keys map[string]string
	}{{"assignments.orgs.", a.Orgs}, {"assignments.repos.", a.Repos}} {
		seen := map[string]string{}
		for _, k := range sortedKeys(m.keys) {
			if first, ok := seen[strings.ToLower(k)]; ok {
				out = append(out, problem(m.path+k, "%q and %q differ only in case; assignment targets compare without case (Spec 3.2.5)", first, k))
			}
			seen[strings.ToLower(k)] = k
		}
	}
	for _, org := range sortedKeys(a.Orgs) {
		p := "assignments.orgs." + org
		if !isOrgName(org) {
			out = append(out, problem(p, "%q is not an organization name", org))
		}
		if q := a.Orgs[org]; neverDeclared(q) || (!declared[q] && !in.queueNamesUnread) {
			out = append(out, problem(p, "queue %q must be a declared queue, not main, all or null (EE-052)", q))
		}
	}
	for _, repo := range sortedKeys(a.Repos) {
		p := "assignments.repos." + repo
		if !isRepoName(repo) {
			out = append(out, problem(p, "%q must have the form <org>/<repo>", repo))
		}
		if q := a.Repos[repo]; q != QueueMain && (neverDeclared(q) || (!declared[q] && !in.queueNamesUnread)) {
			out = append(out, problem(p, "queue %q must be a declared queue or main (EE-053)", q))
		}
	}
	return out
}

// CHK-20: a repository rule with schedule has a name that matches
// ^[a-z][a-z-]{0,30}$ (Spec 4.4.7).
//
// Design choice: the pattern tag of repositoryRules[].name (Spec 9.2)
// already refuses a set name that does not match, so CHK-20 reports only a
// rule with schedule and no name; one bad value gives one line (UT-01).
func chk20(in *checkInput) []Problem {
	var out []Problem
	for i, r := range in.cfg.RepositoryRules {
		if r.Schedule != nil && r.Name == "" {
			out = append(out, problem(fmt.Sprintf("repositoryRules[%d].name", i), "a rule with schedule needs a name that matches ^[a-z][a-z-]{0,30}$, got %q", r.Name))
		}
	}
	return out
}

const minRedactLength = 8

// CHK-21: controller only. Each tenant secret value for the job Secret key
// redact has 8 characters or more: each host-rule token, password and
// httpsPrivateKey (tenants[].hostRulesFile, repositoryRules[].hostRulesFiles)
// and each value of renovateSecretsFile and jobEnvFile (Spec 5.3.4,
// Spec 11.7). A value of more than one line is checked line by line, as the
// redact key holds each line on its own. The messages never hold a value.
func chk21(in *checkInput) []Problem {
	if in.skipFiles {
		return nil
	}
	var out []Problem
	// Spec 5.3.4: the redact key has one line for each line of a value (a
	// trailing CR is removed, an empty line is skipped), and the wrapper
	// skips a line shorter than 8, so each line is checked (Spec 9.8
	// CHK-21). A value of one line keeps the short message.
	checkValue := func(path, prefix, what, value string) {
		lines := strings.Split(value, "\n")
		for n, line := range lines {
			line = strings.TrimSuffix(line, "\r")
			if line == "" || len([]rune(line)) >= minRedactLength {
				continue
			}
			if len(lines) == 1 {
				out = append(out, problem(path, "%s%s has fewer than 8 characters; the wrapper does not redact a shorter value", prefix, what))
			} else {
				out = append(out, problem(path, "%sline %d of %s has fewer than 8 characters; the wrapper does not redact a shorter value", prefix, n+1, what))
			}
		}
	}
	checkRules := func(path string, rules []HostRule) {
		for j, r := range rules {
			for _, c := range []struct{ key, value string }{
				{"token", r.Token}, {"password", r.Password}, {"httpsPrivateKey", r.HTTPSPrivateKey},
			} {
				checkValue(path, fmt.Sprintf("host rule %d: ", j), c.key, c.value)
			}
		}
	}
	for i, t := range in.cfg.Tenants {
		ts := in.cfg.Secrets.Tenants[t.ID]
		if ts == nil {
			continue
		}
		base := fmt.Sprintf("tenants[%d]", i)
		checkRules(base+".hostRulesFile", ts.HostRules)
		for _, k := range sortedKeys(ts.Secrets) {
			if v := ts.Secrets[k]; v == "" {
				out = append(out, problem(base+".renovateSecretsFile", "the value of %q has fewer than 8 characters", k))
			} else {
				checkValue(base+".renovateSecretsFile", "", fmt.Sprintf("the value of %q", k), v)
			}
		}
		// A jobEnvFile value has no line break (the file has one line for
		// each variable).
		for _, e := range ts.JobEnv {
			if v := e.Value.Value(); len([]rune(v)) < minRedactLength {
				out = append(out, problem(base+".jobEnvFile", "the value of %s has fewer than 8 characters", e.Name))
			}
		}
	}
	for _, i := range sortedIntKeys(in.cfg.Secrets.RuleHostRules) {
		checkRules(fmt.Sprintf("repositoryRules[%d].hostRulesFiles", i), in.cfg.Secrets.RuleHostRules[i])
	}
	return out
}

func sortedIntKeys[V any](m map[int]V) []int {
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	return keys
}

// loadHTTPSConfigs reads the server HTTPS configuration (webhook, api) and
// the client HTTPS configuration (all roles). The environment JSON wins over
// the file (Spec 9.3, Spec 11.8). PLUMBLINE_SERVER_HTTPS_CONFIG is a variable
// of the webhook and api roles only (Spec 9.3): another role does not parse
// it and gives a warning. The parse warnings of Spec 11.8.2 (rejectUnauthorized
// without requestCert) are start warnings.
func (l *loader) loadHTTPSConfigs() {
	c := l.cfg
	serverRole := l.opts.Role == RoleWebhook || l.opts.Role == RoleAPI
	parseServer := func(path string, data []byte, fromEnv bool) {
		sc, warnings, err := ParseServerHTTPSConfig(data, fromEnv)
		if err != nil {
			l.add(path, "%v", err)
			return
		}
		for _, w := range warnings {
			l.warn(path, "%s", w)
		}
		c.Process.ServerHTTPS = sc
	}
	if v, ok := l.env.lookup(EnvServerHTTPSConfig); ok {
		if serverRole {
			parseServer(EnvServerHTTPSConfig, []byte(v), true)
		} else {
			l.warn(EnvServerHTTPSConfig, "a variable of the webhook and api roles (Spec 9.3); this role does not read it")
		}
	} else if c.Server.HTTPSConfigFile != "" && serverRole && !l.opts.SkipSecretFiles {
		data, err := readSecretFile(l.opts.ReadFile, string(c.Server.HTTPSConfigFile))
		if err != nil {
			l.add("server.httpsConfigFile", "%v", err)
		} else {
			parseServer("server.httpsConfigFile", []byte(data), false)
		}
	}
	if v, ok := l.env.lookup(EnvClientHTTPSConfig); ok {
		cc, err := ParseClientHTTPSConfig([]byte(v), true)
		if err != nil {
			l.add(EnvClientHTTPSConfig, "%v", err)
		}
		c.Process.ClientHTTPS = cc
	} else if c.Server.ClientHTTPSConfigFile != "" && l.opts.Role != RoleCheck && !l.opts.SkipSecretFiles {
		data, err := readSecretFile(l.opts.ReadFile, string(c.Server.ClientHTTPSConfigFile))
		if err != nil {
			l.add("server.clientHttpsConfigFile", "%v", err)
		} else if cc, err := ParseClientHTTPSConfig([]byte(data), false); err != nil {
			l.add("server.clientHttpsConfigFile", "%v", err)
		} else {
			c.Process.ClientHTTPS = cc
		}
	}
}
