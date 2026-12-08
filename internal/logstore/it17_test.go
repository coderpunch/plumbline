package logstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
	"github.com/coderpunch/plumbline/internal/logstore/s3test"
	"github.com/coderpunch/plumbline/internal/retention"
)

// countingTransport counts the requests of the s3 store by method and by
// the multipart queries (uploads, uploadId, partNumber).
type countingTransport struct {
	mu        sync.Mutex
	methods   map[string]int
	multipart int
}

func newCountingTransport() *countingTransport {
	return &countingTransport{methods: map[string]int{}}
}

func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.methods[r.Method]++
	q := r.URL.Query()
	if q.Has("uploads") || q.Has("uploadId") || q.Has("partNumber") {
		c.multipart++
	}
	c.mu.Unlock()
	return http.DefaultTransport.RoundTrip(r)
}

func (c *countingTransport) reset() (methods map[string]int, multipart int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	methods, multipart = c.methods, c.multipart
	c.methods, c.multipart = map[string]int{}, 0
	return methods, multipart
}

// s3Stores builds stores of type typ with the s3 section of the test server.
func s3Stores(t *testing.T, env *logstoretest.Env, srv *s3test.Server, typ string, s3cfg config.LogStoreS3, dir string,
	tr http.RoundTripper) *Stores {
	t.Helper()
	cfg := config.LogStore{Type: typ, S3: s3cfg, Filesystem: config.LogStoreFilesystem{Dir: config.Path(dir)}}
	stores, err := NewStores(cfg, env.API, StoresOptions{
		S3AccessKeyID: srv.AccessKeyID, S3SecretAccessKey: srv.SecretAccessKey, Transport: tr, DevMode: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return stores
}

// keyRe is the key layout of Spec 3.5.3 for a repository of the tests.
var keyRe = regexp.MustCompile(`^coderpunch/it17-[a-z0-9-]+/[0-9]{8}_[0-9]{6}_[0-9a-f-]{36}\.log$`)

// TestIT17LogStores is IT-17 (Spec 13.2) for the three stores postgres,
// s3 (the local S3 store of Section 13.1.2) and filesystem: the key
// layout and the full address of Spec 3.5.3; the round trip through the
// read path of Spec 3.5.5; the cut at the cap (Spec 3.5.4 rule 5); for s3
// one PutObject for each log with Content-Type text/plain; charset=utf-8
// and no multipart upload (Spec 3.5.4); the delete of the task log-expire,
// also of an orphan object of a writing row (Spec 3.6.3).
func TestIT17LogStores(t *testing.T) {
	env := logstoretest.New(t)
	srv := s3test.Start(t)
	ctx := context.Background()
	body := logBody(3 << 20)
	tr := newCountingTransport()

	for _, typ := range []string{TypePostgres, TypeS3, TypeFilesystem} {
		t.Run(typ, func(t *testing.T) {
			dir := t.TempDir()
			stores := s3Stores(t, env, srv, typ, srv.Config("history/"+typ), dir, tr)
			arts := NewArtifacts(stores, 30, nil)
			reader := NewReader(env.API, stores, 30)
			job := env.ActiveJob(t, "coderpunch/it17-"+typ)
			if !keyRe.MatchString(job.LogKey) || CheckKey(job.LogKey) != nil {
				t.Fatalf("log key %q", job.LogKey)
			}
			tr.reset()
			// The spool of the job API gives the second pass (Spec 3.5.4).
			rb := &rewindBody{Reader: bytes.NewReader(body), data: body}
			st, err := arts.Put(ctx, env.API, PutRequest{JobID: job.ID, Attempt: 1, RepoID: job.RepoID, Kind: KindDebugLog,
				LogKey: job.LogKey, Body: rb, Max: 128 << 20})
			if err != nil {
				t.Fatal(err)
			}
			if st.SHA256 != sha256.Sum256(body) || st.RawBytes != int64(len(body)) || st.Truncated || st.Store != typ {
				t.Errorf("put result %+v", st)
			}
			want := map[string]string{
				TypePostgres:   job.LogKey,
				TypeS3:         "s3://" + srv.Bucket + "/history/s3/" + job.LogKey,
				TypeFilesystem: filepath.Join(dir, filepath.FromSlash(job.LogKey)),
			}[typ]
			if st.Location != want {
				t.Errorf("location %q, want %q", st.Location, want)
			}
			methods, multipart := tr.reset()
			if typ == TypeS3 {
				if methods[http.MethodPut] != 1 || len(methods) != 1 || multipart != 0 || rb.rewinds != 1 {
					t.Errorf("s3 requests %v, multipart %d, rewinds %d: want one PutObject", methods, multipart, rb.rewinds)
				}
				objs := srv.Objects(t, srv.Bucket, "history/s3/")
				if len(objs) != 1 || objs[0].Key != "history/s3/"+job.LogKey || objs[0].Size != int64(len(body)) ||
					objs[0].ContentType != "text/plain; charset=utf-8" {
					t.Errorf("objects %+v", objs)
				}
			} else if len(methods) != 0 {
				t.Errorf("store %s sends S3 requests %v", typ, methods)
			}

			jl, err := reader.Open(ctx, job.ID)
			if err != nil {
				t.Fatal(err)
			}
			if jl.Source != SourceDebugLog || jl.Location != want {
				t.Errorf("job log %+v", jl)
			}
			if got := readAll(t, jl.Body); !bytes.Equal(got, body) {
				t.Fatalf("read %d bytes, want %d", len(got), len(body))
			}

			// The cut at the cap.
			cut := env.ActiveJob(t, "coderpunch/it17-cut-"+typ)
			tr.reset()
			ct, err := arts.Put(ctx, env.API, PutRequest{JobID: cut.ID, Attempt: 1, RepoID: cut.RepoID, Kind: KindDebugLog,
				LogKey: cut.LogKey, Body: bytes.NewReader(body), Max: PartSize + 7})
			if err != nil {
				t.Fatal(err)
			}
			if !ct.Truncated || ct.RawBytes != PartSize+7 || ct.SHA256 != sha256.Sum256(body[:PartSize+7]) {
				t.Errorf("cut %+v", ct.PutResult)
			}
			if typ == TypeS3 {
				if methods, multipart := tr.reset(); methods[http.MethodPut] != 1 || multipart != 0 {
					t.Errorf("cut: s3 requests %v, multipart %d", methods, multipart)
				}
			}
			rc, err := reader.OpenArtifact(ctx, cut.ID, 1, KindDebugLog)
			if err != nil {
				t.Fatal(err)
			}
			if got := readAll(t, rc); !bytes.Equal(got, body[:PartSize+7]) {
				t.Errorf("cut: read %d bytes", len(got))
			}
			if n := env.Int(t, `SELECT count(*) FROM plumbline.job_artifact WHERE id = $1 AND truncated`, ct.ArtifactID); n != 1 {
				t.Error("cut: the row is not truncated")
			}

			// log-expire: the expired row and an orphan object of a writing row.
			orphan := env.ActiveJob(t, "coderpunch/it17-orphan-"+typ)
			orphanLoc := stores.Current().Location(orphan.LogKey)
			switch typ {
			case TypeS3:
				srv.Put(t, srv.Bucket, "history/s3/"+orphan.LogKey, []byte("orphan\n"))
			case TypeFilesystem:
				if err := os.MkdirAll(filepath.Dir(orphanLoc), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(orphanLoc, []byte("orphan\n"), 0o640); err != nil {
					t.Fatal(err)
				}
			}
			enc := EncodingIdentity
			if typ == TypePostgres {
				enc = EncodingZstd
			}
			env.Exec(t, `INSERT INTO plumbline.job_artifact (job_id, attempt, repo_id, kind, store, location, encoding,
       state, expires_at, created_at)
VALUES ($1, 1, $2, 'debug-log', $3, $4, $5, 'writing', now() + interval '30 days', now() - interval '2 hours')`,
				orphan.ID, orphan.RepoID, typ, orphanLoc, enc)
			env.Exec(t, `UPDATE plumbline.job_artifact SET expires_at = now() - interval '1 minute' WHERE id IN ($1, $2)`,
				st.ArtifactID, ct.ArtifactID)
			n, err := retention.LogExpire(ctx, env.API, stores.Delete)
			if err != nil || n != 3 {
				t.Fatalf("LogExpire: %d, %v", n, err)
			}
			if c := env.Int(t, `SELECT count(*) FROM plumbline.job_artifact WHERE job_id IN ($1, $2, $3) AND state = 'deleted'`,
				job.ID, cut.ID, orphan.ID); c != 3 {
				t.Errorf("%d rows deleted, want 3", c)
			}
			switch typ {
			case TypeS3:
				if objs := srv.Objects(t, srv.Bucket, "history/s3/"); len(objs) != 0 {
					t.Errorf("objects left after log-expire: %+v", objs)
				}
			case TypeFilesystem:
				for _, p := range []string{st.Location, ct.Location, orphanLoc} {
					if _, err := os.Stat(p); !os.IsNotExist(err) {
						t.Errorf("file %s left after log-expire: %v", p, err)
					}
				}
			case TypePostgres:
				if c := env.Int(t, `SELECT count(*) FROM plumbline.job_artifact_part WHERE artifact_id IN ($1, $2)`,
					st.ArtifactID, ct.ArtifactID); c != 0 {
					t.Errorf("%d parts left", c)
				}
			}
		})
	}
}

// TestIT17ReadAfterTypeChange is the IT-17 case "read after a change of
// the type" (Spec 3.5.2): the type applies to new uploads; the read path
// and log-expire use the store of job_artifact.store, also for an s3 row
// in an earlier bucket and prefix after a change of logStore.s3.url, and
// for a filesystem row after a change to s3.
func TestIT17ReadAfterTypeChange(t *testing.T) {
	env := logstoretest.New(t)
	srv := s3test.Start(t)
	ctx := context.Background()
	dir := t.TempDir()
	oldBucket := srv.Bucket
	newBucket := oldBucket + "-new"
	srv.MakeBucket(t, newBucket)

	put := func(stores *Stores, name string, data string) (Stored, logstoretest.Job) {
		t.Helper()
		job := env.ActiveJob(t, "coderpunch/it17-change-"+name)
		st, err := NewArtifacts(stores, 30, nil).Put(ctx, env.API, PutRequest{JobID: job.ID, Attempt: 1, RepoID: job.RepoID,
			Kind: KindDebugLog, LogKey: job.LogKey, Body: strings.NewReader(data), Max: 1 << 20})
		if err != nil {
			t.Fatal(err)
		}
		return st, job
	}
	fsRow, fsJob := put(s3Stores(t, env, srv, TypeFilesystem, config.LogStoreS3{}, dir, nil), "fs", "from filesystem\n")
	s3Row, s3Job := put(s3Stores(t, env, srv, TypeS3, srv.ConfigOf(oldBucket, "old/prefix"), dir, nil), "s3", "from s3\n")
	if fsRow.Store != TypeFilesystem || s3Row.Store != TypeS3 || s3Row.Location != "s3://"+oldBucket+"/old/prefix/"+s3Job.LogKey {
		t.Fatalf("rows %+v %+v", fsRow, s3Row)
	}

	for _, c := range []struct {
		name   string
		stores *Stores
	}{
		// s3 to postgres: the s3 store stays while logStore.s3.url and the keys stay.
		{"postgres", s3Stores(t, env, srv, TypePostgres, srv.ConfigOf(oldBucket, "old/prefix"), dir, nil)},
		// A new bucket and prefix: the old row names its own bucket.
		{"s3 in a new bucket", s3Stores(t, env, srv, TypeS3, srv.ConfigOf(newBucket, "new"), dir, nil)},
	} {
		t.Run(c.name, func(t *testing.T) {
			reader := NewReader(env.API, c.stores, 30)
			for _, r := range []struct {
				job  logstoretest.Job
				want string
			}{{fsJob, "from filesystem\n"}, {s3Job, "from s3\n"}} {
				jl, err := reader.Open(ctx, r.job.ID)
				if err != nil {
					t.Fatal(err)
				}
				if got := readAll(t, jl.Body); string(got) != r.want {
					t.Errorf("read %q, want %q", got, r.want)
				}
			}
			newRow, _ := put(c.stores, strings.ReplaceAll(c.name, " ", "-"), "new upload\n")
			if newRow.Store != c.stores.Current().Type() {
				t.Errorf("a new upload goes to %s, want %s", newRow.Store, c.stores.Current().Type())
			}
		})
	}
	if objs := srv.Objects(t, newBucket, "new/"); len(objs) != 1 {
		t.Errorf("new bucket objects %+v", objs)
	}

	// log-expire with the stores of the new bucket deletes the object in
	// the old bucket by the full address of the row.
	stores := s3Stores(t, env, srv, TypeS3, srv.ConfigOf(newBucket, "new"), dir, nil)
	env.Exec(t, `UPDATE plumbline.job_artifact SET expires_at = now() - interval '1 minute' WHERE id IN ($1, $2)`,
		fsRow.ArtifactID, s3Row.ArtifactID)
	if n, err := retention.LogExpire(ctx, env.API, stores.Delete); err != nil || n != 2 {
		t.Fatalf("LogExpire: %d, %v", n, err)
	}
	if objs := srv.Objects(t, oldBucket, ""); len(objs) != 0 {
		t.Errorf("old bucket objects after log-expire: %+v", objs)
	}
	if _, err := os.Stat(fsRow.Location); !os.IsNotExist(err) {
		t.Errorf("filesystem object after log-expire: %v", err)
	}
}

// TestIT17Probe checks the start check of Spec 3.5.2 on the local S3
// store: the put and delete of <prefix>/.plumbline-probe pass and leave no
// object; a missing bucket gives an error that names the bucket, is not a
// network error (the start stops), and holds no key.
func TestIT17Probe(t *testing.T) {
	srv := s3test.Start(t)
	ctx := context.Background()
	ok, err := NewS3(srv.Config("history"), srv.AccessKeyID, srv.SecretAccessKey, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := ok.Probe(ctx); err != nil {
		t.Fatal(err)
	}
	if objs := srv.Objects(t, srv.Bucket, ""); len(objs) != 0 {
		t.Errorf("objects after the probe: %+v", objs)
	}
	missing, err := NewS3(srv.ConfigOf("no-such-bucket-it17", "history"), srv.AccessKeyID, srv.SecretAccessKey, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	err = missing.Probe(ctx)
	var se *S3Error
	if !errors.As(err, &se) || se.Network || se.Code != "NoSuchBucket" {
		t.Fatalf("missing bucket: %v", err)
	}
	if !strings.Contains(err.Error(), "no-such-bucket-it17") || strings.Contains(err.Error(), srv.AccessKeyID.Value()) ||
		strings.Contains(err.Error(), srv.SecretAccessKey.Value()) {
		t.Errorf("message %q", err)
	}
	wrong, err := NewS3(srv.Config("history"), srv.AccessKeyID, config.NewSecret("wrong-secret-value"), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := wrong.Probe(ctx); !errors.As(err, &se) || se.Network {
		t.Errorf("wrong key: %v", err)
	} else if strings.Contains(err.Error(), "wrong-secret-value") {
		t.Errorf("message %q holds the key", err)
	}
}

// TestIT17TwoWritersOneDirectory is the IT-17 case of the one-writer rule
// (Spec 3.5.2): two writers on one directory of the filesystem store stay
// safe, because each write goes to a temporary name first (Spec 3.5.4).
// Each read sees one complete upload, and no temporary file stays.
func TestIT17TwoWritersOneDirectory(t *testing.T) {
	dir := t.TempDir()
	writers := []*Filesystem{NewFilesystem(dir), NewFilesystem(dir)}
	key := Key("coderpunch/it17-writers", testClaim, testJobID)
	bodies := [][]byte{bytes.Repeat([]byte("a"), 3<<20), bytes.Repeat([]byte("b"), 2<<20)}
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for round := range 10 {
		for i, w := range writers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := w.Put(ctx, 1, key, bytes.NewReader(bodies[i]), 8<<20); err != nil {
					errs <- fmt.Errorf("round %d writer %d: %w", round, i, err)
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			rc, err := writers[1].Open(ctx, 1, key)
			if err != nil {
				return // not written yet
			}
			got := readAllErr(rc)
			if !bytes.Equal(got, bodies[0]) && !bytes.Equal(got, bodies[1]) {
				errs <- fmt.Errorf("round %d: a read sees %d bytes, not one complete upload", round, len(got))
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && strings.Contains(d.Name(), ".tmp-") {
			t.Errorf("temporary file left: %s", p)
		}
		return nil
	})
}

// it17Names are the selectors that only the named packages may use, matched
// by name in any package: the S3 keys of config.Secrets (IT-17, Spec 3.5.2).
var it17Names = map[string]map[string]bool{
	"NewStores":         {"internal/roles/apirole": true},
	"NewS3":             {"internal/roles/apirole": true, "internal/logstore": true},
	"S3AccessKeyID":     {"internal/roles/apirole": true, "internal/config": true, "internal/logstore": true, "internal/roles/rolebase": true},
	"S3SecretAccessKey": {"internal/roles/apirole": true, "internal/config": true, "internal/logstore": true, "internal/roles/rolebase": true},
}

// it17Constructors are the constructors of this package that build or wrap
// a log store, matched through the logstore import of a file (a name such
// as NewReader is also in bufio and strings): only the api role calls them
// (IT-17, Spec 3.5.2).
var it17Constructors = map[string]bool{
	"NewStores": true, "NewS3": true, "NewPostgres": true, "NewFilesystem": true, "NewArtifacts": true, "NewReader": true,
}

const logstoreImport = "github.com/coderpunch/plumbline/internal/logstore"

// it17Violations returns the uses in f (a file of the package directory
// rel) that break the rule of IT-17: a log store, or the S3 keys, outside
// plumbline-api.
func it17Violations(fset *token.FileSet, rel string, f *ast.File) []string {
	var out []string
	bad := func(pos token.Pos, what string) {
		out = append(out, fmt.Sprintf("%s uses %s: only plumbline-api holds a log store and the S3 keys (Spec 3.5.2)",
			fset.Position(pos), what))
	}
	local := ""
	for _, imp := range f.Imports {
		if strings.Trim(imp.Path.Value, "`\"") != logstoreImport {
			continue
		}
		local = "logstore"
		if imp.Name != nil {
			local = imp.Name.Name
		}
		if local == "." && rel != "internal/roles/apirole" {
			bad(imp.Pos(), "a dot import of logstore")
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if pkgs, ok := it17Names[sel.Sel.Name]; ok && !pkgs[rel] {
			bad(sel.Pos(), sel.Sel.Name)
			return true
		}
		if x, isIdent := sel.X.(*ast.Ident); isIdent && local != "" && x.Name == local &&
			it17Constructors[sel.Sel.Name] && rel != "internal/roles/apirole" {
			bad(sel.Pos(), "logstore."+sel.Sel.Name)
		}
		return true
	})
	return out
}

// TestIT17Checker checks the rule of TestIT17OnlyAPIHoldsStoreAndKeys on
// small files (IT-17, Spec 3.5.2): a store constructor of this package in
// another role, under any import name, fails; the same name of another
// package does not.
func TestIT17Checker(t *testing.T) {
	for _, c := range []struct {
		name, rel, src string
		bad            bool
	}{
		{"controller NewPostgres", "internal/roles/controllerrole",
			`import "` + logstoreImport + `"; func f() { logstore.NewPostgres(nil) }`, true},
		{"controller NewFilesystem", "internal/roles/controllerrole",
			`import "` + logstoreImport + `"; func f() { logstore.NewFilesystem("/x") }`, true},
		{"alias NewArtifacts", "internal/scheduler",
			`import ls "` + logstoreImport + `"; func f() { ls.NewArtifacts(nil, 1, nil) }`, true},
		{"NewReader", "internal/roles/controllerrole",
			`import "` + logstoreImport + `"; func f() { logstore.NewReader(nil, nil, 1) }`, true},
		{"dot import", "internal/roles/controllerrole",
			`import . "` + logstoreImport + `"; func f() { NewPostgres(nil) }`, true},
		{"NewStores", "internal/roles/controllerrole",
			`import "` + logstoreImport + `"; func f() { logstore.NewStores(c, nil) }`, true},
		{"S3 key", "internal/roles/controllerrole", `func f() { _ = s.S3SecretAccessKey }`, true},
		{"api role", "internal/roles/apirole",
			`import "` + logstoreImport + `"; func f() { logstore.NewPostgres(nil); logstore.NewReader(nil, nil, 1) }`, false},
		{"other NewReader", "internal/roles/controllerrole",
			`import ("bufio"; "strings"); func f() { bufio.NewReader(strings.NewReader("")) }`, false},
		{"chunk writer", "internal/roles/controllerrole",
			`import "` + logstoreImport + `"; func f() { logstore.NewChunkWriter(logstore.ChunkWriterConfig{}) }`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "x.go", "package x\n"+c.src+"\n", parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			if got := it17Violations(fset, c.rel, f); (len(got) > 0) != c.bad {
				t.Errorf("violations %v, want any: %v", got, c.bad)
			}
		})
	}
}

// TestIT17OnlyAPIHoldsStoreAndKeys is the IT-17 case "only plumbline-api
// holds a store and the S3 keys" (Spec 3.5.2, FR-RPT-016): outside the
// tests, only the api role builds or wraps a log store (NewStores, NewS3,
// NewPostgres, NewFilesystem, NewArtifacts, NewReader) and uses the S3 keys
// of config.Secrets; the controller uses only the ChunkWriter.
// internal/config loads the keys only for the role api, and
// internal/roles/rolebase only adds every loaded secret to the redaction
// list and the reload watch of the secret files.
// The chart side (the S3 Secret only in the api Deployment) is a DT-04 case.
func TestIT17OnlyAPIHoldsStoreAndKeys(t *testing.T) {
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, filepath.Dir(p))
		rel = filepath.ToSlash(rel)
		// s3test, logstoretest and the conformance environment ctenv are
		// test helpers: only tests import them.
		if strings.HasPrefix(rel, "internal/logstore/") || rel == "internal/conformance/ctenv" {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, v := range it17Violations(fset, rel, f) {
			t.Error(v)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// testClaim is a claim time of the tests.
var testClaim = time.Date(2026, 11, 28, 10, 30, 0, 0, time.UTC)

// readAllErr reads and closes rc; it returns nil on an error.
func readAllErr(rc io.ReadCloser) []byte {
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	if err != nil {
		return nil
	}
	return b
}
