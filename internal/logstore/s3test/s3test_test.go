package s3test

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// Spec 13.1.2: a Go test keeps the pin of .github/workflows/ci.yml equal to
// the pin of the test helper, and the pin is a digest.
func TestImageMatchesCI(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^  PLUMBLINE_TEST_S3_IMAGE: (\S+)$`).FindSubmatch(raw)
	if m == nil {
		t.Fatal("ci.yml has no PLUMBLINE_TEST_S3_IMAGE line")
	}
	if string(m[1]) != Image {
		t.Errorf("ci.yml pins %s, s3test pins %s", m[1], Image)
	}
	if !regexp.MustCompile(`^docker\.io/versity/versitygw:v[0-9.]+@sha256:[0-9a-f]{64}$`).MatchString(Image) {
		t.Errorf("Image %s is not a digest pin of versitygw", Image)
	}
	if !regexp.MustCompile(`(?m)^ +run: docker pull -q "\$PLUMBLINE_TEST_S3_IMAGE"$`).Match(raw) {
		t.Error("the go job of ci.yml does not pull the S3 test image")
	}
}

// Spec 13.1.2 and Spec 13.1.5 (the Docker rule of the Valkey tests):
// without the tag the test skips; with the tag and without Docker a local
// run skips and a CI run fails.
func TestLevel(t *testing.T) {
	noDocker := func() error { return errors.New("no daemon") }
	okDocker := func() error { return nil }
	env := func(ci string) func(string) string {
		return func(k string) string {
			if k == "CI" {
				return ci
			}
			return ""
		}
	}
	skip, fail := level(env("1"), noDocker)
	if !integration {
		if skip == "" || fail != "" {
			t.Errorf("without the tag: skip %q, fail %q", skip, fail)
		}
		return
	}
	if fail == "" {
		t.Error("CI without Docker does not fail")
	}
	if skip, fail = level(env(""), noDocker); skip == "" || fail != "" {
		t.Errorf("local run without Docker: skip %q, fail %q", skip, fail)
	}
	if skip, fail = level(env("1"), okDocker); skip != "" || fail != "" {
		t.Errorf("with Docker: skip %q, fail %q", skip, fail)
	}
}

// Start gives a server with random keys and a new, empty bucket (Spec
// 13.1.2); an object round trip works with the keys.
func TestStart(t *testing.T) {
	s := Start(t)
	if s.AccessKeyID.IsZero() || s.SecretAccessKey.IsZero() || s.Bucket == "" {
		t.Fatalf("server %+v", s.Endpoint)
	}
	if objs := s.Objects(t, s.Bucket, ""); len(objs) != 0 {
		t.Errorf("new bucket has %d objects", len(objs))
	}
	s.Put(t, s.Bucket, "a/b", []byte("x"))
	if got := s.Get(t, s.Bucket, "a/b"); string(got) != "x" {
		t.Errorf("get %q", got)
	}
	other := Start(t)
	if other.AccessKeyID.Value() == s.AccessKeyID.Value() || other.Bucket == s.Bucket {
		t.Error("two servers share keys or a bucket name")
	}
}
