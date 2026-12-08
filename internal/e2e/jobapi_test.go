package e2e

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// pushJob sends a push of a human to the default branch of the repository
// and waits until the Pod of its job runs (with a held script, until the row
// is running). The script applies to the job.
func (f *fleet) pushJob(hook *running, repoID int64, full, delivery string, s script) (string, *simRun) {
	f.t.Helper()
	f.sim.setDefault(s)
	if c := f.deliver(hook, "push", delivery, pushBody(f.t, repoID, full, "main", "a"+delivery, human, "go.mod")); c != http.StatusAccepted {
		f.t.Fatalf("push %s: %d", delivery, c)
	}
	id := f.jobOf(full, 30*time.Second)
	f.sim.setScript(id, s)
	run := f.sim.waitRun(id, 60*time.Second)
	if s.Hold != nil {
		f.waitState(id, "running", 30*time.Second)
	}
	return id, run
}

// waitState waits until the job row is in the state.
func (f *fleet) waitState(jobID, state string, limit time.Duration) {
	f.t.Helper()
	eventually(f.t, limit, "job "+jobID+" in state "+state, func() bool {
		return f.count(`SELECT count(*) FROM plumbline.job WHERE id = $1 AND state = $2`, jobID, state) == 1
	})
}

func randomToken(t *testing.T) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func cacheFile(repo, payload string) []byte {
	return fmt.Appendf(nil, `{"revision":13,"repository":%q,"fingerprint":"f","payload":%q,"hash":"h"}`, repo, payload)
}

// TestJobAPI is IT-09 and ST-13 (Spec 7.5, Spec 11.14): each job API path
// with a good, a foreign and an expired token; the size caps; the header
// Plumbline-Content-SHA256; the two cache generations; the refusal of an
// empty upload and of an unknown Content-Encoding; and the scope of a token:
// the token of job A does not read or write the cache of job B.
func TestJobAPI(t *testing.T) {
	t.Parallel()
	f := newFleet(t, fleetOptions{
		Limits: "jobTokenGrace: 2s\nuploads:\n  logMaxBytes: 4Ki\n  reportMaxBytes: 4Ki\n",
		Depot:  m1Depot + "  state:\n    maxBytes: 4Ki\n",
	})
	_, api, hook := f.startAll()
	f.waitPoolCheck()
	ctx := context.Background()
	holdA, holdB := make(chan struct{}), make(chan struct{})
	idA, runA := f.pushJob(hook, repoAppID, repoApp, "jobapi-a", script{NoUploads: true, Hold: holdA})
	idB, runB := f.pushJob(hook, repoLibID, repoLib, "jobapi-b", script{NoUploads: true, Hold: holdB})
	defer close(holdB)
	addr := api.addr("job-api")
	wA, err := newWrapper(runA.Secret, addr)
	if err != nil {
		t.Fatal(err)
	}
	wB, _ := newWrapper(runB.Secret, addr)
	foreign := &wrapper{sec: runA.Secret, client: wA.client, base: wA.base, token: randomToken(t)}
	garbage := &wrapper{sec: runA.Secret, client: wA.client, base: wA.base, token: "not-a-token"}
	none := &wrapper{sec: runA.Secret, client: wA.client, base: wA.base}

	stats := []byte(`{"exitCode":0,"sigterm":false,"disks":[{"source":"/dev/vda","target":"/tmp","sizeBytes":100,"usedBytes":10,"usedPercent":10}]}`)
	report := fmt.Appendf(nil, `{"repositories":{%q:{"status":"activated"}}}`, repoApp)
	paths := []struct {
		method, path string
		body         []byte
		good         int
	}{
		{http.MethodGet, "/job/v1/repo-cache", nil, http.StatusNotFound},
		{http.MethodPut, "/job/v1/stats", stats, http.StatusNoContent},
		{http.MethodPut, "/job/v1/log", []byte(`{"msg":"Repository started"}` + "\n"), http.StatusNoContent},
		{http.MethodPut, "/job/v1/report", report, http.StatusNoContent},
		{http.MethodPut, "/job/v1/repo-cache", cacheFile(repoApp, "gen-1"), http.StatusNoContent},
	}
	t.Run("tokens", func(t *testing.T) {
		for _, p := range paths {
			for _, c := range []struct {
				name string
				w    *wrapper
			}{{"foreign token", foreign}, {"not a token", garbage}, {"no token", none}} {
				u, _ := c.w.call(ctx, p.method, p.path, p.body, true, true)
				if u.Code != http.StatusUnauthorized || u.Body != "" {
					t.Errorf("%s %s with a %s: %d %q, want 401 without a body", p.method, p.path, c.name, u.Code, u.Body)
				}
			}
			u, _ := wA.call(ctx, p.method, p.path, p.body, true, true)
			if u.Code != p.good {
				t.Errorf("%s %s with the good token: %d %s, want %d", p.method, p.path, u.Code, u.Body, p.good)
			}
		}
	})

	t.Run("scope of a token (ST-13)", func(t *testing.T) {
		if u, _ := wB.call(ctx, http.MethodPut, "/job/v1/repo-cache", cacheFile(repoLib, "of-b"), true, true); u.Code != http.StatusNoContent {
			t.Fatalf("cache upload of B: %d %s", u.Code, u.Body)
		}
		// A reads its own cache, never the cache of B.
		u, _ := wA.call(ctx, http.MethodGet, "/job/v1/repo-cache", nil, false, false)
		if u.Code != http.StatusOK || !strings.Contains(u.Body, "gen-1") || strings.Contains(u.Body, "of-b") {
			t.Errorf("GET repo-cache of A: %d %q", u.Code, u.Body)
		}
		// A cannot write the cache of B: the body names the repository of B.
		u, _ = wA.call(ctx, http.MethodPut, "/job/v1/repo-cache", cacheFile(repoLib, "from-a"), true, true)
		if u.Code != http.StatusBadRequest || !strings.Contains(u.Body, "invalid-body") {
			t.Errorf("cache of B with the token of A: %d %s, want 400 invalid-body", u.Code, u.Body)
		}
		u, _ = wB.call(ctx, http.MethodGet, "/job/v1/repo-cache", nil, false, false)
		if u.Code != http.StatusOK || !strings.Contains(u.Body, "of-b") {
			t.Errorf("GET repo-cache of B: %d %q", u.Code, u.Body)
		}
	})

	t.Run("size caps", func(t *testing.T) {
		big := strings.Repeat("x", 5000)
		for _, c := range []struct {
			path string
			body []byte
		}{
			{"/job/v1/report", fmt.Appendf(nil, `{"repositories":{%q:{"status":"activated","x":%q}}}`, repoApp, big)},
			{"/job/v1/stats", fmt.Appendf(nil, `{"exitCode":0,"sigterm":false,"disks":[{"source":%q}]}`, strings.Repeat("y", 70<<10))},
			{"/job/v1/repo-cache", cacheFile(repoApp, big)},
		} {
			u, _ := wA.call(ctx, http.MethodPut, c.path, c.body, true, true)
			if u.Code != http.StatusRequestEntityTooLarge || !strings.Contains(u.Body, "upload-too-large") {
				t.Errorf("PUT %s above the cap: %d %s, want 413 upload-too-large", c.path, u.Code, u.Body)
			}
		}
		// The debug log above its cap is stored up to the cap, with the cut
		// recorded (Spec 7.5 "Upload rules").
		u, _ := wA.call(ctx, http.MethodPut, "/job/v1/log", []byte(strings.Repeat(`{"msg":"line"}`+"\n", 1000)), true, true)
		if u.Code != http.StatusNoContent {
			t.Errorf("PUT log above the cap: %d %s, want 204", u.Code, u.Body)
		}
		var truncated bool
		var raw int64
		if err := f.admin.QueryRow(ctx, `SELECT truncated, raw_size_bytes FROM plumbline.job_artifact WHERE job_id = $1 AND kind = 'debug-log'`,
			idA).Scan(&truncated, &raw); err != nil || !truncated || raw > 4096 {
			t.Errorf("debug log artifact: truncated %v raw %d %v, want a cut at 4 KiB", truncated, raw, err)
		}
	})

	t.Run("content hash", func(t *testing.T) {
		gens := func() int {
			return f.count(`SELECT count(*) FROM plumbline.repo_cache c JOIN plumbline.repo r ON r.id = c.repo_id WHERE r.full_name = $1`, repoApp)
		}
		before := gens()
		body := cacheFile(repoApp, "gen-x")
		if u, _ := wA.call(ctx, http.MethodPut, "/job/v1/repo-cache", body, true, false); u.Code != http.StatusUnprocessableEntity ||
			!strings.Contains(u.Body, "content-sha256-mismatch") {
			t.Errorf("cache without the header: %d %s, want 422 content-sha256-mismatch", u.Code, u.Body)
		}
		if u, _ := wA.callWith(ctx, http.MethodPut, "/job/v1/repo-cache", body, true, false,
			map[string]string{"Plumbline-Content-SHA256": strings.Repeat("0", 64)}); u.Code != http.StatusUnprocessableEntity {
			t.Errorf("cache with a wrong hash: %d %s, want 422", u.Code, u.Body)
		}
		if got := gens(); got != before {
			t.Errorf("a refused cache upload stored a generation: %d -> %d", before, got)
		}
		// Another upload with a wrong hash is stored with the API's own hash.
		if u, _ := wA.callWith(ctx, http.MethodPut, "/job/v1/report", report, true, false,
			map[string]string{"Plumbline-Content-SHA256": strings.Repeat("0", 64)}); u.Code != http.StatusNoContent {
			t.Errorf("report with a wrong hash: %d %s, want 204", u.Code, u.Body)
		}
		sum := sha256.Sum256(report)
		if n := f.count(`SELECT count(*) FROM plumbline.job_artifact WHERE job_id = $1 AND kind = 'report' AND sha256 = $2`, idA, sum[:]); n != 1 {
			t.Errorf("the report artifact does not have the SHA-256 of its body")
		}
	})

	t.Run("empty upload and encoding", func(t *testing.T) {
		if u, _ := wA.call(ctx, http.MethodPut, "/job/v1/repo-cache", []byte{}, false, true); u.Code != http.StatusBadRequest ||
			!strings.Contains(u.Body, "invalid-body") {
			t.Errorf("empty cache: %d %s, want 400 invalid-body", u.Code, u.Body)
		}
		if u, _ := wA.callWith(ctx, http.MethodPut, "/job/v1/stats", stats, false, true, map[string]string{"Content-Encoding": "br"}); u.Code != http.StatusUnsupportedMediaType ||
			!strings.Contains(u.Body, "unsupported-encoding") {
			t.Errorf("Content-Encoding br: %d %s, want 415 unsupported-encoding", u.Code, u.Body)
		}
	})

	t.Run("two cache generations", func(t *testing.T) {
		for i := 2; i <= 4; i++ {
			if u, _ := wA.call(ctx, http.MethodPut, "/job/v1/repo-cache", cacheFile(repoApp, fmt.Sprintf("gen-%d", i)), true, true); u.Code != http.StatusNoContent {
				t.Fatalf("cache upload %d: %d %s", i, u.Code, u.Body)
			}
		}
		if n := f.count(`SELECT count(*) FROM plumbline.repo_cache c JOIN plumbline.repo r ON r.id = c.repo_id WHERE r.full_name = $1`, repoApp); n != 2 {
			t.Errorf("cache generations of app: %d, want 2 (Spec 6.2)", n)
		}
		if u, _ := wA.call(ctx, http.MethodGet, "/job/v1/repo-cache", nil, false, false); !strings.Contains(u.Body, "gen-4") {
			t.Errorf("GET repo-cache gives %q, want the newest generation", u.Body)
		}
	})

	t.Run("token after the finalize", func(t *testing.T) {
		// The Pod of A ends and the finalize revokes its token (Spec
		// 3.3.7): each call gets 401 (Spec 7.5 "Credential"). The 401 here
		// can come from the revoke; TestJobTokenGrace checks the grace
		// without the revoke.
		close(holdA)
		f.historyOf(idA, 60*time.Second)
		for _, p := range paths {
			if u, _ := wA.call(ctx, p.method, p.path, p.body, true, true); u.Code != http.StatusUnauthorized {
				t.Errorf("%s %s after the finalize: %d %s, want 401", p.method, p.path, u.Code, u.Body)
			}
		}
		// The token of B still works.
		if u, _ := wB.call(ctx, http.MethodPut, "/job/v1/stats", stats, true, true); u.Code != http.StatusNoContent {
			t.Errorf("stats of B: %d %s", u.Code, u.Body)
		}
	})
	_ = idB
}

// TestJobTokenGrace is the pass condition of IT-09 "a call after the Pod end
// + limits.jobTokenGrace gets 401" (Spec 3.3.6, Spec 7.5 "Credential"), with
// a grace of 4 s, without the revoke of the finalize: the job makes no
// upload, so the controller waits limits.ingestTimeout (20 s) for its
// job_result before the finalize, and job_token.revoked_at stays NULL. The
// finishing write sets expires_at = finishing_at + the grace; a call within
// the grace works, a call after it gets 401.
func TestJobTokenGrace(t *testing.T) {
	t.Parallel()
	f := newFleet(t, fleetOptions{Limits: "jobTokenGrace: 4s\n"})
	_, api, hook := f.startAll()
	f.waitPoolCheck()
	ctx := context.Background()
	hold := make(chan struct{})
	id, run := f.pushJob(hook, repoAppID, repoApp, "grace", script{NoUploads: true, Hold: hold})
	w, err := newWrapper(run.Secret, api.addr("job-api"))
	if err != nil {
		t.Fatal(err)
	}
	if u, _ := w.call(ctx, http.MethodGet, "/job/v1/repo-cache", nil, false, false); u.Code != http.StatusNotFound {
		t.Fatalf("GET repo-cache while the Pod runs: %d %s, want 404", u.Code, u.Body)
	}

	close(hold)
	f.waitState(id, "finishing", 30*time.Second)
	if n := f.count(`SELECT count(*) FROM plumbline.job_token t JOIN plumbline.job j ON j.id = t.job_id
 WHERE t.job_id = $1 AND t.revoked_at IS NULL AND t.expires_at = j.finishing_at + interval '4 seconds'`, id); n != 1 {
		t.Fatalf("job_token.expires_at is not finishing_at + limits.jobTokenGrace (4 s)")
	}
	if u, _ := w.call(ctx, http.MethodGet, "/job/v1/repo-cache", nil, false, false); u.Code != http.StatusNotFound {
		t.Errorf("GET repo-cache within the grace: %d %s, want 404", u.Code, u.Body)
	}
	eventually(t, 15*time.Second, "the end of the grace", func() bool {
		return f.count(`SELECT count(*) FROM plumbline.job_token WHERE job_id = $1 AND expires_at < now() - interval '500 milliseconds'`, id) == 1
	})
	if u, _ := w.call(ctx, http.MethodGet, "/job/v1/repo-cache", nil, false, false); u.Code != http.StatusUnauthorized || u.Body != "" {
		t.Errorf("GET repo-cache after the grace: %d %q, want 401 without a body", u.Code, u.Body)
	}
	// The 401 came from the grace: the token is not revoked and the job is
	// not finalized yet.
	if n := f.count(`SELECT count(*) FROM plumbline.job_token t JOIN plumbline.job j ON j.id = t.job_id
 WHERE t.job_id = $1 AND t.revoked_at IS NULL AND j.state = 'finishing'`, id); n != 1 {
		t.Errorf("the token was revoked or the job finalized before the call; the test does not check the grace")
	}
	f.historyOf(id, 60*time.Second)
}
