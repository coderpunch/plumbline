package ui

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/livelog"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// browserAuth is the Auth of the browser test: the session of a viewer,
// safe for the concurrent requests of the browser (fakeAuth records its
// middleware calls without a lock).
type browserAuth struct{ *fakeAuth }

func (browserAuth) Middleware(next http.Handler) http.Handler { return next }

// browserServices is the service layer of the browser test: an active job
// with stored lines; its methods hold no state (concurrent requests).
type browserServices struct {
	*screenServices
}

func (b *browserServices) JobDetailForRepo(context.Context, *auth.Principal, string, uuid.UUID) (*restapi.JobDetail, error) {
	return jobDetail("running"), nil
}

// ChunksAfter gives the stored lines of the active job: one chunk.
func (b *browserServices) ChunksAfter(_ context.Context, _ uuid.UUID, afterSeq int64, _ int) ([]logstore.StoredChunk, error) {
	if afterSeq >= 0 {
		return nil, nil
	}
	body := `{"level":30,"msg":"stored line 1"}` + "\n" + `{"level":30,"msg":"stored line 2"}` + "\n"
	return []logstore.StoredChunk{{Seq: 0, Attempt: 1, Lines: []byte(body)}}, nil
}

// browserLiveLog answers the stream: the cap (503 page) when refused,
// else one log event and the event end.
type browserLiveLog struct{ refused bool }

func (b browserLiveLog) Serve(w http.ResponseWriter, _ *http.Request, _ uuid.UUID, _ livelog.Position) error {
	if b.refused {
		return livelog.ErrTooManyStreams
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "id: 1:0\nevent: log\ndata: {\"level\":30,\"msg\":\"streamed line\"}\n\n")
	_, _ = io.WriteString(w, "event: end\ndata: {\"status\":\"success\"}\n\n")
	return nil
}

// Spec 8.6 "Job log viewer and live log" ("The job page shows the stored
// chunks at the time of the request, so it works without JavaScript. The
// TypeScript module then removes these lines and opens the stream from the
// start") and Spec 7.4 (the UI stream answers 503 too-many-streams at the
// cap): in Chromium, livelog.js replaces the stored lines with the stream
// once it is open and shows the final status at the event end; when the
// stream cannot start, the stored lines stay and the page says that the
// live log is not available, with the reload link. It needs node and
// Playwright with its Chromium (the browser suites of KT-05 run the full UI
// on kind). Without them it is skipped, unless PLUMBLINE_BROWSER_TESTS is
// "required": the job kind of the CI workflow sets it, with NODE_PATH at
// the Playwright of test/kind/browser, so there a missing browser fails.
func TestLiveLogBrowser(t *testing.T) {
	skip := t.Skipf
	if os.Getenv("PLUMBLINE_BROWSER_TESTS") == "required" {
		skip = t.Fatalf
	}
	node, err := exec.LookPath("node")
	if err != nil {
		skip("node is not in PATH")
	}
	if out, err := exec.Command(node, "-e", "require.resolve('playwright')").CombinedOutput(); err != nil {
		skip("playwright is not installed for node: %s", strings.TrimSpace(string(out)))
	}
	script, err := filepath.Abs(filepath.Join("testdata", "livelog_browser.cjs"))
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"ok", "refused"} {
		t.Run(mode, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.UI.SignInModes = []string{"oidc"}
			f := browserAuth{&fakeAuth{p: uiPrincipal(auth.RoleViewer), s: &auth.Session{Mode: "oidc", Subject: "oidc:https://idp#u1"}, csrf: "tok-1"}}
			svc := &browserServices{screenServices: &screenServices{}}
			h, _, _ := newUI(t, Options{Config: cfg, Auth: f, Services: svc, Chunks: svc,
				LiveLog: browserLiveLog{refused: mode == "refused"}})
			srv := httptest.NewServer(h)
			defer srv.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, node, script, srv.URL+"/ui/repos/acme/web/-/jobs/"+testJobID, mode)
			cmd.Env = os.Environ()
			out, err := cmd.CombinedOutput()
			var ee *exec.ExitError
			switch {
			case errors.As(err, &ee) && ee.ExitCode() == 3:
				if os.Getenv("PLUMBLINE_BROWSER_TESTS") == "required" {
					t.Fatalf("the browser did not start: %s", out)
				}
				t.Skipf("the browser did not start: %s", out)
			case err != nil:
				t.Fatalf("%s: %v\n%s", mode, err, out)
			}
		})
	}
}
