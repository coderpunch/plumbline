// Package leader holds the leader lease of Plumbline (Spec 3.4, ADR-005).
//
// A lease is a row of the table leader_lease with an epoch. The lease
// controller covers the dispatcher, the schedulers, App Sync, retention and
// the controller tasks. The lease events covers the event publisher of
// plumbline-api (Spec 3.4.1, Spec 3.4.7, ADR-015). Thus a leader exists
// exactly when the queue store can take writes.
//
// This file is the contract. It has the types, the timings and the
// interfaces; the SQL of Spec 3.4.2 and Spec 3.4.3 is in the implementation.
package leader

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/model"
)

// Lease names: the CHECK of leader_lease.name (Spec 3.2.8, Spec 3.4.1).
const (
	LeaseController = "controller"
	LeaseEvents     = "events"
)

// ValidLeaseName reports whether name is one of the two lease rows.
func ValidLeaseName(name string) bool { return name == LeaseController || name == LeaseEvents }

// Fence identifies the current leader. Each leader write checks it (Section 3.4.3).
// The Go block of Spec 3.3.12 gives this type in the package store; the
// package queue re-exports it as queue.Fence.
type Fence struct {
	Lease  string // "controller" or "events"
	Holder string // "<pod name>/<16 hex characters>"
	Epoch  int64
}

// ErrNotLeader is the answer of a fenced transaction whose fence failed: no
// row, or a lock timeout (Spec 3.4.3). The caller then stops all leader work.
var ErrNotLeader = errors.New("leader: not the leader (fence failed)")

// Fencer runs fn in one transaction that starts with the fence of Section
// 3.4.3 (SET LOCAL lock_timeout, then SELECT ... FOR SHARE of the lease row).
// It returns ErrNotLeader if the fence fails. The fence covers each write of
// the leader: claim, state changes, stdout chunks, finalize, retry, fire
// records, App Sync, retention and controller tasks.
//
// Design choice: Spec 3.3.12 gives WithFence as a function of the package
// store with a *pgxpool.Pool. This interface is the seam that the leader
// work uses, so that a test can run it without a database.
type Fencer interface {
	WithFence(ctx context.Context, f Fence, fn func(pgx.Tx) error) error
}

// Timings of the lease (Spec 3.4.1). All values are initial.
const (
	DefaultTTL         = 15 * time.Second // lease TTL (ADR-005)
	DefaultRenewEvery  = 5 * time.Second  // renewal interval (ADR-005)
	DefaultTakeEvery   = 5 * time.Second  // take attempt of a follower
	DefaultLockTimeout = 2 * time.Second  // lock_timeout of a fenced transaction
	// CreateMargin: the leader creates a Pod only while its lease is valid by
	// its own clock with this margin before the TTL ends (Spec 5.10.5).
	CreateMargin = 5 * time.Second
)

// Timings holds the lease settings server.leaderLease.ttl and
// server.leaderLease.renewEvery (Spec 5.1.6, Spec 9.2), and the take interval.
type Timings struct {
	TTL         time.Duration
	RenewEvery  time.Duration
	TakeEvery   time.Duration
	LockTimeout time.Duration
}

// DefaultTimings returns the initial values of Spec 3.4.1.
func DefaultTimings() Timings {
	return Timings{TTL: DefaultTTL, RenewEvery: DefaultRenewEvery, TakeEvery: DefaultTakeEvery, LockTimeout: DefaultLockTimeout}
}

// StepDown is the local step-down time: TTL minus one renewal interval
// (10 s with the initial values). The leader stops all leader work when this
// time passed since the send time of the last renewal that passed, measured
// with a monotonic clock (Spec 3.4.1, Spec 3.4.2).
func (t Timings) StepDown() time.Duration { return t.TTL - t.RenewEvery }

// Valid reports whether the timings allow a renewal before the step-down:
// all values positive and RenewEvery below TTL.
func (t Timings) Valid() bool {
	return t.TTL > 0 && t.RenewEvery > 0 && t.TakeEvery > 0 && t.LockTimeout > 0 && t.RenewEvery < t.TTL
}

// holderRe is the holder form of Spec 3.4.1.
var holderRe = regexp.MustCompile(`^[^/\s]+/[0-9a-f]{16}$`)

// NewHolder returns "<pod name>/<16 random hex characters>" (Spec 3.4.1). A
// process calls it one time at its start: a restarted process is a new holder.
func NewHolder(podName string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	h := podName + "/" + hex.EncodeToString(b[:])
	if !holderRe.MatchString(h) {
		return "", errors.New("leader: pod name must be non-empty and have no '/' or space")
	}
	return h, nil
}

// ValidHolder reports whether h has the holder form of Spec 3.4.1.
func ValidHolder(h string) bool { return holderRe.MatchString(h) }

// Take is the result of a take that passed (Spec 3.4.2).
type Take struct {
	Fence Fence // the new epoch: the old epoch plus 1
	// PreviousExpiry is old.expires_at of the take: when the lease before
	// ended. It is the zero time for the initial value '-infinity'.
	PreviousExpiry time.Time
	// TakenAt is the database time now() of the take. The database clock sets
	// each lease time (Spec 3.2.1).
	TakenAt time.Time
}

// OtherHolderEndedRecently reports whether the lease of another holder ended
// less than one TTL before the take: previous_expiry is not older than now()
// minus the TTL. Then the start-up tasks must not run (Spec 3.4.6, Spec 4.2.7,
// EE-016, EE-019). A graceful release sets expires_at = now() (Spec 3.4.2), so
// a leader change in a fleet that runs is such a case.
func (t Take) OtherHolderEndedRecently(ttl time.Duration) bool {
	return !t.PreviousExpiry.Before(t.TakenAt.Add(-ttl))
}

// Store is the SQL of Spec 3.4.2. The roles controller and api each write
// only their own lease row (Spec 3.2.3).
type Store interface {
	// Take takes the lease name if it expired: the epoch goes up by one. It
	// returns nil and no error if another replica holds the lease.
	Take(ctx context.Context, name, holder string, ttl time.Duration) (*Take, error)
	// Renew extends the lease of f. ok is false if the replica lost the lease;
	// it then stops all leader work at once.
	Renew(ctx context.Context, f Fence, ttl time.Duration) (expiresAt time.Time, ok bool, err error)
	// Release ends the lease of f at a graceful stop, so the standby can take it at once.
	Release(ctx context.Context, f Fence) error
}

// Term is one period of leadership of this process.
type Term struct {
	Take
	// Startup is true for the first take of the process after its start
	// (a flag in process memory) when no other holder's lease ended less
	// than one TTL before the take (Spec 3.4.6). Only then do the start-up
	// tasks of sync.onStartup and sync.enqueueOnStartup run.
	Startup bool
}

// StartupAllowed computes Term.Startup (Spec 3.4.6).
func StartupAllowed(firstTake bool, t Take, ttl time.Duration) bool {
	return firstTake && !t.OtherHolderEndedRecently(ttl)
}

// Handler is the leader work of one role. The elector calls Lead after each
// take. ctx ends when the term ends: a renewal fails, the local step-down
// time passes, or the process stops. Lead must return soon after ctx ends:
// stop new claims and wait for a claim in flight. The elector releases the
// lease only after Lead returned (Spec 3.4.2, graceful stop).
type Handler interface {
	Lead(ctx context.Context, term Term)
}

// Elector runs the lease loop of Spec 3.4.1 for one lease row: a follower
// tries a take each TakeEvery; a leader renews each RenewEvery and steps
// down after a failed renewal or after StepDown without a renewal.
type Elector interface {
	// Run blocks until ctx ends. At the end it stops the term and releases
	// the lease if it holds it.
	Run(ctx context.Context, h Handler) error
	// Current returns the fence of the current term, and false while the
	// process is a follower.
	Current() (Fence, bool)
	// ValidFor reports whether the lease is valid by the local monotonic
	// clock for at least margin more (Spec 5.10.5: Pod creates use CreateMargin).
	ValidFor(margin time.Duration) bool
}

// FireRecord is one row of scheduler_fire (Spec 3.2.8, Spec 3.4.4).
type FireRecord struct {
	Name       model.SchedulerName
	FireAt     time.Time
	Epoch      int64
	Replay     bool
	TaskID     string // "" if the task insert added no row (dedup_key of an open task)
	InsertedAt time.Time
}

// SchedulerState is one row of scheduler_state (Spec 3.2.8, Spec 3.4.5).
type SchedulerState struct {
	Name           model.SchedulerName
	Cron           string // "off", "always" or a cron expression
	TimeZone       string // IANA name, default "UTC"
	ConfiguredAt   time.Time
	LastScheduling *time.Time // fire_at of the last fire that completed; nil before the first
	NextFireAt     *time.Time
	UpdatedAt      time.Time
}

// FireRequest is the input of the fire transaction of Spec 3.4.4.
type FireRequest struct {
	Name   model.SchedulerName // $1
	FireAt time.Time           // $2: p, the newest fire time not after now()
	Replay bool                // $4: see IsReplay
	// The task of the fire. A job scheduler uses the action schedule-fire on
	// the controller with priority 0; the cleanup and repair schedulers use
	// the action and the executor of Spec 3.6.4 and Spec 4.10.2.
	Action   model.TaskAction
	Executor model.TaskExecutor
	Priority int
	// DedupKey is "" for schedule-fire: the SQL then uses <name>@<fire_at>.
	// A cleanup or repair task has its fixed key (Spec 4.10.2).
	DedupKey   string
	NextFireAt time.Time // $6, computed in Go
}

// FireResult is the result of RecordFire.
type FireResult struct {
	// Recorded is false if another leader recorded this fire before: the
	// transaction then did nothing more (Spec 3.4.4, ADR-005).
	Recorded bool
	// TaskID is the ID of the new task, or "" if an open task with the same
	// dedup_key waits and does the work.
	TaskID string
}

// FireStore is the SQL of Spec 3.4.4 and Spec 3.4.5. Each call is one fenced
// transaction of the controller leader.
type FireStore interface {
	// RecordFire runs the fire transaction of Spec 3.4.4.
	RecordFire(ctx context.Context, f Fence, r FireRequest) (FireResult, error)
	// FireExists reports whether a scheduler_fire row exists for (name, fireAt) (Spec 3.4.5).
	FireExists(ctx context.Context, name model.SchedulerName, fireAt time.Time) (bool, error)
	// SyncSchedulerState writes the configured value at each lease take; it
	// sets configured_at = now() only if cron or time_zone changed (Spec 3.4.5).
	SyncSchedulerState(ctx context.Context, f Fence, name model.SchedulerName, cron, timeZone string) (SchedulerState, error)
}

// IsReplay is the only rule for scheduler_fire.replay (Spec 3.4.4): true if
// the leader records the fire p more than one renewal interval late.
func IsReplay(p, now time.Time, renewEvery time.Duration) bool { return now.Sub(p) > renewEvery }

// ShouldRecord is the missed-fire rule of Spec 3.4.5 for a fire time p
// without a row: record it only if p is after scheduler_state.configured_at.
// A new installation or a changed cron value thus gives no immediate run.
func ShouldRecord(p, configuredAt time.Time) bool { return p.After(configuredAt) }
