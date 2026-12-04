package logstore

import (
	"bytes"
	"context"
	"os"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
	"github.com/coderpunch/plumbline/internal/retention"
)

// Stores.Delete is the DeleteFunc of the api task log-expire (Spec 3.5.6,
// Spec 3.6.3).
var _ retention.DeleteFunc = (*Stores)(nil).Delete

// TestLogExpireWithStores runs the api task log-expire (Spec 3.6.3) as the
// role plumbline_api with Stores.Delete on an expired debug log of the
// stores postgres and filesystem: the object goes, the parts go, and the row
// gets state deleted.
func TestLogExpireWithStores(t *testing.T) {
	env := logstoretest.New(t)
	ctx := context.Background()
	for _, typ := range []string{TypePostgres, TypeFilesystem} {
		t.Run(typ, func(t *testing.T) {
			stores, err := NewStores(config.LogStore{Type: typ, Filesystem: config.LogStoreFilesystem{Dir: config.Path(t.TempDir())}}, env.API)
			if err != nil {
				t.Fatal(err)
			}
			job := env.ActiveJob(t, "coderpunch/expire-"+typ)
			st, err := NewArtifacts(stores, 30, nil).Put(ctx, env.API, PutRequest{JobID: job.ID, Attempt: 1, RepoID: job.RepoID,
				Kind: KindDebugLog, LogKey: job.LogKey, Body: bytes.NewReader(logBody(2 << 20)), Max: 128 << 20})
			if err != nil {
				t.Fatal(err)
			}
			env.Exec(t, `UPDATE plumbline.job_artifact SET expires_at = now() - interval '1 minute' WHERE id = $1`, st.ArtifactID)
			n, err := retention.LogExpire(ctx, env.API, stores.Delete)
			if err != nil || n != 1 {
				t.Fatalf("LogExpire: %d, %v", n, err)
			}
			if c := env.Int(t, `SELECT count(*) FROM plumbline.job_artifact WHERE id = $1 AND state = 'deleted'`, st.ArtifactID); c != 1 {
				t.Error("the row is not deleted")
			}
			if c := env.Int(t, `SELECT count(*) FROM plumbline.job_artifact_part WHERE artifact_id = $1`, st.ArtifactID); c != 0 {
				t.Errorf("%d parts left", c)
			}
			if typ == TypeFilesystem {
				var loc string
				if err := env.Admin.QueryRow(ctx, `SELECT location FROM plumbline.job_artifact WHERE id = $1`, st.ArtifactID).Scan(&loc); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(loc); !os.IsNotExist(err) {
					t.Errorf("the file %s is still there: %v", loc, err)
				}
			}
		})
	}
}
