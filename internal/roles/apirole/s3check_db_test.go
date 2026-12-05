//go:build integration

package apirole

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/logstore/s3test"
)

// TestCheckS3Server: Spec 3.5.2 and Design choice M3 Q-77 against a real S3
// server (s3test): the start check passes and leaves no probe object; a
// missing bucket and a wrong key stop the start with an error that names
// the bucket and never a key.
func TestCheckS3Server(t *testing.T) {
	srv := s3test.Start(t)
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	check := func(ls config.LogStoreS3, id, secret config.Secret) error {
		return CheckS3(context.Background(), config.LogStore{Type: logstore.TypeS3, S3: ls}, s3Stores(t, ls, id, secret), log)
	}
	if err := check(srv.Config("debug"), srv.AccessKeyID, srv.SecretAccessKey); err != nil {
		t.Fatalf("the check of a usable bucket failed: %v", err)
	}
	if objs := srv.Objects(t, srv.Bucket, ""); len(objs) != 0 {
		t.Fatalf("the probe left objects: %+v", objs)
	}
	for name, tc := range map[string]struct {
		ls         config.LogStoreS3
		id, secret config.Secret
		bucket     string
	}{
		"missing bucket": {srv.ConfigOf("plumbline-missing-bucket", "debug"), srv.AccessKeyID, srv.SecretAccessKey, "plumbline-missing-bucket"},
		"wrong key":      {srv.Config("debug"), srv.AccessKeyID, config.NewSecret("wrong-secret-0123456789abcdefghijklmnop"), srv.Bucket},
	} {
		err := check(tc.ls, tc.id, tc.secret)
		if err == nil {
			t.Fatalf("%s: the start goes on", name)
		}
		msg := err.Error() + buf.String()
		if !strings.Contains(err.Error(), tc.bucket) || strings.Contains(msg, tc.id.Value()) || strings.Contains(msg, tc.secret.Value()) {
			t.Fatalf("%s: error %q", name, err)
		}
	}
}
