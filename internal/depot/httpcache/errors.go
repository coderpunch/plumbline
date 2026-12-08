package httpcache

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"time"
)

// The error codes of depot-http (Spec 6.6 "Listeners and paths"): each
// refusal and each error has the JSON body {"error":"<code>"} with
// Content-Type: application/json.
const (
	CodeHostNotAllowed         = "host-not-allowed"         // 403
	CodePathNotAllowed         = "path-not-allowed"         // 403
	CodeCredentialsNotAllowed  = "credentials-not-allowed"  // 400
	CodeMethodNotAllowed       = "method-not-allowed"       // 405
	CodeUpstreamAddressRefused = "upstream-address-refused" // 502
	CodeRedirectNotAllowed     = "redirect-not-allowed"     // 502
	CodeTooManyRedirects       = "too-many-redirects"       // 502
	CodeUpstreamError          = "upstream-error"           // 502
	CodeUpstreamTimeout        = "upstream-timeout"         // 504
	CodeBudgetExceeded         = "budget-exceeded"          // 429
	CodeInvalidBody            = "invalid-body"             // 400
	CodeUnauthorized           = "unauthorized"             // 401
	CodeNotReady               = "not-ready"                // 503
)

// codeClientGone is the internal code of an upstream request that ended
// because the client of its context went away. It is never written to a
// client and counts no result (resultGone).
const codeClientGone = "client-gone"

// codeStatus is the status of each code (Spec 6.6 table).
var codeStatus = map[string]int{
	CodeHostNotAllowed:         http.StatusForbidden,
	CodePathNotAllowed:         http.StatusForbidden,
	CodeCredentialsNotAllowed:  http.StatusBadRequest,
	CodeMethodNotAllowed:       http.StatusMethodNotAllowed,
	CodeUpstreamAddressRefused: http.StatusBadGateway,
	CodeRedirectNotAllowed:     http.StatusBadGateway,
	CodeTooManyRedirects:       http.StatusBadGateway,
	CodeUpstreamError:          http.StatusBadGateway,
	CodeUpstreamTimeout:        http.StatusGatewayTimeout,
	CodeBudgetExceeded:         http.StatusTooManyRequests,
	CodeInvalidBody:            http.StatusBadRequest,
	CodeUnauthorized:           http.StatusUnauthorized,
	CodeNotReady:               http.StatusServiceUnavailable,
}

// errorBody is {"error":"<code>"}.
type errorBody struct {
	Error string `json:"error"`
}

// writeError writes the JSON error of code with its status (Spec 6.6). A
// budget-exceeded answer has Retry-After in whole seconds, at least 1
// (Spec 6.6 "Per-host budgets").
func writeError(w http.ResponseWriter, code string, retryAfter time.Duration) {
	status, ok := codeStatus[code]
	if !ok {
		status = http.StatusBadGateway
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	if code == CodeBudgetExceeded {
		h.Set("Retry-After", strconv.Itoa(retryAfterSeconds(retryAfter)))
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(errorBody{Error: code})
}

// retryAfterSeconds rounds d up to whole seconds, at least 1 (Spec 6.6).
func retryAfterSeconds(d time.Duration) int {
	return max(1, int(math.Ceil(d.Seconds())))
}
