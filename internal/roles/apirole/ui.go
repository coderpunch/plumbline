package apirole

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/livelog"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/platform/github"
	"github.com/coderpunch/plumbline/internal/rbac"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
	"github.com/coderpunch/plumbline/internal/server"
	"github.com/coderpunch/plumbline/internal/ui"
	"github.com/coderpunch/plumbline/internal/uiauth"
	"github.com/coderpunch/plumbline/internal/uiauth/gatewaymode"
	"github.com/coderpunch/plumbline/internal/uiauth/githubmode"
	"github.com/coderpunch/plumbline/internal/uiauth/oidcmode"
)

// uiParts are the inputs of buildUI that BuildAPI has already made.
type uiParts struct {
	o      APIOptions
	log    *slog.Logger
	now    func() time.Time
	client *http.Client // the client HTTPS options (Spec 11.8.3)
	gh     *rbac.GitHub
	authz  auth.Authorizer
	rest   *restapi.Handler
	reader *logstore.Reader
	live   *livelog.Streamer
}

// builtUI is the Web UI of plumbline-api: the handler of /ui and /oauth,
// the uiauth service and the background discovery of the modes oidc and
// gateway.
type builtUI struct {
	handler http.Handler
	auth    *uiauth.Service
	warm    []func(context.Context)
}

// buildUI builds the Web UI of Spec 8.5 to Spec 8.7 when ui.signInModes is
// not empty, else nil (the UI paths then get the plain 404 of the REST
// handler, Spec 8.7 "Order of the UI checks" step 1). The UI and the REST
// handler share one service layer, one authorizer and one live log
// Streamer (Spec 8.1, ADR-014; the stream cap of Spec 10.2.3 counts both).
func buildUI(p uiParts) (*builtUI, error) {
	cfg := p.o.Config
	if len(cfg.UI.SignInModes) == 0 {
		return nil, nil
	}
	keys, err := uiauth.NewKeys(cfg.Secrets)
	if err != nil {
		return nil, fmt.Errorf("the UI keys: %w", err)
	}
	errPage, err := ui.ErrorPage(cfg, p.o.Version, p.log.With("component", "ui"))
	if err != nil {
		return nil, fmt.Errorf("the UI error page: %w", err)
	}
	log := p.log.With("component", "uiauth")
	store := uiauth.NewDBStore(p.o.Pool, keys, p.now)
	has := func(m string) bool { return slices.Contains(cfg.UI.SignInModes, m) }
	b := &builtUI{}
	uo := uiauth.Options{
		Config: cfg, Pool: p.o.Pool, Keys: keys, HTTPClient: p.client, RBAC: p.gh, Authorizer: p.authz,
		Log: log, Now: p.now, Store: store, ErrorPage: errPage,
	}
	if p.o.Metrics != nil {
		uo.Metrics = p.o.Metrics.API
	}
	if has(uiauth.ModeOIDC) {
		m := oidcmode.New(oidcmode.Options{
			Config: cfg, ClientSecret: cfg.Secrets.OIDCClientSecret, Store: store, Keys: keys,
			HTTPClient: p.client, ErrorPage: errPage, Log: log, Now: p.now,
		})
		uo.Modes = append(uo.Modes, m)
		b.warm = append(b.warm, m.Warm)
	}
	// The mode github and the account link of the modes oidc and gateway
	// (Spec 8.5): one flow serves both, so the callback works whenever
	// ui.github.clientId is set.
	if has(uiauth.ModeGitHub) || cfg.UI.GitHub.ClientID != "" {
		m := githubmode.New(githubmode.Options{
			Config: cfg, ClientSecret: cfg.Secrets.GitHubOAuthClientSecret, Store: store, Keys: keys,
			HTTPClient: p.client, Users: p.gh, GitHubRequests: p.o.GitHubRequests, ErrorPage: errPage,
			Log: log, Now: p.now,
		})
		uo.Modes = append(uo.Modes, m)
		if cfg.UI.GitHub.ClientID != "" {
			uo.Linker = m
		}
	}
	if has(uiauth.ModeGateway) {
		g := gatewaymode.New(gatewaymode.Options{Config: cfg, HTTPClient: p.client, Log: log, Now: p.now})
		uo.Gateway = g
		b.warm = append(b.warm, g.Warm)
	}
	b.auth, err = uiauth.New(uo)
	if err != nil {
		return nil, err
	}
	links, err := github.NewWebLinkBuilder(string(cfg.Platform.WebURL))
	if err != nil {
		return nil, err
	}
	b.handler, err = ui.New(ui.Options{
		Config: cfg, Services: p.rest.Service(), Auth: b.auth, Links: links, LiveLog: p.live, Chunks: ui.DBChunks{DB: p.o.Pool}, Logs: p.reader,
		Version: p.o.Version, Revision: p.o.Revision, Log: p.log.With("component", "ui"), Now: p.now,
	})
	if err != nil {
		return nil, err
	}
	return b, nil
}

// isUIPath reports a path of the UI: /ui, /oauth and the paths under them
// (Spec 8.7 "Order of the UI checks"). It reads the escaped path as the
// client sent it, with no cleaning, so the path check of the UI sees
// "//", "." and ".." (step 3).
func isUIPath(p string) bool {
	return p == "/ui" || p == "/oauth" || strings.HasPrefix(p, "/ui/") || strings.HasPrefix(p, "/oauth/")
}

// dispatch sends the UI paths to the UI and every other path to the REST
// handler of Spec 7.2. Without a UI (ui.signInModes empty) all paths go to
// the REST handler, which answers the plain 404 for /ui and /oauth.
func dispatch(rest, uiHandler http.Handler) http.Handler {
	if uiHandler == nil {
		return rest
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isUIPath(r.URL.EscapedPath()) {
			uiHandler.ServeHTTP(w, r)
			return
		}
		rest.ServeHTTP(w, r)
	})
}

// publicRouteFunc is the route label of port 8080 and of the HTTPS
// listener: the probe patterns that Probes.Route sets, and the route
// template of a UI request (ui.RouteOf, Spec 10.4.2). restapi counts its
// own requests (listener api, Spec 10.4.2), so the listener leaves them out
// and no request counts twice. Without a UI, restapi also counts /ui and
// /oauth.
func publicRouteFunc(withUI bool) server.RouteFunc {
	return func(r *http.Request) string {
		switch r.Pattern {
		case "GET /livez", "GET /readyz", "GET /health":
			return server.PatternRoute(r) // Spec 10.4.2: the template, "/livez"
		}
		if withUI && isUIPath(r.URL.EscapedPath()) {
			return ui.RouteOf(r)
		}
		return server.RouteSkip
	}
}

// uiOn reports whether the configuration has a sign-in mode (Spec 8.5).
func uiOn(cfg *config.Config) bool { return len(cfg.UI.SignInModes) > 0 }
