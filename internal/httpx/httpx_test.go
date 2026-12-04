package httpx

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

var silent = slog.New(slog.NewTextHandler(io.Discard, nil))

func get(url string) func() (*http.Request, error) {
	return func() (*http.Request, error) { return http.NewRequest(http.MethodGet, url, nil) }
}

func TestRetriesTransientErrors(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	resp, err := DoWithRetry(srv.Client(), get(srv.URL), silent)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("resp=%v err=%v", resp, err)
	}
	if calls.Load() != 3 {
		t.Errorf("calls = %d, want 3", calls.Load())
	}
}

func TestDoesNotRetryClientErrors(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	resp, _ := DoWithRetry(srv.Client(), get(srv.URL), silent)
	if resp.StatusCode != http.StatusUnauthorized || calls.Load() != 1 {
		t.Errorf("status=%d calls=%d, want 401 after exactly 1 call", resp.StatusCode, calls.Load())
	}
}

func TestHonorsRetryAfterSeconds(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	start := time.Now()
	resp, err := DoWithRetry(srv.Client(), get(srv.URL), silent)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("resp=%v err=%v", resp, err)
	}
	if elapsed := time.Since(start); elapsed < time.Second {
		t.Errorf("retried after %s, expected to wait the Retry-After 1s", elapsed)
	}
}

func TestGivesUpOnLongRetryAfter(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	resp, err := DoWithRetry(srv.Client(), get(srv.URL), silent)
	if err != nil || resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("resp=%v err=%v, want the 429 surfaced", resp, err)
	}
	if calls.Load() != 1 {
		t.Errorf("calls = %d, want 1 (no retry on hour-long Retry-After)", calls.Load())
	}
}

func TestParseRetryAfter(t *testing.T) {
	if d := parseRetryAfter("7"); d != 7*time.Second {
		t.Errorf("seconds form = %s", d)
	}
	if d := parseRetryAfter(""); d != 0 {
		t.Errorf("empty = %s", d)
	}
	if d := parseRetryAfter("garbage"); d != 0 {
		t.Errorf("garbage = %s", d)
	}
	future := time.Now().Add(30 * time.Second).UTC().Format(http.TimeFormat)
	if d := parseRetryAfter(future); d < 25*time.Second || d > 31*time.Second {
		t.Errorf("http-date form = %s", d)
	}
}

// TestDeadlineBoundsTotalWait: the context deadline bounds the total wait of
// the retries (Spec 2.8.3, Spec 6.13). A retry whose wait would pass the
// deadline is not made: the caller gets the last answer or network error at
// once. A cancelled context ends a wait.
func TestDeadlineBoundsTotalWait(t *testing.T) {
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := closed.URL
	closed.Close()

	tests := []struct {
		name       string
		status     int    // answer of the server; 0 for a network error
		retryAfter string // Retry-After of the answer
		timeout    time.Duration
		cancel     time.Duration // cancel the context after this time; 0 for none
		wantStatus int           // 0 for an error
		wantErr    error
		wantCalls  int32
		maxElapsed time.Duration
	}{
		{name: "429 with Retry-After past the deadline", status: http.StatusTooManyRequests, retryAfter: "2",
			timeout: 500 * time.Millisecond, wantStatus: http.StatusTooManyRequests, wantCalls: 1, maxElapsed: 400 * time.Millisecond},
		{name: "503 backoff past the deadline", status: http.StatusServiceUnavailable,
			timeout: 300 * time.Millisecond, wantStatus: http.StatusServiceUnavailable, wantCalls: 1, maxElapsed: 250 * time.Millisecond},
		{name: "second backoff past the deadline", status: http.StatusBadGateway,
			timeout: 1200 * time.Millisecond, wantStatus: http.StatusBadGateway, wantCalls: 2, maxElapsed: 1100 * time.Millisecond},
		{name: "network error backoff past the deadline", status: 0,
			timeout: 300 * time.Millisecond, wantCalls: 1, maxElapsed: 250 * time.Millisecond},
		{name: "cancel during the wait", status: http.StatusBadGateway,
			timeout: time.Minute, cancel: 100 * time.Millisecond, wantErr: context.Canceled, wantCalls: 1, maxElapsed: 400 * time.Millisecond},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()
			url := srv.URL
			if tc.status == 0 {
				url = closedURL
			}
			ctx, cancel := context.WithTimeout(context.Background(), tc.timeout)
			defer cancel()
			if tc.cancel > 0 {
				time.AfterFunc(tc.cancel, cancel)
			}
			build := func() (*http.Request, error) {
				if tc.status == 0 {
					calls.Add(1) // the closed server counts no call
				}
				return http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			}

			start := time.Now()
			resp, err := DoWithRetry(srv.Client(), build, silent)
			elapsed := time.Since(start)
			if resp != nil {
				defer resp.Body.Close()
			}
			switch {
			case tc.wantStatus != 0:
				if err != nil || resp == nil || resp.StatusCode != tc.wantStatus {
					t.Fatalf("resp=%v err=%v, want status %d", resp, err, tc.wantStatus)
				}
			case err == nil:
				t.Fatalf("resp=%v, want an error", resp)
			case tc.wantErr != nil && !errors.Is(err, tc.wantErr):
				t.Fatalf("err=%v, want %v", err, tc.wantErr)
			}
			if got := calls.Load(); got != tc.wantCalls {
				t.Errorf("calls = %d, want %d", got, tc.wantCalls)
			}
			if elapsed > tc.maxElapsed {
				t.Errorf("returned after %s, want at most %s", elapsed, tc.maxElapsed)
			}
		})
	}
}
