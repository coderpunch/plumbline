// Package httpx: small HTTP helpers shared by the GitHub and Azure clients.
package httpx

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"
)

var retryableStatus = map[int]bool{429: true, 500: true, 502: true, 503: true, 504: true}

// maxRetryAfter caps how long we honor a Retry-After header; beyond it we
// give the caller the 429 instead of stalling.
const maxRetryAfter = 60 * time.Second

// DoWithRetry executes the request produced by build, retrying on network
// errors and transient HTTP status codes (never on other 4xx — those are
// configuration errors). Rate-limit responses (429) honor Retry-After per the
// GitHub/AAD contracts. build is called once per attempt so request bodies
// are safe.
func DoWithRetry(client *http.Client, build func() (*http.Request, error), log *slog.Logger) (*http.Response, error) {
	const retries = 2
	var lastErr error
	delay := time.Duration(0)
	for attempt := 0; attempt <= retries; attempt++ {
		if attempt > 0 {
			log.Debug("retrying request", "attempt", attempt, "delay", delay, "error", fmt.Sprint(lastErr))
			time.Sleep(delay)
		}
		req, err := build()
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			delay = 500 * time.Millisecond << attempt
			continue
		}
		if !retryableStatus[resp.StatusCode] || attempt == retries {
			return resp, nil
		}
		delay = 500 * time.Millisecond << attempt
		if resp.StatusCode == http.StatusTooManyRequests {
			retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
			if retryAfter > maxRetryAfter {
				return resp, nil // too long to wait — surface the 429
			}
			if retryAfter > 0 {
				delay = retryAfter
			}
		}
		lastErr = fmt.Errorf("HTTP %d from %s", resp.StatusCode, req.URL.Host)
		// Drain so the connection can be reused.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
	}
	return nil, lastErr
}

// parseRetryAfter handles the delta-seconds and HTTP-date forms; 0 means
// absent/unparseable.
func parseRetryAfter(v string) time.Duration {
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil && secs >= 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

// ExpectJSON decodes a 2xx response body into out (out may be nil), returning
// a descriptive error on any other status.
func ExpectJSON(resp *http.Response, out any, context string) error {
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("%s: reading response: %w", context, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("%s failed: HTTP %d %s", context, resp.StatusCode, truncate(string(body), 500))
	}
	if out == nil || resp.StatusCode == http.StatusNoContent || len(body) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("%s returned invalid JSON: %s", context, truncate(string(body), 200))
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
