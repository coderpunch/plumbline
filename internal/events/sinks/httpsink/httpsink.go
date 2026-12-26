// Package httpsink is the event sink http (Spec 7.9 "HTTP sink"): HTTPS
// POSTs of JSON batches of typed events with an HMAC signature.
package httpsink

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/httpx"
)

// The request headers of Spec 7.9 "HTTP sink".
const (
	HeaderDelivery  = "Plumbline-Delivery"
	HeaderTimestamp = "Plumbline-Timestamp"
	HeaderSignature = "Plumbline-Signature"
)

// Options configure the sink (events.http of Spec 9.2).
type Options struct {
	URL            string        // events.http.url
	Secret         config.Secret // the key of events.http.hmacSecretFile
	BatchMaxEvents int           // events.http.batchMaxEvents; < 1: 100
	Timeout        time.Duration // events.http.timeout, for each attempt; <= 0: 10 s
	// Client is the outbound client of the role with the client HTTPS
	// options of Spec 11.8.3 (system roots, configured CAs, client
	// certificate). The sink uses a copy with its own timeout and without
	// redirects. nil: http.DefaultClient.
	Client  *http.Client
	DevMode bool // PLUMBLINE_DEV_MODE: an http:// URL is accepted (Spec 9.3)
	Log     *slog.Logger
	Now     func() time.Time
	NewID   func() string // the Plumbline-Delivery UUID; nil: uuid.NewString
}

// Sink posts batches of typed events. It takes no raw lines.
type Sink struct {
	o      Options
	client *http.Client
}

var (
	_ events.Sink           = (*Sink)(nil)
	_ events.PublishBounder = (*Sink)(nil)
)

// New checks the options and returns the sink. The URL must be https://
// (http:// only with DevMode, Spec 7.9) and the key must not be empty.
func New(o Options) (*Sink, error) {
	u, err := url.Parse(o.URL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && !(o.DevMode && u.Scheme == "http")) {
		return nil, errors.New("events.http.url: must be an https:// URL (http:// only with PLUMBLINE_DEV_MODE=true)")
	}
	if o.Secret.IsZero() {
		return nil, errors.New("events.http.hmacSecretFile: the sink http needs the key")
	}
	if o.BatchMaxEvents < 1 {
		o.BatchMaxEvents = 100
	}
	if o.Timeout <= 0 {
		o.Timeout = 10 * time.Second
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.NewID == nil {
		o.NewID = uuid.NewString
	}
	base := o.Client
	if base == nil {
		base = http.DefaultClient
	}
	c := *base
	c.Timeout = o.Timeout // Spec 7.9: events.http.timeout applies to each attempt
	// Spec 7.9: the sink follows no redirect; the 3xx answer is returned
	// and becomes the error code 3xx.
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Sink{o: o, client: &c}, nil
}

// Name implements events.Sink.
func (s *Sink) Name() string { return events.SinkHTTP }

// The retry rule of httpx.DoWithRetry (Spec 7.9 "HTTP sink"), for
// PublishBound.
const (
	retryAttempts = 3                // the rule makes 3 attempts
	maxRetryWait  = 60 * time.Second // the longest wait between two attempts: a Retry-After of up to 60 s (the backoff waits of 500 ms and 1 s are shorter)
	boundMargin   = 10 * time.Second // the reads of the answers and the scheduling
)

// PublishBound implements events.PublishBounder: the longest time of one
// POST with its retries, 3 attempts of events.http.timeout and 2 waits of
// up to 60 s, plus a margin of 10 s (Spec 7.9 "Run rules of the publisher",
// Call bound: 3 × events.http.timeout + 2 × 60 s + 10 s). The publisher
// gives each call one POST (it slices the rows by events.http.batchMaxEvents),
// so the 3 attempts of the rule fit in the deadline of the call.
func (s *Sink) PublishBound() time.Duration {
	return retryAttempts*s.o.Timeout + (retryAttempts-1)*maxRetryWait + boundMargin
}

// Sign returns the value of Plumbline-Signature: "sha256=" and the hex of
// HMAC-SHA256(key, timestamp + "." + body) (Spec 7.9 "HTTP sink").
func Sign(key []byte, timestamp string, body []byte) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(timestamp))
	m.Write([]byte("."))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

// PublishTyped posts the events in POSTs of at most BatchMaxEvents events.
// It returns nil after each POST got a 2xx answer. Each POST has one
// Plumbline-Delivery UUID for its retries; each attempt computes the
// timestamp and the signature again (Spec 7.9 "HTTP sink details"). The
// retries are the rule of httpx.DoWithRetry (3 attempts for 429, 500, 502,
// 503, 504 and network errors). A failed POST returns a SinkError with the
// code of Spec 10.4.7; the POSTs before it were accepted.
func (s *Sink) PublishTyped(ctx context.Context, evs []events.TypedEvent) error {
	for start := 0; start < len(evs); start += s.o.BatchMaxEvents {
		end := min(start+s.o.BatchMaxEvents, len(evs))
		if err := s.post(ctx, evs[start:end]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Sink) post(ctx context.Context, evs []events.TypedEvent) error {
	body, err := json.Marshal(struct {
		Events []events.TypedEvent `json:"events"`
	}{evs})
	if err != nil {
		// Only data that is not JSON fails here (event_outbox.data is jsonb).
		// The code is network, the code of each failure that has no code of
		// its own in the set of the http sink: "a batch that the sink cannot
		// encode" (Spec 10.4.7).
		return &events.SinkError{Code: events.CodeNetwork, Err: err}
	}
	delivery := s.o.NewID()
	key := []byte(s.o.Secret.Value())
	resp, err := httpx.DoWithRetry(s.client, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.o.URL, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		ts := strconv.FormatInt(s.o.Now().Unix(), 10)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(HeaderDelivery, delivery)
		req.Header.Set(HeaderTimestamp, ts)
		req.Header.Set(HeaderSignature, Sign(key, ts, body))
		return req, nil
	}, s.o.Log)
	if err != nil {
		code := events.ErrorCode(err)
		if code == events.CodeOther {
			code = events.CodeNetwork
		}
		return &events.SinkError{Code: code, Err: errors.New(redactURL(err))}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
		return nil
	}
	return &events.SinkError{Code: StatusCode(resp.StatusCode), Err: fmt.Errorf("the receiver answered HTTP %d", resp.StatusCode)}
}

// StatusCode maps an HTTP status that is not 2xx to the code label of
// plumbline_events_sink_errors_total (Spec 10.4.7): 429, 500, 502, 503 and
// 504 as they are, else 3xx, 4xx or 5xx. A status outside 200 to 599 (an
// answer of 1xx, or of 600 to 999) is network, as an answer whose status
// the client cannot read: the set of the http sink has no code other
// (Spec 10.4.7: "an answer ... that has a status outside 200 to 599").
func StatusCode(status int) string {
	switch status {
	case 429, 500, 502, 503, 504:
		return strconv.Itoa(status)
	}
	switch {
	case status >= 300 && status < 400:
		return "3xx"
	case status >= 400 && status < 500:
		return "4xx"
	case status >= 500 && status < 600:
		return "5xx"
	}
	return events.CodeNetwork
}

// redactURL gives the error text without the URL, which can hold a user
// and password (the log never shows a secret, Spec 10.6 rule 5).
func redactURL(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Op + " events.http.url: " + ue.Err.Error()
	}
	return err.Error()
}

// PublishRaw implements events.Sink: the http sink takes no raw lines.
func (s *Sink) PublishRaw(context.Context, []events.RawLine) error { return events.ErrStreamOff }

// Close implements events.Sink.
func (s *Sink) Close(context.Context) error {
	s.client.CloseIdleConnections()
	return nil
}
