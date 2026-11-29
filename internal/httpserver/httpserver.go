// Package httpserver exposes the orchestrator's HTTP surface:
//
//	POST /webhook       — GitHub webhook receiver (HMAC-SHA256 verified)
//	GET  /healthz       — liveness (never touches the database)
//	GET  /readyz        — readiness (after Init; pings the database when
//	                      job persistence is enabled)
//	GET  /status        — queue snapshot (no secrets)
//	POST /trigger/full  — enqueue a full sweep; requires TRIGGER_TOKEN bearer
//	                      auth, and is disabled when TRIGGER_TOKEN is not set
//	POST /trigger/repo/{owner}/{repo} — enqueue one repository run (same auth)
//	GET  /api/jobs      — job history (persistence only): ?status=&kind=&repo=&limit=
//	GET  /api/jobs/{id} — one job
//	GET  /api/repos     — latest job per repository (repo-kind jobs)
package httpserver

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/coderpunch/plumbline/internal/app"
	"github.com/coderpunch/plumbline/internal/hook"
	"github.com/coderpunch/plumbline/internal/store"
)

const maxBodyBytes = 25 << 20 // GitHub's maximum webhook payload size

// VerifySignature checks an X-Hub-Signature-256 header against the raw body.
func VerifySignature(secret string, body []byte, header string) bool {
	const prefix = "sha256="
	if !strings.HasPrefix(header, prefix) {
		return false
	}
	provided, err := hex.DecodeString(header[len(prefix):])
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), provided)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeText(w http.ResponseWriter, status int, s string) {
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, s)
}

type errorBody struct {
	Error string `json:"error"`
}

func Handler(a *app.App) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeText(w, http.StatusOK, "ok")
	})

	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !a.Ready() {
			writeText(w, http.StatusServiceUnavailable, "not ready")
			return
		}
		// With persistence, a dead database means enqueues would fail — go
		// unready so webhook deliveries fail visibly at the ingress instead
		// of being half-accepted. (Liveness stays database-free: a failover
		// must not get pods killed mid-run.)
		if err := a.DBReady(); err != nil {
			writeText(w, http.StatusServiceUnavailable, "database unavailable")
			return
		}
		writeText(w, http.StatusOK, "ready")
	})

	// Database errors are logged in full but never echoed into responses:
	// driver errors can embed host/user/database details.
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		snap, err := a.Queue.Snapshot()
		if err != nil {
			a.Log.Warn("queue snapshot failed", "error", err.Error())
			writeJSON(w, http.StatusServiceUnavailable, errorBody{"queue snapshot unavailable"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ready": a.Ready(), "queue": snap})
	})

	// The TRIGGER_TOKEN bearer gate shared by the trigger endpoints: 404
	// while unconfigured, 401 on a bad token.
	triggerAuthorized := func(w http.ResponseWriter, r *http.Request) bool {
		token := a.Cfg.TriggerToken
		if token == "" {
			writeJSON(w, http.StatusNotFound, errorBody{"trigger endpoint disabled (TRIGGER_TOKEN not configured)"})
			return false
		}
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Bearer ") ||
			!hmac.Equal([]byte(strings.TrimPrefix(auth, "Bearer ")), []byte(token)) {
			writeJSON(w, http.StatusUnauthorized, errorBody{"unauthorized"})
			return false
		}
		return true
	}

	mux.HandleFunc("POST /trigger/full", func(w http.ResponseWriter, r *http.Request) {
		if !triggerAuthorized(w, r) {
			return
		}
		result, err := a.EnqueueFullSweep("trigger-endpoint")
		if err != nil {
			a.Log.Error("trigger enqueue failed", "error", err.Error())
			writeJSON(w, http.StatusInternalServerError, errorBody{"enqueue failed (database unavailable?)"})
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"result": result})
	})

	// Single-repository trigger: the operator-facing analogue of a webhook
	// repo job (Mend CE exposes the same via its jobs API).
	mux.HandleFunc("POST /trigger/repo/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		if !triggerAuthorized(w, r) {
			return
		}
		repo := r.PathValue("owner") + "/" + r.PathValue("repo")
		if !hook.ValidRepoName(repo) {
			writeJSON(w, http.StatusBadRequest, errorBody{"invalid repository name"})
			return
		}
		queued, err := a.EnqueueRepo(repo, "trigger-endpoint")
		if err != nil {
			a.Log.Error("repo trigger failed", "repo", repo, "error", err.Error())
			if errors.Is(err, app.ErrRepoResolve) {
				writeJSON(w, http.StatusBadGateway,
					errorBody{"cannot resolve installation (is the App installed on this repository?)"})
				return
			}
			writeJSON(w, http.StatusInternalServerError, errorBody{"enqueue failed (database unavailable?)"})
			return
		}
		writeJSON(w, http.StatusAccepted, queued)
	})

	mux.HandleFunc("POST /webhook", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
		if err != nil {
			writeJSON(w, http.StatusRequestEntityTooLarge, errorBody{"payload too large"})
			return
		}
		if !VerifySignature(a.Cfg.WebhookSecret, body, r.Header.Get("X-Hub-Signature-256")) {
			a.Log.Warn("webhook rejected: invalid signature", "delivery", r.Header.Get("X-GitHub-Delivery"))
			writeJSON(w, http.StatusUnauthorized, errorBody{"invalid signature"})
			return
		}

		event := r.Header.Get("X-GitHub-Event")
		payload, err := hook.Parse(body)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errorBody{"invalid JSON payload"})
			return
		}

		a.Log.Info("webhook received",
			"event", event,
			"action", payload.Action,
			"repo", payload.Repository.FullName,
			"delivery", r.Header.Get("X-GitHub-Delivery"))

		queued, err := a.HandleWebhook(event, payload)
		if err != nil {
			// The delivery shows up as failed in GitHub and can be redelivered;
			// jobs enqueued before the failure coalesce on redelivery.
			a.Log.Error("webhook enqueue failed", "error", err.Error())
			writeJSON(w, http.StatusInternalServerError,
				map[string]any{"error": "enqueue failed (database unavailable?)", "queued": queued})
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"queued": queued})
	})

	registerAPI(mux, a)

	return mux
}

// registerAPI adds the job-history endpoints. Without persistence they answer
// 404 with a hint. Like /status they are unauthenticated and list repository
// names — the chart's ingress exposes only /webhook by default.
func registerAPI(mux *http.ServeMux, a *app.App) {
	requireStore := func(w http.ResponseWriter) bool {
		if a.Store == nil {
			writeJSON(w, http.StatusNotFound, errorBody{"job persistence not enabled (configure DATABASE_URL or PGHOST)"})
			return false
		}
		return true
	}

	validStatuses := map[string]bool{
		store.StatusPending: true, store.StatusRunning: true, store.StatusSucceeded: true,
		store.StatusFailed: true, store.StatusInterrupted: true,
	}

	mux.HandleFunc("GET /api/jobs", func(w http.ResponseWriter, r *http.Request) {
		if !requireStore(w) {
			return
		}
		q := r.URL.Query()
		filter := store.JobFilter{Status: q.Get("status"), Kind: q.Get("kind"), Repo: q.Get("repo"), Limit: 50}
		if filter.Status != "" && !validStatuses[filter.Status] {
			writeJSON(w, http.StatusBadRequest, errorBody{"invalid status (pending|running|succeeded|failed|interrupted)"})
			return
		}
		if ls := q.Get("limit"); ls != "" {
			n, err := strconv.Atoi(ls)
			if err != nil || n < 1 || n > 500 {
				writeJSON(w, http.StatusBadRequest, errorBody{"limit must be an integer between 1 and 500"})
				return
			}
			filter.Limit = n
		}
		jobs, err := a.Store.ListJobs(r.Context(), filter)
		if err != nil {
			a.Log.Warn("listing jobs failed", "error", err.Error())
			writeJSON(w, http.StatusInternalServerError, errorBody{"database error"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
	})

	mux.HandleFunc("GET /api/jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !requireStore(w) {
			return
		}
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errorBody{"invalid job id"})
			return
		}
		job, err := a.Store.GetJob(r.Context(), id)
		if err != nil {
			a.Log.Warn("fetching job failed", "error", err.Error())
			writeJSON(w, http.StatusInternalServerError, errorBody{"database error"})
			return
		}
		if job == nil {
			writeJSON(w, http.StatusNotFound, errorBody{"no such job"})
			return
		}
		writeJSON(w, http.StatusOK, job)
	})

	// Latest job per repository. Only repo-kind (webhook-triggered) jobs
	// appear: sweeps run per installation and are not attributed to repos.
	mux.HandleFunc("GET /api/repos", func(w http.ResponseWriter, r *http.Request) {
		if !requireStore(w) {
			return
		}
		repos, err := a.Store.RepoStatuses(r.Context(), 500)
		if err != nil {
			a.Log.Warn("listing repo statuses failed", "error", err.Error())
			writeJSON(w, http.StatusInternalServerError, errorBody{"database error"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"repos": repos})
	})
}
