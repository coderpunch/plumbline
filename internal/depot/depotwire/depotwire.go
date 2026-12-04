// Package depotwire holds the wire types of the depot-http admin API
// (Spec 6.6 "Admin API and deletion") and of the replica results of the
// extension API (Spec 7.4 "Depot administration"). The depot-http server
// (internal/depot/httpcache) and the admin client of plumbline-api
// (internal/depot/replicas) both use them, so the two sides cannot drift.
// The package imports nothing from Plumbline.
package depotwire

import "strconv"

// Paths of the admin API on port 8445 (Spec 6.6).
const (
	PathStats = "/admin/v1/stats"
	PathPurge = "/admin/v1/purge"
)

// Counts is <counts> of Spec 6.6: the entry count, the stored bytes, and the
// hit, miss and error counts since the start of the replica.
//
// Design choice: M2 Q-30. Hit counts the hit-like results of the recording
// rule (hit, revalidated, coalesced, negative, stale), Miss counts miss and
// Error counts error.
type Counts struct {
	Entries int64 `json:"entries"`
	Bytes   int64 `json:"bytes"`
	Hit     int64 `json:"hit"`
	Miss    int64 `json:"miss"`
	Error   int64 `json:"error"`
}

// Add adds o to c (the sums of Spec 6.6 total and Spec 7.4 total).
func (c *Counts) Add(o Counts) {
	c.Entries += o.Entries
	c.Bytes += o.Bytes
	c.Hit += o.Hit
	c.Miss += o.Miss
	c.Error += o.Error
}

// Stats is the answer of GET /admin/v1/stats and the type DepotStats of
// Spec 7.4: hosts maps each host to its counts; total has the counts of all
// hosts.
type Stats struct {
	Hosts map[string]Counts `json:"hosts"`
	Total Counts            `json:"total"`
}

// PurgeRequest is the body of POST /admin/v1/purge and of POST
// /plumbline/v1/depot/purge (Spec 6.6, Spec 7.4): exactly one of URL or
// Host. Design choice: M2 Q-30 (strict decode, exactly one key).
type PurgeRequest struct {
	URL  string `json:"url,omitempty"`
	Host string `json:"host,omitempty"`
}

// MaxPurgeBody bounds the body of POST /admin/v1/purge: a depot-http
// replica refuses a larger body with 400 invalid-body, and plumbline-api
// refuses with 400 invalid-body a purge whose body for the replicas would be
// larger (Spec 7.4), so that no retry gets 502 depot-partial for a body that
// no replica takes.
//
// Design choice: 64 KiB, far above one URL; Spec 6.6 gives no limit.
const MaxPurgeBody = 64 << 10

// PurgeResponse is the answer of a purge: {"deleted": n} (Spec 6.6, and the
// 200 answer of Spec 7.4, design choice M2 Q-66).
type PurgeResponse struct {
	Deleted int64 `json:"deleted"`
}

// ReplicaResult is one entry of replicas[] (Spec 7.4), in the order of the
// Pod names. A replica that answered has Stats or Deleted; a replica that
// did not answer has Error.
type ReplicaResult struct {
	Replica string `json:"replica"`
	Stats   *Stats `json:"stats,omitempty"`
	Deleted *int64 `json:"deleted,omitempty"`
	Error   string `json:"error,omitempty"`
}

// Values of replicas[].error (Spec 7.4: timeout, unreachable or
// status-<code>).
const (
	ErrTimeout     = "timeout"
	ErrUnreachable = "unreachable"
	// ErrInvalidAnswer is a 200 answer whose body does not decode.
	// Design choice: M2 Q-65.
	ErrInvalidAnswer = "invalid-answer"
)

// StatusError returns the replicas[].error value of an answer with an HTTP
// status other than 200: "status-<code>" (Spec 7.4).
func StatusError(code int) string { return "status-" + strconv.Itoa(code) }
