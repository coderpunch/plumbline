package model

// PlatformKind is the value of PLUMBLINE_PLATFORM and of platform.type
// (Spec 4.1.1, Spec 9.2, EE-002): the column platform.type (Spec 3.2.4).
// The package platform names it platform.Kind.
type PlatformKind string

const (
	PlatformGitHub          PlatformKind = "github"           // GitHub.com (M1); GHES and GHE.com (M7)
	PlatformGitLab          PlatformKind = "gitlab"           // M7
	PlatformBitbucketServer PlatformKind = "bitbucket-server" // Bitbucket Data Center, M7
)

// PlatformKinds lists the values of the CHECK list of platform.type.
var PlatformKinds = []PlatformKind{PlatformGitHub, PlatformGitLab, PlatformBitbucketServer}

// Valid reports whether k is one of the three platform values. Any other
// value must stop the process at start (Spec 4.1.1, EE-002).
func (k PlatformKind) Valid() bool { return contains(PlatformKinds, k) }

// ParsePlatformKind returns s as a PlatformKind, or an error for an unknown value.
func ParsePlatformKind(s string) (PlatformKind, error) {
	return parseEnum("platform", PlatformKinds, s)
}

// NestedRepoNames reports whether the platform allows repository names with
// more than two segments: only GitLab (Spec 4.5.2 step 2, Spec 4.1.7, ADR-032).
func (k PlatformKind) NestedRepoNames() bool { return k == PlatformGitLab }

// SizeClass is the size class of a job (Spec 5.6.1): the column job.size_class.
type SizeClass string

const (
	SizeS SizeClass = "s"
	SizeM SizeClass = "m" // the default class (Spec 5.6.1)
	SizeL SizeClass = "l"
)

// SizeClasses lists the values of the CHECK list of job.size_class, from small to large.
var SizeClasses = []SizeClass{SizeS, SizeM, SizeL}

// DefaultSizeClass is the class of a pool or repository that sets none (Spec 5.6.1).
const DefaultSizeClass = SizeM

// Valid reports whether c is one of the three size classes.
func (c SizeClass) Valid() bool { return contains(SizeClasses, c) }

// ParseSizeClass returns s as a SizeClass, or an error for an unknown value.
func ParseSizeClass(s string) (SizeClass, error) { return parseEnum("size class", SizeClasses, s) }

// TrustTier is tenants[].trustTier (Spec 9.2, ADR-009, Q6). A repository rule
// can lower it with trust: untrusted, never raise it (Spec 6.3 read-only rule 3).
type TrustTier string

const (
	TrustTrusted   TrustTier = "trusted" // the default
	TrustUntrusted TrustTier = "untrusted"
)

// TrustTiers lists the values of tenants[].trustTier.
var TrustTiers = []TrustTier{TrustTrusted, TrustUntrusted}

// Valid reports whether t is one of the two trust tiers.
func (t TrustTier) Valid() bool { return contains(TrustTiers, t) }

// Lower returns the lower of t and u: untrusted wins (Spec 9.2 repositoryRules
// trust: "A rule can lower the trust tier, never raise it").
func (t TrustTier) Lower(u TrustTier) TrustTier {
	if t == TrustUntrusted || u == TrustUntrusted {
		return TrustUntrusted
	}
	return TrustTrusted
}
