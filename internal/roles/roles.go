// Package roles runs the process roles of the one Plumbline binary
// (Spec 2.2, ADR-013): PLUMBLINE_ROLE selects plumbline-webhook,
// plumbline-api, plumbline-controller or depot-http (milestone M2).
//
// Each role is its own package (webhookrole, apirole, controllerrole,
// depothttprole), so that the import boundary of the controller is one
// package (ST-15).
package roles

import (
	"context"
	"fmt"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/roles/apirole"
	"github.com/coderpunch/plumbline/internal/roles/controllerrole"
	"github.com/coderpunch/plumbline/internal/roles/depothttprole"
	"github.com/coderpunch/plumbline/internal/roles/rolebase"
	"github.com/coderpunch/plumbline/internal/roles/webhookrole"
)

// Deps are the inputs of a role: the configuration, the logger, the database
// pool, the platform factory, the Kubernetes clientset and the clock. The
// tests put in the fake GitHub API and the fake clientset.
type Deps = rolebase.Deps

// RunWebhook runs plumbline-webhook until ctx ends.
func RunWebhook(ctx context.Context, d Deps) error { return webhookrole.Run(ctx, d) }

// RunAPI runs plumbline-api until ctx ends.
func RunAPI(ctx context.Context, d Deps) error { return apirole.Run(ctx, d) }

// RunController runs plumbline-controller until ctx ends.
func RunController(ctx context.Context, d Deps) error { return controllerrole.Run(ctx, d) }

// RunDepotHTTP runs depot-http until ctx ends (Spec 6.6).
func RunDepotHTTP(ctx context.Context, d Deps) error { return depothttprole.Run(ctx, d) }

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
		return RunDepotHTTP(ctx, d)
	}
	return fmt.Errorf("unknown role %q", role)
}
