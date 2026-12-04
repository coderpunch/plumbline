package logstore

import (
	"context"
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
}

// NewStores builds the stores of the section logStore (Spec 9.2, Spec
// 3.5.2). The postgres store always exists: it keeps the reports. The type
// s3 is refused until milestone M3 (ErrS3NotSupported); the seam is the
// Store interface. The filesystem store exists for the type filesystem, and
// also for the type postgres when a directory is set, so the logs of an
// earlier type stay readable.
func NewStores(cfg config.LogStore, db DB) (*Stores, error) {
	s := &Stores{postgres: NewPostgres(db)}
	switch cfg.Type {
	case "", TypePostgres:
		s.current = s.postgres
		if cfg.Filesystem.Dir != "" {
			s.filesystem = NewFilesystem(string(cfg.Filesystem.Dir))
		}
	case TypeFilesystem:
		s.filesystem = NewFilesystem(string(cfg.Filesystem.Dir))
		s.current = s.filesystem
	case TypeS3:
		return nil, ErrS3NotSupported
	default:
		return nil, fmt.Errorf("logstore: unknown log store type %q", cfg.Type)
	}
	return s, nil
}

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
	case typ == TypeS3:
		return nil, ErrS3NotSupported
	default:
		return nil, fmt.Errorf("logstore: the store %q of the row is not configured", typ)
	}
}

// KeyOf returns the key of a job_artifact.location of store typ: the
// location itself for postgres, the path below the directory for
// filesystem (Spec 3.5.3).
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
