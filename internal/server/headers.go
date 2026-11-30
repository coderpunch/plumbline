package server

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/apierr"
)

// Headers sets the headers of Spec 7.2 "Headers" that every response of
// every listener has: Plumbline-Version, and Plumbline-Request-Id with a new
// UUID. The header is set before h runs, so a handler that logs the request
// ID reads it from w.Header() and the log line and the response carry the
// same value (restapi and jobapi do so).
func Headers(version string, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		if version != "" {
			hd.Set(apierr.HeaderVersion, version)
		}
		if hd.Get(apierr.HeaderRequestID) == "" {
			hd.Set(apierr.HeaderRequestID, uuid.NewString())
		}
		h.ServeHTTP(w, r)
	})
}
