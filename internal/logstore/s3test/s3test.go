// Package s3test starts a throwaway local S3 store for the tests of the log
// store s3 (IT-17, IT-18): the Apache-2.0 server versitygw, pinned by digest,
// in Docker, with random keys and a new bucket (Spec 13.1.2).
//
// The tests that use it are tests of the level pg (Spec 13.2: IT-17 has
// the Env pg): they run only with the build tag integration (Spec 13.1.5);
// without the tag they skip. Without Docker, local runs skip the test and
// CI runs (CI set) fail, as for the depot-kv tests (internal/depot/kvtest).
// PLUMBLINE_TEST_S3_IMAGE replaces the image (Spec 9.3).
//
// The package does not import internal/logstore, so the tests of that
// package can use it.
package s3test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/coderpunch/plumbline/internal/config"
)

// Image is the pinned versitygw image of the S3 tests (Spec 13.1.2). The
// go job of .github/workflows/ci.yml pulls the same pin
// (TestImageMatchesCI).
const Image = "docker.io/versity/versitygw:v1.11.0@sha256:8319a530d08d537426e2f855bae5280709795dc73a3f0c347973ef915d6343c5"

// EnvImage replaces Image (Spec 9.3, Spec 13.1.2).
const EnvImage = "PLUMBLINE_TEST_S3_IMAGE"

// Region is the region of the server (the versitygw default).
const Region = "us-east-1"

// Server is one throwaway S3 store.
type Server struct {
	// Endpoint is http://127.0.0.1:<port> (plain HTTP: the store needs the
	// development mode for it, Spec 9.3).
	Endpoint string
	// Bucket is the bucket that Start creates.
	Bucket string
	// AccessKeyID and SecretAccessKey are the random keys of the server.
	AccessKeyID, SecretAccessKey config.Secret

	client    *minio.Core
	container string
}

// level is the decision of Start: skip or fail without the tag or Docker.
func level(getenv func(string) string, docker func() error) (skip, fail string) {
	if !integration {
		return "S3 test of the level pg; run it with go test -tags integration (Spec 13.1.5)", ""
	}
	if err := docker(); err != nil {
		if getenv("CI") != "" {
			return "", "Docker is not available; the S3 tests must run in CI: " + err.Error()
		}
		return "Docker is not available; skipping the S3 integration test", ""
	}
	return "", ""
}

func dockerInfo() error {
	out, err := exec.Command("docker", "info", "--format", "{{.ServerVersion}}").CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker info: %v: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

func randomHex(t testing.TB, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// Start starts an S3 store with random keys and a new bucket, and stops it
// when the test ends.
func Start(t testing.TB) *Server {
	t.Helper()
	skip, fail := level(os.Getenv, dockerInfo)
	if fail != "" {
		t.Fatal(fail)
	}
	if skip != "" {
		t.Skip(skip)
	}
	image := os.Getenv(EnvImage)
	if image == "" {
		image = Image
	}
	id, secret := "PLB"+strings.ToUpper(randomHex(t, 8)), randomHex(t, 20)
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	s := &Server{
		Endpoint:        "http://" + addr,
		Bucket:          "plumbline-logs-" + randomHex(t, 4),
		AccessKeyID:     config.NewSecret(id),
		SecretAccessKey: config.NewSecret(secret),
		container:       fmt.Sprintf("plumbline-s3test-%d-%s", os.Getpid(), randomHex(t, 4)),
	}
	// The keys go through the environment of the docker command (-e NAME
	// without a value), not through its arguments.
	cmd := exec.Command("docker", "run", "-d", "--name", s.container, "-p", addr+":7070",
		"-e", "ROOT_ACCESS_KEY_ID", "-e", "ROOT_SECRET_ACCESS_KEY", "--entrypoint", "sh", image,
		"-c", "mkdir -p /tmp/vgw && exec /usr/local/bin/versitygw posix /tmp/vgw")
	cmd.Env = append(os.Environ(), "ROOT_ACCESS_KEY_ID="+id, "ROOT_SECRET_ACCESS_KEY="+secret)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("starting %s: %v: %s", image, err, bytes.TrimSpace(out))
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", s.container).Run() })
	s.client, err = minio.NewCore(addr, &minio.Options{
		Creds: credentials.NewStaticV4(id, secret, ""), Region: Region, BucketLookup: minio.BucketLookupPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	s.waitReady(t)
	s.MakeBucket(t, s.Bucket)
	return s
}

func (s *Server) waitReady(t testing.TB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	for {
		_, err := s.client.ListBuckets(ctx)
		if err == nil {
			return
		}
		select {
		case <-ctx.Done():
			out, _ := exec.Command("docker", "logs", s.container).CombinedOutput()
			t.Fatalf("the S3 store did not start: %v\n%s", err, out)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// MakeBucket creates one more bucket.
func (s *Server) MakeBucket(t testing.TB, name string) {
	t.Helper()
	if err := s.client.MakeBucket(context.Background(), name, minio.MakeBucketOptions{Region: Region}); err != nil {
		t.Fatalf("make bucket %s: %v", name, err)
	}
}

// Config returns the section logStore.s3 for prefix ("" for none) in the
// bucket of Start: the endpoint of the server and the path style (the
// server has no virtual host names).
func (s *Server) Config(prefix string) config.LogStoreS3 {
	return s.ConfigOf(s.Bucket, prefix)
}

// ConfigOf returns the section logStore.s3 for another bucket.
func (s *Server) ConfigOf(bucket, prefix string) config.LogStoreS3 {
	u := "s3://" + bucket
	if prefix != "" {
		u += "/" + prefix
	}
	return config.LogStoreS3{URL: u, Endpoint: config.URL(s.Endpoint), ForcePathStyle: true}
}

// Object is one object of a listing.
type Object struct {
	Key         string
	Size        int64
	ContentType string
}

// Objects lists the objects of bucket below prefix, sorted by key, with
// their Content-Type.
func (s *Server) Objects(t testing.TB, bucket, prefix string) []Object {
	t.Helper()
	ctx := context.Background()
	var out []Object
	marker := ""
	for {
		res, err := s.client.ListObjects(bucket, prefix, marker, "", 1000)
		if err != nil {
			t.Fatalf("list %s/%s: %v", bucket, prefix, err)
		}
		for _, o := range res.Contents {
			info, err := s.client.StatObject(ctx, bucket, o.Key, minio.StatObjectOptions{})
			if err != nil {
				t.Fatalf("stat %s/%s: %v", bucket, o.Key, err)
			}
			out = append(out, Object{Key: o.Key, Size: o.Size, ContentType: info.ContentType})
		}
		if !res.IsTruncated {
			break
		}
		marker = res.NextMarker
		if marker == "" && len(res.Contents) > 0 {
			marker = res.Contents[len(res.Contents)-1].Key
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// Get returns the data of an object.
func (s *Server) Get(t testing.TB, bucket, key string) []byte {
	t.Helper()
	rc, _, _, err := s.client.GetObject(context.Background(), bucket, key, minio.GetObjectOptions{})
	if err != nil {
		t.Fatalf("get %s/%s: %v", bucket, key, err)
	}
	defer func() { _ = rc.Close() }()
	var b bytes.Buffer
	if _, err := b.ReadFrom(rc); err != nil {
		t.Fatalf("get %s/%s: %v", bucket, key, err)
	}
	return b.Bytes()
}

// Put writes an object, for orphans and old rows of the tests.
func (s *Server) Put(t testing.TB, bucket, key string, data []byte) {
	t.Helper()
	if _, err := s.client.PutObject(context.Background(), bucket, key, bytes.NewReader(data), int64(len(data)), "", "",
		minio.PutObjectOptions{DisableMultipart: true}); err != nil {
		t.Fatalf("put %s/%s: %v", bucket, key, err)
	}
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port, nil
}
