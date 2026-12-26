package pkgapi

import (
	"context"
	"strconv"

	"github.com/99designs/gqlgen/graphql"

	"github.com/coderpunch/plumbline/internal/pkgapi/model"
	"github.com/coderpunch/plumbline/internal/pkgapi/packagesgql"
	"github.com/coderpunch/plumbline/internal/pkgapi/repositorygql"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/cursor"
)

// The page size rule of Spec 7.7 "Pagination" (GQL:L31-L32): first is 50
// when absent, from 1 to 10000, and a larger value becomes 10000.
const (
	defaultFirst = 50
	maxFirst     = 10000
)

// The op values of the cursors: the root fields (Spec 7.7 "Pagination").
const (
	opSearchPackages = "searchPackages"
	opSearchUsages   = "searchUsages"
)

// resolver is the ResolverRoot of both exec packages: Query of
// packages.graphql and RepositoryQuery of repository-packages.graphql have
// the same resolvers.
type resolver struct{ s *Server }

var (
	_ packagesgql.ResolverRoot   = resolver{}
	_ repositorygql.ResolverRoot = resolver{}
)

func (r resolver) Query() packagesgql.QueryResolver { return queryResolver(r) }

func (r resolver) RepositoryQuery() repositorygql.RepositoryQueryResolver { return queryResolver(r) }

type queryResolver struct{ s *Server }

// pageSize applies the rule of first; a value below 1 is BAD_USER_INPUT
// (Spec 7.7 "Pagination"). An explicit null is the default, as an absent
// argument. Design choice: GraphQL lets an explicit null replace a default;
// Spec 7.7 gives no rule for it.
func pageSize(first *int) (int, error) {
	if first == nil {
		return defaultFirst, nil
	}
	if *first < 1 {
		return 0, codedError(CodeBadUserInput, "first must be from 1 to 10000")
	}
	return min(*first, maxFirst), nil
}

// filterHash is the field f of the cursors of a root field: the hash of the
// scope and of the filters (Spec 7.7 "Pagination").
func filterHash(s pkgindex.Scope, canonicalFilter string) string {
	return cursor.Hash(s.Canonical() + "|" + canonicalFilter)
}

func invalidCursor() error {
	return codedError(CodeInvalidCursor, "the cursor does not decode or belongs to other filters")
}

// readPage reads one page of a root field from the index, one at a time on
// the connection of the request, and takes its size from the memory budget
// (Spec 7.7 "Memory budget"). Above the budget it reads no more page.
func readPage[T any](ctx context.Context, s *Server, req *request, size func(*T) int,
	read func() (pkgindex.Page[T], error)) (pkgindex.Page[T], error) {
	req.mu.Lock()
	defer req.mu.Unlock()
	if req.budget.over.Load() {
		return pkgindex.Page[T]{}, errOverBudget
	}
	page, err := read()
	if err != nil {
		return pkgindex.Page[T]{}, s.timeLimitOrInternal(ctx, err)
	}
	var n int64
	for i := range page.Items {
		n += int64(size(&page.Items[i]))
	}
	if !req.budget.spend(n) {
		return pkgindex.Page[T]{}, errOverBudget
	}
	return page, nil
}

// SearchPackages resolves searchPackages (Spec 7.7 "Filter semantics").
func (q queryResolver) SearchPackages(ctx context.Context, packageNameContains, registryURL *string,
	abandoned, deprecated, replacementAvailable *bool, first *int, after *string,
) (*model.PackageConnection, error) {
	req := requestFrom(ctx)
	n, err := pageSize(first)
	if err != nil {
		return nil, err
	}
	f := pkgindex.PackageFilter{PackageNameContains: packageNameContains, RegistryURL: registryURL,
		Abandoned: abandoned, Deprecated: deprecated, ReplacementAvailable: replacementAvailable}
	hash := filterHash(req.scope, f.Canonical())
	var key *pkgindex.PackageKey
	if after != nil {
		k, err := cursor.Decode(*after, opSearchPackages, hash, 3)
		if err != nil {
			return nil, invalidCursor()
		}
		key = &pkgindex.PackageKey{Datasource: k[0], PackageName: k[1], RegistryURL: k[2]}
	}
	var page pkgindex.Page[pkgindex.PackageSummary]
	if req.scope.Kind != pkgindex.ScopeEmpty { // Spec 7.2 rule 5: an empty scope lists nothing
		page, err = readPage(ctx, q.s, req, (*pkgindex.PackageSummary).Bytes, func() (pkgindex.Page[pkgindex.PackageSummary], error) {
			return q.s.o.Store.SearchPackages(ctx, req.q, req.scope, f, key, n)
		})
		if err != nil {
			return nil, err
		}
	}
	out := &model.PackageConnection{Nodes: make([]*model.PackageSummary, 0, len(page.Items)), PageInfo: &model.PageInfo{HasNextPage: page.HasNext}}
	for _, p := range page.Items {
		out.Nodes = append(out.Nodes, &model.PackageSummary{Datasource: p.Datasource, PackageName: p.PackageName, RegistryURL: p.RegistryURL})
	}
	if l := len(page.Items); l > 0 {
		last := page.Items[l-1]
		c, err := cursor.Encode(opSearchPackages, hash, []string{last.Datasource, last.PackageName, last.RegistryURL})
		if err != nil {
			// The caps of the index writer keep every cursor below the limit
			// (Spec 7.7 "Index writes"); a longer one is a fault.
			return nil, q.s.timeLimitOrInternal(ctx, err)
		}
		out.PageInfo.EndCursor = &c
	}
	return out, nil
}

// SearchUsages resolves searchUsages of both schemas (Spec 7.7 "Filter
// semantics"). It loads the update targets only when the query selects
// nodes.updateTargets.
func (q queryResolver) SearchUsages(ctx context.Context, datasource, packageName, packageNameContains, registryURL,
	currentValue, currentDigest, lockedVersion *string, abandoned, deprecated, replacementAvailable *bool,
	first *int, after *string,
) (*model.UsageConnection, error) {
	req := requestFrom(ctx)
	n, err := pageSize(first)
	if err != nil {
		return nil, err
	}
	f := pkgindex.UsageFilter{Datasource: datasource, PackageName: packageName, PackageNameContains: packageNameContains,
		RegistryURL: registryURL, CurrentValue: currentValue, CurrentDigest: currentDigest, LockedVersion: lockedVersion,
		Abandoned: abandoned, Deprecated: deprecated, ReplacementAvailable: replacementAvailable}
	hash := filterHash(req.scope, f.Canonical())
	var key *pkgindex.UsageKey
	if after != nil {
		k, err := cursor.Decode(*after, opSearchUsages, hash, 2)
		if err != nil {
			return nil, invalidCursor()
		}
		id, err := strconv.ParseInt(k[1], 10, 64)
		if err != nil || id < 1 {
			return nil, invalidCursor()
		}
		key = &pkgindex.UsageKey{FullName: k[0], ID: id}
	}
	var page pkgindex.Page[pkgindex.Usage]
	if req.scope.Kind != pkgindex.ScopeEmpty {
		page, err = readPage(ctx, q.s, req, (*pkgindex.Usage).Bytes, func() (pkgindex.Page[pkgindex.Usage], error) {
			return q.s.o.Store.SearchUsages(ctx, req.q, req.scope, f, key, n, selectsUpdateTargets(ctx))
		})
		if err != nil {
			return nil, err
		}
	}
	out := &model.UsageConnection{Nodes: make([]*model.Usage, 0, len(page.Items)), PageInfo: &model.PageInfo{HasNextPage: page.HasNext}}
	for i := range page.Items {
		out.Nodes = append(out.Nodes, usageModel(&page.Items[i]))
	}
	if l := len(page.Items); l > 0 {
		last := page.Items[l-1]
		c, err := cursor.Encode(opSearchUsages, hash, []string{last.Repository, strconv.FormatInt(last.ID, 10)})
		if err != nil {
			return nil, q.s.timeLimitOrInternal(ctx, err)
		}
		out.PageInfo.EndCursor = &c
	}
	return out, nil
}

// selectsUpdateTargets reports whether the selection of the current root
// field holds nodes { updateTargets }, also through fragments.
func selectsUpdateTargets(ctx context.Context) bool {
	opCtx := graphql.GetOperationContext(ctx)
	for _, f := range graphql.CollectFieldsCtx(ctx, []string{"UsageConnection"}) {
		if f.Name != "nodes" {
			continue
		}
		for _, c := range graphql.CollectFields(opCtx, f.Selections, []string{"Usage"}) {
			if c.Name == "updateTargets" {
				return true
			}
		}
	}
	return false
}

// usageModel maps one index row to the type Usage (Spec 7.7 Usage field
// table).
func usageModel(u *pkgindex.Usage) *model.Usage {
	m := &model.Usage{
		Repository:         &model.Repository{FullName: u.Repository},
		PackageName:        u.PackageName,
		RegistryURL:        u.RegistryURL,
		BaseBranch:         u.BaseBranch,
		PackageFilePath:    u.PackageFilePath,
		Manager:            u.Manager,
		DepType:            u.DepType,
		DepName:            u.DepName,
		CurrentValue:       u.CurrentValue,
		CurrentDigest:      u.CurrentDigest,
		LockedVersion:      u.LockedVersion,
		SourceURL:          u.SourceURL,
		Datasource:         u.Datasource,
		Abandoned:          u.Abandoned,
		Deprecated:         u.Deprecated,
		DeprecationMessage: u.DeprecationMessage,
		SkipReason:         u.SkipReason,
		IndexedAt:          restapi.FormatTime(u.IndexedAt),
		UpdateTargets:      make([]*model.UpdateTarget, 0, len(u.UpdateTargets)),
	}
	// Spec 7.7: replacement is null without a replacement update; the
	// stored '' is a replacement update without a valid newName, which
	// gives {"newName": null} (Design choice: M5 Q-18).
	if u.ReplacementName != nil {
		m.Replacement = &model.Replacement{NewName: nonEmpty(*u.ReplacementName)}
	}
	for _, t := range u.UpdateTargets {
		st := &model.UpdateState{BranchName: t.BranchName, State: t.State, IndexedAt: restapi.FormatTime(t.IndexedAt)}
		if t.PRNumber != nil {
			pr := int(*t.PRNumber)
			st.PrNumber = &pr
		}
		m.UpdateTargets = append(m.UpdateTargets, &model.UpdateTarget{
			UpdateType: t.UpdateType, ToVersion: t.ToVersion, ToDigest: t.ToDigest, ToValue: t.ToValue, UpdateState: st,
		})
	}
	return m
}

// nonEmpty maps the empty string to null: the stored replacement_name ”
// is a replacement update without a valid newName (Design choice: M5
// Q-18).
func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
