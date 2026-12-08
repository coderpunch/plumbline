package logstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/coderpunch/plumbline/internal/config"
)

// Stores holds the store of new uploads and the stores that old rows name.
// A change of logStore.type applies to new uploads only; the read path uses
// the store of job_artifact.store while its settings stay (Spec 3.5.2).
type Stores struct {
	current    Store
	postgres   *Postgres
	filesystem *Filesystem // nil without a directory
	s3         *S3         // nil without logStore.s3.url (or its keys, for a type other than s3)
}

// NewStores builds the stores of the section logStore (Spec 9.2, Spec
// 3.5.2). The postgres store always exists: it keeps the reports. The
// filesystem store exists for the type filesystem, and also for another
// type when a directory is set, so the logs of an earlier type stay
// readable. The s3 store exists whenever logStore.s3.url is set: for the
// type s3 the two keys of o are necessary; for the other types the store
// is built only when both keys are present (Spec 3.5.2), so the API can
// still read and delete the old s3 logs.
//
// Design choice: o is variadic (at most one value), so that the callers of
// the stores postgres and filesystem keep the call without options; the
// role api passes the keys, the client HTTPS transport and the
// development mode (M3 plan Section 2.9).
func NewStores(cfg config.LogStore, db DB, o ...StoresOptions) (*Stores, error) {
	if len(o) > 1 {
		return nil, errors.New("logstore: NewStores takes at most one StoresOptions")
	}
	var opts StoresOptions
	if len(o) == 1 {
		opts = o[0]
	}
	s := &Stores{postgres: NewPostgres(db)}
	if cfg.Filesystem.Dir != "" || cfg.Type == TypeFilesystem {
		s.filesystem = NewFilesystem(string(cfg.Filesystem.Dir))
	}
	keys := !opts.S3AccessKeyID.IsZero() && !opts.S3SecretAccessKey.IsZero()
	if cfg.S3.URL != "" && (cfg.Type == TypeS3 || keys) {
		st, err := NewS3(cfg.S3, opts.S3AccessKeyID, opts.S3SecretAccessKey, opts.Transport, opts.DevMode)
		if err != nil {
			return nil, err
		}
		s.s3 = st
	}
	switch cfg.Type {
	case "", TypePostgres:
		s.current = s.postgres
	case TypeFilesystem:
		s.current = s.filesystem
	case TypeS3:
		if s.s3 == nil {
			return nil, errors.New("logstore: the type s3 needs logStore.s3.url")
		}
		s.current = s.s3
	default:
		return nil, fmt.Errorf("logstore: unknown log store type %q", cfg.Type)
	}
	return s, nil
}

// S3 is the s3 store, or nil when it is not configured. plumbline-api
// calls its Probe at start for the type s3 (Spec 3.5.2).
func (s *Stores) S3() *S3 { return s.s3 }

// Current is the store of new debug logs (logStore.type).
func (s *Stores) Current() Store { return s.current }

// Postgres is the store of the reports (Spec 3.2.9).
func (s *Stores) Postgres() *Postgres { return s.postgres }

// Get returns the store of a job_artifact.store value.
func (s *Stores) Get(typ string) (Store, error) {
	switch {
	case typ == TypePostgres:
		return s.postgres, nil
	case typ == TypeFilesystem && s.filesystem != nil:
		return s.filesystem, nil
	case typ == TypeS3 && s.s3 != nil:
		return s.s3, nil
	default:
		return nil, fmt.Errorf("logstore: the store %q of the row is not configured", typ)
	}
}

// KeyOf returns the key of a job_artifact.location of store typ: the
// location itself for postgres, the path below the directory for
// filesystem (Spec 3.5.3), and the full address for s3: the s3 store finds
// the bucket and the object from it (Spec 3.5.2).
func (s *Stores) KeyOf(typ, location string) (string, error) {
	if typ == TypeFilesystem && s.filesystem != nil {
		return s.filesystem.KeyOf(location)
	}
	return location, nil
}

// Delete deletes the object of one job_artifact row: the store, the row ID
// and job_artifact.location. It has the signature of retention.DeleteFunc
// (Spec 3.6.2, task log-expire). A missing object is not an error.
func (s *Stores) Delete(ctx context.Context, typ string, artifactID int64, location string) error {
	st, err := s.Get(typ)
	if err != nil {
		return err
	}
	key, err := s.KeyOf(typ, location)
	if err != nil {
		return err
	}
	return st.Delete(ctx, artifactID, key)
}
