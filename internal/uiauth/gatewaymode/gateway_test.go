package gatewaymode

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	fakeoidc "github.com/coderpunch/plumbline/internal/testfake/oidc"
	"github.com/coderpunch/plumbline/internal/uiauth"
	"github.com/coderpunch/plumbline/internal/uiauth/oidcdisc"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }

func (c *clock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func newGateway(t *testing.T, p *fakeoidc.Provider, c *clock) *Gateway {
	t.Helper()
	cfg := &config.Config{}
	cfg.UI.SignInModes = []string{"gateway"}
	cfg.UI.Gateway = config.UIGateway{
		IDTokenHeader: "X-Oidc-Id-Token", IssuerURL: config.URL(p.Issuer()), Audience: "envoy-client",
		GroupsClaim: "groups", SigningAlgorithms: []string{"RS256"}, ClockSkew: 60 * time.Second,
		SignOutPath: "/oauth2/sign_out",
	}
	return New(Options{Config: cfg, HTTPClient: p.Client(), Log: slog.New(slog.DiscardHandler), Now: c.Now})
}

func mint(t *testing.T, p *fakeoidc.Provider, c fakeoidc.Claims, o fakeoidc.MintOptions) string {
	t.Helper()
	if o.Aud == nil {
		o.Aud = "envoy-client"
	}
	raw, err := p.Mint(c, o)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

var user = fakeoidc.Claims{"sub": "u-1", "preferred_username": "alice", "groups": []any{"k8s-admins", 7, "other"}}

// ST-05 at the unit level (Spec 8.5 mode gateway, the table of checks):
// each token that fails a check is ErrInvalidToken, which the UI answers
// with 401; the boundary of ui.gateway.clockSkew.
func TestVerifyST05(t *testing.T) {
	p := fakeoidc.Start(t, fakeoidc.Config{})
	now := time.Now()
	c := &clock{t: now}
	g := newGateway(t, p, c)
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		raw  string
		ok   bool
	}{
		{"valid", mint(t, p, user, fakeoidc.MintOptions{}), true},
		{"no token", "", false},
		{"plain user header", "alice", false},
		{"three dots of garbage", "a.b.c", false},
		{"wrong signature", mint(t, p, user, fakeoidc.MintOptions{WrongKey: true}), false},
		{"wrong issuer", mint(t, p, user, fakeoidc.MintOptions{Iss: "https://evil.example/realms/x"}), false},
		{"wrong audience", mint(t, p, user, fakeoidc.MintOptions{Aud: "other-client"}), false},
		{"audience list with the audience", mint(t, p, user, fakeoidc.MintOptions{Aud: []string{"x", "envoy-client"}}), true},
		{"algorithm outside signingAlgorithms", mint(t, p, user, fakeoidc.MintOptions{Alg: "RS384"}), false},
		{"alg none", mint(t, p, user, fakeoidc.MintOptions{Alg: "none"}), false},
		{"alg HS256 with the public key", mint(t, p, user, fakeoidc.MintOptions{Alg: "HS256"}), false},
		{"expired more than the skew ago", mint(t, p, user, fakeoidc.MintOptions{Exp: now.Add(-61 * time.Second)}), false},
		{"expired within the skew", mint(t, p, user, fakeoidc.MintOptions{Exp: now.Add(-59 * time.Second)}), true},
		{"nbf beyond the skew", mint(t, p, user, fakeoidc.MintOptions{Nbf: now.Add(61 * time.Second)}), false},
		{"nbf within the skew", mint(t, p, user, fakeoidc.MintOptions{Nbf: now.Add(59 * time.Second)}), true},
		{"no exp", mint(t, p, user, fakeoidc.MintOptions{NoExp: true}), false},
		{"no sub", mint(t, p, fakeoidc.Claims{"preferred_username": "x"}, fakeoidc.MintOptions{}), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cl, err := g.Verify(ctx, tc.raw, now)
			if tc.ok {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if !errors.Is(err, uiauth.ErrInvalidToken) || oidcdisc.IsFault(err) {
				t.Fatalf("err %v, want ErrInvalidToken", err)
			}
			if cl.Subject != "" {
				t.Fatal("claims with an error")
			}
			if tc.raw != "" && strings.Contains(err.Error(), tc.raw) {
				t.Fatal("the error holds the token")
			}
		})
	}
}

// Spec 8.5: the claims of a valid token, the group claim rules of the
// group map (Q-29) and the alg and kid of the header.
func TestVerifyClaims(t *testing.T) {
	p := fakeoidc.Start(t, fakeoidc.Config{})
	c := &clock{t: time.Now()}
	g := newGateway(t, p, c)
	cl, err := g.Verify(context.Background(), mint(t, p, user, fakeoidc.MintOptions{}), c.Now())
	if err != nil {
		t.Fatal(err)
	}
	if cl.Issuer != p.Issuer() || cl.Subject != "u-1" || cl.PreferredUsername != "alice" ||
		strings.Join(cl.Groups, ",") != "k8s-admins,other" || cl.Alg != "RS256" || cl.Kid != p.Kid("RS256") {
		t.Fatalf("claims %+v", cl)
	}
	single := fakeoidc.Claims{"sub": "u-2", "groups": "k8s-viewers"}
	if cl, _ := g.Verify(context.Background(), mint(t, p, single, fakeoidc.MintOptions{}), c.Now()); strings.Join(cl.Groups, ",") != "k8s-viewers" {
		t.Fatalf("single string groups %v", cl.Groups)
	}
	other := fakeoidc.Claims{"sub": "u-3", "groups": map[string]any{"a": 1}}
	if cl, _ := g.Verify(context.Background(), mint(t, p, other, fakeoidc.MintOptions{}), c.Now()); len(cl.Groups) != 0 || cl.Groups == nil {
		t.Fatalf("object groups %v", cl.Groups)
	}
	if o, ok := g.EndSessionOrigin(context.Background()); !ok || o != p.Server.URL {
		t.Fatalf("end-session origin %q %v", o, ok)
	}
}

// Spec 8.5: a new key ID after a rotation works once the refetch interval
// passed; a fault of the issuer is not ErrInvalidToken (M4 critic C-11).
func TestRotationAndFaults(t *testing.T) {
	p := fakeoidc.Start(t, fakeoidc.Config{})
	c := &clock{t: time.Now()}
	g := newGateway(t, p, c)
	ctx := context.Background()
	if _, err := g.Verify(ctx, mint(t, p, user, fakeoidc.MintOptions{}), c.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.RotateKey("RS256"); err != nil {
		t.Fatal(err)
	}
	c.Add(11 * time.Second)
	if _, err := g.Verify(ctx, mint(t, p, user, fakeoidc.MintOptions{Exp: c.Now().Add(time.Minute)}), c.Now()); err != nil {
		t.Fatalf("after the rotation: %v", err)
	}
	c.Add(time.Minute)
	p.FailNext(fakeoidc.EndpointJWKS, http.StatusServiceUnavailable)
	_, err := g.Verify(ctx, mint(t, p, user, fakeoidc.MintOptions{Kid: "rotated-again", Exp: c.Now().Add(time.Minute)}), c.Now())
	if !oidcdisc.IsFault(err) || errors.Is(err, uiauth.ErrInvalidToken) {
		t.Fatalf("JWKS down: %v", err)
	}
	q := fakeoidc.Start(t, fakeoidc.Config{})
	q.FailNext(fakeoidc.EndpointDiscovery, 503)
	g2 := newGateway(t, q, c)
	if _, err := g2.Verify(ctx, mint(t, q, user, fakeoidc.MintOptions{}), c.Now()); !oidcdisc.IsFault(err) {
		t.Fatalf("discovery down: %v", err)
	}
}
