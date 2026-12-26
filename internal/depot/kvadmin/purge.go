package kvadmin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// PurgeBatch is the number of key names that ends one page of the prefix
// deletion and of the key count (Spec 6.5).
const PurgeBatch = 1000

// Purge deletes every key of the prefix plb:<domainId>: page by page, about
// batch keys in one page (Spec 6.5 "Invalidation"). check runs before each
// page, so a cancel or a lost fence stops the deletion between two pages;
// nil checks only ctx. It returns the count of deleted keys.
//
// The prefix ends with ':', and a domain ID has no '*', '?', '[' or '\'
// (jobconfig.DomainPattern), so the pattern matches only the keys of the
// domain: not plb:<domainId>.cs<hex>: and not plb:<domainId>x:.
func Purge(ctx context.Context, admin Admin, domainID string, batch int, check func(context.Context) error) (int64, error) {
	if !jobconfig.ValidDomainID(domainID) {
		return 0, ErrInvalidDomain
	}
	if batch <= 0 {
		batch = PurgeBatch
	}
	if check == nil {
		check = func(ctx context.Context) error { return ctx.Err() }
	}
	var cursor uint64
	var deleted int64
	for {
		if err := check(ctx); err != nil {
			return deleted, err
		}
		next, n, err := admin.PurgePage(ctx, cursor, KeyPrefix(domainID)+"*", batch)
		deleted += n
		if err != nil || next == 0 {
			return deleted, err
		}
		cursor = next
	}
}

// PurgeOptions are the inputs of PurgeHandler.
type PurgeOptions struct {
	// Admin is the admin connection; nil while depot.kv.enabled is false:
	// the handler then refuses each task (design choice: M2 Q-10).
	Admin Admin
	// Known are the known trust domains (jobconfig.KnownDomainIDs, M2 Q-11).
	Known map[string]struct{}
	// Fencer checks the fence of the term before each page (Spec 4.10.3,
	// ADR-005); nil checks only the context.
	Fencer leader.Fencer
	// Log: nil gives slog.Default().
	Log *slog.Logger
}

// ErrKVOff is the refusal of a depot-kv-purge task while the controller has
// no depot-kv connection.
var ErrKVOff = errors.New("kvadmin: depot-kv is off (depot.kv.enabled: false)")

// PurgeHandler returns the handler of the task depot-kv-purge (Spec 4.10.2,
// Spec 6.5, Spec 7.4 POST /plumbline/v1/depot/kv/purge). The payload is
// {"domain": "<domainId>"}, decoded strictly. A payload that does not
// decode, a domain that does not match the domain pattern or is not known,
// and a controller without depot-kv fail the task at once (tasks.Permanent).
// The log line has the domain and the count of deleted keys, never a key
// name.
func PurgeHandler(o PurgeOptions) tasks.Handler {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return tasks.HandlerFunc(func(ctx context.Context, r tasks.Run) error {
		var p tasks.DepotKVPurgePayload
		if err := tasks.Decode(r.Task.Payload, &p); err != nil {
			return tasks.Permanent(err)
		}
		if !jobconfig.ValidDomainID(p.Domain) {
			return tasks.Permanent(ErrInvalidDomain)
		}
		if _, ok := o.Known[p.Domain]; !ok {
			return tasks.Permanent(fmt.Errorf("kvadmin: trust domain %s is not known", p.Domain))
		}
		if o.Admin == nil {
			return tasks.Permanent(ErrKVOff)
		}
		check := func(ctx context.Context) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if o.Fencer == nil || r.Fence == nil {
				return nil
			}
			return o.Fencer.WithFence(ctx, *r.Fence, func(pgx.Tx) error { return nil })
		}
		// Spec 10.6 rule 2: the result lines of the task carry its task_id.
		log := o.Log.With("task_id", r.Task.ID)
		n, err := Purge(ctx, o.Admin, p.Domain, PurgeBatch, check)
		if err != nil {
			log.Warn("depot-kv purge stopped", "domain", p.Domain, "deleted", n, "error", err.Error())
			return err
		}
		log.Info("depot-kv purge done", "domain", p.Domain, "deleted", n)
		return nil
	})
}
