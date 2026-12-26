package pkgindex

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// MaxFirst is the largest page of a search: a larger first becomes 10000
// (Spec 7.7 "Pagination", GQL:L31-L32).
const MaxFirst = 10000

// MaxPageBytes is the largest size of a page of usages in the count of
// Usage.Bytes, 8 MiB (Spec 7.7 "Pagination", ADR-039): a page ends before
// the usage that goes above it, also with less than first items. A page
// always has the first usage, so a search always goes on. A usage of a
// normal report has about 1 to 2.5 KiB, thus only very large values or many
// update targets end a page early. The API and the UI hold a page in
// memory.
const MaxPageBytes = 8 << 20

// errFirst is the error of a search with first below 1. The GraphQL engine
// answers such a value with BAD_USER_INPUT before it calls the Store (Spec
// 7.7 "Pagination").
var errFirst = errors.New("pkgindex: first is below 1")

// PG is the Store on PostgreSQL (Spec 7.7, Spec 3.2.11).
type PG struct{}

// New returns the Store on PostgreSQL.
func New() *PG { return &PG{} }

var _ Store = (*PG)(nil)

// baseFilter is the filter of each search: the last indexed data of each
// installed, enabled repository of an enabled organization (Spec 7.7
// "Filter semantics"; r.removed_at IS NULL is the same as r.state =
// 'installed').
const baseFilter = `r.enabled AND r.removed_at IS NULL AND o.enabled`

// enqueueFilter is baseFilter plus the organizations whose jobs can run:
// each path that enqueues jobs from the index also excludes a suspended or
// removed organization (Spec 7.7 "Filter semantics", ADR-039).
const enqueueFilter = baseFilter + ` AND NOT o.suspended AND o.removed_at IS NULL`

// searchUsagesSQL is the searchUsages query of Spec 7.7 "Filter semantics"
// with the explicit column list of Spec 3.2.11 in place of u.*; the casts
// of $1, $2 and $14 are those of the spec (ADR-039).
const searchUsagesSQL = `
SELECT u.id, u.repo_id, r.full_name, u.package_name, u.datasource, u.registry_url, u.base_branch,
       u.package_file, u.manager, u.dep_type, u.dep_name, u.current_value, u.current_digest,
       u.locked_version, u.source_url, u.skip_reason, u.deprecation_message, u.abandoned,
       u.deprecated, u.replacement_name, u.indexed_at
  FROM plumbline.package_usage u
  JOIN plumbline.repo r ON r.id = u.repo_id
  JOIN plumbline.org  o ON o.id = r.org_id
 WHERE ` + baseFilter + `
   AND ($1::bigint IS NULL OR o.id = $1)
   AND ($2::bigint IS NULL OR r.id = $2)
   AND ($3::text  IS NULL OR u.datasource = $3)
   AND ($4::text  IS NULL OR u.package_name = $4)
   AND ($5::text  IS NULL OR lower(u.package_name) LIKE '%' || lower($5) || '%' ESCAPE '\')
   AND ($6::text  IS NULL OR u.registry_url = $6)
   AND ($7::text  IS NULL OR u.current_value = $7)
   AND ($8::text  IS NULL OR u.current_digest = $8)
   AND ($9::text  IS NULL OR u.locked_version = $9)
   AND ($10::bool IS NULL OR u.abandoned = $10)
   AND ($11::bool IS NULL OR ($11 AND u.deprecated))
   AND ($12::bool IS NULL OR ($12 AND u.replacement_name IS NOT NULL))
   AND ($13::text IS NULL OR (r.full_name, u.id) > ($13, $14::bigint))
 ORDER BY r.full_name, u.id
 LIMIT $15 + 1`

// searchUsagesTargetsSQL is searchUsagesSQL with the update targets of
// each usage of the page, in the order of the report (ordinal), as arrays
// of the columns of package_update_target. A usage without targets has
// NULL arrays.
//
// Design choice: the page and its targets are one statement, so that they
// come from one snapshot. Two statements in READ COMMITTED could see an
// index write that commits between them: the write deletes the old usages
// and their targets (U-30), so the page would show the old usages without
// targets (Spec 7.7 Usage table: updateTargets are the targets of the
// usage). The page is read first with its LIMIT, so that only the targets
// of the page are aggregated.
const searchUsagesTargetsSQL = `
WITH page AS (` + searchUsagesSQL + `)
SELECT p.*, t.update_types, t.to_versions, t.to_digests, t.to_values, t.branch_names, t.pr_numbers,
       t.branch_states, t.indexed_ats
  FROM page p
  LEFT JOIN LATERAL (
       SELECT array_agg(update_type ORDER BY ordinal) AS update_types,
              array_agg(to_version ORDER BY ordinal) AS to_versions,
              array_agg(to_digest ORDER BY ordinal) AS to_digests,
              array_agg(to_value ORDER BY ordinal) AS to_values,
              array_agg(branch_name ORDER BY ordinal) AS branch_names,
              array_agg(pr_number ORDER BY ordinal) AS pr_numbers,
              array_agg(branch_state ORDER BY ordinal) AS branch_states,
              array_agg(indexed_at ORDER BY ordinal) AS indexed_ats
         FROM plumbline.package_update_target
        WHERE usage_id = p.id) t ON true
 ORDER BY p.full_name, p.id`

// searchPackagesSQL is searchPackages: the distinct triples of the usages
// that match the filters of searchUsages that searchPackages has, ordered
// by the triple, with the triple as the keyset (Spec 7.7 "Filter
// semantics").
const searchPackagesSQL = `
SELECT DISTINCT u.datasource, u.package_name, u.registry_url
  FROM plumbline.package_usage u
  JOIN plumbline.repo r ON r.id = u.repo_id
  JOIN plumbline.org  o ON o.id = r.org_id
 WHERE ` + baseFilter + `
   AND ($1::bigint IS NULL OR o.id = $1)
   AND ($2::bigint IS NULL OR r.id = $2)
   AND ($3::text  IS NULL OR lower(u.package_name) LIKE '%' || lower($3) || '%' ESCAPE '\')
   AND ($4::text  IS NULL OR u.registry_url = $4)
   AND ($5::bool  IS NULL OR u.abandoned = $5)
   AND ($6::bool  IS NULL OR ($6 AND u.deprecated))
   AND ($7::bool  IS NULL OR ($7 AND u.replacement_name IS NOT NULL))
   AND ($8::text  IS NULL OR (u.datasource, u.package_name, u.registry_url) > ($8, $9::text, $10::text))
 ORDER BY u.datasource, u.package_name, u.registry_url
 LIMIT $11 + 1`

// matchingReposSQL is step 2 of the package job trigger (Spec 7.7): the
// distinct repositories of the scope with a usage that matches the path
// values and the query filters. An empty filter value is an exact filter
// on the empty string.
const matchingReposSQL = `
SELECT DISTINCT r.id, r.org_id, r.full_name
  FROM plumbline.package_usage u
  JOIN plumbline.repo r ON r.id = u.repo_id
  JOIN plumbline.org  o ON o.id = r.org_id
 WHERE ` + enqueueFilter + `
   AND ($1::bigint IS NULL OR o.id = $1)
   AND ($2::bigint IS NULL OR r.id = $2)
   AND u.datasource = $3::text
   AND u.package_name = $4::text
   AND ($5::text IS NULL OR u.registry_url = $5)
   AND ($6::text IS NULL OR u.current_value = $6)
   AND ($7::text IS NULL OR u.current_digest = $7)
   AND ($8::text IS NULL OR u.locked_version = $8)
 ORDER BY r.id`

// usedDatasourcesSQL is the list of the datasources of the index of the
// repositories that the remediate scan can enqueue (Spec 4.11.3 step 2).
const usedDatasourcesSQL = `
SELECT DISTINCT u.datasource
  FROM plumbline.package_usage u
  JOIN plumbline.repo r ON r.id = u.repo_id
  JOIN plumbline.org  o ON o.id = r.org_id
 WHERE ` + enqueueFilter + `
 ORDER BY u.datasource`

// matchByNameSQL is the name match of the remediate scan (Spec 4.11.3 step
// 5, Spec 4.11.6) for pairs of datasource and name (keys k). It has three
// parts, so that the first can use the index package_usage_name:
//
//   - a plain match of the lower-case name, for each datasource but pypi,
//     without the index rows named go of the datasources go and
//     golang-version;
//   - pypi: the PEP 503 form of the index name (each run of "-", "_" and
//     "." is one "-") equals the name of the key. The form of all names comes
//     first (MATERIALIZED): in a table without statistics, PostgreSQL
//     otherwise computes it for each pair of a key and a usage;
//   - go and golang-version: an index row named go matches the key name
//     stdlib only with dep_type toolchain (renovate vulnerabilities.ts
//     L207-L213).
//
// The caller gives the names in the form of the matcher (NameKey). Each
// repository counts once for each key.
const matchByNameSQL = `
WITH k (ds, name) AS (SELECT * FROM unnest($1::text[], $2::text[])),
     p (repo_id, name) AS MATERIALIZED (
       SELECT DISTINCT u.repo_id, regexp_replace(u.package_name_lower, '[-_.]+', '-', 'g')
         FROM plumbline.package_usage u
        WHERE u.datasource = 'pypi' AND EXISTS (SELECT FROM k WHERE k.ds = 'pypi'))
SELECT DISTINCT r.id, o.id, o.name, m.ds, m.name
  FROM (SELECT u.repo_id, k.ds, k.name
          FROM k
          JOIN plumbline.package_usage u ON u.package_name_lower = k.name AND u.datasource = k.ds
         WHERE k.ds <> 'pypi'
           AND NOT (k.ds IN ('go', 'golang-version') AND u.package_name_lower = 'go')
        UNION ALL
        SELECT p.repo_id, k.ds, k.name
          FROM k
          JOIN p ON p.name = k.name
         WHERE k.ds = 'pypi'
        UNION ALL
        SELECT u.repo_id, k.ds, k.name
          FROM k
          JOIN plumbline.package_usage u
            ON u.datasource = k.ds AND u.package_name_lower = 'go' AND u.dep_type = 'toolchain'
         WHERE k.ds IN ('go', 'golang-version') AND k.name = 'stdlib') m
  JOIN plumbline.repo r ON r.id = m.repo_id
  JOIN plumbline.org  o ON o.id = r.org_id
 WHERE ` + enqueueFilter + `
 ORDER BY r.id, m.ds, m.name`

// scopeArgs returns the parameters $1 (organization) and $2 (repository)
// of the scope; ok is false for ScopeEmpty and an unknown kind, whose lists
// are empty without a statement (Spec 7.2 rule 5).
func scopeArgs(s Scope) (org, repo *int64, ok bool) {
	switch s.Kind {
	case ScopeSystem:
		return nil, nil, true
	case ScopeOrg:
		id := s.OrgID
		return &id, nil, true
	case ScopeRepo:
		id := s.RepoID
		return nil, &id, true
	default:
		return nil, nil, false
	}
}

// isText reports whether a filter value can be a text parameter: valid
// UTF-8 without U+0000. PostgreSQL refuses another value in a text
// parameter. No stored value is such a value (Spec 7.7 "Index writes"), so
// a filter with it matches nothing.
func isText(p *string) bool {
	return p == nil || (utf8.ValidString(*p) && !strings.ContainsRune(*p, 0))
}

// likePattern escapes the LIKE wildcards %, _ and the escape character \
// of a packageNameContains value (Spec 7.7 filter table).
func likePattern(p *string) *string {
	if p == nil {
		return nil
	}
	s := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(*p)
	return &s
}

// clampFirst checks first: below 1 is an error, above MaxFirst becomes
// MaxFirst.
func clampFirst(first int) (int, error) {
	if first < 1 {
		return 0, errFirst
	}
	return min(first, MaxFirst), nil
}

// SearchUsages implements Store.
func (*PG) SearchUsages(ctx context.Context, q Querier, s Scope, f UsageFilter, after *UsageKey, first int,
	withTargets bool) (Page[Usage], error) {
	first, err := clampFirst(first)
	if err != nil {
		return Page[Usage]{}, err
	}
	org, repo, ok := scopeArgs(s)
	if !ok {
		return Page[Usage]{}, nil
	}
	for _, p := range []*string{f.Datasource, f.PackageName, f.PackageNameContains, f.RegistryURL,
		f.CurrentValue, f.CurrentDigest, f.LockedVersion} {
		if !isText(p) {
			return Page[Usage]{}, nil
		}
	}
	var afterName *string
	var afterID *int64
	if after != nil {
		if !isText(&after.FullName) {
			return Page[Usage]{}, nil
		}
		name, id := after.FullName, after.ID
		afterName, afterID = &name, &id
	}
	sql := searchUsagesSQL
	if withTargets {
		sql = searchUsagesTargetsSQL
	}
	canceled := new(atomic.Bool) // set by cancelRest
	qctx := context.WithValue(ctx, canceledKey{}, canceled)
	rows, err := q.Query(qctx, sql, org, repo, f.Datasource, f.PackageName,
		likePattern(f.PackageNameContains), f.RegistryURL, f.CurrentValue, f.CurrentDigest, f.LockedVersion,
		f.Abandoned, f.Deprecated, f.ReplacementAvailable, afterName, afterID, first)
	if err != nil {
		return Page[Usage]{}, err
	}
	defer rows.Close()
	var page Page[Usage]
	size := 0
	for rows.Next() {
		if len(page.Items) == first {
			page.HasNext = true
			break
		}
		var u Usage
		dest := []any{&u.ID, &u.RepoID, &u.Repository, &u.PackageName, &u.Datasource, &u.RegistryURL,
			&u.BaseBranch, &u.PackageFilePath, &u.Manager, &u.DepType, &u.DepName, &u.CurrentValue,
			&u.CurrentDigest, &u.LockedVersion, &u.SourceURL, &u.SkipReason, &u.DeprecationMessage,
			&u.Abandoned, &u.Deprecated, &u.ReplacementName, &u.IndexedAt}
		var t targetArrays
		if withTargets {
			dest = append(dest, &t.types, &t.toVersions, &t.toDigests, &t.toValues, &t.branches, &t.prs,
				&t.states, &t.indexedAts)
		}
		if err := rows.Scan(dest...); err != nil {
			return Page[Usage]{}, err
		}
		u.IndexedAt = u.IndexedAt.UTC()
		if withTargets {
			if u.UpdateTargets, err = t.targets(); err != nil {
				return Page[Usage]{}, err
			}
		}
		if size += u.Bytes(); size > MaxPageBytes && len(page.Items) > 0 {
			page.HasNext = true
			cancelRest(ctx, rows, canceled)
			break
		}
		page.Items = append(page.Items, u)
	}
	rows.Close()
	// The end of the statement that cancelRest asked for is no error, as
	// long as the request goes on.
	if err := rows.Err(); err != nil && (!CanceledOnPurpose(qctx, err) || ctx.Err() != nil) {
		return Page[Usage]{}, err
	}
	return page, nil
}

// canceledKey is the context key of the statement of SearchUsages. Its
// value is an *atomic.Bool that cancelRest sets.
type canceledKey struct{}

// cancelRest ends the statement of rows after a page that MaxPageBytes cut
// (Spec 7.7 "Pagination", ADR-039). rows.Close reads the result to its end,
// and PostgreSQL makes and sends the rows of LIMIT first + 1 one after the
// other: up to 10000 usages, each with 1 MiB of update targets. The cancel
// request ends the statement with SQLSTATE query_canceled, and the
// connection serves the next statement. canceled is set before the request.
//
// In a transaction (TxStatus not idle) rows.Close reads the rest, because
// the cancel would abort the transaction. A failed cancel request is no
// fault: rows.Close then reads the rest too. pgx then prepares the
// statement again on its next use on the connection (an error invalidates
// the cached statement).
func cancelRest(ctx context.Context, rows pgx.Rows, canceled *atomic.Bool) {
	c := rows.Conn()
	if c == nil || c.PgConn().TxStatus() != 'I' {
		return
	}
	canceled.Store(true)
	_ = c.PgConn().CancelRequest(ctx)
}

// CanceledOnPurpose reports whether err is the end of a statement of
// SearchUsages that cancelRest asked for. ctx is the context of the
// statement, as a pgx tracer gets it. Such an end is no database error:
// the error tracer of the roles does not count it in
// plumbline_db_errors_total (Spec 10.4.2).
func CanceledOnPurpose(ctx context.Context, err error) bool {
	c, ok := ctx.Value(canceledKey{}).(*atomic.Bool)
	if !ok || !c.Load() {
		return false
	}
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "57014" // query_canceled
}

// targetArrays holds the target columns of one row of
// searchUsagesTargetsSQL; each array has one element for each target.
type targetArrays struct {
	branches, states                       []string
	types, toVersions, toDigests, toValues []*string
	prs                                    []*int64
	indexedAts                             []time.Time
}

// errTargetArrays is the error of target arrays of different lengths,
// which the statement does not return.
var errTargetArrays = errors.New("pkgindex: update target arrays of different lengths")

// targets returns the update targets of the arrays in their order. A usage
// without targets gets an empty list (the SDL field updateTargets is a
// non-null list).
func (a targetArrays) targets() ([]UpdateTarget, error) {
	n := len(a.types)
	for _, l := range []int{len(a.toVersions), len(a.toDigests), len(a.toValues), len(a.branches), len(a.prs),
		len(a.states), len(a.indexedAts)} {
		if l != n {
			return nil, errTargetArrays
		}
	}
	out := make([]UpdateTarget, n)
	for i := range out {
		out[i] = UpdateTarget{UpdateType: a.types[i], ToVersion: a.toVersions[i], ToDigest: a.toDigests[i],
			ToValue: a.toValues[i], BranchName: a.branches[i], PRNumber: a.prs[i], State: a.states[i],
			IndexedAt: a.indexedAts[i].UTC()}
	}
	return out, nil
}

// SearchPackages implements Store.
func (*PG) SearchPackages(ctx context.Context, q Querier, s Scope, f PackageFilter, after *PackageKey,
	first int) (Page[PackageSummary], error) {
	first, err := clampFirst(first)
	if err != nil {
		return Page[PackageSummary]{}, err
	}
	org, repo, ok := scopeArgs(s)
	if !ok || !isText(f.PackageNameContains) || !isText(f.RegistryURL) {
		return Page[PackageSummary]{}, nil
	}
	var ds, name, url *string
	if after != nil {
		k := *after
		if !isText(&k.Datasource) || !isText(&k.PackageName) || !isText(&k.RegistryURL) {
			return Page[PackageSummary]{}, nil
		}
		ds, name, url = &k.Datasource, &k.PackageName, &k.RegistryURL
	}
	rows, err := q.Query(ctx, searchPackagesSQL, org, repo, likePattern(f.PackageNameContains), f.RegistryURL,
		f.Abandoned, f.Deprecated, f.ReplacementAvailable, ds, name, url, first)
	if err != nil {
		return Page[PackageSummary]{}, err
	}
	defer rows.Close()
	var page Page[PackageSummary]
	for rows.Next() {
		if len(page.Items) == first {
			page.HasNext = true
			break
		}
		var p PackageSummary
		if err := rows.Scan(&p.Datasource, &p.PackageName, &p.RegistryURL); err != nil {
			return Page[PackageSummary]{}, err
		}
		page.Items = append(page.Items, p)
	}
	rows.Close()
	return page, rows.Err()
}

// MatchingRepos implements Store.
func (*PG) MatchingRepos(ctx context.Context, q Querier, s Scope, f TriggerFilter) ([]RepoRef, error) {
	org, repo, ok := scopeArgs(s)
	if !ok || !isText(&f.Datasource) || !isText(&f.PackageName) {
		return nil, nil
	}
	for _, p := range []*string{f.RegistryURL, f.CurrentValue, f.CurrentDigest, f.LockedVersion} {
		if !isText(p) {
			return nil, nil
		}
	}
	rows, err := q.Query(ctx, matchingReposSQL, org, repo, f.Datasource, f.PackageName, f.RegistryURL,
		f.CurrentValue, f.CurrentDigest, f.LockedVersion)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RepoRef
	for rows.Next() {
		var r RepoRef
		if err := rows.Scan(&r.ID, &r.OrgID, &r.FullName); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UsedDatasources implements Store.
func (*PG) UsedDatasources(ctx context.Context, q Querier) ([]string, error) {
	rows, err := q.Query(ctx, usedDatasourcesSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var ds string
		if err := rows.Scan(&ds); err != nil {
			return nil, err
		}
		out = append(out, ds)
	}
	return out, rows.Err()
}

// MatchByName implements Store. A key whose datasource or name is not text
// (see isText) matches nothing and is left out.
func (*PG) MatchByName(ctx context.Context, q Querier, keys []NameKey) ([]NameMatch, error) {
	ds := make([]string, 0, len(keys))
	names := make([]string, 0, len(keys))
	for _, k := range keys {
		if isText(&k.Datasource) && isText(&k.Name) {
			ds = append(ds, k.Datasource)
			names = append(names, k.Name)
		}
	}
	if len(ds) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, matchByNameSQL, ds, names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NameMatch
	for rows.Next() {
		var m NameMatch
		if err := rows.Scan(&m.RepoID, &m.OrgID, &m.Org, &m.Datasource, &m.NameLower); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// DeleteRepos implements Store with the package-level DeleteRepos.
func (*PG) DeleteRepos(ctx context.Context, q Querier, repoIDs []int64) (int64, error) {
	return DeleteRepos(ctx, q, repoIDs)
}
