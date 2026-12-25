package restapi

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/pkgindex"
)

// PackageGraphQLTimeLimit is the time limit of one GraphQL request (Spec 7.7
// "Time limit": 10 s, initial, from the start of the handler). It runs from
// the start of the request (the start of the write deadline of ServeHTTP),
// so the path check and the authorization use part of it. The handler sets
// the rest on the request context before the scope lookup: an expiry
// before the operation starts gives 500 internal, and the engine runs with
// what is left. The authorization itself keeps its own lookup budget
// (AuthDeadline), so a slow platform still gives rbac-unavailable; the
// answer thus ends by max(AuthDeadline, 10 s), before ResponseWriteDeadline
// (Design choice: M5 Q-27).
const PackageGraphQLTimeLimit = 10 * time.Second

// systemPackagesGraphql is POST /system/v1beta1/packages/graphql (EE-117,
// Spec 7.3.1 row 5, Spec 7.7): the root Query over all organizations.
// ServeHTTP already checked System.
func (h *Handler) systemPackagesGraphql(c *call) error {
	return h.serveGraphQL(c, pkgindex.EndpointSystem, func(ctx context.Context) (pkgindex.Scope, error) {
		// Spec 7.7 "Faults": Plumbline gets a database connection before
		// the operation starts; a fault there is 500 internal.
		if err := h.pool.Ping(ctx); err != nil {
			return pkgindex.Scope{}, err
		}
		return pkgindex.Scope{Kind: pkgindex.ScopeSystem}, nil
	})
}

// orgPackagesGraphql is POST /api/v1beta1/orgs/{org}/-/packages/graphql
// (EE-135, Spec 7.3.1 row 23, Spec 7.7): the root Query over one
// organization; org:write (Spec 8.4). A bad org path gets 400 with a
// GraphqlResponse and the code BAD_REQUEST (Spec 7.7 "Request errors",
// Spec 7.2 org rule 4). An organization without a row follows org rule 5:
// empty lists for a caller with the scope on every name, else 403 (Design
// choice: M5 Q-28).
func (h *Handler) orgPackagesGraphql(c *call) error {
	org, err := SplitOrg(c.params[0], orgsBetaPrefix, false)
	if err != nil {
		h.writeGraphQLPathError(c, pkgindex.EndpointOrg, err)
		return nil
	}
	if err := h.authorize(c, orgRequirement(c, org)); err != nil {
		return err
	}
	return h.serveGraphQL(c, pkgindex.EndpointOrg, func(ctx context.Context) (pkgindex.Scope, error) {
		return h.orgScope(ctx, c, org)
	})
}

// repoPackagesGraphql is POST /api/v1beta1/repos/{orgRepo}/-/packages/graphql
// (EE-136, Spec 7.3.1 row 24, Spec 7.7): the root RepositoryQuery over one
// repository; repo:write (Spec 8.4). A bad orgRepo path gets 400 BAD_REQUEST
// (Spec 7.2 rule 5). A repository without a row, a removed repository and a
// disabled repository follow org rule 5 of Spec 7.2 (repoPackagesGraphql
// bullet) and Spec 7.7 "Faults": empty lists for a caller with the scope on
// every name, else 403 (repoScope).
func (h *Handler) repoPackagesGraphql(c *call) error {
	orgRepo, _, err := SplitOrgRepo(c.params[0], repoBetaPrefix)
	if err != nil {
		h.writeGraphQLPathError(c, pkgindex.EndpointRepo, err)
		return nil
	}
	if err := h.authorizeRepoName(c, orgRepo); err != nil {
		return err
	}
	return h.serveGraphQL(c, pkgindex.EndpointRepo, func(ctx context.Context) (pkgindex.Scope, error) {
		return h.repoScope(ctx, c, orgRepo)
	})
}

// writeGraphQLPathError writes the 400 GraphqlResponse BAD_REQUEST of a bad
// org or orgRepo path on the three GraphQL operations (Spec 7.7 "Request
// errors", Spec 7.2; Design choice: M5 Q-23), with the message of the
// ErrorResponse that the other operations give. It counts the request as
// result error of the endpoint ep (Spec 10.4.7: error includes
// BAD_REQUEST).
func (h *Handler) writeGraphQLPathError(c *call, ep pkgindex.Endpoint, err error) {
	msg := "the path is not valid"
	if e, ok := asAPIError(err); ok {
		msg = e.Message
	}
	h.countGraphQLError(ep)
	pkgindex.WriteBadRequest(c.w, c.r, msg)
}

// serveGraphQL is the common part of the three GraphQL operations after the
// path and the authorization: the rest of the time limit, the body (read
// under the limit of Spec 7.1: body-too-large stays an ErrorResponse), the
// scope, then the engine (Spec 7.7 "Transport and limits"). A fault before
// the operation (the wiring, the time limit, the scope lookup or the
// connection check) gives 500 internal and counts as result error (Spec
// 10.4.7); errForbidden of rule 5 is an authorization outcome and does not
// count.
func (h *Handler) serveGraphQL(c *call, ep pkgindex.Endpoint, resolve func(ctx context.Context) (pkgindex.Scope, error)) error {
	ctx, cancel := context.WithTimeout(c.ctx(), h.graphQLTimeLeft(c))
	defer cancel()
	body, err := readBody(c.r)
	if err != nil {
		return err
	}
	scope, err := h.graphQLScope(ctx, resolve)
	if err != nil {
		if _, denied := err.(errForbidden); !denied {
			h.countGraphQLError(ep)
		}
		return err
	}
	h.packageGQL.Serve(c.w, c.r.WithContext(ctx), pkgindex.GraphQLCall{
		Endpoint: ep, Scope: scope, Body: body, Mode: string(c.mode),
	})
	return nil
}

// graphQLTimeLeft is what is left of PackageGraphQLTimeLimit since the
// start of the request c (Spec 7.7 "Time limit"). The elapsed time is read
// on the clock of the handler, as the start is.
func (h *Handler) graphQLTimeLeft(c *call) time.Duration {
	if c.start.IsZero() {
		return PackageGraphQLTimeLimit
	}
	return PackageGraphQLTimeLimit - h.now().Sub(c.start)
}

// graphQLScope checks the wiring and the time limit, then resolves the
// scope (Spec 7.7: "Before the operation starts, the expiry gives 500
// internal").
func (h *Handler) graphQLScope(ctx context.Context, resolve func(ctx context.Context) (pkgindex.Scope, error)) (pkgindex.Scope, error) {
	if h.packageGQL == nil || h.pool == nil {
		return pkgindex.Scope{}, errPackagesNotWired
	}
	if err := ctx.Err(); err != nil {
		return pkgindex.Scope{}, fmt.Errorf("the time limit of the GraphQL request ended before the operation: %w", err)
	}
	return resolve(ctx)
}

// countGraphQLError counts plumbline_graphql_requests_total{endpoint=ep,
// result="error"} for a request that the engine does not see (Spec 10.4.7).
func (h *Handler) countGraphQLError(ep pkgindex.Endpoint) {
	if h.metrics.API != nil && h.metrics.API.GraphQLRequests != nil {
		h.metrics.API.GraphQLRequests.WithLabelValues(string(ep), "error").Inc()
	}
}

// orgScope is the scope of the organization org (Spec 7.7): the org row
// with o.id, or ScopeEmpty for a name without a row and a caller with the
// scope on every name (Spec 7.2 org rule 5), else errForbidden.
func (h *Handler) orgScope(ctx context.Context, c *call, org string) (pkgindex.Scope, error) {
	o, err := lookupOrg(ctx, h.pool, org)
	if err != nil {
		return pkgindex.Scope{}, err
	}
	if o == nil {
		return emptyScopeOr(c)
	}
	return pkgindex.Scope{Kind: pkgindex.ScopeOrg, OrgID: o.ID}, nil
}

// repoScope is the scope of the repository orgRepo (Spec 7.7): the repo row
// of an installed and enabled repository, else org rule 5 of Spec 7.2 as
// orgScope: a name without a row, a removed repository (also one of a
// removed organization) and a disabled repository give ScopeEmpty to a
// caller with the scope on every name and 403 to any other caller, such as
// a caller with RBAC scopes only (Spec 7.2 repoPackagesGraphql bullet, Spec
// 7.7 "Faults"). A suspended organization is not in the rule: its
// repositories keep their scope.
func (h *Handler) repoScope(ctx context.Context, c *call, orgRepo string) (pkgindex.Scope, error) {
	var ref *repoRef
	err := h.readTx(ctx, func(tx pgx.Tx) error {
		var err error
		ref, err = lookupRepo(ctx, tx, orgRepo)
		return err
	})
	if err != nil {
		return pkgindex.Scope{}, err
	}
	if ref == nil || ref.Removed || ref.Disabled {
		return emptyScopeOr(c)
	}
	return pkgindex.Scope{Kind: pkgindex.ScopeRepo, RepoID: ref.ID}, nil
}

// emptyScopeOr is rule 5 of Spec 7.2 for the package operations (Design
// choice: M5 Q-28): ScopeEmpty for a caller that holds a scope of the
// operation on every name, else 403.
func emptyScopeOr(c *call) (pkgindex.Scope, error) {
	if holdsEveryName(c.p, routeScopes(c)) {
		return pkgindex.Scope{Kind: pkgindex.ScopeEmpty}, nil
	}
	return pkgindex.Scope{}, errForbidden{}
}
