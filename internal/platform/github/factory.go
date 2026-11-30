// Package github is the GitHub platform adapter of Plumbline (Spec 4.1.1,
// Spec 4.1.2, ADR-017). It is a port of the prototype packages
// internal/ghapp and internal/hook, and of VerifySignature of
// internal/httpserver (Spec 2.8.2, Spec 2.8.3, OD-1).
//
// The parts run in different roles (Spec 2.2.8, ADR-013):
//
//	Verifier  plumbline-webhook     X-Hub-Signature-256 (Spec 4.5.1)
//	Mapper    plumbline-api         event map (Spec 4.5.3 to 4.5.7)
//	Client    plumbline-controller  App JWT, tokens, App Sync, rate limit, deliveries
//
// GitHub.com is the M1 target. The GHE.com and GHES endpoints work through
// the same code; their acceptance tests are in M7 (Spec 4.1.3, OD-2).
package github

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/coderpunch/plumbline/internal/platform"
)

// DefaultEndpoint is the default of `endpoint` (Spec 4.1.2, EE-002).
const DefaultEndpoint = "https://api.github.com/"

// Options are the settings of the adapter that are not credentials.
//
// Design choice: platform.Factory takes only the credentials in its
// constructors. The other settings of the parts are here, in the
// constructor of the GitHub factory.
type Options struct {
	// Endpoint is `endpoint` (PLUMBLINE_ENDPOINT); it must end with "/".
	// Default DefaultEndpoint.
	Endpoint string
	// Version is the Plumbline version of the user agent plumbline/<version>
	// (Spec 4.1.2, EE-011). Default "dev".
	Version string
	// RebasePaginationLinks is github.rebasePaginationLinks (Spec 4.1.3, EE-006, U-45).
	RebasePaginationLinks bool
	// MinJobTokenLife is activeDeadlineSeconds + maxPending: check 4 of
	// Spec 5.5.2. A minted token must live at least this long. Zero
	// checks only that expires_at is in the future.
	MinJobTokenLife time.Duration
	// HTTPClient sends the calls. Default: a client with a 30 s timeout.
	HTTPClient *http.Client
	// Logger gets the debug and warning lines. It never gets a token.
	Logger *slog.Logger
	// ReadFile reads the secret files of ControllerCredentials. Default os.ReadFile.
	ReadFile func(string) ([]byte, error)
	// Now is the clock of the controller client. Default time.Now.
	Now func() time.Time
	// Observe gets each HTTP attempt of the controller client with the
	// route template of its path and the status code, or CodeError without
	// an answer. The role wiring counts plumbline_github_requests_total
	// with it (Spec 10.4.2, D-7). Optional.
	Observe func(endpoint, code string)
}

// defaultHTTPTimeout bounds one attempt of a call. Design choice: the
// spec gives no value; the context deadline of a caller bounds all retries
// (Spec 6.13).
const defaultHTTPTimeout = 30 * time.Second

func (o Options) withDefaults() Options {
	if o.Endpoint == "" {
		o.Endpoint = DefaultEndpoint
	}
	if o.Version == "" {
		o.Version = "dev"
	}
	if o.HTTPClient == nil {
		o.HTTPClient = &http.Client{Timeout: defaultHTTPTimeout}
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.ReadFile == nil {
		o.ReadFile = os.ReadFile
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// Factory builds the GitHub parts (platform.Factory).
type Factory struct {
	opts Options

	mu      sync.Mutex
	clients map[platform.ControllerCredentials]*Client
}

var _ platform.Factory = (*Factory)(nil)

// NewFactory checks the endpoint and returns the factory.
func NewFactory(o Options) (*Factory, error) {
	o = o.withDefaults()
	if _, _, err := parseEndpoint(o.Endpoint); err != nil {
		return nil, err
	}
	return &Factory{opts: o, clients: map[platform.ControllerCredentials]*Client{}}, nil
}

// Kind returns platform.KindGitHub.
func (f *Factory) Kind() platform.Kind { return platform.KindGitHub }

// NewWebhookVerifier returns the X-Hub-Signature-256 verifier (Spec 4.5.1).
// The length rules of the secret are checks of the configuration load
// (Spec 4.5.1 settings, EE-038); here only an empty secret is refused.
func (f *Factory) NewWebhookVerifier(secret []byte) (platform.WebhookVerifier, error) {
	return NewVerifier(secret)
}

// NewEventMapper returns the GitHub event map (Spec 4.5.4).
func (f *Factory) NewEventMapper() platform.EventMapper { return Mapper{} }

// client returns one Client for each set of credentials.
//
// Design choice: the Discoverer, the CredentialIssuer and the RateLimiter of
// one controller are the same *Client, so that they share the App JWT and
// the token cache of the controller's own calls.
func (f *Factory) client(c platform.ControllerCredentials) (*Client, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if cl, ok := f.clients[c]; ok {
		return cl, nil
	}
	cl, err := NewClient(f.opts, c)
	if err != nil {
		return nil, err
	}
	f.clients[c] = cl
	return cl, nil
}

// NewDiscoverer returns the App Sync part (Spec 4.2). The result is a
// *Client, which also has the delivery calls of Spec 4.2.6 (Redeliverer).
func (f *Factory) NewDiscoverer(c platform.ControllerCredentials) (platform.Discoverer, error) {
	return f.client(c)
}

// NewCredentialIssuer returns the token part (Spec 5.5).
func (f *Factory) NewCredentialIssuer(c platform.ControllerCredentials) (platform.CredentialIssuer, error) {
	return f.client(c)
}

// NewRateLimiter returns the GET /rate_limit part (Spec 6.7).
func (f *Factory) NewRateLimiter(c platform.ControllerCredentials) (platform.RateLimiter, error) {
	return f.client(c)
}

// NewHookReconciler returns the no-operation reconciler: a GitHub App gets
// its webhooks from the App registration, not from repository hooks
// (Spec 4.1.1 table: HookReconciler on GitHub is "No operation").
func (f *Factory) NewHookReconciler(platform.ControllerCredentials) (platform.HookReconciler, error) {
	return noHooks{}, nil
}

// NewRBACLookup returns the RBAC part. GitHub RBAC is M3 (Spec 4.1.1 table,
// Spec 8.4); in M1 each method returns platform.ErrNotSupported.
func (f *Factory) NewRBACLookup() (platform.RBACLookup, error) { return rbacM3{}, nil }

// noHooks is the GitHub HookReconciler: the App webhooks need no repository
// hook (Spec 4.1.1, Spec 4.2.8).
type noHooks struct{}

func (noHooks) ReconcileHooks(context.Context, platform.Repository) error { return nil }
func (noHooks) RemoveHooks(context.Context, platform.Repository) error    { return nil }

// rbacM3 is the GitHub RBACLookup of M1. The user and permission calls of
// Section 8.4 (GET /user, the repository permission and the organization
// membership with the caller token) come in M3 (Spec 4.1.1 table, Spec 8.4).
type rbacM3 struct{}

// errRBAC is the answer of each RBAC call before M3 (Spec 8.4).
var errRBAC = errors.Join(platform.ErrNotSupported, errors.New("github RBAC lookup comes in M3 (Spec 8.4)"))

func (rbacM3) Identity(context.Context, string) (platform.Identity, error) {
	return platform.Identity{}, errRBAC
}
func (rbacM3) RepoRole(context.Context, string, string) (platform.Role, error) {
	return platform.Role{}, errRBAC
}
func (rbacM3) OrgRole(context.Context, string, string) (platform.Role, error) {
	return platform.Role{}, errRBAC
}
