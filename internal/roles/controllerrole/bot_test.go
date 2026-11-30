package controllerrole

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"

	"k8s.io/client-go/kubernetes/fake"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/platform/github"
	"github.com/coderpunch/plumbline/internal/poolcheck"
)

// fakeDisc is a Discoverer whose bot identity the test sets.
type fakeDisc struct {
	platform.Discoverer
	mu  sync.Mutex
	bot platform.Bot
	err error
}

func (d *fakeDisc) set(b platform.Bot, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.bot, d.err = b, err
}

func (d *fakeDisc) Bot(context.Context) (platform.Bot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.bot, d.err
}

// fakeIssuer gives the platform configuration of the bot identity.
type fakeIssuer struct{ platform.CredentialIssuer }

func (fakeIssuer) JobPlatformConfig(_ platform.Repository, bot platform.Bot, _ platform.JobToken) platform.JobPlatformConfig {
	return platform.JobPlatformConfig{Platform: "github", Endpoint: "https://api.github.com/",
		Username: bot.Login, GitAuthor: bot.GitAuthor}
}

type allSupported struct{}

func (allSupported) Supported(string) bool { return true }

var _ dispatch.Images = allSupported{}

const botYAML = `schemaVersion: 1
github:
  appId: 1
tenants:
  - id: coderpunch
    orgs: [coderpunch]
pools:
  - name: default
    image: ghcr.io/coderpunch/plumbline-job:45.3.2@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
`

// newBotController is a controller with the parts of refreshChecks: the
// Discoverer, the issuer and the configuration check runner, made as init
// makes it, with the bot identity bot.
func newBotController(t *testing.T, disc *fakeDisc, bot platform.Bot) (*controller, *jobconfig.Builder) {
	t.Helper()
	files := map[string]string{"/etc/plumbline/config.yaml": botYAML}
	read := func(p string) ([]byte, error) {
		if s, ok := files[p]; ok {
			return []byte(s), nil
		}
		return nil, fmt.Errorf("%s: no such file", p)
	}
	cfg, problems := config.LoadWith("/etc/plumbline/config.yaml", config.Options{
		Role: config.RoleCheck, Getenv: func(string) string { return "" }, Environ: []string{}, ReadFile: read,
	})
	if cfg == nil {
		t.Fatalf("config load: %v", problems)
	}
	b, err := jobconfig.New(cfg, read)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	c := &controller{cfg: cfg, log: log, disc: disc, issuer: fakeIssuer{}, builder: b}
	c.checks, err = poolcheck.New(poolcheck.Options{Config: cfg, Builder: b, Client: fake.NewClientset(),
		Fencer: leader.PoolFencer{}, Images: allSupported{}, Platform: c.checkPlatform(bot), Log: log})
	if err != nil {
		t.Fatal(err)
	}
	return c, b
}

// TestRefreshChecksAtLaterTake: Spec 5.16.2 ("The fixed keys username and
// gitAuthor contain these values"; the checksums are computed again when a
// new bot identity is stored) and D-5. A replica that computed its
// checksums before the first installation, lost the lease while App Sync
// of another replica stored the bot, and takes the lease again, computes
// the checksums again from the bot identity that its lifecycle gives the
// jobs in this term (the Discoverer). Without an installation or after an
// error, the checksums stay.
func TestRefreshChecksAtLaterTake(t *testing.T) {
	login := "coderpunch-plumbline[bot]"
	noBot := platform.Bot{Login: login}
	disc := &fakeDisc{}
	disc.set(noBot, github.ErrNoInstallation)
	// First take, before the first installation: init computes the
	// checksums with the user ID 0.
	c, b := newBotController(t, disc, noBot)
	c.dispatcher = &dispatch.Dispatcher{} // init ran at the first take
	sum := func() string {
		s, ok := c.checks.Checksums().Checksum("default")
		if !ok {
			t.Fatal("no checksum of the pool default")
		}
		return s
	}
	s0 := sum()
	log := c.log

	// A later take without an installation: the checksums stay.
	if err := c.prepare(context.Background(), leader.Fence{}, log); err != nil {
		t.Fatal(err)
	}
	if got := sum(); got != s0 {
		t.Errorf("checksum changed without a bot identity: %s, want %s", got, s0)
	}

	// The other replica stored the bot; this replica takes the lease again.
	bot := platform.Bot{UserID: 4242, Login: login,
		GitAuthor: login + " <4242+" + login + "@users.noreply.github.com>"}
	disc.set(bot, nil)
	if err := c.prepare(context.Background(), leader.Fence{}, log); err != nil {
		t.Fatal(err)
	}
	want, err := b.PoolChecksum("default", c.checkPlatform(bot))
	if err != nil {
		t.Fatal(err)
	}
	s1 := sum()
	if s1 == s0 || s1 != want {
		t.Errorf("checksum after the take %s (before %s), want %s: the checksum of the bot identity of the jobs", s1, s0, want)
	}

	// A failed read of the bot keeps the checksums.
	disc.set(platform.Bot{}, errors.New("HTTP 502"))
	if err := c.prepare(context.Background(), leader.Fence{}, log); err != nil {
		t.Fatal(err)
	}
	if got := sum(); got != s1 {
		t.Errorf("checksum changed after a failed read: %s, want %s", got, s1)
	}
}

// TestConfigError: Spec 4.1.2 and Spec 10.1.2. Only the GET /app answers
// 401 and 404 are configuration errors that stop the process; a network
// error, 429, 5xx, a database error and a failed fence are not.
func TestConfigError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"401", fmt.Errorf("GET /app: %w", platform.ErrUnauthorized), true},
		{"404", fmt.Errorf("GET /app: %w", platform.ErrNotFound), true},
		{"429", fmt.Errorf("GET /app: %w", &platform.RateLimitedError{}), false},
		{"503", errors.New("github: GET /app: HTTP 503"), false},
		{"network", fmt.Errorf("GET /app: %w", context.DeadlineExceeded), false},
		{"fence", fmt.Errorf("write: %w", leader.ErrNotLeader), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := configError(c.err); got != c.want {
				t.Errorf("configError(%v) = %v, want %v", c.err, got, c.want)
			}
		})
	}
}
