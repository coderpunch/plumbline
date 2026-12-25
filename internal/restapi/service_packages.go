package restapi

import (
	"context"
	"strconv"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// PackagePage and UsagePage are the pages of the Packages screen (Spec 8.6):
// the rows of searchPackages and searchUsages and the cursor of the next
// page ("" on the last page; the screen shows no total).
type (
	PackagePage = Page[pkgindex.PackageSummary]
	UsagePage   = Page[pkgindex.Usage]
)

// The cursor operations of the Packages screen (Spec 7.2: the cursor names
// its operation). The screen reads the index through the Store, not through
// GraphQL, so its cursors are its own.
const (
	opUIPackages = "ui:packages"
	opUIUsages   = "ui:usages"
)

// The operations whose authorization and audit rows the Packages screen
// uses (Spec 8.1: the UI calls the service layer of the REST operation;
// Spec 8.4 permission matrix rows 5, 6, 23 and 25).
const (
	opSystemPackagesGraphql    = "systemPackagesGraphql"
	opOrgPackagesGraphql       = "orgPackagesGraphql"
	opEnqueueSystemPackageJobs = "enqueueSystemPackageJobs"
	opEnqueueOrgPackageJobs    = "enqueueOrgPackageJobs"
)

// packageScope authorizes a read of the Packages screen and returns its
// scope: org "" is all organizations (System, as systemPackagesGraphql);
// else the organization org (org:write, as orgPackagesGraphql), with org
// rule 5 of Spec 7.2 for a name without a row (Design choice: M5 Q-28).
func (s *Service) packageScope(ctx context.Context, c *call, org string) (pkgindex.Scope, error) {
	h := s.h
	if h.packages == nil || h.pool == nil {
		return pkgindex.Scope{}, errPackagesNotWired
	}
	if org == "" {
		if err := h.system(c); err != nil {
			return pkgindex.Scope{}, err
		}
		return pkgindex.Scope{Kind: pkgindex.ScopeSystem}, nil
	}
	if err := checkOrgName(org); err != nil {
		return pkgindex.Scope{}, err
	}
	if err := h.authorize(c, orgRequirement(c, org)); err != nil {
		return pkgindex.Scope{}, err
	}
	return h.orgScope(ctx, c, org)
}

// packageOp is the operation of a Packages screen call on org.
func packageOp(org, system, scoped string) string {
	if org == "" {
		return system
	}
	return scoped
}

// textFilters refuses a filter value that is not UTF-8 text or that has
// U+0000 (Spec 7.2 "Filters"): 400 invalid-parameter.
func textFilters(vals map[string]*string) error {
	for k, v := range vals {
		if v != nil && !isText(*v) {
			return apierr.Newf(apierr.CodeInvalidParameter, "%s must be UTF-8 text without NUL", k)
		}
	}
	return nil
}

// SearchPackages is the package list of the Packages screen (Spec 8.6,
// searchPackages of Spec 7.7): the distinct triples of the scope that match
// f, first rows from cursor. org "" is all organizations and needs System;
// else org:write on org. first is ui.pageSize (pageLimit).
func (s *Service) SearchPackages(ctx context.Context, p *auth.Principal, org string, f pkgindex.PackageFilter, cursor string, first int) (PackagePage, error) {
	var out PackagePage
	err := s.run(ctx, p, packageOp(org, opSystemPackagesGraphql, opOrgPackagesGraphql), func(c *call) error {
		scope, err := s.packageScope(ctx, c, org)
		if err != nil {
			return err
		}
		if err := textFilters(map[string]*string{"packageNameContains": f.PackageNameContains,
			"registryUrl": f.RegistryURL}); err != nil {
			return err
		}
		filter := scope.Canonical() + "\n" + f.Canonical()
		var after *pkgindex.PackageKey
		if cursor != "" {
			k, err := DecodeCursor(cursor, opUIPackages, filter, 3)
			if err != nil {
				return err
			}
			after = &pkgindex.PackageKey{Datasource: k[0], PackageName: k[1], RegistryURL: k[2]}
		}
		pg, err := s.h.packages.SearchPackages(ctx, s.h.pool, scope, f, after, pageLimit(first))
		if err != nil {
			return err
		}
		out.Items = pg.Items
		if pg.HasNext && len(pg.Items) > 0 {
			last := pg.Items[len(pg.Items)-1]
			out.Next = EncodeCursor(opUIPackages, filter, []string{last.Datasource, last.PackageName, last.RegistryURL})
		}
		return nil
	})
	return out, err
}

// SearchUsages is the usage list of the Packages screen (Spec 8.6,
// searchUsages of Spec 7.7) with the update targets of each usage; the
// scope and the authorization are those of SearchPackages.
func (s *Service) SearchUsages(ctx context.Context, p *auth.Principal, org string, f pkgindex.UsageFilter, cursor string, first int) (UsagePage, error) {
	var out UsagePage
	err := s.run(ctx, p, packageOp(org, opSystemPackagesGraphql, opOrgPackagesGraphql), func(c *call) error {
		scope, err := s.packageScope(ctx, c, org)
		if err != nil {
			return err
		}
		if err := textFilters(map[string]*string{"datasource": f.Datasource, "packageName": f.PackageName,
			"packageNameContains": f.PackageNameContains, "registryUrl": f.RegistryURL,
			"currentValue": f.CurrentValue, "currentDigest": f.CurrentDigest, "lockedVersion": f.LockedVersion}); err != nil {
			return err
		}
		filter := scope.Canonical() + "\n" + f.Canonical()
		var after *pkgindex.UsageKey
		if cursor != "" {
			k, err := DecodeCursor(cursor, opUIUsages, filter, 2)
			if err != nil {
				return err
			}
			id, perr := strconv.ParseInt(k[1], 10, 64)
			if perr != nil || id < 1 {
				return apierr.New(apierr.CodeInvalidCursor, MessageInvalidCursor)
			}
			after = &pkgindex.UsageKey{FullName: k[0], ID: id}
		}
		pg, err := s.h.packages.SearchUsages(ctx, s.h.pool, scope, f, after, pageLimit(first), true)
		if err != nil {
			return err
		}
		out.Items = pg.Items
		if pg.HasNext && len(pg.Items) > 0 {
			last := pg.Items[len(pg.Items)-1]
			out.Next = EncodeCursor(opUIUsages, filter, []string{last.Repository, strconv.FormatInt(last.ID, 10)})
		}
		return nil
	})
	return out, err
}

// EnqueuePackageJobs is the Run action of the Packages screen (Spec 8.6):
// the package job trigger of Spec 7.7 with the request ID of the UI request
// (the dedup key package-fanout:<request ID>). org "" is the System scope
// (enqueueSystemPackageJobs: System, and the audit row package-jobs.enqueue
// through this service layer, Spec 8.3); else the organization org
// (enqueueOrgPackageJobs: org:write, no audit row, org rule 5 of Spec 7.2).
// It returns the number of matched repositories.
func (s *Service) EnqueuePackageJobs(ctx context.Context, p *auth.Principal, org string, f pkgindex.TriggerFilter, requestID string) (int, error) {
	var n int
	err := s.run(ctx, p, packageOp(org, opEnqueueSystemPackageJobs, opEnqueueOrgPackageJobs), func(c *call) error {
		h := s.h
		// The dedup key package-fanout:<request ID> needs an ID; a caller
		// without one gets the ID of the call, else a fresh UUID, never an
		// empty ID that would join the runs of other requests.
		if requestID == "" {
			requestID = c.requestID()
		}
		if requestID == "" {
			requestID = uuid.NewString()
		}
		if org == "" {
			// Spec 8.3: the target is set before the checks, so the denied
			// row names the package.
			if f.Datasource != "" && f.PackageName != "" && isText(f.Datasource) && isText(f.PackageName) {
				c.target = packageTarget(f.Datasource, f.PackageName)
			}
			if err := h.system(c); err != nil {
				return err
			}
			if err := checkTrigger(f); err != nil {
				return err
			}
			var err error
			n, err = h.enqueuePackageJobs(c, pkgindex.Scope{Kind: pkgindex.ScopeSystem}, nil, f, requestID)
			return err
		}
		if err := checkOrgName(org); err != nil {
			return err
		}
		if err := h.authorize(c, orgRequirement(c, org)); err != nil {
			return err
		}
		if err := checkTrigger(f); err != nil {
			return err
		}
		var err error
		n, err = h.enqueueOrgPackages(c, org, f, requestID)
		return err
	})
	return n, err
}
