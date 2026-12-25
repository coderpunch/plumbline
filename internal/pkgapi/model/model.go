// Package model holds the Go types of the two MIT SDL files of the GraphQL
// Package API (Spec 7.7 "Schema summary", third_party/mend/packages.graphql
// and third_party/mend/repository-packages.graphql). Both generated exec
// packages (packagesgql, repositorygql) bind to these types through the
// models of their gqlgen configuration (Design choice: M5 Q-1), so the
// resolvers of package pkgapi build one set of values for the three
// endpoints.
package model

// PackageConnection is the type PackageConnection of packages.graphql.
type PackageConnection struct {
	Nodes    []*PackageSummary
	PageInfo *PageInfo
}

// PackageSummary is one distinct triple of searchPackages.
type PackageSummary struct {
	Datasource  string
	PackageName string
	RegistryURL string
}

// PageInfo is the type PageInfo: EndCursor is nil for an empty page (Spec
// 7.7 "Pagination").
type PageInfo struct {
	HasNextPage bool
	EndCursor   *string
}

// UsageConnection is the type UsageConnection.
type UsageConnection struct {
	Nodes    []*Usage
	PageInfo *PageInfo
}

// Usage is the type Usage (Spec 7.7 Usage field table).
type Usage struct {
	Repository         *Repository
	PackageName        string
	RegistryURL        string
	BaseBranch         string
	PackageFilePath    string
	Manager            string
	DepType            string
	DepName            *string
	CurrentValue       *string
	CurrentDigest      *string
	LockedVersion      *string
	SourceURL          *string
	Datasource         string
	Abandoned          *bool
	Deprecated         *bool
	DeprecationMessage *string
	SkipReason         *string
	Replacement        *Replacement
	IndexedAt          string // Spec 7.2 "Timestamps" form
	UpdateTargets      []*UpdateTarget
}

// Repository is the type Repository.
type Repository struct {
	FullName string
}

// Replacement is the type Replacement: NewName is nil when the replacement
// update has no valid newName (Spec 7.7; Design choice: M5 Q-18).
type Replacement struct {
	NewName *string
}

// UpdateTarget is the type UpdateTarget (Spec 7.7 UpdateTarget field table).
type UpdateTarget struct {
	UpdateType  *string
	ToVersion   *string
	ToDigest    *string
	ToValue     *string
	UpdateState *UpdateState
}

// UpdateState is the type UpdateState.
type UpdateState struct {
	BranchName string
	PrNumber   *int
	State      string
	IndexedAt  string // Spec 7.2 "Timestamps" form
}
