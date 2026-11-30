// Package adapter is the platform adapter conformance suite, test CT-01
// (Spec 13.2, Spec 4.1.1 "One adapter conformance suite runs the same cases
// against each adapter with a fake platform server", FR-PLAT-001,
// FR-PLAT-003).
//
// RunAdapterSuite runs one platform-neutral case list against an adapter.
// The caller gives a TargetFactory: it starts the fake platform server of
// its adapter with the World of a case and returns the adapter factory, the
// credentials and the control of the fake (Fake). GitHub runs the suite in
// M1 with internal/testfake/github (github_test.go); GitLab and Bitbucket
// Data Center run the same suite in M7 with their fakes (Spec 13.1.3 "Fake
// GitLab and Bitbucket Data Center servers"). Capabilities turn the cases
// on that only some platforms have (Spec 4.1.1 table of the parts).
package adapter

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
)

// World is the platform-neutral state that the fake platform serves.
type World struct {
	Orgs []Org
}

// Org is one organization: a GitHub account with an App installation, a
// GitLab group path or a Bitbucket DC project key (ADR-032, Spec 4.1.7).
type Org struct {
	Name string
	// Suspended marks a suspended installation (GitHub only,
	// Capabilities.Suspend).
	Suspended bool
	Repos     []Repo
}

// Repo is one repository of an Org.
type Repo struct {
	PlatformID    int64
	FullName      string // "<org>/<name>"
	DefaultBranch string
	Fork          bool
	Archived      bool
	Private       bool
}

// Capabilities are the parts that differ between the platforms (Spec 4.1.1,
// Spec 4.1.4, Spec 4.1.5, Spec 4.1.7).
type Capabilities struct {
	// Installations: one installation with a platform ID for each
	// organization (GitHub). False: one installation with ID 0 for all
	// organizations (GitLab, Bitbucket DC, Spec 4.1.1 InstallationRef).
	Installations bool
	// Suspend: the platform reports a suspended installation (GitHub only,
	// OA:L2586-L2593).
	Suspend bool
	// PresetToken: MintPresetToken works (GitHub, Spec 5.5.8); else it
	// returns platform.ErrNotSupported.
	PresetToken bool
	// RateLimit: the platform gives rate-limit data (Spec 6.7); else
	// RateLimit returns an empty snapshot.
	RateLimit bool
	// Hooks: HookReconciler manages repository webhooks (GitLab, Bitbucket
	// DC, Spec 4.2.8); on GitHub it is a no-operation.
	Hooks bool
	// RBAC: the RBAC lookup of Spec 8.4 is implemented (M3); else each
	// method returns platform.ErrNotSupported.
	RBAC bool
}

// Operation names one platform call of the fake for Fake.FailNext.
type Operation string

// The operations that the suite makes fail.
const (
	OpListRepositories Operation = "list-repositories" // one page of the repository list
	OpMintToken        Operation = "mint-token"        // the job token mint
)

// Scenario names one webhook delivery of Fake.Webhook.
type Scenario string

// The webhook scenarios of the suite (Spec 4.5.4).
const (
	// ScenarioConfigPush: a user pushes a change of renovate.json to the
	// default branch of the repository (row 17, reason
	// renovate-config-commit).
	ScenarioConfigPush Scenario = "config-push"
	// ScenarioBotBranchPush: the bot pushes the same change to its branch
	// BotBranch, which is not a base branch (loop guard, Spec 4.5.6: ignore).
	ScenarioBotBranchPush Scenario = "bot-branch-push"
)

// BotBranch is the bot branch of ScenarioBotBranchPush (prefix renovate/,
// Spec 4.5.3).
const BotBranch = "renovate/lodash-4.x"

// Delivery is one signed webhook delivery of the fake.
type Delivery struct {
	Header http.Header
	Body   []byte
	// SignatureHeader is the header that carries the signature or the token.
	SignatureHeader string
	// IDHeaders are the event and delivery headers (Spec 4.5.1 step 3).
	IDHeaders []string
	// Want is the Delivery that Verify must return.
	Want platform.Delivery
}

// Fake is the control of the fake platform server of a Target.
type Fake interface {
	// TokenValid reports whether the platform accepts the token now.
	TokenValid(token string) bool
	// TokenRepos returns the repositories ("<org>/<repo>") that a minted
	// token covers, in any order; nil for a token that the fake did not mint.
	TokenRepos(token string) []string
	// FailNext makes the next call of op answer status.
	FailNext(op Operation, status int)
	// UserAgents returns the User-Agent of each request so far.
	UserAgents() []string
	// HookCount returns the number of Plumbline webhooks of a repository.
	HookCount(fullName string) int
	// Webhook returns a delivery of the scenario for repo, signed with the
	// webhook secret of the Target. bot is the bot of the World.
	Webhook(s Scenario, repo Repo, bot platform.Bot) Delivery
}

// Target is one adapter and its fake platform server for one World.
type Target struct {
	Factory     platform.Factory
	Credentials platform.ControllerCredentials
	// Version is the Plumbline version of the user agent plumbline/<version>
	// (Spec 4.1.2, EE-011).
	Version string
	// Endpoint is the endpoint that JobPlatformConfig must give.
	Endpoint string
	// BotLogin and BotUserID are the bot of the fake.
	BotLogin  string
	BotUserID int64
	// WebhookSecret is the secret of Fake.Webhook.
	WebhookSecret []byte
	Caps          Capabilities
	Fake          Fake
}

// TargetFactory starts a fake for w and returns the Target. It registers its
// cleanup with t.
type TargetFactory func(t *testing.T, w World) Target

// pageItems is above the page size of 100 of the platforms (GitHub
// per_page=100, Spec 4.2.2; GitLab and Bitbucket DC use the same page size).
const pageItems = 150

// DefaultWorld is the World of most cases: two organizations, one with a
// suspended installation, and repositories with each flag.
func DefaultWorld() World {
	return World{Orgs: []Org{
		{Name: "acme", Repos: []Repo{
			{PlatformID: 5001, FullName: "acme/api", DefaultBranch: "main", Private: true},
			{PlatformID: 5002, FullName: "acme/web", DefaultBranch: "develop"},
			{PlatformID: 5003, FullName: "acme/old", DefaultBranch: "master", Archived: true},
			{PlatformID: 5004, FullName: "acme/fork", DefaultBranch: "main", Fork: true},
		}},
		{Name: "beta", Repos: []Repo{
			{PlatformID: 6001, FullName: "beta/tool", DefaultBranch: "main"},
		}},
		{Name: "frozen", Suspended: true, Repos: []Repo{
			{PlatformID: 7001, FullName: "frozen/svc", DefaultBranch: "main"},
		}},
	}}
}

// PagedWorld has one organization with more repositories than one page.
func PagedWorld() World {
	o := Org{Name: "big"}
	for i := 1; i <= pageItems; i++ {
		o.Repos = append(o.Repos, Repo{PlatformID: int64(9000 + i), FullName: fmt.Sprintf("big/repo-%03d", i), DefaultBranch: "main"})
	}
	return World{Orgs: []Org{o}}
}

// suite holds one Target and its parts.
type suite struct {
	t   *testing.T
	w   World
	tg  Target
	ctx context.Context
}

func newSuite(t *testing.T, newTarget TargetFactory, w World) *suite {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return &suite{t: t, w: w, tg: newTarget(t, w), ctx: ctx}
}

func (s *suite) discoverer() platform.Discoverer {
	s.t.Helper()
	d, err := s.tg.Factory.NewDiscoverer(s.tg.Credentials)
	if err != nil {
		s.t.Fatalf("NewDiscoverer: %v", err)
	}
	return d
}

func (s *suite) issuer() platform.CredentialIssuer {
	s.t.Helper()
	c, err := s.tg.Factory.NewCredentialIssuer(s.tg.Credentials)
	if err != nil {
		s.t.Fatalf("NewCredentialIssuer: %v", err)
	}
	return c
}

// installations returns the installations of the adapter by organization
// name. On a platform without installations each organization has the one
// installation with ID 0.
func (s *suite) installations() map[string]platform.Installation {
	s.t.Helper()
	insts, err := s.discoverer().ListInstallations(s.ctx)
	if err != nil {
		s.t.Fatalf("ListInstallations: %v", err)
	}
	out := map[string]platform.Installation{}
	if !s.tg.Caps.Installations {
		if len(insts) != 1 || insts[0].Ref.ID != 0 {
			s.t.Fatalf("ListInstallations = %+v, want one installation with ID 0 (Spec 4.1.1)", insts)
		}
		for _, o := range s.w.Orgs {
			out[o.Name] = insts[0]
		}
		return out
	}
	for _, in := range insts {
		out[strings.ToLower(in.Ref.Account)] = in
	}
	return out
}

// ref returns the installation of an organization.
func (s *suite) ref(org string) platform.InstallationRef {
	s.t.Helper()
	in, ok := s.installations()[strings.ToLower(org)]
	if !ok {
		s.t.Fatalf("no installation for organization %q", org)
	}
	return in.Ref
}

func toPlatform(r Repo, org string) platform.Repository {
	return platform.Repository{PlatformID: r.PlatformID, FullName: r.FullName, DefaultBranch: r.DefaultBranch,
		Fork: r.Fork, Archived: r.Archived, Private: r.Private, Organization: org}
}

// RunAdapterSuite runs the CT-01 case list against the adapter of newTarget.
func RunAdapterSuite(t *testing.T, newTarget TargetFactory) {
	cases := []struct {
		name string
		run  func(t *testing.T, newTarget TargetFactory)
	}{
		{"Kind", caseKind},
		{"Bot", caseBot},
		{"Installations", caseInstallations},
		{"ListRepositories", caseListRepositories},
		{"Pagination", casePagination},
		{"PageFailure", casePageFailure},
		{"SuspendedInstallation", caseSuspended},
		{"MintAndRevoke", caseMintAndRevoke},
		{"TypedErrors", caseTypedErrors},
		{"JobPlatformConfig", caseJobPlatformConfig},
		{"PresetToken", casePresetToken},
		{"RateLimit", caseRateLimit},
		{"Hooks", caseHooks},
		{"RBAC", caseRBAC},
		{"WebhookVerify", caseWebhookVerify},
		{"EventMap", caseEventMap},
		{"UserAgent", caseUserAgent},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { c.run(t, newTarget) })
	}
}

// Spec 4.1.1: Kind is one of the closed set of PLUMBLINE_PLATFORM (EE-002).
func caseKind(t *testing.T, nt TargetFactory) {
	s := newSuite(t, nt, DefaultWorld())
	if k := s.tg.Factory.Kind(); !k.Valid() {
		t.Fatalf("Kind() = %q, not a platform value", k)
	}
}

// Spec 4.1.2 start check 3, EE-005: the bot login, the user ID and gitAuthor
// with both of them.
func caseBot(t *testing.T, nt TargetFactory) {
	s := newSuite(t, nt, DefaultWorld())
	bot, err := s.discoverer().Bot(s.ctx)
	if err != nil {
		t.Fatalf("Bot: %v", err)
	}
	if bot.Login != s.tg.BotLogin || bot.UserID != s.tg.BotUserID {
		t.Fatalf("Bot = %+v, want login %q and ID %d", bot, s.tg.BotLogin, s.tg.BotUserID)
	}
	if !strings.HasPrefix(bot.GitAuthor, bot.Login+" <") || !strings.Contains(bot.GitAuthor, strconv.FormatInt(bot.UserID, 10)) {
		t.Fatalf("GitAuthor %q lacks the login or the user ID", bot.GitAuthor)
	}
}

// Spec 4.1.1 InstallationRef, Spec 4.2.2 step 1, EE-020: one installation
// for each organization (GitHub) or the one installation with ID 0, with the
// repository selection and the suspend state.
func caseInstallations(t *testing.T, nt TargetFactory) {
	s := newSuite(t, nt, DefaultWorld())
	insts := s.installations()
	ids := map[int64]bool{}
	for _, o := range s.w.Orgs {
		in, ok := insts[o.Name]
		if !ok {
			t.Fatalf("no installation for %q: %+v", o.Name, insts)
		}
		if sel := in.RepositorySelection; sel != platform.RepositorySelectionAll && sel != platform.RepositorySelectionSelected {
			t.Errorf("%s: repository selection %q", o.Name, sel)
		}
		if !s.tg.Caps.Installations {
			continue
		}
		if in.Ref.ID == 0 || ids[in.Ref.ID] {
			t.Errorf("%s: installation ID %d is 0 or not unique", o.Name, in.Ref.ID)
		}
		ids[in.Ref.ID] = true
		if s.tg.Caps.Suspend && (in.SuspendedAt != nil) != o.Suspended {
			t.Errorf("%s: SuspendedAt %v, want suspended=%v", o.Name, in.SuspendedAt, o.Suspended)
		}
	}
}

// Spec 4.1.1 Repository, Spec 4.2.2: each repository with its platform ID,
// full name, default branch, flags and organization.
func caseListRepositories(t *testing.T, nt TargetFactory) {
	s := newSuite(t, nt, DefaultWorld())
	d := s.discoverer()
	for _, o := range s.w.Orgs {
		if o.Suspended {
			continue // caseSuspended
		}
		var got []platform.Repository
		if err := d.ListRepositories(s.ctx, s.ref(o.Name), func(p []platform.Repository) error {
			got = append(got, p...)
			return nil
		}); err != nil {
			t.Fatalf("%s: ListRepositories: %v", o.Name, err)
		}
		if !s.tg.Caps.Installations {
			got = slices.DeleteFunc(got, func(r platform.Repository) bool { return r.Organization != o.Name })
		}
		var want []platform.Repository
		for _, r := range o.Repos {
			want = append(want, toPlatform(r, o.Name))
		}
		byID := func(a, b platform.Repository) int { return int(a.PlatformID - b.PlatformID) }
		slices.SortFunc(got, byID)
		slices.SortFunc(want, byID)
		if !slices.Equal(got, want) {
			t.Errorf("%s: repositories\n got %+v\nwant %+v", o.Name, got, want)
		}
	}
}

// Spec 4.2.2 step 6: all pages; no repository twice.
func casePagination(t *testing.T, nt TargetFactory) {
	s := newSuite(t, nt, PagedWorld())
	pages, seen := 0, map[int64]bool{}
	err := s.discoverer().ListRepositories(s.ctx, s.ref("big"), func(p []platform.Repository) error {
		pages++
		for _, r := range p {
			if seen[r.PlatformID] {
				t.Errorf("repository %d twice", r.PlatformID)
			}
			seen[r.PlatformID] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != pageItems || pages < 2 {
		t.Fatalf("%d repositories in %d pages, want %d in 2 or more", len(seen), pages, pageItems)
	}
}

// Spec 4.1.1 Discoverer, Spec 4.2.2 data-safety rule: a failed page fails the
// whole list, so that App Sync marks no repository removed. An error of
// visit stops the list too.
func casePageFailure(t *testing.T, nt TargetFactory) {
	t.Run("second page", func(t *testing.T) {
		s := newSuite(t, nt, PagedWorld())
		pages := 0
		err := s.discoverer().ListRepositories(s.ctx, s.ref("big"), func([]platform.Repository) error {
			pages++
			if pages == 1 {
				s.tg.Fake.FailNext(OpListRepositories, http.StatusForbidden)
			}
			return nil
		})
		if err == nil || pages != 1 {
			t.Fatalf("err %v after %d pages, want an error after 1 page", err, pages)
		}
	})
	t.Run("first page", func(t *testing.T) {
		s := newSuite(t, nt, PagedWorld())
		ref := s.ref("big")
		s.tg.Fake.FailNext(OpListRepositories, http.StatusForbidden)
		called := false
		err := s.discoverer().ListRepositories(s.ctx, ref, func([]platform.Repository) error { called = true; return nil })
		if err == nil || called {
			t.Fatalf("err %v, visit called %v", err, called)
		}
	})
	t.Run("visit error", func(t *testing.T) {
		s := newSuite(t, nt, PagedWorld())
		stop := errors.New("stop")
		pages := 0
		err := s.discoverer().ListRepositories(s.ctx, s.ref("big"), func([]platform.Repository) error { pages++; return stop })
		if !errors.Is(err, stop) || pages != 1 {
			t.Fatalf("err %v after %d pages, want the visit error after 1", err, pages)
		}
	})
}

// Spec 4.3.4, Spec 7.3.2 rule 3: a suspended installation mints no token.
func caseSuspended(t *testing.T, nt TargetFactory) {
	s := newSuite(t, nt, DefaultWorld())
	if !s.tg.Caps.Suspend {
		t.Skip("the platform has no suspended installation (OA:L2586-L2593: always false)")
	}
	tok, err := s.issuer().MintJobToken(s.ctx, s.ref("frozen"), toPlatform(s.w.Orgs[2].Repos[0], "frozen"), "0f8fad5b-d9cb-469f-a165-70867728950e")
	if err == nil || tok.Value != "" {
		t.Fatalf("mint on a suspended installation: token %v, err %v", tok.Value != "", err)
	}
}

const testJobID = "0f8fad5b-d9cb-469f-a165-70867728950e"

// Spec 5.5.2, Spec 5.5.3, Spec 5.5.4, ADR-008: a job token for one
// repository, a new token for each mint, a revoke that the platform
// honours, and a second revoke of the same token that succeeds.
func caseMintAndRevoke(t *testing.T, nt TargetFactory) {
	s := newSuite(t, nt, DefaultWorld())
	iss := s.issuer()
	repo := toPlatform(s.w.Orgs[0].Repos[0], "acme")
	ref := s.ref("acme")
	before := time.Now()
	tok, err := iss.MintJobToken(s.ctx, ref, repo, testJobID)
	if err != nil {
		t.Fatalf("MintJobToken: %v", err)
	}
	if tok.Value == "" || !tok.ExpiresAt.After(before) {
		t.Fatalf("token: value set %v, expires %v", tok.Value != "", tok.ExpiresAt)
	}
	if !s.tg.Fake.TokenValid(tok.Value) {
		t.Fatal("the platform does not accept the minted token")
	}
	if got := s.tg.Fake.TokenRepos(tok.Value); len(got) != 1 || !strings.EqualFold(got[0], repo.FullName) {
		t.Fatalf("token covers %v, want only %s (ADR-008)", got, repo.FullName)
	}
	again, err := iss.MintJobToken(s.ctx, ref, repo, "7c9e6679-7425-40de-944b-e07fc1f90ae7")
	if err != nil {
		t.Fatal(err)
	}
	if again.Value == tok.Value {
		t.Fatal("the issuer returned a cached job token (Spec 5.5.4)")
	}
	if err := iss.RevokeJobToken(s.ctx, repo, testJobID, tok); err != nil {
		t.Fatalf("RevokeJobToken: %v", err)
	}
	if s.tg.Fake.TokenValid(tok.Value) {
		t.Fatal("the token is valid after the revoke")
	}
	if !s.tg.Fake.TokenValid(again.Value) {
		t.Fatal("the revoke of one token revoked another")
	}
	if err := iss.RevokeJobToken(s.ctx, repo, testJobID, tok); err != nil {
		t.Fatalf("second revoke: %v, want nil (Spec 5.5.3: already invalid is done)", err)
	}
}

// Spec 4.1.1: the typed errors ErrNotFound, ErrUnauthorized and
// ErrRateLimited with the reset time.
func caseTypedErrors(t *testing.T, nt TargetFactory) {
	tests := []struct {
		status int
		want   error
	}{
		{http.StatusNotFound, platform.ErrNotFound},
		{http.StatusUnauthorized, platform.ErrUnauthorized},
		{http.StatusTooManyRequests, platform.ErrRateLimited},
	}
	for _, tc := range tests {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			s := newSuite(t, nt, DefaultWorld())
			ref := s.ref("acme")
			iss := s.issuer()
			s.tg.Fake.FailNext(OpMintToken, tc.status)
			// A short deadline: the client must not wait for a retry past it
			// (Spec 6.13), so the 429 comes back at once.
			ctx, cancel := context.WithTimeout(s.ctx, 400*time.Millisecond)
			defer cancel()
			_, err := iss.MintJobToken(ctx, ref, toPlatform(s.w.Orgs[0].Repos[0], "acme"), testJobID)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err %v, want %v", err, tc.want)
			}
			if tc.want == platform.ErrRateLimited {
				var rl *platform.RateLimitedError
				if !errors.As(err, &rl) || rl.Reset.IsZero() {
					t.Fatalf("err %v has no reset time", err)
				}
			}
		})
	}
}

// Spec 5.4.1, Spec 4.1.1 JobPlatformConfig: platform, endpoint, username
// and gitAuthor of config.json.
func caseJobPlatformConfig(t *testing.T, nt TargetFactory) {
	s := newSuite(t, nt, DefaultWorld())
	bot, err := s.discoverer().Bot(s.ctx)
	if err != nil {
		t.Fatal(err)
	}
	iss := s.issuer()
	repo := toPlatform(s.w.Orgs[0].Repos[0], "acme")
	tok, err := iss.MintJobToken(s.ctx, s.ref("acme"), repo, testJobID)
	if err != nil {
		t.Fatal(err)
	}
	c := iss.JobPlatformConfig(repo, bot, tok)
	if c.Platform != string(s.tg.Factory.Kind()) || c.Endpoint != s.tg.Endpoint || c.Username != bot.Login || c.GitAuthor != bot.GitAuthor {
		t.Fatalf("JobPlatformConfig = %+v, want platform %s, endpoint %s, bot %+v", c, s.tg.Factory.Kind(), s.tg.Endpoint, bot)
	}
	if !strings.HasSuffix(c.Endpoint, "/") {
		t.Fatalf("endpoint %q must end with / (EE-002)", c.Endpoint)
	}
	for _, r := range c.HostRules {
		for k, v := range r {
			if v == tok.Value {
				t.Fatalf("host rule key %s holds the job token; the caller sets token (Spec 5.5)", k)
			}
		}
	}
}

// Spec 5.5.8: the preset token covers exactly the named repositories, or the
// platform has none (ErrNotSupported).
func casePresetToken(t *testing.T, nt TargetFactory) {
	s := newSuite(t, nt, DefaultWorld())
	names := []string{"acme/web", "acme/old"}
	tok, err := s.issuer().MintPresetToken(s.ctx, s.ref("acme"), names)
	if !s.tg.Caps.PresetToken {
		if !errors.Is(err, platform.ErrNotSupported) {
			t.Fatalf("MintPresetToken: %v, want ErrNotSupported", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	got := s.tg.Fake.TokenRepos(tok.Value)
	for i := range got {
		got[i] = strings.ToLower(got[i])
	}
	slices.Sort(got)
	if want := []string{"acme/old", "acme/web"}; !slices.Equal(got, want) {
		t.Fatalf("preset token covers %v, want %v", got, want)
	}
}

// Spec 6.7, EE-013: the rate-limit snapshot of an installation.
func caseRateLimit(t *testing.T, nt TargetFactory) {
	s := newSuite(t, nt, DefaultWorld())
	rl, err := s.tg.Factory.NewRateLimiter(s.tg.Credentials)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := rl.RateLimit(s.ctx, s.ref("acme"))
	if err != nil {
		t.Fatalf("RateLimit: %v", err)
	}
	if !s.tg.Caps.RateLimit {
		if len(snap.Resources) != 0 {
			t.Fatalf("snapshot %+v, want empty (Spec 4.1.1)", snap)
		}
		return
	}
	core, ok := snap.Resources["core"]
	if !ok || core.Limit <= 0 || core.Remaining < 0 || core.Reset <= 0 {
		t.Fatalf("snapshot %+v has no core resource", snap)
	}
}

// Spec 4.1.1 HookReconciler, Spec 4.2.8: idempotent reconcile and remove; a
// no-operation on GitHub.
func caseHooks(t *testing.T, nt TargetFactory) {
	s := newSuite(t, nt, DefaultWorld())
	hr, err := s.tg.Factory.NewHookReconciler(s.tg.Credentials)
	if err != nil {
		t.Fatal(err)
	}
	repo := toPlatform(s.w.Orgs[0].Repos[0], "acme")
	want := 0
	if s.tg.Caps.Hooks {
		want = 1
	}
	for i := 0; i < 2; i++ {
		if err := hr.ReconcileHooks(s.ctx, repo); err != nil {
			t.Fatalf("ReconcileHooks %d: %v", i, err)
		}
		if n := s.tg.Fake.HookCount(repo.FullName); n != want {
			t.Fatalf("after reconcile %d: %d hooks, want %d", i, n, want)
		}
	}
	for i := 0; i < 2; i++ {
		if err := hr.RemoveHooks(s.ctx, repo); err != nil {
			t.Fatalf("RemoveHooks %d: %v", i, err)
		}
		if n := s.tg.Fake.HookCount(repo.FullName); n != 0 {
			t.Fatalf("after remove: %d hooks", n)
		}
	}
}

// Spec 8.4: the RBAC lookup, or ErrNotSupported before M3.
func caseRBAC(t *testing.T, nt TargetFactory) {
	s := newSuite(t, nt, DefaultWorld())
	if s.tg.Caps.RBAC {
		t.Fatal("the adapter has the RBAC lookup of Spec 8.4: add its cases to CT-01 (M3)")
	}
	r, err := s.tg.Factory.NewRBACLookup()
	if err != nil {
		t.Fatal(err)
	}
	_, e1 := r.Identity(s.ctx, "caller")
	_, e2 := r.RepoRole(s.ctx, "caller", "acme/api")
	_, e3 := r.OrgRole(s.ctx, "caller", "acme")
	for i, err := range []error{e1, e2, e3} {
		if !errors.Is(err, platform.ErrNotSupported) {
			t.Errorf("call %d: %v, want ErrNotSupported", i, err)
		}
	}
}

// Spec 4.5.1 steps 2 and 3: a good signature; a changed body, an absent
// signature or another secret gives ErrBadSignature; an absent event or
// delivery header with a good signature gives ErrMissingHeader; an empty
// secret is refused.
func caseWebhookVerify(t *testing.T, nt TargetFactory) {
	s := newSuite(t, nt, DefaultWorld())
	if _, err := s.tg.Factory.NewWebhookVerifier(nil); err == nil {
		t.Error("NewWebhookVerifier accepts an empty secret")
	}
	v, err := s.tg.Factory.NewWebhookVerifier(s.tg.WebhookSecret)
	if err != nil {
		t.Fatal(err)
	}
	bot := platform.Bot{Login: s.tg.BotLogin, UserID: s.tg.BotUserID}
	d := s.tg.Fake.Webhook(ScenarioConfigPush, s.w.Orgs[0].Repos[0], bot)
	got, err := v.Verify(d.Header.Clone(), d.Body)
	if err != nil || got != d.Want {
		t.Fatalf("Verify = %+v, %v; want %+v", got, err, d.Want)
	}
	bad := func(name string, h http.Header, body []byte, ver platform.WebhookVerifier, want error) {
		t.Helper()
		if _, err := ver.Verify(h, body); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", name, err, want)
		}
	}
	changed := append([]byte(nil), d.Body...)
	changed[len(changed)-2] ^= 0x01
	bad("changed body", d.Header.Clone(), changed, v, platform.ErrBadSignature)
	h := d.Header.Clone()
	h.Del(d.SignatureHeader)
	bad("no signature", h, d.Body, v, platform.ErrBadSignature)
	other, err := s.tg.Factory.NewWebhookVerifier([]byte("another-secret-0123456789abcdef!"))
	if err != nil {
		t.Fatal(err)
	}
	bad("other secret", d.Header.Clone(), d.Body, other, platform.ErrBadSignature)
	for _, name := range d.IDHeaders {
		h := d.Header.Clone()
		h.Del(name)
		bad("no "+name, h, d.Body, v, platform.ErrMissingHeader)
	}
}

// Spec 4.5.2 to 4.5.7: Parse and Map of a config push give one enqueue with
// the EE reason renovate-config-commit; a bot push to its own branch, an
// unknown repository, a repository that is not enabled and an account
// outside the tenants give no enqueue.
func caseEventMap(t *testing.T, nt TargetFactory) {
	s := newSuite(t, nt, DefaultWorld())
	m := s.tg.Factory.NewEventMapper()
	bot := platform.Bot{Login: s.tg.BotLogin, UserID: s.tg.BotUserID}
	repo := s.w.Orgs[0].Repos[0]
	view := platform.RepoView{Known: true, Enabled: true, Status: string(model.RepoStatusActivated),
		BaseBranches: []string{repo.DefaultBranch}, ConfigFileName: "renovate.json"}
	cfg := platform.MapConfig{TenantOrgs: []string{"acme", "beta"}}

	parse := func(sc Scenario) platform.Event {
		t.Helper()
		d := s.tg.Fake.Webhook(sc, repo, bot)
		e, err := m.Parse(d.Want, d.Body)
		if err != nil {
			t.Fatalf("%s: Parse: %v", sc, err)
		}
		if e.Repo == nil || e.Repo.PlatformID != repo.PlatformID || !strings.EqualFold(e.Repo.FullName, repo.FullName) {
			t.Fatalf("%s: event repository %+v, want %d %s", sc, e.Repo, repo.PlatformID, repo.FullName)
		}
		return e
	}
	enqueues := func(acts []platform.Action) []platform.Action {
		return slices.DeleteFunc(slices.Clone(acts), func(a platform.Action) bool { return a.Kind != platform.ActionEnqueue })
	}

	e := parse(ScenarioConfigPush)
	acts := m.Map(e, view, bot, cfg)
	enq := enqueues(acts)
	if len(enq) != 1 || enq[0].RepoID != repo.PlatformID || enq[0].Reason != string(model.ReasonRenovateConfigCommit) {
		t.Fatalf("config push: %+v, want one enqueue of %d with reason renovate-config-commit", acts, repo.PlatformID)
	}

	botPush := parse(ScenarioBotBranchPush)
	if got := enqueues(m.Map(botPush, view, bot, cfg)); len(got) != 0 {
		t.Errorf("bot push to its branch: %+v, want no enqueue (Spec 4.5.6)", got)
	}
	unknown := view
	unknown.Known = false
	if got := enqueues(m.Map(e, unknown, bot, cfg)); len(got) != 0 {
		t.Errorf("unknown repository: %+v, want no enqueue (Spec 4.5.7 rules 3, 4)", got)
	}
	noTenant := cfg
	noTenant.TenantOrgs = []string{"beta"}
	got := m.Map(e, view, bot, noTenant)
	if len(got) != 1 || got[0].Kind != platform.ActionIgnore {
		t.Errorf("account outside the tenants: %+v, want one ignore (Spec 4.5.7 rule 1, ADR-026)", got)
	}
	disabled := view
	disabled.Enabled = false
	if got := enqueues(m.Map(e, disabled, bot, cfg)); len(got) != 0 {
		t.Errorf("repository not enabled: %+v, want no enqueue (Spec 4.5.7 rule 6)", got)
	}
}

// Spec 4.1.2, EE-011, ADR-019: each call of the server roles sends the user
// agent plumbline/<version>, never mend-renovate.
func caseUserAgent(t *testing.T, nt TargetFactory) {
	s := newSuite(t, nt, DefaultWorld())
	if _, err := s.discoverer().Bot(s.ctx); err != nil {
		t.Fatal(err)
	}
	repo := toPlatform(s.w.Orgs[0].Repos[0], "acme")
	iss := s.issuer()
	tok, err := iss.MintJobToken(s.ctx, s.ref("acme"), repo, testJobID)
	if err != nil {
		t.Fatal(err)
	}
	if err := iss.RevokeJobToken(s.ctx, repo, testJobID, tok); err != nil {
		t.Fatal(err)
	}
	uas := s.tg.Fake.UserAgents()
	if len(uas) == 0 {
		t.Fatal("the fake recorded no request")
	}
	for _, ua := range uas {
		if ua != "plumbline/"+s.tg.Version {
			t.Fatalf("user agent %q, want plumbline/%s", ua, s.tg.Version)
		}
	}
}
