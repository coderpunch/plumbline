package logstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/coderpunch/plumbline/internal/config"
)

// S3ContentType is the Content-Type of each log object (Spec 3.5.4).
const S3ContentType = "text/plain; charset=utf-8"

// S3ProbeObject is the name below the prefix of the object of the start
// check of plumbline-api (Spec 3.5.2).
const S3ProbeObject = ".plumbline-probe"

// s3DefaultRegion is the signing region with an endpoint and without
// logStore.s3.region (Spec 3.5.2).
const s3DefaultRegion = "us-east-1"

// S3 is the store s3 of Spec 3.5.2 (EE-099): a plain text object at
// <prefix>/<key> in the bucket of logStore.s3.url, written with one
// PutObject (Spec 3.5.4). Only plumbline-api holds it and the keys.
type S3 struct {
	core          *minio.Core
	bucket        string
	prefix        string // without a final /; "" for none
	probeSchedule probeSchedule
}

var _ Store = (*S3)(nil)

// S3Error is the error of an S3 request. It holds only the S3 error code
// and the HTTP status, never the message, the body or the keys of the
// request (Spec 3.5.2). Network is true for an error without an S3 answer
// (connection, TLS, time-out); Err then holds the transport error without
// the request URL.
type S3Error struct {
	Op      string // put, get, delete
	Code    string // the S3 error code, for example AccessDenied; "" without an answer
	Status  int    // the HTTP status; 0 without an answer
	Network bool
	Err     error
}

func (e *S3Error) Error() string {
	if e.Network {
		return fmt.Sprintf("logstore: s3 %s: no answer: %v", e.Op, e.Err)
	}
	if e.Status == 0 {
		return fmt.Sprintf("logstore: s3 %s: %s", e.Op, e.Code)
	}
	return fmt.Sprintf("logstore: s3 %s: %s (HTTP %d)", e.Op, e.Code, e.Status)
}

func (e *S3Error) Unwrap() error { return e.Err }

// Transient reports whether the error is an S3 outage and not a refusal:
// no answer, or an answer with a status of 500 or more (for example 503
// SlowDown, 500 InternalError, or a 502 of a load balancer without an S3
// body). The start check tries it again and then only warns (Spec 3.5.2:
// an S3 outage must not stop the EE API). A 4xx answer (a refused right, a
// missing bucket, a wrong setting) is final.
func (e *S3Error) Transient() bool { return e.Network || e.Status >= 500 }

// NewS3 builds the s3 store of the section logStore.s3 (Spec 3.5.2, Spec
// 9.2) with the keys of the two key files. It makes no request.
//
//   - The credentials are only the two static keys; the AWS environment
//     chain and the instance metadata service are never read.
//   - The region is logStore.s3.region, else us-east-1 with an endpoint;
//     the store never asks S3 for the location of the bucket.
//   - Without an endpoint the address is s3.<region>.amazonaws.com.
//   - The path style applies with forcePathStyle or a dotted bucket name.
//   - An http:// endpoint needs devMode (Spec 9.3), as the config check.
//
// Design choice: the client makes one try for each request (MaxRetries 1):
// the wrapper retries a failed upload (Spec 5.11), and Probe has its own
// tries (Spec 3.5.2).
func NewS3(cfg config.LogStoreS3, accessKeyID, secretAccessKey config.Secret, transport http.RoundTripper, devMode bool) (*S3, error) {
	bucket, prefix, err := parseS3URL(cfg.URL)
	if err != nil {
		return nil, err
	}
	if accessKeyID.IsZero() || secretAccessKey.IsZero() {
		return nil, errors.New("logstore: the s3 store needs both key files of logStore.s3")
	}
	region := cfg.Region
	host, secure := "", true
	if cfg.Endpoint == "" {
		if region == "" {
			return nil, errors.New("logStore.s3.region is required when logStore.s3.endpoint is empty")
		}
		host = "s3." + region + ".amazonaws.com"
	} else {
		u, err := url.Parse(string(cfg.Endpoint))
		if err != nil || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil {
			return nil, errors.New("logStore.s3.endpoint must be https://host[:port] without a path")
		}
		switch u.Scheme {
		case "https":
		case "http":
			if !devMode {
				return nil, errors.New("logStore.s3.endpoint http:// needs PLUMBLINE_DEV_MODE (Spec 9.3)")
			}
			secure = false
		default:
			return nil, errors.New("logStore.s3.endpoint must be an https:// URL")
		}
		host = u.Host
		if region == "" {
			region = s3DefaultRegion
		}
	}
	forcePath := cfg.ForcePathStyle
	core, err := minio.NewCore(host, &minio.Options{
		Creds:      credentials.NewStaticV4(accessKeyID.Value(), secretAccessKey.Value(), ""),
		Secure:     secure,
		Transport:  transport,
		Region:     region,
		MaxRetries: 1,
		BucketLookupViaURL: func(_ url.URL, bucket string) minio.BucketLookupType {
			if forcePath || strings.Contains(bucket, ".") {
				return minio.BucketLookupPath
			}
			return minio.BucketLookupDNS
		},
	})
	if err != nil {
		return nil, fmt.Errorf("logstore: s3 client: %w", err)
	}
	// The address is s3.<region>.amazonaws.com, the host of the egress rule
	// of the chart (api.egressHosts, Spec 10.9.4), not the dual-stack host.
	core.SetS3EnableDualstack(false)
	if err := checkS3Host(core, bucket, host, cfg.Endpoint == ""); err != nil {
		return nil, err
	}
	return &S3{core: core, bucket: bucket, prefix: prefix, probeSchedule: defaultProbeSchedule}, nil
}

// checkS3Host checks that the client sends its requests to host (or to
// <bucket>.host in the virtual host style): s3.<region>.amazonaws.com
// without an endpoint (Spec 3.5.2), else the host of the endpoint; the
// egress rule of the chart allows only that host (Spec 10.9.4). The client
// replaces the host of an Amazon endpoint with its own table entry of the
// region: amazonaws.com.cn for a China region, us-east-1 for a region that
// the table does not list. The check reads the host of a presigned URL,
// which the client builds as the URL of a request, without a request (the
// region is always set, so the client never asks S3 for it).
//
// Design choice: such a configuration stops the start with an error that
// names logStore.s3.endpoint, the setting that gives the host.
func checkS3Host(core *minio.Core, bucket, host string, noEndpoint bool) error {
	u, err := core.Client.PresignedGetObject(context.Background(), bucket, S3ProbeObject, time.Minute, nil)
	if err != nil {
		return fmt.Errorf("logstore: s3 client: %w", err)
	}
	want := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		want = h
	}
	if got := u.Hostname(); got == want || got == bucket+"."+want {
		return nil
	}
	if noEndpoint {
		return fmt.Errorf("logStore.s3.region %q: the S3 client does not send its requests to %s (Spec 3.5.2); set logStore.s3.endpoint",
			strings.TrimSuffix(strings.TrimPrefix(want, "s3."), ".amazonaws.com"), want)
	}
	return fmt.Errorf("logStore.s3.endpoint: the S3 client sends its requests to %s, not to the host of the endpoint %s (Spec 3.5.2); set an endpoint of the region", u.Hostname(), want)
}

// parseS3URL splits s3://<bucket>/<prefix> (Spec 3.5.2). A final / of the
// prefix is removed.
func parseS3URL(u string) (bucket, prefix string, err error) {
	rest, ok := strings.CutPrefix(u, "s3://")
	if !ok {
		return "", "", fmt.Errorf("logStore.s3.url %q is not s3://<bucket>/<prefix>", u)
	}
	bucket, _, _ = strings.Cut(rest, "/")
	prefix, _ = config.S3URLPrefix(u)
	if bucket == "" {
		return "", "", fmt.Errorf("logStore.s3.url %q has no bucket", u)
	}
	return bucket, prefix, nil
}

// Type implements Store.
func (s *S3) Type() string { return TypeS3 }

// Bucket is the bucket of logStore.s3.url.
func (s *S3) Bucket() string { return s.bucket }

// object is the object name of a key: <prefix>/<key>.
func (s *S3) object(key string) string {
	if s.prefix == "" {
		return key
	}
	return s.prefix + "/" + key
}

// Location implements Store: s3://<bucket>/<prefix>/<key> (Spec 3.5.3).
func (s *S3) Location(key string) string {
	return "s3://" + s.bucket + "/" + s.object(key)
}

// address returns the bucket and the object of a key of Open and Delete:
// a key of Spec 3.5.3 is below the bucket and the prefix of the
// configuration; a full address s3://<bucket>/<object> (job_artifact.location)
// names its own bucket and prefix, so the logs of an earlier bucket stay
// readable and deletable with the same keys (Spec 3.5.2). The object of a
// full address must have the layout of Spec 3.5.3 after any prefix: each
// prefix segment has the rule of the <org>/<repo> segments (CHK-26).
func (s *S3) address(key string) (bucket, object string, err error) {
	rest, ok := strings.CutPrefix(key, "s3://")
	if !ok {
		if err := CheckKey(key); err != nil {
			return "", "", err
		}
		return s.bucket, s.object(key), nil
	}
	bucket, object, _ = strings.Cut(rest, "/")
	if bucket == "" {
		return "", "", fmt.Errorf("%w: %q", ErrInvalidKey, key)
	}
	if err := CheckKey(object); err != nil {
		return "", "", err
	}
	return bucket, object, nil
}

// Put implements Store with the rules of Spec 3.5.4 for s3: pass 1 reads
// the body and computes the length, the cut at max and the SHA-256; pass 2
// sends exactly these bytes in one PutObject with Content-Length and
// Content-Type text/plain; charset=utf-8, without a multipart upload. The
// request signs the SHA-256 of pass 1, so S3 refuses a second pass that
// differs. The second pass comes from Rewind when r is a Rewinder (the
// spool of the job API).
//
// Design choice: a reader without Rewind (tests, Spec 3.5.4 names only the
// spool) is kept in memory, at most max bytes.
func (s *S3) Put(ctx context.Context, _ int64, key string, r io.Reader, max int64) (PutResult, error) {
	if err := CheckKey(key); err != nil {
		return PutResult{}, err
	}
	var (
		n         int64
		truncated bool
		sum       [32]byte
		body      io.Reader
		err       error
	)
	if rw, ok := r.(Rewinder); ok {
		if n, truncated, sum, err = copyLimited(io.Discard, r, max); err != nil {
			return PutResult{}, err
		}
		second, err := rw.Rewind()
		if err != nil {
			return PutResult{}, err
		}
		body = io.LimitReader(second, n)
	} else {
		var buf bytes.Buffer
		if n, truncated, sum, err = copyLimited(&buf, r, max); err != nil {
			return PutResult{}, err
		}
		body = &buf
	}
	if _, err := s.core.PutObject(ctx, s.bucket, s.object(key), body, n, "", hex.EncodeToString(sum[:]),
		minio.PutObjectOptions{ContentType: S3ContentType, DisableMultipart: true, DisableContentSha256: true}); err != nil {
		return PutResult{}, s3Err("put", err)
	}
	return PutResult{RawBytes: n, StoredBytes: n, SHA256: sum, Truncated: truncated}, nil
}

// Open implements Store. NoSuchKey gives ErrNotFound; NoSuchBucket also
// does, as in Delete: no bucket means no object (Spec 3.5.6), for example
// the full address of an earlier bucket that the operator deleted (Spec
// 3.5.2). A 403 stays an error: it cannot be told apart from a refused
// right.
func (s *S3) Open(ctx context.Context, _ int64, key string) (io.ReadCloser, error) {
	bucket, object, err := s.address(key)
	if err != nil {
		return nil, err
	}
	rc, _, _, err := s.core.GetObject(ctx, bucket, object, minio.GetObjectOptions{})
	if err != nil {
		switch minio.ToErrorResponse(err).Code {
		case minio.NoSuchKey, minio.NoSuchBucket:
			return nil, ErrNotFound
		}
		return nil, s3Err("get", err)
	}
	return rc, nil
}

// Delete implements Store. A missing object is not an error; a missing
// bucket also means a missing object.
func (s *S3) Delete(ctx context.Context, _ int64, key string) error {
	bucket, object, err := s.address(key)
	if err != nil {
		return err
	}
	if err := s.core.RemoveObject(ctx, bucket, object, minio.RemoveObjectOptions{}); err != nil {
		switch minio.ToErrorResponse(err).Code {
		case minio.NoSuchKey, minio.NoSuchBucket:
			return nil
		}
		return s3Err("delete", err)
	}
	return nil
}

// probeSchedule is the try plan of Probe: tries, the time limit of one try
// and the pause between two tries.
type probeSchedule struct {
	tries   int
	timeout time.Duration
	pause   time.Duration
}

// defaultProbeSchedule: 3 tries in 30 s (Spec 3.5.2).
var defaultProbeSchedule = probeSchedule{tries: 3, timeout: 8 * time.Second, pause: 3 * time.Second}

// Probe is the start check of plumbline-api (Spec 3.5.2): it puts and
// deletes <prefix>/.plumbline-probe, so it tests the rights that the store
// uses. The error names the bucket and the S3 code, never the keys.
// A network error or an answer of 500 or more is tried 3 times in 30 s;
// the error that stays then has an *S3Error whose Transient is true: the
// caller logs a warning and starts. Any other error (a refused right, a
// missing bucket) must stop the start.
func (s *S3) Probe(ctx context.Context) error {
	object := s.object(S3ProbeObject)
	var last error
	for i := range s.probeSchedule.tries {
		if i > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(s.probeSchedule.pause):
			}
		}
		last = s.probeOnce(ctx, object)
		var se *S3Error
		if last == nil || !errors.As(last, &se) || !se.Transient() {
			break
		}
	}
	if last != nil {
		return fmt.Errorf("logstore: s3 start check of bucket %q: %w", s.bucket, last)
	}
	return nil
}

func (s *S3) probeOnce(ctx context.Context, object string) error {
	ctx, cancel := context.WithTimeout(ctx, s.probeSchedule.timeout)
	defer cancel()
	body := []byte("plumbline\n")
	sum := sha256Hex(body)
	if _, err := s.core.PutObject(ctx, s.bucket, object, bytes.NewReader(body), int64(len(body)), "", sum,
		minio.PutObjectOptions{ContentType: S3ContentType, DisableMultipart: true, DisableContentSha256: true}); err != nil {
		return s3Err("put", err)
	}
	if err := s.core.RemoveObject(ctx, s.bucket, object, minio.RemoveObjectOptions{}); err != nil {
		return s3Err("delete", err)
	}
	return nil
}

// sha256Hex is the hex SHA-256 of b.
func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// s3Err maps an error of the client to an *S3Error with the S3 code only.
func s3Err(op string, err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	resp := minio.ToErrorResponse(err)
	if resp.Code != "" {
		return &S3Error{Op: op, Code: resp.Code, Status: resp.StatusCode}
	}
	// No S3 answer: keep the transport error without the request URL.
	var ue *url.Error
	if errors.As(err, &ue) {
		return &S3Error{Op: op, Network: true, Err: ue.Err}
	}
	if resp.StatusCode != 0 {
		return &S3Error{Op: op, Code: http.StatusText(resp.StatusCode), Status: resp.StatusCode}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &S3Error{Op: op, Network: true, Err: context.DeadlineExceeded}
	}
	return &S3Error{Op: op, Network: true, Err: errors.New("request failed")}
}
