package e2e

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/logstore/s3test"
	ghfake "github.com/coderpunch/plumbline/internal/testfake/github"
)

// it10UserTok is the fake platform user token of the M3 part of IT-10.
const it10UserTok = "ghp_it10LeakScanUser0000000000000000000000"

// TestCredentialLeakScanM3 is the M3 part of IT-10 (FR-EXEC-009,
// FR-RPT-016, NFR-SEC-006, NFR-SEC-007; Spec 3.5.2, Spec 8.3, Spec 8.4):
// the log store is s3 with its two key files, RBAC is on, and the fleet has
// a Plumbline API key and a platform user token in use. Two jobs print the
// secrets of M1. The scan of TestCredentialLeakScan (tables, stored stdout
// chunks, debug logs and reports read through the s3 store, component logs)
// also looks for the S3 key values, the API key secret and the user token,
// and finds none of them.
func TestCredentialLeakScanM3(t *testing.T) {
	t.Parallel()
	srv := s3test.Start(t)
	cfg := srv.Config("it10")
	dir := t.TempDir()
	keyFile := func(name string, v string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(v+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	f := leakFleet(t, fleetOptions{YAML: it22YAML + "logStore:\n  type: s3\n  s3:\n    url: " + cfg.URL +
		"\n    endpoint: " + string(cfg.Endpoint) + "\n    forcePathStyle: true\n"})
	f.env["PLUMBLINE_S3_ACCESS_KEY_ID_FILE"] = keyFile("s3-access-key-id", srv.AccessKeyID.Value())
	f.env["PLUMBLINE_S3_SECRET_ACCESS_KEY_FILE"] = keyFile("s3-secret-access-key", srv.SecretAccessKey.Value())
	f.gh.AddUser(ghfake.User{ID: 1001, Login: "it10-reader", Token: it10UserTok,
		Repos: map[string]ghfake.RepoAccess{repoApp: {RoleName: "read"}}})
	_, api, hook := f.startAll()
	f.waitPoolCheck()

	secrets := f.fleetSecrets()
	secrets["S3 access key ID"] = srv.AccessKeyID.Value()
	secrets["S3 secret access key"] = srv.SecretAccessKey.Value()
	secrets["platform user token"] = it10UserTok

	// The API key and the user token in use (Spec 8.3, Spec 8.4).
	code, body := apiCall(t, api, "POST", "/plumbline/v1/api-keys",
		`{"name":"it10","scopes":["repo:read@`+repoApp+`"],"expiresIn":"1h"}`, systemAuth)
	var key struct{ ID, Secret string }
	if code != http.StatusCreated || json.Unmarshal(body, &key) != nil || key.Secret == "" {
		t.Fatalf("create the API key: %d %s", code, body)
	}
	secrets["API key secret"] = key.Secret
	// Spec 8.3: <id> is public; the 43 base64url characters of <secret> are
	// the credential, so the scan also looks for the secret part alone (the
	// last 43 characters: base64url can hold "_", so no split at "_").
	secrets["API key secret part"] = key.Secret[len(key.Secret)-43:]
	for _, tok := range []string{key.Secret, it10UserTok} {
		if code, body := apiCall(t, api, "GET", "/api/v1/repos/"+repoApp, "", "Bearer "+tok); code != http.StatusOK {
			t.Fatalf("GET the repository with a token: %d %s", code, body)
		}
	}
	if code, _ := apiCall(t, api, "GET", "/api/v1/repos/"+repoApp, "", "Bearer "+wrongSecret(key.Secret)); code != http.StatusUnauthorized {
		t.Errorf("a wrong API key secret: %d, want 401", code)
	}

	s := script{Stdout: printAll, DebugLog: append(append([]string{}, printAll...),
		`{"level":30,"msg":"Repository finished","result":"done","status":"activated","durationMs":5}`)}
	var jobs []string
	for i, r := range []struct {
		id   int64
		name string
	}{{repoAppID, repoApp}, {repoLibID, repoLib}} {
		id, run := f.pushJob(hook, r.id, r.name, "it10m3-"+r.name, s)
		f.historyOf(id, 90*time.Second)
		for k, v := range jobSecrets(run) {
			secrets[k+" "+string(rune('A'+i))] = v
		}
		jobs = append(jobs, id)
	}
	// The control: the debug log of each job is in the bucket (Spec 3.5),
	// so readStored reads it through the s3 store.
	if objs := srv.Objects(t, srv.Bucket, "it10/"); len(objs) < len(jobs) {
		t.Fatalf("the bucket holds %d objects below it10/, want at least %d: %+v", len(objs), len(jobs), objs)
	}
	f.scanLeaks(secrets, jobs)
}
