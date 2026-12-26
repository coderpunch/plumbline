package logstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

// The test keys. They are fake values, and the tests check that no error
// text holds them.
const (
	testS3KeyID  = "AKIAPLUMBLINETEST01"
	testS3Secret = "c2VjcmV0LXZhbHVlLW9mLXRoZS10ZXN0LWtleQ"
)

// fakeS3 is an S3 server for the unit tests of the s3 store: path or
// virtual-host addressing, objects in memory, the XML errors of S3. It
// checks the signed payload hash of each PUT.
type fakeS3 struct {
	mu      sync.Mutex
	objects map[string][]byte // "<bucket>/<object>"
	reqs    []fakeS3Req
	// fail answers each request with this S3 error code (and status);
	// failStatus without failCode answers with an HTML body and no S3 error
	// (a load balancer in front of the S3 service).
	failCode   string
	failStatus int
	// deleteCode answers each DELETE with this error code (status 404).
	deleteCode string
	// lost ends the connection of each GET after one half of the length that
	// its header names.
	lost bool
}

type fakeS3Req struct {
	Method, Host, Bucket, Object, Query string
	Header                              http.Header
	ContentLength                       int64
	TransferEncoding                    []string
	Body                                []byte
}

func newFakeS3() *fakeS3 { return &fakeS3{objects: map[string][]byte{}} }

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	bucket, object := "", strings.TrimPrefix(r.URL.Path, "/")
	host, _, _ := strings.Cut(r.Host, ":")
	switch b, aws, _ := strings.Cut(host, ".s3."); {
	case strings.HasSuffix(host, ".s3.test"):
		bucket = strings.TrimSuffix(host, ".s3.test") // virtual host style
	case aws != "" && b != "" && strings.HasSuffix(aws, ".amazonaws.com"):
		bucket = b // virtual host style of AWS
	default:
		bucket, object, _ = strings.Cut(object, "/")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, fakeS3Req{Method: r.Method, Host: r.Host, Bucket: bucket, Object: object, Query: r.URL.RawQuery,
		Header: r.Header.Clone(), ContentLength: r.ContentLength, TransferEncoding: r.TransferEncoding, Body: body})
	if f.failCode != "" {
		writeS3Error(w, f.failStatus, f.failCode, object)
		return
	}
	if f.failStatus != 0 {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(f.failStatus)
		_, _ = io.WriteString(w, "<html><body>gateway detail "+testS3Secret+"</body></html>")
		return
	}
	k := bucket + "/" + object
	switch r.Method {
	case http.MethodPut:
		sum := sha256.Sum256(body)
		if r.Header.Get("X-Amz-Content-Sha256") != hex.EncodeToString(sum[:]) {
			writeS3Error(w, http.StatusBadRequest, "XAmzContentSHA256Mismatch", object)
			return
		}
		f.objects[k] = body
		w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:16])+`"`)
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		b, ok := f.objects[k]
		if !ok {
			writeS3Error(w, http.StatusNotFound, "NoSuchKey", object)
			return
		}
		sum := sha256.Sum256(b)
		w.Header().Set("Content-Type", S3ContentType)
		w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:16])+`"`)
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		if f.lost {
			w.Header().Set("Content-Length", strconv.Itoa(2*len(b)))
		}
		_, _ = w.Write(b)
	case http.MethodDelete:
		if f.deleteCode != "" {
			writeS3Error(w, http.StatusNotFound, f.deleteCode, object)
			return
		}
		delete(f.objects, k)
		w.WriteHeader(http.StatusNoContent)
	default:
		writeS3Error(w, http.StatusMethodNotAllowed, "MethodNotAllowed", object)
	}
}

// writeS3Error writes an S3 error whose message holds a text that must not
// reach an error of the store (Spec 3.5.2).
func writeS3Error(w http.ResponseWriter, status int, code, key string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>server detail text %s</Message><Key>%s</Key><RequestId>1</RequestId></Error>`,
		code, testS3Secret, key)
}

func (f *fakeS3) requests() []fakeS3Req {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeS3Req(nil), f.reqs...)
}

func (f *fakeS3) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = nil
}

// newTestS3 starts a fake server and builds a store with an http endpoint
// in the development mode.
func newTestS3(t *testing.T, cfg config.LogStoreS3) (*S3, *fakeS3) {
	t.Helper()
	fake := newFakeS3()
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	cfg.Endpoint = config.URL(srv.URL)
	if cfg.URL == "" {
		cfg.URL = "s3://plumbline-logs/history/"
	}
	st, err := NewS3(cfg, config.NewSecret(testS3KeyID), config.NewSecret(testS3Secret), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	st.probeSchedule = probeSchedule{tries: 3, timeout: 2 * time.Second, pause: time.Millisecond}
	return st, fake
}

// rewindBody is a Rewinder like the spool of the job API.
type rewindBody struct {
	io.Reader
	data    []byte
	rewinds int
}

func (r *rewindBody) Rewind() (io.Reader, error) {
	r.rewinds++
	return bytes.NewReader(r.data), nil
}

// TestS3PutRequestShape checks the s3 write rule of Spec 3.5.4: one
// PutObject for each log, with Content-Length and Content-Type
// text/plain; charset=utf-8, without a multipart upload; the body is read
// two times through the Rewinder; the cut at the cap and the SHA-256 are
// those of the kept bytes; the object is <prefix>/<key> (Spec 3.5.3). The
// request is signed with SigV4 and the two static keys only (Spec 3.5.2).
func TestS3PutRequestShape(t *testing.T) {
	st, fake := newTestS3(t, config.LogStoreS3{ForcePathStyle: true})
	key := Key("coderpunch/h3xinfra", time.Date(2026, 11, 28, 10, 30, 0, 0, time.UTC), testJobID)
	body := []byte(strings.Repeat(`{"level":20,"msg":"x"}`+"\n", 100))
	cases := []struct {
		name      string
		rewind    bool
		max       int64
		keep      []byte
		truncated bool
	}{
		{"rewinder", true, 1 << 20, body, false},
		{"rewinder cut at the cap", true, 50, body[:50], true},
		{"plain reader", false, 1 << 20, body, false},
		{"plain reader cut at the cap", false, 10, body[:10], true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake.reset()
			var r io.Reader = bytes.NewReader(body)
			rb := &rewindBody{Reader: bytes.NewReader(body), data: body}
			if c.rewind {
				r = rb
			}
			res, err := st.Put(context.Background(), 1, key, r, c.max)
			if err != nil {
				t.Fatal(err)
			}
			if res.RawBytes != int64(len(c.keep)) || res.StoredBytes != res.RawBytes || res.Truncated != c.truncated ||
				res.SHA256 != sha256.Sum256(c.keep) {
				t.Errorf("result %+v", res)
			}
			if c.rewind && rb.rewinds != 1 {
				t.Errorf("Rewind called %d times, want 1", rb.rewinds)
			}
			reqs := fake.requests()
			if len(reqs) != 1 {
				t.Fatalf("%d requests, want one PutObject: %+v", len(reqs), reqs)
			}
			q := reqs[0]
			if q.Method != http.MethodPut || q.Bucket != "plumbline-logs" || q.Object != "history/"+key || q.Query != "" {
				t.Errorf("request %s %s/%s?%s", q.Method, q.Bucket, q.Object, q.Query)
			}
			if q.ContentLength != int64(len(c.keep)) || len(q.TransferEncoding) != 0 || q.Header.Get("Content-Encoding") != "" {
				t.Errorf("Content-Length %d, Transfer-Encoding %v, Content-Encoding %q", q.ContentLength, q.TransferEncoding,
					q.Header.Get("Content-Encoding"))
			}
			if ct := q.Header.Get("Content-Type"); ct != "text/plain; charset=utf-8" {
				t.Errorf("Content-Type %q", ct)
			}
			if !bytes.Equal(q.Body, c.keep) {
				t.Errorf("body of %d bytes, want %d", len(q.Body), len(c.keep))
			}
			auth := q.Header.Get("Authorization")
			if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential="+testS3KeyID+"/") || !strings.Contains(auth, "/us-east-1/s3/aws4_request") {
				t.Errorf("Authorization %q", auth)
			}
		})
	}
}

// TestS3LocationAndAddress checks the full address of Spec 3.5.3 and the
// read and delete of an old row by its full address, in any bucket and
// prefix (Spec 3.5.2).
func TestS3LocationAndAddress(t *testing.T) {
	st, fake := newTestS3(t, config.LogStoreS3{ForcePathStyle: true})
	ctx := context.Background()
	key := Key("coderpunch/h3xinfra", time.Date(2026, 11, 28, 10, 30, 0, 0, time.UTC), testJobID)
	if loc := st.Location(key); loc != "s3://plumbline-logs/history/"+key {
		t.Errorf("Location %q", loc)
	}
	if _, err := st.Put(ctx, 1, key, strings.NewReader("new"), 100); err != nil {
		t.Fatal(err)
	}
	if b := readAll(t, mustOpen(t, st, st.Location(key))); string(b) != "new" {
		t.Errorf("open by location: %q", b)
	}
	if b := readAll(t, mustOpen(t, st, key)); string(b) != "new" {
		t.Errorf("open by key: %q", b)
	}
	// A row of an earlier bucket and prefix.
	fake.objects["old-bucket/a/b/"+key] = []byte("old")
	old := "s3://old-bucket/a/b/" + key
	if b := readAll(t, mustOpen(t, st, old)); string(b) != "old" {
		t.Errorf("open old: %q", b)
	}
	if err := st.Delete(ctx, 1, old); err != nil {
		t.Fatal(err)
	}
	if _, ok := fake.objects["old-bucket/a/b/"+key]; ok {
		t.Error("old object not deleted")
	}
	for _, bad := range []string{
		"s3:///history/" + key, "s3://plumbline-logs/../" + key, "s3://plumbline-logs/history/x.log",
		"s3://plumbline-logs/" + key + "/x", "history/" + key + "/../x", "../" + key,
	} {
		if _, err := st.Open(ctx, 1, bad); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("Open(%q) = %v", bad, err)
		}
		if err := st.Delete(ctx, 1, bad); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("Delete(%q) = %v", bad, err)
		}
	}
	if _, err := st.Put(ctx, 1, "../"+key, strings.NewReader("x"), 10); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("Put with a bad key: %v", err)
	}
}

func mustOpen(t *testing.T, st Store, key string) io.ReadCloser {
	t.Helper()
	rc, err := st.Open(context.Background(), 1, key)
	if err != nil {
		t.Fatal(err)
	}
	return rc
}

// TestS3OpenAndDeleteMissing checks the Store contract of Spec 3.5.6:
// Open of a missing object gives ErrNotFound (NoSuchKey); Delete of a
// missing object is not an error, also for a missing bucket; other errors
// stay errors.
func TestS3OpenAndDeleteMissing(t *testing.T) {
	st, fake := newTestS3(t, config.LogStoreS3{ForcePathStyle: true})
	ctx := context.Background()
	key := Key("coderpunch/h3xinfra", time.Now(), testJobID)
	if _, err := st.Open(ctx, 1, key); !errors.Is(err, ErrNotFound) {
		t.Errorf("Open missing: %v", err)
	}
	// Spec 3.5.6: no bucket means no object, as for Delete; a refused
	// right stays an error (it cannot be told apart from a real refusal).
	for _, c := range []struct {
		code   string
		status int
		found  bool
	}{{"NoSuchBucket", http.StatusNotFound, true}, {"AccessDenied", http.StatusForbidden, false}} {
		fake.failCode, fake.failStatus = c.code, c.status
		_, err := st.Open(ctx, 1, key)
		if errors.Is(err, ErrNotFound) != c.found {
			t.Errorf("Open with answer %s: %v", c.code, err)
		}
		// A full address of an earlier bucket (Spec 3.5.2) the same way.
		_, err = st.Open(ctx, 1, "s3://old-bucket/x/"+key)
		if errors.Is(err, ErrNotFound) != c.found {
			t.Errorf("Open of a full address with answer %s: %v", c.code, err)
		}
	}
	fake.failCode, fake.failStatus = "", 0
	for _, c := range []struct {
		code string
		ok   bool
	}{{"", true}, {"NoSuchKey", true}, {"NoSuchBucket", true}, {"AccessDenied", false}} {
		fake.deleteCode = c.code
		err := st.Delete(ctx, 1, key)
		if (err == nil) != c.ok {
			t.Errorf("Delete with answer %q: %v", c.code, err)
		}
	}
}

// TestS3LostConnection checks Spec 3.5.5: a connection to S3 that ends
// before the end of the object is an error, not the end of the log.
func TestS3LostConnection(t *testing.T) {
	st, fake := newTestS3(t, config.LogStoreS3{ForcePathStyle: true})
	key := Key("coderpunch/h3xinfra", time.Now(), testJobID)
	if _, err := st.Put(context.Background(), 1, key, strings.NewReader("a log\n"), 100); err != nil {
		t.Fatal(err)
	}
	fake.lost = true
	rc := mustOpen(t, st, key)
	defer rc.Close()
	if b, err := io.ReadAll(rc); string(b) != "a log\n" || err == nil {
		t.Errorf("read %q, %v", b, err)
	}
}

// TestS3ErrorsHoldOnlyTheCode checks Spec 3.5.2: an S3 error in a log line
// or an answer has only the S3 error code, never the message, the body or
// the keys of the request.
func TestS3ErrorsHoldOnlyTheCode(t *testing.T) {
	st, fake := newTestS3(t, config.LogStoreS3{ForcePathStyle: true})
	fake.failCode, fake.failStatus = "AccessDenied", http.StatusForbidden
	ctx := context.Background()
	key := Key("coderpunch/h3xinfra", time.Now(), testJobID)
	_, perr := st.Put(ctx, 1, key, strings.NewReader("body text"), 100)
	_, oerr := st.Open(ctx, 1, key)
	derr := st.Delete(ctx, 1, key)
	for _, err := range []error{perr, oerr, derr} {
		var se *S3Error
		if !errors.As(err, &se) || se.Code != "AccessDenied" || se.Status != http.StatusForbidden || se.Network {
			t.Fatalf("error %v", err)
		}
		msg := err.Error()
		for _, banned := range []string{"server detail", testS3Secret, testS3KeyID, "body text"} {
			if strings.Contains(msg, banned) {
				t.Errorf("error %q holds %q", msg, banned)
			}
		}
	}
}

// TestS3Probe checks the start check of Spec 3.5.2: a put and a delete of
// <prefix>/.plumbline-probe; a refused right stops (one try, the error
// names the bucket and never the keys); a network error is tried 3 times
// and gives an *S3Error with Network true.
func TestS3Probe(t *testing.T) {
	st, fake := newTestS3(t, config.LogStoreS3{ForcePathStyle: true})
	ctx := context.Background()
	if err := st.Probe(ctx); err != nil {
		t.Fatal(err)
	}
	reqs := fake.requests()
	if len(reqs) != 2 || reqs[0].Method != http.MethodPut || reqs[1].Method != http.MethodDelete ||
		reqs[0].Object != "history/.plumbline-probe" || reqs[1].Object != "history/.plumbline-probe" {
		t.Fatalf("probe requests %+v", reqs)
	}
	if len(fake.objects) != 0 {
		t.Error("the probe object stays")
	}

	for _, code := range []string{"AccessDenied", "NoSuchBucket"} {
		fake.reset()
		fake.failCode, fake.failStatus = code, http.StatusForbidden
		err := st.Probe(ctx)
		var se *S3Error
		if !errors.As(err, &se) || se.Network || se.Code != code {
			t.Fatalf("%s: %v", code, err)
		}
		if !strings.Contains(err.Error(), `"plumbline-logs"`) || strings.Contains(err.Error(), testS3KeyID) ||
			strings.Contains(err.Error(), testS3Secret) {
			t.Errorf("%s: message %q", code, err)
		}
		if n := len(fake.requests()); n != 1 {
			t.Errorf("%s: %d tries, want 1", code, n)
		}
	}

	// A server that does not answer.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	conns := 0
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns++
			mu.Unlock()
			_ = c.Close()
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	down, err := NewS3(config.LogStoreS3{URL: "s3://plumbline-logs", Endpoint: config.URL("http://" + ln.Addr().String()), ForcePathStyle: true},
		config.NewSecret(testS3KeyID), config.NewSecret(testS3Secret), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	down.probeSchedule = probeSchedule{tries: 3, timeout: time.Second, pause: time.Millisecond}
	err = down.Probe(ctx)
	var se *S3Error
	if !errors.As(err, &se) || !se.Network {
		t.Fatalf("network error: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if conns != 3 {
		t.Errorf("%d tries, want 3", conns)
	}
	if defaultProbeSchedule.tries != 3 || time.Duration(defaultProbeSchedule.tries)*defaultProbeSchedule.timeout+
		time.Duration(defaultProbeSchedule.tries-1)*defaultProbeSchedule.pause > 30*time.Second {
		t.Errorf("default schedule %+v is not 3 tries in 30 s", defaultProbeSchedule)
	}
}

// TestS3ProbeOutage checks Spec 3.5.2: an S3 outage must not stop the EE
// API. An answer with a status of 500 or more (503 SlowDown or
// ServiceUnavailable, 500 InternalError, or a 502 without an S3 body) is
// not a refused right or a missing bucket: it is tried 3 times like a
// network error, and the error that stays is transient. A 4xx refusal
// stays final.
func TestS3ProbeOutage(t *testing.T) {
	st, fake := newTestS3(t, config.LogStoreS3{ForcePathStyle: true})
	ctx := context.Background()
	for _, c := range []struct {
		code   string
		status int
	}{{"SlowDown", http.StatusServiceUnavailable}, {"ServiceUnavailable", http.StatusServiceUnavailable},
		{"InternalError", http.StatusInternalServerError}, {"", http.StatusBadGateway}, {"", http.StatusGatewayTimeout}} {
		fake.reset()
		fake.failCode, fake.failStatus = c.code, c.status
		err := st.Probe(ctx)
		var se *S3Error
		if !errors.As(err, &se) || !se.Transient() || se.Status != c.status {
			t.Fatalf("%s %d: %v", c.code, c.status, err)
		}
		if n := len(fake.requests()); n != 3 {
			t.Errorf("%s %d: %d tries, want 3", c.code, c.status, n)
		}
		if strings.Contains(err.Error(), testS3Secret) || strings.Contains(err.Error(), "detail") {
			t.Errorf("%s %d: message %q", c.code, c.status, err)
		}
	}
	for _, c := range []struct {
		code   string
		status int
	}{{"AccessDenied", http.StatusForbidden}, {"NoSuchBucket", http.StatusNotFound},
		{"PermanentRedirect", http.StatusMovedPermanently}, {"AuthorizationHeaderMalformed", http.StatusBadRequest}} {
		fake.reset()
		fake.failCode, fake.failStatus = c.code, c.status
		err := st.Probe(ctx)
		var se *S3Error
		if !errors.As(err, &se) || se.Transient() || se.Code != c.code {
			t.Fatalf("%s: %v", c.code, err)
		}
		if n := len(fake.requests()); n != 1 {
			t.Errorf("%s: %d tries, want 1", c.code, n)
		}
	}
}

// TestS3Addressing checks the addressing rules of Spec 3.5.2: the virtual
// host style by default; the path style with forcePathStyle or a dotted
// bucket name; without an endpoint the AWS address of the region over
// HTTPS; with an endpoint and without a region the signature uses
// us-east-1.
func TestS3Addressing(t *testing.T) {
	fake := newFakeS3()
	srv := httptest.NewTLSServer(fake)
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	// The transport sends every request to the test server, whatever the host.
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		},
		TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "example.com", MinVersion: tls.VersionTLS12},
	}
	cases := []struct {
		name     string
		cfg      config.LogStoreS3
		host     string
		pathPart string
		region   string
	}{
		{"virtual host", config.LogStoreS3{URL: "s3://logs/p", Endpoint: "https://s3.test"}, "logs.s3.test", "/p/", "us-east-1"},
		{"forcePathStyle", config.LogStoreS3{URL: "s3://logs/p", Endpoint: "https://s3.test", ForcePathStyle: true, Region: "eu-west-3"}, "s3.test", "/logs/p/", "eu-west-3"},
		{"dotted bucket", config.LogStoreS3{URL: "s3://logs.example/p", Endpoint: "https://s3.test"}, "s3.test", "/logs.example/p/", "us-east-1"},
		{"aws region", config.LogStoreS3{URL: "s3://logs/p", Region: "eu-central-1"}, "logs.s3.eu-central-1.amazonaws.com", "/p/", "eu-central-1"},
		{"aws path style", config.LogStoreS3{URL: "s3://logs/p", Region: "eu-central-1", ForcePathStyle: true}, "s3.eu-central-1.amazonaws.com", "/logs/p/", "eu-central-1"},
	}
	key := Key("coderpunch/h3xinfra", time.Now(), testJobID)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st, err := NewS3(c.cfg, config.NewSecret(testS3KeyID), config.NewSecret(testS3Secret), transport, false)
			if err != nil {
				t.Fatal(err)
			}
			hosts := map[string]bool{}
			fake.reset()
			if _, err := st.Put(context.Background(), 1, key, strings.NewReader("x"), 10); err != nil {
				t.Fatal(err)
			}
			for _, r := range fake.requests() {
				hosts[r.Host] = true
				if r.Host != c.host {
					t.Errorf("host %q, want %q", r.Host, c.host)
				}
				if !strings.Contains(r.Header.Get("Authorization"), "/"+c.region+"/s3/aws4_request") {
					t.Errorf("Authorization %q, want region %s", r.Header.Get("Authorization"), c.region)
				}
			}
			if len(hosts) == 0 {
				t.Fatal("no request")
			}
		})
	}
}

// TestNewS3Config checks the settings rules of Spec 3.5.2 and Spec 9.3
// that the store checks itself.
func TestNewS3Config(t *testing.T) {
	id, sec := config.NewSecret(testS3KeyID), config.NewSecret(testS3Secret)
	cases := []struct {
		name    string
		cfg     config.LogStoreS3
		id, sec config.Secret
		dev     bool
		ok      bool
	}{
		{"aws", config.LogStoreS3{URL: "s3://logs/p", Region: "eu-central-1"}, id, sec, false, true},
		{"no region and no endpoint", config.LogStoreS3{URL: "s3://logs/p"}, id, sec, false, false},
		{"https endpoint", config.LogStoreS3{URL: "s3://logs", Endpoint: "https://s3.example:9000"}, id, sec, false, true},
		{"http endpoint without dev mode", config.LogStoreS3{URL: "s3://logs", Endpoint: "http://s3.example"}, id, sec, false, false},
		{"http endpoint in dev mode", config.LogStoreS3{URL: "s3://logs", Endpoint: "http://s3.example"}, id, sec, true, true},
		{"endpoint with a path", config.LogStoreS3{URL: "s3://logs", Endpoint: "https://s3.example/x"}, id, sec, false, false},
		{"no key id", config.LogStoreS3{URL: "s3://logs", Region: "eu-central-1"}, config.Secret{}, sec, false, false},
		{"no secret", config.LogStoreS3{URL: "s3://logs", Region: "eu-central-1"}, id, config.Secret{}, false, false},
		{"not s3://", config.LogStoreS3{URL: "https://logs", Region: "eu-central-1"}, id, sec, false, false},
		{"no bucket", config.LogStoreS3{URL: "s3:///p", Region: "eu-central-1"}, id, sec, false, false},
		// Spec 3.5.2: without an endpoint the store sends its requests to
		// s3.<region>.amazonaws.com (the egress host of Spec 10.9.4). The
		// client sends a China region to amazonaws.com.cn and a region that
		// its table does not list to us-east-1, so these need an endpoint.
		{"china region without an endpoint", config.LogStoreS3{URL: "s3://logs", Region: "cn-north-1"}, id, sec, false, false},
		{"unlisted region without an endpoint", config.LogStoreS3{URL: "s3://logs", Region: "xx-plumbline-1"}, id, sec, false, false},
		{"china region with its endpoint", config.LogStoreS3{URL: "s3://logs", Region: "cn-north-1",
			Endpoint: "https://s3.cn-north-1.amazonaws.com.cn"}, id, sec, false, true},
		{"amazon endpoint of another host", config.LogStoreS3{URL: "s3://logs", Region: "eu-west-1",
			Endpoint: "https://s3.amazonaws.com"}, id, sec, false, false},
		{"path style region check", config.LogStoreS3{URL: "s3://logs", Region: "cn-north-1", ForcePathStyle: true}, id, sec, false, false},
	}
	for _, c := range cases {
		st, err := NewS3(c.cfg, c.id, c.sec, nil, c.dev)
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
		if err != nil && (strings.Contains(err.Error(), testS3KeyID) || strings.Contains(err.Error(), testS3Secret)) {
			t.Errorf("%s: the error holds a key", c.name)
		}
		if err != nil && strings.Contains(c.name, "region") && !strings.Contains(err.Error(), "logStore.s3.endpoint") {
			t.Errorf("%s: the error %q does not name logStore.s3.endpoint", c.name, err)
		}
		if st != nil && st.Bucket() != "logs" {
			t.Errorf("%s: bucket %q", c.name, st.Bucket())
		}
	}
}

// TestNewStoresS3 checks Spec 3.5.2: the type s3 writes new logs to the s3
// store and needs both keys; for another type the s3 store exists whenever
// logStore.s3.url and both keys are set, so old s3 logs stay readable and
// deletable after a change of the type.
func TestNewStoresS3(t *testing.T) {
	s3cfg := config.LogStoreS3{URL: "s3://logs/history", Region: "eu-central-1"}
	keys := StoresOptions{S3AccessKeyID: config.NewSecret(testS3KeyID), S3SecretAccessKey: config.NewSecret(testS3Secret)}
	s, err := NewStores(config.LogStore{Type: TypeS3, S3: s3cfg}, nil, keys)
	if err != nil || s.Current().Type() != TypeS3 || s.S3() == nil {
		t.Fatalf("type s3: %v", err)
	}
	if got, err := s.Get(TypeS3); err != nil || got != s.S3() {
		t.Errorf("Get s3: %v", err)
	}
	loc := "s3://old/x/coderpunch/h3xinfra/20261128_103000_" + testJobID + ".log"
	if k, err := s.KeyOf(TypeS3, loc); err != nil || k != loc {
		t.Errorf("KeyOf s3 = %q, %v", k, err)
	}
	if _, err := NewStores(config.LogStore{Type: TypeS3, S3: s3cfg}, nil); err == nil {
		t.Error("type s3 without keys accepted")
	}
	p, err := NewStores(config.LogStore{Type: TypePostgres, S3: s3cfg}, nil, keys)
	if err != nil || p.Current().Type() != TypePostgres {
		t.Fatal(err)
	}
	if _, err := p.Get(TypeS3); err != nil {
		t.Errorf("type postgres with s3 url and keys: Get s3: %v", err)
	}
	f, err := NewStores(config.LogStore{Type: TypeFilesystem, S3: s3cfg, Filesystem: config.LogStoreFilesystem{Dir: "/data"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if f.S3() != nil {
		t.Error("an s3 store without keys for the type filesystem")
	}
	if _, err := NewStores(config.LogStore{}, nil, keys, keys); err == nil {
		t.Error("two options accepted")
	}
}
