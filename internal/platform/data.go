package platform

import (
	"errors"
	"fmt"
	"time"
)

// RateLimitSnapshot is the body of GET /rate_limit (Spec 6.7, EE-013). The
// column rate_limit_snapshot.snapshot keeps resources and rate as GitHub
// returns them: the shape of GitHubRateLimitSnapshot (OA:L3029-L3045).
// Platforms without rate-limit data return an empty snapshot (Spec 4.1.1).
//
// Design choice: Spec 6.7 names the type and reads s.Resources[name] with the
// fields Limit, Remaining and Reset in HoldUntil; the JSON names are those of
// the GitHub body.
type RateLimitSnapshot struct {
	Resources map[string]RateLimitResource `json:"resources"`
	Rate      RateLimitResource            `json:"rate"`
}

// RateLimitResource is one entry of resources, for example "core" or "graphql".
type RateLimitResource struct {
	Limit     int   `json:"limit"`
	Used      int   `json:"used"`
	Remaining int   `json:"remaining"`
	Reset     int64 `json:"reset"` // Unix seconds
}

// Identity is the platform user of a caller token (Spec 8.4: GET /user gives
// login and id).
//
// Design choice: Spec 4.1.1 refers to Section 8.4 for the type, which gives
// only the two values.
type Identity struct {
	Login string
	ID    int64
}

// Role is the platform role of a caller on one repository or organization
// (Spec 8.4). The authorizer of Section 8.1 maps it to a scope.
//
// Design choice: Section 8.4 maps from the platform values, and the map of
// triage depends on rbac.githubTriageScope. Thus the adapter returns the
// platform values, and the authorizer applies the rules of Section 8.4.
type Role struct {
	// Name is the platform role: on GitHub the role_name of a repository
	// (admin, maintain, write, triage, read or a custom role) or the role of
	// an organization membership (admin, member, billing_manager).
	Name string
	// Access is the generic level: on GitHub the permission field of a
	// repository answer. AccessNone for no membership, 403 or 404 (Spec 8.4).
	Access Access
}

// Access is the generic access level of a Role.
type Access string

const (
	AccessNone  Access = "none"
	AccessRead  Access = "read"
	AccessWrite Access = "write"
	AccessAdmin Access = "admin"
)

// Typed errors of the adapter (Spec 4.1.1, design decision of the spec).
// Callers decide on retries.
var (
	ErrNotFound     = errors.New("platform: not found")
	ErrUnauthorized = errors.New("platform: unauthorized")
	// ErrRateLimited matches a *RateLimitedError with errors.Is.
	ErrRateLimited = errors.New("platform: rate limited")
	// ErrNotSupported is the answer of a part that the platform does not
	// have, for example MintPresetToken on GitLab. (Design choice.)
	ErrNotSupported = errors.New("platform: not supported")
	// ErrNotAvailable is the start error for gitlab and bitbucket-server in
	// M1 to M6 (Spec 4.1.1: "platform not available before M7").
	ErrNotAvailable = errors.New("platform not available before M7")
)

// RateLimitedError is ErrRateLimited with the reset time of the platform.
type RateLimitedError struct {
	Reset time.Time
}

func (e *RateLimitedError) Error() string {
	return fmt.Sprintf("platform: rate limited until %s", e.Reset.UTC().Format(time.RFC3339))
}

// Is makes errors.Is(err, ErrRateLimited) true.
func (e *RateLimitedError) Is(target error) bool { return target == ErrRateLimited }

// CheckAvailable returns nil if the process can start with the platform k in
// this release (M1 to M6): only github. It returns ErrNotAvailable for gitlab
// and bitbucket-server, and an error for each other value (Spec 4.1.1, EE-002).
func CheckAvailable(k Kind) error {
	switch {
	case k == KindGitHub:
		return nil
	case k.Valid():
		return fmt.Errorf("platform %q: %w", k, ErrNotAvailable)
	}
	return fmt.Errorf("platform %q: not one of github, gitlab, bitbucket-server", k)
}
