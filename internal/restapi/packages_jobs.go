package restapi

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// errPackagesNotWired is the fault of a package operation without its part
// in Options (Packages, PackageGraphQL): 500 internal, a wiring error (M5
// plan Section 2.5).
var errPackagesNotWired = errors.New("restapi: the package operation is not wired")

// EnqueuePackageJobsResponse is the OA schema EnqueuePackageJobsResponse
// (OA:L2205-L2214, additionalProperties false): the 202 body of the package
// job trigger has exactly this member (Spec 7.7 "Package job trigger" step
// 4).
type EnqueuePackageJobsResponse struct {
	MatchedRepositories int `json:"matchedRepositories"`
}

// The query parameters of the package job trigger (Spec 7.7 step 2,
// OA:L265-L271).
const (
	qpRegistryURL   = "registryUrl"
	qpCurrentValue  = "currentValue"
	qpCurrentDigest = "currentDigest"
	qpLockedVersion = "lockedVersion"
)

// triggerQuery reads the optional query filters of the package job trigger
// (Spec 7.7 "Package job trigger"): registryUrl, currentValue, currentDigest
// and lockedVersion. A value that does not decode, that is not UTF-8 text or
// that has U+0000, and a parameter that is in the query more than one time,
// get 400 invalid-parameter. An empty value is an exact filter on the empty
// string (a non-nil pointer to ""). Unknown parameters are ignored, as on
// the other EE operations; a bad escape in an unknown parameter is ignored
// too.
func triggerQuery(rawQuery string, f *pkgindex.TriggerFilter) error {
	dst := map[string]**string{
		qpRegistryURL: &f.RegistryURL, qpCurrentValue: &f.CurrentValue,
		qpCurrentDigest: &f.CurrentDigest, qpLockedVersion: &f.LockedVersion,
	}
	seen := map[string]bool{}
	for part := range strings.SplitSeq(rawQuery, "&") {
		if part == "" {
			continue
		}
		rawKey, rawVal, _ := strings.Cut(part, "=")
		key, err := url.QueryUnescape(rawKey)
		if err != nil {
			continue
		}
		p, known := dst[key]
		if !known {
			continue
		}
		if seen[key] {
			return apierr.Newf(apierr.CodeInvalidParameter, "the query parameter %s is repeated", key)
		}
		seen[key] = true
		v, err := url.QueryUnescape(rawVal)
		if err != nil || !isText(v) {
			return apierr.Newf(apierr.CodeInvalidParameter, "the query parameter %s is not valid text", key)
		}
		*p = &v
	}
	return nil
}

// checkTrigger applies the text rule of triggerQuery and the empty rule of
// step 1 to a TriggerFilter of the service layer (the Packages screen,
// Spec 8.6): an empty or non-text datasource or packageName, or an optional
// filter that is not text, gets 400 invalid-parameter.
func checkTrigger(f pkgindex.TriggerFilter) error {
	if f.Datasource == "" || !isText(f.Datasource) {
		return apierr.New(apierr.CodeInvalidParameter, "the path parameter datasource is empty or not valid")
	}
	if f.PackageName == "" || !isText(f.PackageName) {
		return apierr.New(apierr.CodeInvalidParameter, "the path parameter packageName is empty or not valid")
	}
	for k, v := range map[string]*string{qpRegistryURL: f.RegistryURL, qpCurrentValue: f.CurrentValue,
		qpCurrentDigest: f.CurrentDigest, qpLockedVersion: f.LockedVersion} {
		if v != nil && !isText(*v) {
			return apierr.Newf(apierr.CodeInvalidParameter, "the query parameter %s is not valid text", k)
		}
	}
	return nil
}

// packagePathFilter decodes the datasource and packageName segments one
// time (Spec 7.7 step 1, Spec 7.2 rule 1) and reads the query filters.
func packagePathFilter(c *call, dsEscaped, pnEscaped string) (pkgindex.TriggerFilter, error) {
	var f pkgindex.TriggerFilter
	var err error
	if f.Datasource, err = decodePackageSegment(dsEscaped, "datasource"); err != nil {
		return f, err
	}
	if f.PackageName, err = decodePackageSegment(pnEscaped, "packageName"); err != nil {
		return f, err
	}
	return f, triggerQuery(c.r.URL.RawQuery, &f)
}

// enqueueSystemPackageJobs is POST
// /system/v1beta1/packages/{datasource}/{packageName}/jobs (EE-118, Spec
// 7.3.1 row 6, Spec 7.7 "Package job trigger"): the count over all
// organizations, the task package-fanout of type internal and the audit row
// package-jobs.enqueue (ok also for 0 matches, Spec 8.3). ServeHTTP already
// checked System and set the audit target from the path (targetPackage).
func (h *Handler) enqueueSystemPackageJobs(c *call) error {
	f, err := packagePathFilter(c, c.params[0], c.params[1])
	if err != nil {
		return err
	}
	n, err := h.enqueuePackageJobs(c, pkgindex.Scope{Kind: pkgindex.ScopeSystem}, nil, f, c.requestID())
	if err != nil {
		return err
	}
	h.writeJSON(c, http.StatusAccepted, EnqueuePackageJobsResponse{MatchedRepositories: n})
	return nil
}

// enqueueOrgPackageJobs is POST
// /api/v1beta1/orgs/{org}/-/packages/{datasource}/{packageName}/jobs
// (EE-137, Spec 7.3.1 row 25, Spec 7.7): one organization, org:write (Spec
// 8.4), the task package-fanout of type external with the org_id, no audit
// row (Spec 8.3). An organization without a row follows org rule 5 of Spec
// 7.2: a caller with the scope on every name gets 202 with 0 matches, any
// other caller 403.
func (h *Handler) enqueueOrgPackageJobs(c *call) error {
	org, err := SplitOrg(c.params[0], orgsBetaPrefix, false)
	if err != nil {
		return err
	}
	if err := h.authorize(c, orgRequirement(c, org)); err != nil {
		return err
	}
	f, err := packagePathFilter(c, c.params[1], c.params[2])
	if err != nil {
		return err
	}
	n, err := h.enqueueOrgPackages(c, org, f, c.requestID())
	if err != nil {
		return err
	}
	h.writeJSON(c, http.StatusAccepted, EnqueuePackageJobsResponse{MatchedRepositories: n})
	return nil
}

// enqueueOrgPackages runs the trigger on the organization org after the
// authorization: the org lookup with rule 5, then enqueuePackageJobs.
func (h *Handler) enqueueOrgPackages(c *call, org string, f pkgindex.TriggerFilter, requestID string) (int, error) {
	if h.packages == nil {
		return 0, errPackagesNotWired
	}
	o, err := lookupOrg(c.ctx(), h.pool, org)
	if err != nil {
		return 0, err
	}
	if o == nil {
		// Spec 7.2 org rule 5 (Design choice: M5 Q-28): no row gives the
		// empty result to a caller with the scope on every name.
		if holdsEveryName(c.p, routeScopes(c)) {
			return 0, nil
		}
		return 0, errForbidden{}
	}
	id := o.ID
	return h.enqueuePackageJobs(c, pkgindex.Scope{Kind: pkgindex.ScopeOrg, OrgID: id}, &id, f, requestID)
}

// enqueuePackageJobs is steps 2 and 3 of the package job trigger (Spec 7.7)
// in one transaction: the distinct matching repositories of the scope
// (Store.MatchingRepos, which leaves out disabled repositories, disabled,
// suspended and removed organizations), one task package-fanout when the
// count is not 0 (tasks.PackageFanout: dedup
// package-fanout:<Plumbline-Request-Id>, requested_by the actor), and the
// audit row of the route if it has one (package-jobs.enqueue of the System
// operation, with details {"repositories": n}, also for 0). It returns the
// count.
func (h *Handler) enqueuePackageJobs(c *call, s pkgindex.Scope, orgID *int64, f pkgindex.TriggerFilter, requestID string) (int, error) {
	if h.packages == nil {
		return 0, errPackagesNotWired
	}
	ctx := c.ctx()
	var n int
	err := h.inTx(ctx, func(tx pgx.Tx) error {
		refs, err := h.packages.MatchingRepos(ctx, tx, s, f)
		if err != nil {
			return err
		}
		n = len(refs)
		if n > 0 {
			ids := make([]int64, n)
			for i, r := range refs {
				ids[i] = r.ID
			}
			t, err := tasks.PackageFanout(orgID, ids, requestID, c.p.Subject)
			if err != nil {
				return err
			}
			if _, _, err := h.tasks.Add(ctx, tx, t); err != nil {
				return err
			}
		}
		return h.audit(ctx, tx, c, auditOK, map[string]any{"repositories": n})
	})
	return n, err
}
