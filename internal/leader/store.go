package leader

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The SQL of Spec 3.4.2, verbatim. The take also returns now() as taken_at:
// the database time of the take (Spec 3.2.1), which the start-up rule of
// Spec 3.4.6 compares with previous_expiry.
const (
	takeSQL = `UPDATE plumbline.leader_lease
   SET holder = $2, epoch = epoch + 1, acquired_at = now(), renewed_at = now(),
       expires_at = now() + make_interval(secs => $3)
 WHERE name = $1 AND expires_at <= now()
RETURNING new.epoch, old.expires_at AS previous_expiry, now() AS taken_at`

	renewSQL = `UPDATE plumbline.leader_lease
   SET renewed_at = now(), expires_at = now() + make_interval(secs => $4)
 WHERE name = $1 AND holder = $2 AND epoch = $3 AND expires_at > now()
RETURNING expires_at`

	releaseSQL = `UPDATE plumbline.leader_lease
   SET expires_at = now()
 WHERE name = $1 AND holder = $2 AND epoch = $3`
)

// ErrInvalidLease is the error of a call with a lease name that is not one
// of the two rows, or with a holder that is not of the form of Spec 3.4.1.
var ErrInvalidLease = errors.New("leader: invalid lease name or holder")

// PGStore is the Store of Spec 3.4.2 on PostgreSQL. The role controller can
// write only the row controller, the role api only the row events (row-level
// security of Spec 3.2.12).
type PGStore struct {
	Pool *pgxpool.Pool
}

// NewStore returns the lease store of pool.
func NewStore(pool *pgxpool.Pool) *PGStore { return &PGStore{Pool: pool} }

var _ Store = (*PGStore)(nil)

// Take implements Store.
func (s *PGStore) Take(ctx context.Context, name, holder string, ttl time.Duration) (*Take, error) {
	if !ValidLeaseName(name) || !ValidHolder(holder) || ttl <= 0 {
		return nil, ErrInvalidLease
	}
	var (
		epoch int64
		prev  pgtype.Timestamptz
		now   time.Time
	)
	err := s.Pool.QueryRow(ctx, takeSQL, name, holder, ttl.Seconds()).Scan(&epoch, &prev, &now)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil // another replica holds the lease
	}
	if err != nil {
		return nil, err
	}
	t := &Take{Fence: Fence{Lease: name, Holder: holder, Epoch: epoch}, TakenAt: now}
	// The initial value '-infinity' gives the zero time (contract of Take).
	if prev.Valid && prev.InfinityModifier == pgtype.Finite {
		t.PreviousExpiry = prev.Time
	}
	return t, nil
}

// Renew implements Store.
func (s *PGStore) Renew(ctx context.Context, f Fence, ttl time.Duration) (time.Time, bool, error) {
	if !ValidLeaseName(f.Lease) || ttl <= 0 {
		return time.Time{}, false, ErrInvalidLease
	}
	var exp time.Time
	err := s.Pool.QueryRow(ctx, renewSQL, f.Lease, f.Holder, f.Epoch, ttl.Seconds()).Scan(&exp)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil // the replica lost the lease
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return exp, true, nil
}

// Release implements Store.
func (s *PGStore) Release(ctx context.Context, f Fence) error {
	if !ValidLeaseName(f.Lease) {
		return ErrInvalidLease
	}
	_, err := s.Pool.Exec(ctx, releaseSQL, f.Lease, f.Holder, f.Epoch)
	return err
}
