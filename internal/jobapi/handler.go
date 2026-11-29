package jobapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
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
	// ReadDeadline and WriteDeadline: Spec 7.1 (initial 300 s and 30 s).
	readDeadline  time.Duration
	writeDeadline time.Duration
	now           func() time.Time
}

// NewHandler returns the handler of the job API. version is the Plumbline
// version of the header Plumbline-Version (EE-110). m is optional.
func NewHandler(svc *Service, version string, m *metrics.API, log *slog.Logger) *Handler {
	if log == nil {
		log = slog.Default()
	}
	return &Handler{svc: svc, version: version, metrics: m, log: log,
		readDeadline: UploadReadDeadline, writeDeadline: ResponseWriteDeadline, now: time.Now}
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

	kind := routeOf(r.URL.Path)
	if kind == "" {
		writeStatus(w, r, http.StatusNotFound, "no job API path "+strconv.Quote(r.URL.EscapedPath()))
		return
	}
	if allow := allowed(kind); !strings.Contains(allow, r.Method) {
		hd.Set("Allow", allow)
		writeStatus(w, r, http.StatusMethodNotAllowed, "method "+r.Method+" is not allowed")
		return
	}

	rc := http.NewResponseController(w)
	if r.Method == http.MethodPut {
		// Spec 7.1: the read deadline of 300 s for the body, in place of the ReadTimeout of 60 s.
		_ = rc.SetReadDeadline(h.now().Add(h.readDeadline))
	}

	job, err := h.svc.Authenticate(r.Context(), r.Header.Get("Authorization"))
	if err != nil {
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

// allowed is the Allow header of a kind: each path takes PUT; the
// repository cache also GET.
func allowed(kind string) string {
	if kind == KindRepoCache {
		return "GET, PUT"
	}
	return "PUT"
}

// put runs one upload. n is the decoded size that the API read.
func (h *Handler) put(r *http.Request, kind string, job JobIdentity) (n int64, kept bool, err error) {
	sha := r.Header.Get(HeaderContentSHA256)
	enc := r.Header.Get("Content-Encoding")
	lim := h.svc.Limits()
	switch kind {
	case KindStats:
		body := newUploadBody(r.Body, enc, StatsMaxBytes)
		data, err := body.readAll()
		if err != nil {
			return body.n, false, err
		}
		if !hashMatches(sha, body.sum.Sum(nil)) {
			h.log.Warn("job upload: Plumbline-Content-SHA256 does not match the body", "kind", kind,
				"job", job.JobID, "attempt", job.Attempt)
		}
		var st JobStats
		if err := apierr.DecodeStrictBytes(data, &st); err != nil {
			var ae *apierr.Error
			if errors.As(err, &ae) {
				return body.n, false, invalidBody{msg: ae.Message}
			}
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
			h.log.Warn("job API: repository cache response not sent", "job", job.JobID, "error", err.Error())
		}
		return
	}
	hd.Set("Content-Encoding", "gzip")
	w.WriteHeader(http.StatusOK)
	gz := gzip.NewWriter(w)
	if _, err := io.Copy(gz, body); err == nil {
		err = gz.Close()
		if err != nil {
			h.log.Warn("job API: repository cache response not sent", "job", job.JobID, "error", err.Error())
		}
	} else {
		h.log.Warn("job API: repository cache response not sent", "job", job.JobID, "error", err.Error())
	}
}

// acceptsGzip reports whether Accept-Encoding allows gzip: gzip or * with a
// q value above 0 (RFC 9110 Section 12.5.3).
func acceptsGzip(values []string) bool {
	gzipQ, starQ := -1.0, -1.0
	for _, v := range values {
		for _, part := range strings.Split(v, ",") {
			name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
			q := 1.0
			for _, p := range strings.Split(params, ";") {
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
		Reason: http.StatusText(status), Message: msg, URL: apierr.RequestURL(r),
	})
}
