// Package httpcache is the depot-http cache of Spec 6.6: the mirror
// /m/<host>/<path> with its allowlist, the disk store with its index and LRU,
// single flight for each key, the per-host budgets, the guarded upstream
// client, and the admin API of port 8445. The role wiring is
// internal/roles/depothttprole.
//
// The package has no database and no platform client (Spec 9.3, Spec 10.4.2:
// depot-http has no database connection). It imports only the configuration
// types, the metrics, the path glob and the wire types of the admin API.
package httpcache

import (
	"context"
	"io"
	"net/http"
	"time"
)

// The types of Spec 6.6 "Go interfaces", verbatim.

// Class is the TTL class of a path rule.
type Class string

const (
	ClassImmutable Class = "immutable"
	ClassIndex     Class = "index"
	ClassOSV       Class = "osv"
	ClassPass      Class = "pass"
	ClassMetadata  Class = "metadata" // Phase 2 only
)

// Entry is the metadata of one stored answer.
type Entry struct {
	Key               string
	URL               string
	Status            int
	Header            http.Header // Content-Type, ETag, Last-Modified only
	StoredAt          time.Time
	FreshUntil        time.Time
	StaleIfErrorUntil time.Time
	Size              int64
	SHA256            [32]byte
}

// Store keeps bodies and metadata on the PVC of one replica.
type Store interface {
	Get(ctx context.Context, key string) (*Entry, io.ReadSeekCloser, error)
	Put(ctx context.Context, e *Entry, body io.Reader) error
	Delete(ctx context.Context, key string) error
	DeleteHost(ctx context.Context, host string) (int, error)
}

// Budget limits the upstream requests of one host in one replica.
type Budget interface {
	// Acquire waits for a token and a concurrency slot until ctx ends.
	// It returns the wait time for Retry-After when it gives up.
	Acquire(ctx context.Context, host string) (release func(), retryAfter time.Duration, err error)
}
