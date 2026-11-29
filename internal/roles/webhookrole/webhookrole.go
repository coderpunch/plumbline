// Package webhookrole runs the role plumbline-webhook (Spec 2.2.2): the
// intake POST /webhook on port 8080 (Spec 4.5.1) with the probes, and the
// metrics listener on port 9090 (Spec 7.1).
package webhookrole

import (
	"context"
	"fmt"
	"net/http"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/platform/github"
	"github.com/coderpunch/plumbline/internal/roles/rolebase"
	"github.com/coderpunch/plumbline/internal/store"
	"github.com/coderpunch/plumbline/internal/webhook"
)

// Run runs plumbline-webhook until ctx ends, then runs the stop order. The
// role never migrates: it waits with /readyz false until the schema is new
// enough (Spec 3.7.2).
func Run(ctx context.Context, d rolebase.Deps) error {
	p, err := rolebase.Start(&d, config.RoleWebhook, store.RequiredSchemaAPI)
	if err != nil {
		return err
	}
	// The stop order: the listeners (readiness off, drain, close), then the
	// background loops and the pool.
	defer p.Close()
	defer p.Shutdown()
	cfg := d.Config

	wm, err := metrics.NewWebhook(d.Registry, []string{cfg.Platform.Type}, webhook.MetricEvents)
	if err != nil {
		return err
	}
	verifier, err := newVerifier(d.Platform, cfg)
	if err != nil {
		return err
	}
	h, err := webhook.New(webhook.Options{
		Verifier: verifier, DB: p.DB, Platform: cfg.Platform.Type,
		Deliveries: wm.Deliveries, Health: p.Health, Log: d.Log.With("component", "webhook"),
	})
	if err != nil {
		return err
	}
	// Port 8080: POST /webhook, /livez, /readyz and /health (Spec 7.1).
	mux := http.NewServeMux()
	mux.Handle("POST /webhook", h)
	p.Probes.Register(mux, true)

	// The listeners start before the database (Spec 10.1.4).
	if err := p.ListenPublic(mux, nil); err != nil {
		return err
	}
	if err := p.ListenMetrics(true); err != nil {
		return err
	}

	pool, err := p.OpenPool(ctx)
	if err != nil {
		return rolebase.StartErr(ctx, err)
	}
	if err := p.WaitSchema(ctx, pool, store.RequiredSchemaAPI); err != nil {
		return nil // ctx ended before the schema was ready
	}
	p.Health.SetStarted()
	d.Log.Info("plumbline-webhook started")
	select {
	case <-ctx.Done():
		return nil
	case err := <-p.Group.Err():
		return err
	}
}

// newVerifier returns the signature check of Spec 4.5.1 with the webhook
// secret (CHK-05). webhook.skipSignatureVerification works only in the dev
// mode (Spec 9.3).
func newVerifier(f platform.Factory, cfg *config.Config) (platform.WebhookVerifier, error) {
	if cfg.Webhook.SkipSignatureVerification {
		if !cfg.Process.DevMode {
			return nil, fmt.Errorf("webhook.skipSignatureVerification needs PLUMBLINE_DEV_MODE=true (Spec 9.3)")
		}
		return github.NewUnsignedVerifier(), nil
	}
	return f.NewWebhookVerifier([]byte(cfg.Secrets.WebhookSecret.Value()))
}
