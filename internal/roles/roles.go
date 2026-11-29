// Package roles runs the process roles of the one Plumbline binary
// (Spec 2.2, ADR-013): PLUMBLINE_ROLE selects plumbline-webhook,
// plumbline-api or plumbline-controller. depot-http is milestone M2; this
// binary refuses it.
//
// Each role is its own package (webhookrole, apirole, controllerrole), so
// that the import boundary of the controller is one package (ST-15).
package roles

import (
	"context"
	"errors"
	"fmt"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/roles/apirole"
	"github.com/coderpunch/plumbline/internal/roles/controllerrole"
	"github.com/coderpunch/plumbline/internal/roles/rolebase"
	"github.com/coderpunch/plumbline/internal/roles/webhookrole"
)

// Deps are the inputs of a role: the configuration, the logger, the database
// pool, the platform factory, the Kubernetes clientset and the clock. The
// tests put in the fake GitHub API and the fake clientset.
type Deps = rolebase.Deps

// ErrDepotHTTPNotAvailable is the answer for PLUMBLINE_ROLE=depot-http: the
// depot is milestone M2 (Spec 13.4).
var ErrDepotHTTPNotAvailable = errors.New("PLUMBLINE_ROLE=depot-http is milestone M2; this binary runs webhook, api and controller only")

// RunWebhook runs plumbline-webhook until ctx ends.
func RunWebhook(ctx context.Context, d Deps) error { return webhookrole.Run(ctx, d) }

// RunAPI runs plumbline-api until ctx ends.
func RunAPI(ctx context.Context, d Deps) error { return apirole.Run(ctx, d) }

// RunController runs plumbline-controller until ctx ends.
func RunController(ctx context.Context, d Deps) error { return controllerrole.Run(ctx, d) }

// Run runs the role. It returns nil after a clean stop at the end of ctx.
func Run(ctx context.Context, role config.Role, d Deps) error {
	switch role {
	case config.RoleWebhook:
		return RunWebhook(ctx, d)
	case config.RoleAPI:
		return RunAPI(ctx, d)
	case config.RoleController:
		return RunController(ctx, d)
	case config.RoleDepotHTTP:
		return ErrDepotHTTPNotAvailable
	}
	return fmt.Errorf("unknown role %q", role)
}
