package controllerrole

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dispatch"
)

// fakeRegistry serves the registry API of one repository with the token
// flow of ghcr.io: a 401 with a bearer challenge, then the token service.
type fakeRegistry struct {
	*httptest.Server
	mu      sync.Mutex
	objects map[string][]byte // "manifests/<digest>" or "blobs/<digest>"
	types   map[string]string
	fail    bool // answer 500 for each object
	reads   int
}

func digestOf(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

func newFakeRegistry(t *testing.T) *fakeRegistry {
	r := &fakeRegistry{objects: map[string][]byte{}, types: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /token", func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Query().Get("scope") != "repository:coderpunch/plumbline-job:pull" || req.URL.Query().Get("service") != "fake" {
			http.Error(w, "bad scope", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"token": "anon-token"})
	})
	mux.HandleFunc("GET /v2/coderpunch/plumbline-job/{kind}/{digest}", func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "Bearer anon-token" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+r.URL+`/token",service="fake",scope="repository:coderpunch/plumbline-job:pull"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.reads++
		if r.fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		key := req.PathValue("kind") + "/" + req.PathValue("digest")
		b, ok := r.objects[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", r.types[key])
		_, _ = w.Write(b)
	})
	r.Server = httptest.NewTLSServer(mux)
	t.Cleanup(r.Close)
	return r
}

func (r *fakeRegistry) put(kind, mediaType string, body []byte) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	d := digestOf(body)
	r.objects[kind+"/"+d] = body
	r.types[kind+"/"+d] = mediaType
	return d
}

// image stores an index with a linux/amd64 manifest and a configuration
// with labels, and returns the index digest.
func (r *fakeRegistry) image(t *testing.T, labels map[string]string, arch string) string {
	t.Helper()
	cfg, _ := json.Marshal(map[string]any{"config": map[string]any{"Labels": labels}})
	cd := r.put("blobs", "application/vnd.oci.image.config.v1+json", cfg)
	man, _ := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": mediaOCIManifest,
		"config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": cd}})
	md := r.put("manifests", mediaOCIManifest, man)
	idx, _ := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": mediaOCIIndex, "manifests": []any{
		map[string]any{"mediaType": mediaOCIManifest, "digest": md, "platform": map[string]string{"os": "linux", "architecture": arch}},
	}})
	return r.put("manifests", mediaOCIIndex, idx)
}

func (r *fakeRegistry) host() string { return strings.TrimPrefix(r.URL, "https://") }

// TestRegistryImages: the image check of Spec 5.3.2: the controller reads
// the index, the linux/amd64 manifest and the configuration (step 1), checks
// the labels (steps 2 and 3), refuses the pool otherwise (step 4) and keeps
// the result of each digest (step 5). A failed read is tried again.
func TestRegistryImages(t *testing.T) {
	reg := newFakeRegistry(t)
	good := map[string]string{dispatch.LabelJobProtocol: dispatch.JobProtocol, dispatch.LabelRenovateVersion: "45.3.2"}
	okDigest := reg.image(t, good, "amd64")
	badProto := reg.image(t, map[string]string{dispatch.LabelJobProtocol: "2", dispatch.LabelRenovateVersion: "45.3.2"}, "amd64")
	noAMD64 := reg.image(t, good, "arm64")
	ref := func(tag, digest string) string { return reg.host() + "/coderpunch/plumbline-job:" + tag + "@" + digest }

	cfg := &config.Config{Pools: []config.Pool{
		{Name: "default", Image: ref("45.3.2", okDigest)},
		{Name: "wrong-tag", Image: ref("45.3.1", okDigest)}, // the tag differs from the label
		{Name: "protocol", Image: ref("45.3.2", badProto)},
		{Name: "arm", Image: ref("45.3.2", noAMD64)},
		{Name: "missing", Image: ref("45.3.2", digestOf([]byte("absent")))},
		{Name: "no-digest", Image: reg.host() + "/coderpunch/plumbline-job:45.3.2"},
	}}
	ri := NewRegistryImages(cfg, reg.Client(), "https", slog.New(slog.DiscardHandler))
	ri.checkAll(context.Background(), false)
	want := map[string]bool{"default": true, "wrong-tag": false, "protocol": false, "arm": false, "missing": false, "no-digest": false}
	for pool, ok := range want {
		if got := ri.Supported(pool); got != ok {
			t.Errorf("Supported(%s) = %v, want %v", pool, got, ok)
		}
	}
	if ri.Supported("unknown") {
		t.Error("an unknown pool is supported")
	}
	if len(ri.failed) != 0 {
		t.Errorf("refusals are kept for retry: %v", ri.failed)
	}

	// Step 5: the result of a digest is kept; no new read.
	reg.mu.Lock()
	before := reg.reads
	reg.mu.Unlock()
	ri.checkAll(context.Background(), false)
	reg.mu.Lock()
	after := reg.reads
	reg.mu.Unlock()
	if after != before {
		t.Errorf("%d new reads for checked digests", after-before)
	}

	// A failed read is not a result: the pool waits and is read again.
	retry := reg.image(t, map[string]string{dispatch.LabelJobProtocol: "1", dispatch.LabelRenovateVersion: "45.4.0"}, "amd64")
	ri2 := NewRegistryImages(&config.Config{Pools: []config.Pool{{Name: "p", Image: ref("45.4.0", retry)}}},
		reg.Client(), "https", slog.New(slog.DiscardHandler))
	reg.mu.Lock()
	reg.fail = true
	reg.mu.Unlock()
	ri2.checkAll(context.Background(), false)
	if ri2.Supported("p") || !ri2.failed["p"] {
		t.Fatal("a failed read gave a result")
	}
	reg.mu.Lock()
	reg.fail = false
	reg.mu.Unlock()
	ri2.checkAll(context.Background(), true)
	if !ri2.Supported("p") {
		t.Error("the retry did not pass")
	}
}

// TestRegistryDigestCheck: a body that does not match its digest is refused.
func TestRegistryDigestCheck(t *testing.T) {
	reg := newFakeRegistry(t)
	d := reg.image(t, map[string]string{dispatch.LabelJobProtocol: "1", dispatch.LabelRenovateVersion: "45.3.2"}, "amd64")
	reg.mu.Lock()
	reg.objects["manifests/"+d] = []byte(`{"manifests":[]}`)
	reg.mu.Unlock()
	ri := NewRegistryImages(&config.Config{Pools: []config.Pool{{Name: "p", Image: reg.host() + "/coderpunch/plumbline-job:45.3.2@" + d}}},
		reg.Client(), "https", slog.New(slog.DiscardHandler))
	err := ri.check(context.Background(), ri.pools["p"])
	if err == nil || !strings.Contains(err.Error(), "digest") {
		t.Errorf("a changed body passed: %v", err)
	}
}
