// Package gatewaymode is the sign-in mode gateway of the Web UI (Spec 8.5
// mode gateway): the check of the ID token that the OIDC filter of Envoy
// Gateway sets in the header ui.gateway.idTokenHeader. It implements
// uiauth.GatewayVerifier; the uiauth Service reads the header and keeps the
// ui_session row of the pair (iss, sub).
package gatewaymode

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	jose "github.com/go-jose/go-jose/v4"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/uiauth"
	"github.com/coderpunch/plumbline/internal/uiauth/oidcdisc"
)

// Mode is the name of the mode (Spec 8.5, ui_session.mode).
const Mode = "gateway"

// Gateway is the mode gateway. It is safe for concurrent use.
type Gateway struct {
	cfg  config.UIGateway
	disc *oidcdisc.Discovery
}

var _ uiauth.GatewayVerifier = (*Gateway)(nil)

// Options are the parts of the mode.
type Options struct {
	Config *config.Config
	// HTTPClient has the client HTTPS options (Spec 11.8.3).
	HTTPClient *http.Client
	Log        *slog.Logger     // nil: slog.Default()
	Now        func() time.Time // nil: time.Now
}

// New returns the mode for o.Config.UI.Gateway. It makes no call; Warm
// starts the discovery in the background.
func New(o Options) *Gateway {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	ui := o.Config.UI
	return &Gateway{
		cfg: ui.Gateway,
		disc: oidcdisc.New(oidcdisc.Options{Issuer: string(ui.Gateway.IssuerURL), HTTPClient: o.HTTPClient,
			Log: o.Log, Now: o.Now}),
	}
}

// Warm runs the discovery of ui.gateway.issuerUrl in the background (Spec
// 8.5: "a background try at the start").
func (g *Gateway) Warm(ctx context.Context) { g.disc.Warm(ctx) }

// EndSessionOrigin implements uiauth.GatewayVerifier: the origin of the
// end_session_endpoint of the issuer once the discovery worked (Spec 8.7:
// "In the mode gateway, the end_session_endpoint comes from the discovery
// document of ui.gateway.issuerUrl"). It makes no call.
func (g *Gateway) EndSessionOrigin(context.Context) (string, bool) { return g.disc.EndSessionOrigin() }

// invalid wraps the reason of a refused token. The text never holds the
// token.
func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", uiauth.ErrInvalidToken, fmt.Sprintf(format, a...))
}

// Verify implements uiauth.GatewayVerifier (Spec 8.5 mode gateway, the
// table of checks): the signature against the JWKS of ui.gateway.issuerUrl
// with an algorithm of ui.gateway.signingAlgorithms, iss, aud with
// ui.gateway.audience (go-oidc), then exp and nbf with ui.gateway.clockSkew
// (Plumbline). A token that fails gives uiauth.ErrInvalidToken; a fault of
// the discovery or of a key fetch gives an oidcdisc.FaultError (M4 critic
// C-11).
func (g *Gateway) Verify(ctx context.Context, raw string, now time.Time) (uiauth.GatewayClaims, error) {
	if raw == "" {
		return uiauth.GatewayClaims{}, invalid("no token")
	}
	algs := g.cfg.SigningAlgorithms
	if len(algs) == 0 {
		algs = []string{gooidc.RS256}
	}
	// Spec 8.5: "Plumbline checks the times itself; the OIDC library checks
	// the signature, the algorithm, the issuer and the audience."
	t, err := g.disc.Verify(ctx, raw, gooidc.Config{ClientID: g.cfg.Audience, SupportedSigningAlgs: algs, SkipExpiryCheck: true})
	if err != nil {
		if oidcdisc.IsFault(err) {
			return uiauth.GatewayClaims{}, err
		}
		return uiauth.GatewayClaims{}, invalid("%v", err)
	}
	var claims map[string]any
	if err := t.Claims(&claims); err != nil {
		return uiauth.GatewayClaims{}, invalid("claims: %v", err)
	}
	if err := oidcdisc.CheckTimes(claims, now, g.cfg.ClockSkew); err != nil {
		return uiauth.GatewayClaims{}, invalid("%v", err)
	}
	if t.Subject == "" {
		return uiauth.GatewayClaims{}, invalid("no sub")
	}
	c := uiauth.GatewayClaims{
		Issuer: t.Issuer, Subject: t.Subject,
		PreferredUsername: oidcdisc.String(claims, "preferred_username"),
		Groups:            oidcdisc.Groups(claims, g.cfg.GroupsClaim),
	}
	if jws, err := jose.ParseSigned(raw, toJose(algs)); err == nil && len(jws.Signatures) == 1 {
		c.Alg, c.Kid = jws.Signatures[0].Header.Algorithm, jws.Signatures[0].Header.KeyID
	}
	return c, nil
}

func toJose(algs []string) []jose.SignatureAlgorithm {
	out := make([]jose.SignatureAlgorithm, len(algs))
	for i, a := range algs {
		out[i] = jose.SignatureAlgorithm(a)
	}
	return out
}
