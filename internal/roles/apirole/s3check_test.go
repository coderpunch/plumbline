package apirole

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/logstore"
)

// s3Stores builds the stores of the type s3 for ls with the keys.
func s3Stores(t *testing.T, ls config.LogStoreS3, id, secret config.Secret) *logstore.Stores {
	t.Helper()
	s, err := logstore.NewStores(config.LogStore{Type: logstore.TypeS3, S3: ls}, nil, logstore.StoresOptions{
		S3AccessKeyID: id, S3SecretAccessKey: secret, Transport: http.DefaultTransport, DevMode: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestCheckS3NetworkWarns: Spec 3.5.2 and Design choice M3 Q-77: an s3
// store that does not answer the start check (here a closed port) logs a
// warning, and the role starts. The warning names no key. The types
// postgres and filesystem have no check.
func TestCheckS3NetworkWarns(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	id, secret := config.NewSecret("AKIAEXAMPLEPROBE0001"), config.NewSecret("probe-secret-0123456789abcdefghijklmnopqrs")
	ls := config.LogStoreS3{URL: "s3://plumbline-logs/debug", Endpoint: config.URL("http://" + addr), ForcePathStyle: true}
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	if err := CheckS3(context.Background(), config.LogStore{Type: logstore.TypeS3, S3: ls}, s3Stores(t, ls, id, secret), log); err != nil {
		t.Fatalf("a store without an answer stops the start: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "level=WARN") || strings.Contains(out, id.Value()) || strings.Contains(out, secret.Value()) {
		t.Fatalf("log %q", out)
	}
	pg, err := logstore.NewStores(config.LogStore{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckS3(context.Background(), config.LogStore{}, pg, log); err != nil {
		t.Fatal(err)
	}
}
