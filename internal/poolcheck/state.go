package poolcheck

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/leader"
)

// The writes of the table pool_state (Spec 3.2.14, Spec 5.16.3, Spec 5.3.2
// step 6). The API cannot compute the pool checksum (ADR-013), so the
// controller leader publishes it, with the image result, for
// GET /plumbline/v1/pools (Spec 7.4). Each write runs in a fenced
// transaction of the leader (Spec 3.4.3).
const (
	// upsertPoolStateSQL writes the current checksum and the configured
	// image of one pool (Spec 5.16.3). The result of the image check stays
	// while the image is the same; a new image gets pending until its check
	// (Spec 3.2.14).
	upsertPoolStateSQL = `INSERT INTO plumbline.pool_state (pool, config_checksum, image) VALUES ($1, $2, $3)
ON CONFLICT (pool) DO UPDATE
   SET config_checksum = EXCLUDED.config_checksum, image = EXCLUDED.image,
       renovate_version = CASE WHEN plumbline.pool_state.image = EXCLUDED.image
                               THEN plumbline.pool_state.renovate_version END,
       image_state = CASE WHEN plumbline.pool_state.image = EXCLUDED.image
                          THEN plumbline.pool_state.image_state ELSE 'pending' END,
       updated_at = now()`

	// deletePoolStateSQL deletes the rows of the pools that the
	// configuration no longer has (Spec 5.16.3, the D-4 pattern).
	deletePoolStateSQL = `DELETE FROM plumbline.pool_state WHERE NOT (pool = ANY ($1::text[]))`
)

// writePoolState writes the pool_state row of each pool of the
// configuration and deletes the rows of the other pools, in tx (Spec
// 5.16.3: at each start and after each new computation of the checksums;
// the adoption of each term runs it). pools are the pools with a computed
// checksum.
//
// Design choice: a pool of the configuration whose checksum could not be
// computed (see computePools) gets the checksum "": it has no current
// checksum, its gate config-check stays closed, and the API answers
// configCheck pending, as the gauge of Spec 5.16.7 does.
func writePoolState(ctx context.Context, tx pgx.Tx, cfg *config.Config, pools []poolInput) error {
	sums := make(map[string]string, len(pools))
	for _, p := range pools {
		sums[p.name] = p.sum
	}
	names := make([]string, 0, len(cfg.Pools))
	for _, p := range cfg.Pools {
		names = append(names, p.Name)
		if _, err := tx.Exec(ctx, upsertPoolStateSQL, p.Name, sums[p.Name], p.Image); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, deletePoolStateSQL, names)
	return err
}

// writeImages writes the image result of each pool of the configuration
// whose result changed since the last write of the term into its
// pool_state row (Spec 5.3.2 step 6), in one fenced transaction. It runs
// only when Options.Images implements dispatch.ImageResults. A failed write
// is tried again at the next pass; the loss of the lease ends the term.
func (t *term) writeImages(ctx context.Context) error {
	ir, ok := t.r.images.(dispatch.ImageResults)
	if !ok {
		return nil
	}
	type change struct {
		pool string
		res  dispatch.ImageResult
	}
	var changes []change
	for _, p := range t.r.cfg.Pools {
		res, ok := ir.ImageResult(p.Name)
		if !ok {
			continue
		}
		if res.Image == "" {
			res.Image = p.Image
		}
		if last, ok := t.images[p.Name]; ok && last == res {
			continue
		}
		changes = append(changes, change{pool: p.Name, res: res})
	}
	if len(changes) == 0 {
		return nil
	}
	err := t.r.fenced(ctx, t.f, func(tx pgx.Tx) error {
		for _, c := range changes {
			if err := dispatch.WriteImageState(ctx, tx, c.pool, c.res); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, leader.ErrNotLeader) {
			return err
		}
		t.r.log.Warn("pool state: write of the image results failed; new try at the next pass", "error", err)
		return nil
	}
	for _, c := range changes {
		t.images[c.pool] = c.res
	}
	return nil
}
