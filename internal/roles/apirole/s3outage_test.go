package apirole

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/logstore"
)

// TestCheckS3OutageWarns: Spec 3.5.2 (Design choice M3 Q-77): "an S3
// outage must not stop the EE API". An answer of 500 or more (503 SlowDown
// with an S3 body, a 502 of a load balancer without one) is an outage, not
// a refused right or a missing bucket: the start check tries it 3 times,
// logs a warning that names no key, and the role starts. A 403 refusal
// still stops the start.
func TestCheckS3OutageWarns(t *testing.T) {
	id, secret := config.NewSecret("AKIAEXAMPLEPROBE0002"), config.NewSecret("probe-secret-9876543210abcdefghijklmnopqrs")
	for _, c := range []struct {
		name, body string
		status     int
		starts     bool
	}{
		{"503 SlowDown", `<?xml version="1.0" encoding="UTF-8"?><Error><Code>SlowDown</Code><Message>m</Message></Error>`, http.StatusServiceUnavailable, true},
		{"502 without an S3 body", "<html>bad gateway</html>", http.StatusBadGateway, true},
		{"403 AccessDenied", `<?xml version="1.0" encoding="UTF-8"?><Error><Code>AccessDenied</Code><Message>m</Message></Error>`, http.StatusForbidden, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var tries atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				tries.Add(1)
				if strings.HasPrefix(c.body, "<?xml") {
					w.Header().Set("Content-Type", "application/xml")
				}
				w.WriteHeader(c.status)
				_, _ = io.WriteString(w, c.body)
			}))
			defer srv.Close()
			ls := config.LogStoreS3{URL: "s3://plumbline-logs/debug", Endpoint: config.URL(srv.URL), ForcePathStyle: true}
			var buf bytes.Buffer
			log := slog.New(slog.NewTextHandler(&buf, nil))
			err := CheckS3(context.Background(), config.LogStore{Type: logstore.TypeS3, S3: ls}, s3Stores(t, ls, id, secret), log)
			if (err == nil) != c.starts {
				t.Fatalf("start check: %v, want the start to go on: %v", err, c.starts)
			}
			out := buf.String()
			if strings.Contains(out, id.Value()) || strings.Contains(out, secret.Value()) {
				t.Fatalf("log %q holds a key", out)
			}
			if c.starts && (!strings.Contains(out, "level=WARN") || tries.Load() != 3) {
				t.Errorf("log %q after %d tries, want a warning after 3", out, tries.Load())
			}
		})
	}
}
