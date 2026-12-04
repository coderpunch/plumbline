// Package jobapi is the job API of plumbline-api on port 8444 (Spec 7.5,
// interface I-02): the only interface between a job VM and the control
// plane after the start of the job. It authenticates the job API token of
// one attempt (Spec 5.5), and it takes the uploads of the wrapper (stats,
// debug log, report, repository cache) and serves the stored repository
// cache (Spec 6.2). Each stored upload inserts the ingest task of Spec 7.6.
package jobapi

import (
	"context"
	"errors"
	"io"

	"github.com/coderpunch/plumbline/internal/jobapi/jobtoken"
)

// JobStats is the body of PUT /job/v1/stats, as the wrapper of
// Section 5.3 writes it. All values come from the job VM and are
// untrusted (Section 7.6).
type JobStats struct {
	ExitCode int       `json:"exitCode"` // exit code of the renovate process
	Sigterm  bool      `json:"sigterm"`  // the wrapper got SIGTERM
	Disks    []DiskUse `json:"disks"`    // df of /tmp and /opt/containerbase
}

type DiskUse struct {
	Source      string `json:"source"` // device name, for the disk usage filter
	Target      string `json:"target"` // mount point
	SizeBytes   int64  `json:"sizeBytes"`
	UsedBytes   int64  `json:"usedBytes"`
	UsedPercent int    `json:"usedPercent"`
}

// JobAPI is the server side of port 8444. A handler gets the job
// identity only from the verified token, never from the request.
// contentSHA256 is the value of the header Plumbline-Content-SHA256.
type JobAPI interface {
	GetRepoCache(ctx context.Context, job JobIdentity) (io.ReadCloser, error) // ErrNoCache gives 404
	PutStats(ctx context.Context, job JobIdentity, stats JobStats) error
	PutLog(ctx context.Context, job JobIdentity, body io.Reader, contentSHA256 string, truncated bool) error
	PutReport(ctx context.Context, job JobIdentity, body io.Reader, contentSHA256 string) error
	// PutRepoCache returns ErrAttemptNotActive, ErrJobCancelled or ErrContentHash
	// for the 409 and 422 refusals of "Upload rules", and ErrInvalidBody for the 400 refusal.
	PutRepoCache(ctx context.Context, job JobIdentity, body io.Reader, contentSHA256 string) error
}

type JobIdentity struct {
	JobID    string // UUID
	Attempt  int
	RepoID   int64
	TenantID string
	FullName string // "<org>/<repo>"
}

// The refusals of the job API (Spec 7.5). The handler maps each one to its
// status and plumblineCode (Spec 7.2).
var (
	ErrNoCache             = errors.New("jobapi: the repository has no stored repository cache")    // 404 repo-cache-not-found
	ErrAttemptNotActive    = errors.New("jobapi: the token does not belong to the active attempt")  // 409 attempt-not-active
	ErrJobCancelled        = errors.New("jobapi: the job has a cancel request")                     // 409 job-cancelled
	ErrUploadInProgress    = errors.New("jobapi: another upload of the same kind runs")             // 409 upload-in-progress
	ErrContentHash         = errors.New("jobapi: Plumbline-Content-SHA256 does not match the body") // 422 content-sha256-mismatch
	ErrTooLarge            = errors.New("jobapi: the decoded body is above the limit")              // 413 upload-too-large
	ErrUnsupportedEncoding = errors.New("jobapi: Content-Encoding is not gzip or identity")         // 415 unsupported-encoding
	ErrInvalidBody         = errors.New("jobapi: the body does not have the necessary format")      // 400 invalid-body
	// ErrUnauthorized is the 401 of a token that is absent, unknown,
	// expired or revoked (Spec 7.5 "Credential").
	ErrUnauthorized = errors.New("jobapi: no valid job API token")
)

// invalidBody is an ErrInvalidBody with a message for the client.
type invalidBody struct{ msg string }

func (e invalidBody) Error() string   { return "jobapi: invalid body: " + e.msg }
func (e invalidBody) Is(t error) bool { return t == ErrInvalidBody }

// TokenBytes is the size of a job API token: 256 random bits (Spec 7.5).
const TokenBytes = jobtoken.TokenBytes

// NewToken returns a new job API token and its job_token.token_hash; see
// jobtoken.NewToken.
func NewToken() (token string, hash [32]byte, err error) { return jobtoken.NewToken() }

// HashToken returns the job_token.token_hash of a presented token; see
// jobtoken.HashToken.
func HashToken(token string) (hash [32]byte, ok bool) { return jobtoken.HashToken(token) }
