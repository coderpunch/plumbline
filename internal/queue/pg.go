package queue

import (
	"context"
	"errors"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/leader"
)

// ErrStateChanged is the error of a state change whose UPDATE or DELETE
// changed no row: another step changed the job first. The controller reads
// the row again and does not repeat the step (Spec 3.3.6).
var ErrStateChanged = errors.New("queue: the job is not in the expected state")

// ErrInvalid is the error of a request with a value that the schema refuses.
var ErrInvalid = errors.New("queue: invalid request")

// PG is the job queue of Spec 3.3 on PostgreSQL. It implements Queue,
// ActiveReader and ResultReader. The fenced calls run behind the fencer; a
// role without a lease (plumbline-api) passes a nil fencer and calls only the
// methods without a Fence.
type PG struct {
	pool   *pgxpool.Pool
	fencer leader.Fencer
	// finalizeBackoff is the first wait of the finalize retry; zero means
	// FinalizeFirstBackoff. Tests shorten it.
	finalizeBackoff time.Duration
	// outbox writes the typed events of the queue changes (job.queued,
	// job.started, job.finished; Spec 7.9) in the transaction of the
	// change; nil writes none (group G4 writes the calls).
	outbox *events.Outbox
}

var (
	_ Queue        = (*PG)(nil)
	_ ActiveReader = (*PG)(nil)
	_ ResultReader = (*PG)(nil)
)

// New returns the job queue of pool. fencer is nil for plumbline-api.
func New(pool *pgxpool.Pool, fencer leader.Fencer) *PG {
	return &PG{pool: pool, fencer: fencer}
}

// WithOutbox sets the event writer of the queue (Spec 7.9 "Writers of the
// outbox") and returns q. A nil o writes no event.
func (q *PG) WithOutbox(o *events.Outbox) *PG {
	q.outbox = o
	return q
}

// Outbox returns the event writer of the queue, or nil.
func (q *PG) Outbox() *events.Outbox { return q.outbox }

// fenced runs fn in one fenced transaction with the call timeout d
// (Spec 3.3.12, Spec 3.4.3). fn gets the context of the call: its
// statements end at the call timeout, so that a fenced transaction stays
// short and does not hold the lease row past it.
func (q *PG) fenced(ctx context.Context, d time.Duration, f Fence, fn func(context.Context, pgx.Tx) error) error {
	if q.fencer == nil {
		return ErrNotLeader
	}
	return fencedCall(ctx, q.fencer, d, f, fn)
}

func fencedCall(ctx context.Context, fencer leader.Fencer, d time.Duration, f Fence, fn func(context.Context, pgx.Tx) error) error {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	return fencer.WithFence(ctx, f, func(tx pgx.Tx) error { return fn(ctx, tx) })
}

// inTx runs fn in one transaction without a fence, with the call timeout d
// (Spec 3.3.12). fn gets the context of the call, and each statement on its
// tx ends at the call timeout (leader.Bound).
func inTx(ctx context.Context, pool *pgxpool.Pool, d time.Duration, fn func(context.Context, pgx.Tx) error) error {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		btx, release := leader.Bound(ctx, tx)
		defer release()
		return fn(ctx, btx)
	})
}

// notify sends one notification at the commit of tx (Spec 3.3.2, I-06).
func notify(ctx context.Context, tx pgx.Tx, channel, payload string) error {
	_, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, channel, payload)
	return err
}

// uniqueViolation reports whether err is a unique violation of the index name.
func uniqueViolation(err error, index string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == index
}

// nullText maps "" to SQL NULL.
func nullText(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// textOf maps SQL NULL to "".
func textOf(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// textArray maps nil to an empty array: the array columns are NOT NULL.
func textArray(a []string) []string {
	if a == nil {
		return []string{}
	}
	return a
}

// maxErrMessage is the limit of job_history.error_message (Spec 5.9.5).
const maxErrMessage = 1024

// truncateRunes cuts s to at most n characters.
func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n])
}

// seconds is the value of make_interval(secs => ...).
func seconds(d time.Duration) float64 { return d.Seconds() }
