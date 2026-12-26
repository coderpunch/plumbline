package jobapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/klauspost/compress/gzip"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/metrics"
)

// Paths of the job API (Spec 7.5 "Endpoints").
const (
	PathRepoCache = "/job/v1/repo-cache"
	PathStats     = "/job/v1/stats"
	PathLog       = "/job/v1/log"
	PathReport    = "/job/v1/report"
)

// Headers of the uploads (Spec 7.5, Spec 5.3.4).
const (
	HeaderContentSHA256 = "Plumbline-Content-SHA256"
	HeaderTruncated     = "Plumbline-Truncated"
)

// Handler is the http.Handler of port 8444 (Spec 7.1, Spec 7.5). The job
// API is always on and always strict (Spec 7.1, Spec 7.2). Port 8444
// accepts no credential other than the job API token (Spec 8.4).
type Handler struct {
	svc     *Service
	version string
	metrics *metrics.API
	log     *slog.Logger
	// The deadlines of Spec 7.1 (initial 10 s, 300 s and 30 s).
	tokenDeadline time.Duration
	readDeadline  time.Duration
	writeDeadline time.Duration
	now           func() time.Time
	authLog       *authLogLimit // shared by copies of the Handler
}

// The bound of the refusal log lines (Spec 10.10.14 step 1).
//
// Design choice: Spec 10.10.14 asks for the line, not for a rate. At most
// AuthLogMax lines in each AuthLogWindow keep a flood of forged tokens from
// filling the log; the alert PlumblineJobApiAuthFailures fires at 20 in
// 15 minutes, so a burst under the bound has a line for each refusal. The
// first line of a later window gives in suppressed the count of the lines
// that the bound left out. The counter plumbline_auth_requests_total still
// counts each refusal.
const (
	AuthLogMax    = 30
	AuthLogWindow = time.Minute
)

// authLogLimit is a fixed window of AuthLogMax lines.
type authLogLimit struct {
	mu         sync.Mutex
	start      time.Time
	n          int
	suppressed int
}

// take reports whether a line can be written at now, and the count of the
// lines left out before it.
func (l *authLogLimit) take(now time.Time) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.start) >= AuthLogWindow {
		l.start, l.n = now, 0
	}
	if l.n >= AuthLogMax {
		l.suppressed++
		return false, 0
	}
	l.n++
	s := l.suppressed
	l.suppressed = 0
	return true, s
}

// logAuthFailure writes the warn line of a refused token (Spec 10.10.14
// step 1: job_id and the client address). It never writes the header
// Authorization, the token or its hash (Spec 10.6 rule 5), nor the query.
// The path is one of the four job API paths (routeOf).
func (h *Handler) logAuthFailure(w http.ResponseWriter, r *http.Request, err error) {
	ok, suppressed := h.authLog.take(h.now())
	if !ok {
		return
	}
	result := authInvalid
	attrs := []any{"client_addr", r.RemoteAddr, "method", r.Method, "path", r.URL.Path,
		"request_id", apierr.RequestID(w)}
	var ae *AuthError
	if errors.As(err, &ae) {
		result = ae.Result
		if ae.Job != nil {
			attrs = append(attrs, "job_id", ae.Job.JobID, "attempt", ae.Job.Attempt)
		}
	}
	attrs = append(attrs, "result", result)
	if suppressed > 0 {
		attrs = append(attrs, "suppressed", suppressed)
	}
	h.log.Warn("job API token refused", attrs...)
}

// NewHandler returns the handler of the job API. version is the Plumbline
// version of the header Plumbline-Version (EE-110). m is optional.
func NewHandler(svc *Service, version string, m *metrics.API, log *slog.Logger) *Handler {
	if log == nil {
		log = slog.Default()
	}
	return &Handler{svc: svc, version: version, metrics: m, log: log,
		tokenDeadline: TokenReadDeadline, readDeadline: UploadReadDeadline, writeDeadline: ResponseWriteDeadline,
		now: time.Now, authLog: &authLogLimit{}}
}

// NewServer returns the http.Server of the job API with the limits of the
// role plumbline-api (Spec 7.1 "HTTP server limits"): ReadHeaderTimeout
// 10 s, ReadTimeout 60 s (the PUT routes move their read deadline to 300 s),
// no WriteTimeout (the handler sets 30 s for the full response), IdleTimeout
// 90 s. The caller sets TLSConfig with the certificate of the internal CA
// (Q14) and serves with ListenAndServeTLS.
func NewServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hd := w.Header()
	if hd.Get(apierr.HeaderRequestID) == "" {
		hd.Set(apierr.HeaderRequestID, uuid.NewString())
	}
	if h.version != "" {
		hd.Set(apierr.HeaderVersion, h.version)
	}
	hd.Set("Cache-Control", "no-store")

	// Spec 7.1: each answer has the write deadline, also a refusal before the
	// authentication. A client that does not read it would hold the connection.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(h.now().Add(h.writeDeadline))
	// The server reads the rest of a short body before it writes a refusal.
	// A request without a body keeps the ReadTimeout: its end would cancel
	// the context of a restore that waits.
	if r.ContentLength != 0 {
		_ = rc.SetReadDeadline(h.now().Add(h.tokenDeadline))
	}

	kind := routeOf(r.URL.Path)
	if kind == "" {
		writeStatus(w, r, http.StatusNotFound, "no job API path "+strconv.Quote(cut(r.URL.EscapedPath())))
		return
	}
	if methods := allowedMethods(kind); !slices.Contains(methods, r.Method) {
		hd.Set("Allow", strings.Join(methods, ", "))
		writeStatus(w, r, http.StatusMethodNotAllowed, "method "+cut(r.Method)+" is not allowed")
		return
	}

	job, err := h.svc.Authenticate(r.Context(), r.Header.Get("Authorization"))
	if err != nil {
		if errors.Is(err, ErrUnauthorized) {
			h.logAuthFailure(w, r, err)
		}
		if r.Method == http.MethodPut {
			h.count(kind, resultOf(err))
		}
		h.writeErr(w, r, rc, err)
		return
	}

	if r.Method == http.MethodGet {
		h.getRepoCache(w, r, rc, job)
		return
	}
	// Spec 7.1: only a client with a token gets 300 s for the body. The first
	// read of the body can write "100 Continue", also after a wait for the
	// memory budget: a write past its deadline would break the connection.
	// The time of the answer starts after the body.
	_ = rc.SetReadDeadline(h.now().Add(h.readDeadline))
	_ = rc.SetWriteDeadline(h.now().Add(h.readDeadline + h.writeDeadline))
	n, kept, err := h.put(r, kind, job)
	_ = rc.SetWriteDeadline(h.now().Add(h.writeDeadline))
	if err != nil {
		h.count(kind, resultOf(err))
		h.writeErr(w, r, rc, err)
		return
	}
	result := "stored"
	if kept {
		result = "kept-old"
	}
	h.count(kind, result)
	if h.metrics != nil {
		h.metrics.IngestBytes.WithLabelValues(kind).Add(float64(n))
	}
	w.WriteHeader(http.StatusNoContent)
}

// routeOf returns the upload kind of a path, or "".
func routeOf(path string) string {
	switch path {
	case PathRepoCache:
		return KindRepoCache
	case PathStats:
		return KindStats
	case PathLog:
		return KindLog
	case PathReport:
		return KindReport
	}
	return ""
}

// allowedMethods is the exact method list of a kind (Spec 7.5
// "Endpoints"): each path takes PUT; the repository cache also GET. The
// Allow header of a 405 joins it with ", ".
func allowedMethods(kind string) []string {
	if kind == KindRepoCache {
		return []string{http.MethodGet, http.MethodPut}
	}
	return []string{http.MethodPut}
}

// put runs one upload. n is the decoded size that the API read.
func (h *Handler) put(r *http.Request, kind string, job JobIdentity) (n int64, kept bool, err error) {
	sha := r.Header.Get(HeaderContentSHA256)
	enc := r.Header.Get("Content-Encoding")
	lim := h.svc.Limits()
	switch kind {
	case KindStats:
		release, err := h.svc.startUpload(r.Context(), kind, job)
		if err != nil {
			return 0, false, err
		}
		defer release()
		body := newUploadBody(r.Body, enc, StatsMaxBytes)
		data, err := readBody(body, StatsMaxBytes)
		if err != nil {
			return body.n, false, err
		}
		if !hashMatches(sha, body.sum.Sum(nil)) {
			h.log.Warn("job upload: Plumbline-Content-SHA256 does not match the body", "kind", kind,
				"job_id", job.JobID, "attempt", job.Attempt)
		}
		st, err := decodeStats(data)
		if err != nil {
			return body.n, false, err
		}
		return body.n, false, h.svc.PutStats(r.Context(), job, st)
	case KindLog:
		body := newUploadBody(r.Body, enc, -1)
		truncated := strings.EqualFold(strings.TrimSpace(r.Header.Get(HeaderTruncated)), "true")
		err := h.svc.PutLog(r.Context(), job, body, sha, truncated)
		return min(body.n, lim.LogMaxBytes), false, err
	case KindReport:
		body := newUploadBody(r.Body, enc, lim.ReportMaxBytes)
		err := h.svc.PutReport(r.Context(), job, body, sha)
		return body.n, false, err
	default: // KindRepoCache
		body := newUploadBody(r.Body, enc, lim.CacheMaxBytes)
		kept, err := h.svc.putRepoCache(r.Context(), job, body, sha)
		return body.n, kept, err
	}
}

// getRepoCache serves GET /job/v1/repo-cache: 200 with the stored file
// without change, with Content-Encoding: gzip if the request allows it;
// 404 when no cache exists (Spec 7.5).
func (h *Handler) getRepoCache(w http.ResponseWriter, r *http.Request, rc *http.ResponseController, job JobIdentity) {
	body, err := h.svc.GetRepoCache(r.Context(), job)
	if err != nil {
		h.writeErr(w, r, rc, err)
		return
	}
	defer body.Close()
	_ = rc.SetWriteDeadline(h.now().Add(h.writeDeadline))
	hd := w.Header()
	hd.Set("Content-Type", "application/octet-stream")
	hd.Add("Vary", "Accept-Encoding")
	if !acceptsGzip(r.Header.Values("Accept-Encoding")) {
		w.WriteHeader(http.StatusOK)
		if _, err := io.Copy(w, body); err != nil {
			h.log.Warn("job API: repository cache response not sent", "job_id", job.JobID, "error", err.Error())
		}
		return
	}
	hd.Set("Content-Encoding", "gzip")
	w.WriteHeader(http.StatusOK)
	gz := gzip.NewWriter(w)
	if _, err := io.Copy(gz, body); err == nil {
		err = gz.Close()
		if err != nil {
			h.log.Warn("job API: repository cache response not sent", "job_id", job.JobID, "error", err.Error())
		}
	} else {
		h.log.Warn("job API: repository cache response not sent", "job_id", job.JobID, "error", err.Error())
	}
}

// acceptsGzip reports whether Accept-Encoding allows gzip: gzip or * with a
// q value above 0 (RFC 9110 Section 12.5.3).
func acceptsGzip(values []string) bool {
	gzipQ, starQ := -1.0, -1.0
	for _, v := range values {
		for part := range strings.SplitSeq(v, ",") {
			name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
			q := 1.0
			for p := range strings.SplitSeq(params, ";") {
				if k, val, ok := strings.Cut(strings.TrimSpace(p), "="); ok && strings.EqualFold(k, "q") {
					if f, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err == nil {
						q = f
					}
				}
			}
			switch strings.ToLower(strings.TrimSpace(name)) {
			case "gzip", "x-gzip":
				gzipQ = q
			case "*":
				starQ = q
			}
		}
	}
	if gzipQ >= 0 {
		return gzipQ > 0
	}
	return starQ > 0
}

// writeErr maps an error of the service to its answer (Spec 7.5, Spec 7.2).
func (h *Handler) writeErr(w http.ResponseWriter, r *http.Request, rc *http.ResponseController, err error) {
	_ = rc.SetWriteDeadline(h.now().Add(h.writeDeadline))
	if errors.Is(err, ErrUnauthorized) {
		apierr.WriteUnauthorized(w)
		return
	}
	if e := toAPIError(err); e != nil {
		apierr.Write(w, r, apierr.ModeStrict, e)
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		h.log.Warn("job API request ended early", "path", r.URL.Path, "error", err.Error(),
			"requestId", apierr.RequestID(w))
	}
	apierr.WriteInternal(w, r, h.log, err)
}

// toAPIError maps the refusals of Spec 7.5 to the codes of Spec 7.2.
func toAPIError(err error) *apierr.Error {
	var ib invalidBody
	switch {
	case errors.As(err, &ib):
		return apierr.New(apierr.CodeInvalidBody, ib.msg)
	case errors.Is(err, ErrInvalidBody):
		return apierr.New(apierr.CodeInvalidBody, "the body does not have the necessary format")
	case errors.Is(err, ErrNoCache):
		return apierr.New(apierr.CodeRepoCacheNotFound, "the repository has no stored repository cache")
	case errors.Is(err, ErrAttemptNotActive):
		return apierr.New(apierr.CodeAttemptNotActive, "the token does not belong to the newest attempt of the job")
	case errors.Is(err, ErrJobCancelled):
		return apierr.New(apierr.CodeJobCancelled, "the job has a cancel request")
	case errors.Is(err, ErrUploadInProgress):
		return apierr.New(apierr.CodeUploadInProgress, "another upload of the same kind for this attempt runs")
	case errors.Is(err, ErrContentHash):
		return apierr.New(apierr.CodeContentSHA256Mismatch,
			"the header Plumbline-Content-SHA256 is absent or does not match the decoded body")
	case errors.Is(err, ErrTooLarge):
		return apierr.New(apierr.CodeUploadTooLarge, "the decoded body is above the limit of the upload")
	case errors.Is(err, ErrUnsupportedEncoding):
		return apierr.New(apierr.CodeUnsupportedEncoding, "Content-Encoding must be gzip or identity")
	}
	return nil
}

// resultOf is the label result of plumbline_ingest_total for an error
// (Spec 10.4.4).
func resultOf(err error) string {
	switch {
	case errors.Is(err, ErrUnauthorized):
		return "unauthorized"
	case errors.Is(err, ErrTooLarge):
		return "too-large"
	case errors.Is(err, ErrInvalidBody), errors.Is(err, ErrUnsupportedEncoding), errors.Is(err, ErrContentHash):
		return "invalid"
	case errors.Is(err, ErrAttemptNotActive), errors.Is(err, ErrJobCancelled), errors.Is(err, ErrUploadInProgress):
		return "conflict"
	}
	return "error"
}

func (h *Handler) count(kind, result string) {
	if h.metrics != nil {
		h.metrics.Ingest.WithLabelValues(kind, result).Inc()
	}
}

// writeStatus writes an ErrorResponse without a machine code.
func writeStatus(w http.ResponseWriter, r *http.Request, status int, msg string) {
	apierr.WriteJSON(w, status, apierr.ErrorResponse{
		Reason: http.StatusText(status), Message: msg, URL: cut(apierr.RequestURL(r)),
	})
}

// maxEcho bounds a text of a request in an answer or in a log line (Spec
// 7.5, initial).
const maxEcho = 256

// cut returns the first maxEcho bytes of a text of a request.
func cut(s string) string {
	return strings.ToValidUTF8(s[:min(len(s), maxEcho)], "")
}
