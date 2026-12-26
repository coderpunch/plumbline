// Package pkgindex is the package index of Spec 7.7 (EE-156 to EE-165):
// the rows package_usage and package_update_target that the ingest task
// writes (step 8 of Spec 7.6), the searches of the GraphQL Package API, the
// repository count of the package job trigger and the name match of the
// remediate scan (Spec 4.11).
//
// api.go is the shared contract of milestone M5 (plan Section 2.3): the
// types that the index writer, the GraphQL engine (pkgapi), restapi, the UI,
// App Sync and the remediate scan use. The Store implementation is in this
// package (group G1); DeleteRepos (delete.go) is used by App Sync.
package pkgindex

import (
	"context"
	"encoding/json"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Querier is satisfied by *pgxpool.Pool, *pgxpool.Conn and pgx.Tx. The
// callers of Store.SearchUsages give a q without an open transaction (see
// there).
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// ScopeKind is the kind of the scope of a request (Spec 7.7 "Schema
// summary": the scope of an endpoint comes from the path).
type ScopeKind uint8

// The scope kinds.
const (
	ScopeSystem ScopeKind = iota + 1 // all organizations (EE-117)
	ScopeOrg                         // o.id = OrgID (EE-135)
	ScopeRepo                        // r.id = RepoID (EE-136)
	// ScopeEmpty: no org or repo row for the path; every list is empty
	// (Spec 7.2 rule 5; Design choice: M5 Q-28).
	ScopeEmpty
)

// Scope comes from the path only; a GraphQL argument cannot change it
// (Spec 7.7, EE-157).
type Scope struct {
	Kind          ScopeKind
	OrgID, RepoID int64
}

// Canonical is the scope part of the cursor filter hash (Spec 7.7
// "Pagination": f is the hash of the filters and of the scope): "system",
// "org:<id>", "repo:<id>" or "empty".
func (s Scope) Canonical() string {
	switch s.Kind {
	case ScopeSystem:
		return "system"
	case ScopeOrg:
		return "org:" + strconv.FormatInt(s.OrgID, 10)
	case ScopeRepo:
		return "repo:" + strconv.FormatInt(s.RepoID, 10)
	default:
		return "empty"
	}
}

// UsageFilter holds the arguments of searchUsages (Spec 7.7 filter table);
// a nil pointer is an absent argument.
type UsageFilter struct {
	Datasource, PackageName, PackageNameContains, RegistryURL,
	CurrentValue, CurrentDigest, LockedVersion *string
	Abandoned, Deprecated, ReplacementAvailable *bool
}

// PackageFilter holds the filter arguments of searchPackages (Spec 7.7).
type PackageFilter struct {
	PackageNameContains, RegistryURL            *string
	Abandoned, Deprecated, ReplacementAvailable *bool
}

// TriggerFilter is the match of the package job trigger (Spec 7.7 "Package
// job trigger" step 2): the path values and the optional query filters. A
// non-nil empty value is an exact filter on the empty string.
type TriggerFilter struct {
	Datasource, PackageName                                 string
	RegistryURL, CurrentValue, CurrentDigest, LockedVersion *string
}

// Canonical is the filter part of the cursor filter hash of searchUsages:
// the JSON of all arguments in a fixed order, null for an absent argument.
// Thus an absent argument and an empty string differ.
func (f UsageFilter) Canonical() string {
	b, _ := json.Marshal(struct {
		Datasource           *string `json:"datasource"`
		PackageName          *string `json:"packageName"`
		PackageNameContains  *string `json:"packageNameContains"`
		RegistryURL          *string `json:"registryUrl"`
		CurrentValue         *string `json:"currentValue"`
		CurrentDigest        *string `json:"currentDigest"`
		LockedVersion        *string `json:"lockedVersion"`
		Abandoned            *bool   `json:"abandoned"`
		Deprecated           *bool   `json:"deprecated"`
		ReplacementAvailable *bool   `json:"replacementAvailable"`
	}{f.Datasource, f.PackageName, f.PackageNameContains, f.RegistryURL, f.CurrentValue,
		f.CurrentDigest, f.LockedVersion, f.Abandoned, f.Deprecated, f.ReplacementAvailable})
	return string(b)
}

// Canonical is the filter part of the cursor filter hash of searchPackages,
// in the form of UsageFilter.Canonical.
func (f PackageFilter) Canonical() string {
	b, _ := json.Marshal(struct {
		PackageNameContains  *string `json:"packageNameContains"`
		RegistryURL          *string `json:"registryUrl"`
		Abandoned            *bool   `json:"abandoned"`
		Deprecated           *bool   `json:"deprecated"`
		ReplacementAvailable *bool   `json:"replacementAvailable"`
	}{f.PackageNameContains, f.RegistryURL, f.Abandoned, f.Deprecated, f.ReplacementAvailable})
	return string(b)
}

// UsageKey is the keyset of searchUsages: (r.full_name, u.id).
type UsageKey struct {
	FullName string
	ID       int64
}

// PackageKey is the keyset of searchPackages: the triple.
type PackageKey struct{ Datasource, PackageName, RegistryURL string }

// Usage is one row of package_usage with the full name of its repository
// (Spec 7.7 Usage field table).
type Usage struct {
	ID, RepoID                                                                          int64
	Repository                                                                          string // r.full_name
	PackageName, Datasource, RegistryURL, BaseBranch, PackageFilePath, Manager, DepType string
	// DepName is nil for the NULL of dep_name; a reported "" stays ""
	// (Spec 7.7 "Index writes": an empty value is valid for a nullable
	// field).
	DepName                                                                               *string
	CurrentValue, CurrentDigest, LockedVersion, SourceURL, SkipReason, DeprecationMessage *string
	Abandoned, Deprecated                                                                 *bool
	// ReplacementName is nil without a replacement update; "" for a
	// replacement update without a valid newName (Spec 7.7).
	ReplacementName *string
	IndexedAt       time.Time
	UpdateTargets   []UpdateTarget // only when asked (withTargets)
}

// UpdateTarget is one row of package_update_target (Spec 7.7 UpdateTarget
// field table).
type UpdateTarget struct {
	// UpdateType is nil for the NULL of update_type; a reported "" stays
	// "" (Spec 7.7 "Index writes").
	UpdateType                   *string
	ToVersion, ToDigest, ToValue *string
	BranchName                   string
	PRNumber                     *int64
	State                        string // the report branch result, else "unknown"
	IndexedAt                    time.Time
}

// The fixed parts of Usage.Bytes and PackageSummary.Bytes: more than the
// structs and the string headers of a row, and of the same row as a value
// of the GraphQL schema (internal/pkgapi/model). The part of a target is
// larger than its structs, because the answer has two objects for a target.
const (
	usageBytes   = 768
	targetBytes  = 512
	packageBytes = 160
)

// Bytes is the size of the usage and its update targets for the limits of a
// response (Spec 7.7 "Pagination", "Memory budget"): a fixed part for the
// usage and for each target, and the length of each value in JSON, which is
// never less than its memory.
func (u *Usage) Bytes() int {
	n := usageBytes
	for _, s := range []string{u.Repository, u.PackageName, u.Datasource, u.RegistryURL, u.BaseBranch, u.PackageFilePath,
		u.Manager, u.DepType} {
		n += JSONLen(s)
	}
	for _, p := range []*string{u.DepName, u.CurrentValue, u.CurrentDigest, u.LockedVersion, u.SourceURL, u.SkipReason,
		u.DeprecationMessage, u.ReplacementName} {
		n += optJSONLen(p)
	}
	for i := range u.UpdateTargets {
		t := &u.UpdateTargets[i]
		n += targetBytes + optJSONLen(t.UpdateType) + optJSONLen(t.ToVersion) + optJSONLen(t.ToDigest) +
			optJSONLen(t.ToValue) + JSONLen(t.BranchName) + JSONLen(t.State)
	}
	return n
}

// JSONLen is the largest length of s as a JSON string of a response: a
// control character has at most 6 bytes, a quote and a backslash have 2.
func JSONLen(s string) int {
	n := len(s) + 2
	for i := range len(s) {
		switch c := s[i]; {
		case c < 0x20:
			n += 5
		case c == '"' || c == '\\':
			n++
		}
	}
	return n
}

func optJSONLen(p *string) int {
	if p == nil {
		return 0
	}
	return JSONLen(*p)
}

// PackageSummary is one distinct triple of searchPackages.
type PackageSummary struct{ Datasource, PackageName, RegistryURL string }

// Bytes is the size of the triple, as Usage.Bytes.
func (p *PackageSummary) Bytes() int {
	return packageBytes + JSONLen(p.Datasource) + JSONLen(p.PackageName) + JSONLen(p.RegistryURL)
}

// Page is one page of a search; HasNext is true if row first+1 exists
// (Spec 7.7 "Pagination").
type Page[T any] struct {
	Items   []T
	HasNext bool
}

// RepoRef is a repository that the package job trigger enqueues.
type RepoRef struct {
	ID, OrgID int64
	FullName  string
}

// NameKey is one name of the remediate name match (Spec 4.11.6): the index
// datasource and the name in the form of the matcher (lower case; for
// datasource pypi the PEP 503 form, runs of "-", "_" and "." as one "-").
// Design choice: M5 C-3 (pairs, no datasource x name cross product).
type NameKey struct{ Datasource, Name string }

// NameMatch is one eligible repository with a usage that matches a NameKey
// (Spec 4.11.3 step 4; Design choice: M5 Q-84). NameLower is the Name of
// the NameKey that matched.
type NameMatch struct {
	RepoID, OrgID              int64
	Org, Datasource, NameLower string
}

// Store reads the package index. Each method runs its statements on q.
type Store interface {
	// SearchUsages is searchUsages (Spec 7.7 "Filter semantics"); first is
	// 1 to 10000 and after the keyset of the last row of the page before.
	// q has no open transaction: a page that MaxPageBytes cuts cancels the
	// rest of its statement, and in a transaction it reads the rest instead,
	// because the cancel would abort the transaction.
	SearchUsages(ctx context.Context, q Querier, s Scope, f UsageFilter, after *UsageKey, first int, withTargets bool) (Page[Usage], error)
	// SearchPackages is searchPackages: the distinct triples of the usages
	// that match, ordered by the triple.
	SearchPackages(ctx context.Context, q Querier, s Scope, f PackageFilter, after *PackageKey, first int) (Page[PackageSummary], error)
	// MatchingRepos is step 2 of the package job trigger: the distinct
	// repositories of the scope with a matching usage, without the
	// repositories of a suspended or removed organization.
	MatchingRepos(ctx context.Context, q Querier, s Scope, f TriggerFilter) ([]RepoRef, error)
	// UsedDatasources and MatchByName serve the remediate scan (Spec
	// 4.11.3 steps 1 and 4); both read eligible repositories only
	// (Design choice: M5 Q-84). For ecosystem Go, an index row named go
	// (datasource go or golang-version) matches the name stdlib only with
	// dep_type toolchain (Design choice: M5 Q-76).
	UsedDatasources(ctx context.Context, q Querier) ([]string, error)
	MatchByName(ctx context.Context, q Querier, keys []NameKey) ([]NameMatch, error)
	// DeleteRepos deletes one batch of at most DeleteBatch usages of the
	// repositories, with their update targets (package-level DeleteRepos);
	// the caller repeats it until it returns 0.
	DeleteRepos(ctx context.Context, q Querier, repoIDs []int64) (int64, error)
}

// IndexInput is the input of the index writer (ingest step 8, Spec 7.6 and
// 7.7 "Index writes").
type IndexInput struct {
	RepoID    int64
	JobID     uuid.UUID
	Attempt   int
	Pool      string  // job_attempt.pool
	ExitCode  *int64  // exit_code_reported
	CLIResult *string // cli_result
	// DryRun is job_attempt.dry_run; a dry-run attempt writes the index
	// (Spec 7.7; Design choice: M5 C-15).
	DryRun bool
	// BaseBranch is the base branch of the index (Spec 7.7 "Index
	// writes"); "" means no base branch: the writer writes nothing.
	BaseBranch string
	// Branches are the checked report branches by branchName.
	Branches map[string]BranchState
	// PackageFiles is the report packageFiles of the base branch as the
	// ingest decoded it (Spec 7.6 step 2): one entry for each member
	// (manager -> list of package files), in the order of the document.
	// nil means no packageFiles (absent, null or not a JSON object: the
	// writer writes nothing); an empty, non-nil list is an empty object (the
	// writer deletes the rows of the repository).
	PackageFiles []ManagerFiles
	Now          time.Time
}

// ManagerFiles is one member of the report packageFiles.
type ManagerFiles struct {
	Manager string
	// Files is the decoded value of the member: nil, bool, json.Number,
	// string, []any or an Object.
	Files any
}

// Object is a decoded JSON object of the report (ingest.Object, which keeps
// the members in the order of the document). Get returns the value of the
// first member with key; a value is nil, bool, json.Number, string, []any
// or an Object.
type Object interface {
	Get(key string) (any, bool)
}

// BranchState is the state of a report branch: prNo and result.
type BranchState struct {
	PRNumber *int64
	Result   string
}

// Endpoint is one of the three GraphQL endpoints (Spec 7.7 "Schema
// summary").
type Endpoint string

// The GraphQL endpoints.
const (
	EndpointSystem Endpoint = "system" // systemPackagesGraphql
	EndpointOrg    Endpoint = "org"    // orgPackagesGraphql
	EndpointRepo   Endpoint = "repo"   // repoPackagesGraphql (repository-packages.graphql)
)

// GraphQLCall is one GraphQL request that restapi hands to the engine after
// the authentication, the switches, the body limit and the scope.
type GraphQLCall struct {
	Endpoint Endpoint
	Scope    Scope
	Body     []byte // read by restapi under the 1 MiB limit (Spec 7.1)
	Mode     string // "ee" or "strict" (Spec 7.2)
}

// GraphQL is the GraphQL engine (pkgapi.Server).
type GraphQL interface {
	Serve(w http.ResponseWriter, r *http.Request, c GraphQLCall)
}

// Media types of a GraphQL response (Spec 7.7 "Transport and limits";
// Design choice: M5 Q-30).
const (
	MediaTypeGraphQLResponse = "application/graphql-response+json"
	ContentTypeGraphQL       = MediaTypeGraphQLResponse + "; charset=utf-8"
	ContentTypeJSON          = "application/json; charset=utf-8"
)

// CodeBadRequest is the extensions.code of a request that Plumbline cannot
// read (Spec 7.7; Design choice: M5 Q-23).
const CodeBadRequest = "BAD_REQUEST"

// WantsGraphQLResponse reports whether the Accept header of r names
// application/graphql-response+json (Spec 7.7: the response media type).
// A media range with q=0 does not name it.
func WantsGraphQLResponse(r *http.Request) bool {
	for _, h := range r.Header.Values("Accept") {
		for part := range strings.SplitSeq(h, ",") {
			mt, params, err := mime.ParseMediaType(strings.TrimSpace(part))
			if err != nil || !strings.EqualFold(mt, MediaTypeGraphQLResponse) {
				continue
			}
			if q, ok := params["q"]; ok {
				if v, err := strconv.ParseFloat(q, 64); err == nil && v == 0 {
					continue
				}
			}
			return true
		}
	}
	return false
}

// ResponseContentType is the Content-Type of a GraphQL response to r.
func ResponseContentType(r *http.Request) string {
	if WantsGraphQLResponse(r) {
		return ContentTypeGraphQL
	}
	return ContentTypeJSON
}

// WriteBadRequest writes 400 with the GraphqlResponse
// {"errors":[{"message":msg,"extensions":{"code":"BAD_REQUEST"}}]}, without
// data, with the negotiated media type, in both modes. restapi uses it for a
// bad org or orgRepo path on the three GraphQL operations (Spec 7.7 "Request
// errors"; Design choice: M5 Q-23).
func WriteBadRequest(w http.ResponseWriter, r *http.Request, msg string) {
	type extensions struct {
		Code string `json:"code"`
	}
	type gqlError struct {
		Message    string     `json:"message"`
		Extensions extensions `json:"extensions"`
	}
	b, _ := json.Marshal(struct {
		Errors []gqlError `json:"errors"`
	}{[]gqlError{{Message: msg, Extensions: extensions{Code: CodeBadRequest}}}})
	w.Header().Set("Content-Type", ResponseContentType(r))
	w.WriteHeader(http.StatusBadRequest)
	_, _ = w.Write(b)
}
