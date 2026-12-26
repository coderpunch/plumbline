// Package ui is the Web UI of plumbline-api under /ui (Spec 8.6): Go
// html/template pages on the server, the static files of the compiled
// TypeScript modules, and the dispatch of /oauth to the sign-in modes of
// Spec 8.5. The UI calls the service layer of the REST API in process with
// the principal of the session (Spec 8.1, ADR-014, EE-179).
//
// Group G3 of the M4 plan owns the framework (the chain of the checks,
// router, layout, websec, static files, error pages, sign-in, account and
// about pages), group G6 the screens and actions, group G5 the package
// logview.
package ui

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/livelog"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/ui/websec"
)

// LiveLog serves the live log stream of a job (Spec 8.6, Spec 7.4): the
// testable seam of M4 critic addition C-15. *livelog.Streamer implements
// it.
type LiveLog interface {
	Serve(w http.ResponseWriter, r *http.Request, jobID uuid.UUID, from livelog.Position) error
}

var _ LiveLog = (*livelog.Streamer)(nil)

// ChunkReader reads the stdout chunks of a job after the seq afterSeq, in
// seq order across the attempts of the job (Spec 7.4: "The chunk seq
// counts across the attempts of a job"), at most limit rows: the read of
// logstore.ChunksAfter.
type ChunkReader interface {
	ChunksAfter(ctx context.Context, jobID uuid.UUID, afterSeq int64, limit int) ([]logstore.StoredChunk, error)
}

// DBChunks is the ChunkReader of the database (plumbline_api).
type DBChunks struct{ DB logstore.Querier }

// ChunksAfter reads the chunks with logstore.ChunksAfter.
func (d DBChunks) ChunksAfter(ctx context.Context, jobID uuid.UUID, afterSeq int64, limit int) ([]logstore.StoredChunk, error) {
	return logstore.ChunksAfter(ctx, d.DB, jobID, afterSeq, limit)
}

// Options are the parts of the UI handler.
type Options struct {
	Config   *config.Config
	Services Services // *restapi.Service
	Auth     Auth     // *uiauth.Service
	Links    platform.LinkBuilder
	LiveLog  LiveLog
	// Chunks reads the stored chunks of an active job across its attempts
	// for the job page (Spec 8.6 "Active job"): DBChunks on the database
	// of the role.
	Chunks ChunkReader
	Logs   *logstore.Reader
	// Version and Revision are the Plumbline build (footer, About page).
	Version, Revision string
	Log               *slog.Logger
	// Now is the clock (tests). Nil: time.Now.
	Now func() time.Time
}

// UI is the handler of /ui and /oauth.
type UI struct {
	o  Options
	rd *renderer
	// places holds one value for each page in work (takePlace); pageWait
	// is the longest wait for a place (tests shorten it).
	places   chan struct{}
	pageWait time.Duration
}

// New returns the handler of /ui and /oauth. The role wiring calls it only
// when ui.signInModes is not empty; with no mode, /ui and /oauth get the
// plain 404 of the REST handler (Spec 8.5, Spec 8.7 "Order of the UI
// checks" step 1).
//
// The handler runs the steps 2 to 9 of Spec 8.7 "Order of the UI checks":
// the headers (websec), the path check, then the Auth middleware (origin,
// authentication and CSRF token, steps 4 to 6), then the route, the
// authorization and the handler (serve).
func New(o Options) (http.Handler, error) {
	if o.Config == nil {
		return nil, errors.New("ui: Options.Config is required")
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	rd, err := newRenderer(o.Config, o.Version, o.Log)
	if err != nil {
		return nil, fmt.Errorf("ui: templates: %w", err)
	}
	u := newHandler(o, rd)
	var h http.Handler = http.HandlerFunc(u.serve)
	if o.Auth != nil {
		h = o.Auth.Middleware(h)
	}
	h = u.guard(h)
	wo := websec.Options{CSP: o.Config.UI.CSP, PublicURL: string(o.Config.UI.PublicURL)}
	if o.Auth != nil {
		wo.FormActionOrigins = o.Auth.FormActionOrigins
	}
	return websec.Headers(wo, h), nil
}

// newHandler returns the UI of o with the places of the pages (Spec 8.6
// "Memory of the pages").
func newHandler(o Options, rd *renderer) *UI {
	return &UI{o: o, rd: rd, places: make(chan struct{}, pagePlaces), pageWait: pageWait}
}

// perWriteRoutes are the routes that move the write deadline at each write
// and set none before the first write: the log download and the live log
// stream (Spec 7.1; M4 critic addition C-14). Every other UI response has
// the deadline restapi.ResponseWriteDeadline for the full response.
var perWriteRoutes = []string{
	"/ui/repos/{orgRepo}/-/jobs/{jobId}/log",
	"/ui/repos/{orgRepo}/-/jobs/{jobId}/log/stream",
}

// guard is step 3 of Spec 8.7 "Order of the UI checks" and the limits of
// Spec 7.1 for each UI request:
//   - the path check: a path with a "." or ".." segment (also as %2e),
//     "//", a backslash, a control character, %2f or %5c gets the 404 page;
//   - GET and HEAD /ui get 308 to /ui/ (Spec 8.6; Design choice: M4 plan
//     Section 1.5 item 2). Another method on /ui goes on to the Auth
//     middleware: the 308 is a route answer, and Spec 8.7 "Order of the UI
//     checks" puts the origin, session and CSRF refusals (steps 4 to 6)
//     before it; the router then gives 404;
//   - the body limit of 1 MiB (Spec 7.1; a larger body gives the 400 page,
//     Spec 8.7 "CSRF");
//   - the write deadline of 30 s for the full response, except the
//     per-write routes;
//   - the request ID of the response in the request context, for the
//     log lines of the service calls (restapi.WithRequestID);
//   - the budget of the platform lookups of the request, 25 s from its
//     start (restapi.WithLookupBudget, Spec 8.4 "Caches").
func (u *UI) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		if badPath(r) {
			u.errorPage(w, r, http.StatusNotFound)
			return
		}
		if r.URL.EscapedPath() == "/ui" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			target := "/ui/"
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusPermanentRedirect)
			return
		}
		if !slices.Contains(perWriteRoutes, RouteOf(r)) {
			_ = http.NewResponseController(w).SetWriteDeadline(u.o.Now().Add(restapi.ResponseWriteDeadline))
		}
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, restapi.BodyLimit)
		}
		// Spec 7.2 "Errors": the log lines of the service calls of the
		// request carry its request ID (restapi call.requestID), the
		// error ID of the UI pages (Spec 8.7 "Errors").
		if id := apierr.RequestID(w); id != "" {
			r = r.WithContext(restapi.WithRequestID(r.Context(), id))
		}
		// Spec 8.4 "Caches", Spec 7.1 (M4 round 4 M4R4-FP-1): one budget
		// for the platform lookups of the request (the identity lookup of
		// the session check and the lookups of each service call), from
		// its start, also on the per-write routes.
		r = r.WithContext(restapi.WithLookupBudget(r.Context(), start))
		next.ServeHTTP(w, r)
	})
}

// badPath reports a path that step 3 of Spec 8.7 "Order of the UI checks"
// refuses. It reads the escaped path, so an encoded "/" or "\" stays
// visible, and each segment after one decode.
func badPath(r *http.Request) bool {
	raw := r.URL.EscapedPath()
	lower := strings.ToLower(raw)
	if strings.Contains(raw, "//") || strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") {
		return true
	}
	for _, seg := range strings.Split(raw, "/") {
		d, err := unescapeSegment(seg)
		if err != nil || d == "." || d == ".." {
			return true
		}
		for _, c := range []byte(d) {
			if c < 0x20 || c == 0x7f || c == '\\' {
				return true
			}
		}
	}
	return false
}
