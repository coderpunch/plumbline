package controllerrole

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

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
	token   []byte // the answer of the token service
	fail    bool   // answer 500 for each object
	reads   int
}

func digestOf(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

func newFakeRegistry(t *testing.T) *fakeRegistry {
	r := &fakeRegistry{objects: map[string][]byte{}, types: map[string]string{}, token: []byte(`{"token":"anon-token"}`)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /token", func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Query().Get("scope") != "repository:coderpunch/plumbline-job:pull" || req.URL.Query().Get("service") != "fake" {
			http.Error(w, "bad scope", http.StatusBadRequest)
			return
		}
		_, _ = w.Write(r.token)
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

	// Spec 5.3.2 step 6, Spec 3.2.14: the result of each pool for its
	// pool_state row; the CLI version label of a usable image.
	if res, ok := ri.ImageResult("default"); !ok || res != (dispatch.ImageResult{
		Image: cfg.Pools[0].Image, RenovateVersion: "45.3.2", State: dispatch.ImageUsable}) {
		t.Errorf("ImageResult(default) = %+v, %v", res, ok)
	}
	if res, ok := ri.ImageResult("protocol"); !ok || res.State != dispatch.ImageRefused || res.Image != cfg.Pools[2].Image {
		t.Errorf("ImageResult(protocol) = %+v, %v", res, ok)
	}
	if res, ok := ri.ImageResult("missing"); !ok || res.State != dispatch.ImageRefused || res.RenovateVersion != "" {
		t.Errorf("ImageResult(missing) = %+v, %v", res, ok)
	}
	if _, ok := ri.ImageResult("unknown"); ok {
		t.Error("an unknown pool has a result")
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
	if _, ok := ri2.ImageResult("p"); ok {
		t.Error("a failed read gave an image result")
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

// TestRegistryNeedsCredentials is D-6 (Spec 5.3.2 steps 1 and 4, ADR-035):
// version 1 reads a pool image without credentials. An image that the
// registry gives only with credentials is image-refused, with a message that
// names the cause, and is not read again. A token service that fails for
// another cause is a read failure that is tried again.
func TestRegistryNeedsCredentials(t *testing.T) {
	const repoPath = "/v2/coderpunch/private-job/manifests/"
	tests := []struct {
		name      string
		token     int    // the status of the token service
		challenge string // the WWW-Authenticate header of the registry; "" with the realm
		registry  int    // the status of the registry with the anonymous token
		refused   bool   // image-refused (true) or a read failure that is retried
	}{
		{"token service 401", http.StatusUnauthorized, "", 0, true},
		{"token service 403", http.StatusForbidden, "", 0, true},
		{"anonymous token refused", http.StatusOK, "", http.StatusUnauthorized, true},
		{"registry 403", http.StatusOK, "", http.StatusForbidden, true},
		{"basic challenge", 0, `Basic realm="registry"`, 0, true},
		{"token service 503", http.StatusServiceUnavailable, "", 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var srv *httptest.Server
			mux := http.NewServeMux()
			mux.HandleFunc("GET /token", func(w http.ResponseWriter, _ *http.Request) {
				if tc.token != http.StatusOK {
					w.WriteHeader(tc.token)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]string{"token": "anon-token"})
			})
			mux.HandleFunc("GET "+repoPath+"{digest}", func(w http.ResponseWriter, req *http.Request) {
				if req.Header.Get("Authorization") == "Bearer anon-token" {
					w.WriteHeader(tc.registry)
					return
				}
				ch := tc.challenge
				if ch == "" {
					ch = `Bearer realm="` + srv.URL + `/token",service="fake",scope="repository:coderpunch/private-job:pull"`
				}
				w.Header().Set("WWW-Authenticate", ch)
				w.WriteHeader(http.StatusUnauthorized)
			})
			srv = httptest.NewTLSServer(mux)
			t.Cleanup(srv.Close)
			host := strings.TrimPrefix(srv.URL, "https://")
			ref := host + "/coderpunch/private-job:45.3.2@" + digestOf([]byte("private"))
			ri := NewRegistryImages(&config.Config{Pools: []config.Pool{{Name: "p", Image: ref}}},
				srv.Client(), "https", slog.New(slog.DiscardHandler))
			ri.checkAll(context.Background(), false)
			if ri.Supported("p") {
				t.Fatal("a pool whose image needs credentials is usable")
			}
			if got := ri.failed["p"]; got == tc.refused {
				t.Fatalf("retried = %v, want %v", got, !tc.refused)
			}
			if !tc.refused {
				return
			}
			err := ri.results["p"]
			if err == nil || !strings.Contains(err.Error(), "needs credentials") || !strings.Contains(err.Error(), "must be public") {
				t.Errorf("message %v: it must tell that the image needs credentials", err)
			}
			if strings.Contains(err.Error(), "anon-token") {
				t.Error("the message names the token")
			}
		})
	}
}

// liveHeap is the live memory of the process.
func liveHeap() int64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

// TestRegistryMemory (Spec 5.3.2 step 1, Spec 10.2.5): the objects of an image
// and the answer of the token service can have any content of 4 MiB. The check
// of one image needs less than 16 MiB, and it keeps almost nothing.
func TestRegistryMemory(t *testing.T) {
	const mib = 1 << 20
	const platform = `"platform":{"os":"linux","architecture":"amd64"}`
	good := fmt.Sprintf(`{"config":{"Labels":{%q:"1",%q:"45.3.2"}}}`, dispatch.LabelJobProtocol, dispatch.LabelRenovateVersion)
	// full is an object of almost 4 MiB with as many items as fit.
	full := func(start string, item func(i int) string, end string) string {
		b := []byte(start)
		for i := 0; len(b) < maxRegistryBody-4<<10; i++ {
			b = append(b, item(i)...)
		}
		return string(append(b, end...))
	}
	same := func(s string) func(int) string {
		s = strings.Repeat(s, 1000)
		return func(int) string { return s }
	}
	for _, tc := range []struct {
		name                 string
		index, config, token string // AMD64 in the index is the entry of the genuine manifest
		want                 string // a part of the log line; "": the image passes
	}{
		{name: "index of empty entries", index: full(`{"manifests":[`, same("{},"), "{}]}"), want: "no linux/amd64 manifest"},
		{name: "empty entries after the manifest", index: full(`{"manifests":[AMD64,`, same("{},"), "{}]}")},
		{name: "entry of 4 MiB", index: full(`{"manifests":[{"digest":"`, same("a"), `"},AMD64]}`)},
		{name: "digest of 4 MiB", index: full(`{"manifests":[{`+platform+`,"digest":"`, same("a"), `"}]}`), want: "digest"},
		{name: "configuration of labels", config: full(strings.TrimSuffix(good, "}}}"), func(i int) string { return fmt.Sprintf(`,"%x":""`, i) }, "}}}")},
		{name: "label of 4 MiB", config: full(strings.TrimSuffix(good, `45.3.2"}}}`), same("1"), `"}}}`), want: "renovate-version"},
		{name: "token of 4 MiB", token: full(`{"token":"`, same("a"), `"}`), want: "token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := newFakeRegistry(t)
			reg.token = []byte(cmp.Or(tc.token, string(reg.token)))
			cd := reg.put("blobs", "application/vnd.oci.image.config.v1+json", []byte(cmp.Or(tc.config, good)))
			md := reg.put("manifests", mediaOCIManifest, fmt.Appendf(nil, `{"config":{"digest":%q}}`, cd))
			amd64 := fmt.Sprintf(`{"digest":%q,%s}`, md, platform)
			d := reg.put("manifests", mediaOCIIndex, []byte(strings.Replace(cmp.Or(tc.index, `{"manifests":[AMD64]}`), "AMD64", amd64, 1)))
			var logged bytes.Buffer
			ri := NewRegistryImages(&config.Config{Pools: []config.Pool{{Name: "p", Image: reg.host() + "/coderpunch/plumbline-job:45.3.2@" + d}}},
				reg.Client(), "https", slog.New(slog.NewTextHandler(&logged, nil)))
			base, peak := liveHeap(), int64(0)
			done := make(chan struct{})
			go func() { defer close(done); ri.checkAll(t.Context(), false) }()
			for running := true; running; {
				select {
				case <-done:
					running = false
				case <-time.After(time.Millisecond):
					peak = max(peak, liveHeap()-base)
				}
			}
			kept := liveHeap() - base
			t.Logf("%.1f MiB live, %.2f MiB kept", float64(peak)/mib, float64(kept)/mib)
			if peak > 16*mib || kept > mib {
				t.Errorf("the check needs %.1f MiB and keeps %.2f MiB, want at most 16 and 1", float64(peak)/mib, float64(kept)/mib)
			}
			if ri.Supported("p") != (tc.want == "") || !strings.Contains(logged.String(), tc.want) || logged.Len() > 1024 {
				t.Errorf("supported %v, want %v and a short log line with %q: %d bytes, %.300s",
					ri.Supported("p"), tc.want == "", tc.want, logged.Len(), logged.String())
			}
			runtime.KeepAlive(reg)
		})
	}
}

// TestRegistryIndexEntries (Spec 5.3.2 step 1): the check examines the first
// 1000 entries of an index.
func TestRegistryIndexEntries(t *testing.T) {
	reg := newFakeRegistry(t)
	cd := reg.put("blobs", "", fmt.Appendf(nil, `{"config":{"Labels":{%q:"1",%q:"45.3.2"}}}`, dispatch.LabelJobProtocol, dispatch.LabelRenovateVersion))
	md := reg.put("manifests", mediaOCIManifest, fmt.Appendf(nil, `{"config":{"digest":%q}}`, cd))
	for before, ok := range map[int]bool{999: true, 1000: false} {
		d := reg.put("manifests", mediaOCIIndex, fmt.Appendf(nil, `{"manifests":[%s{"digest":%q,"platform":{"os":"linux","architecture":"amd64"}}]}`,
			strings.Repeat("{},", before), md))
		ri := NewRegistryImages(&config.Config{Pools: []config.Pool{{Name: "p", Image: reg.host() + "/coderpunch/plumbline-job:45.3.2@" + d}}},
			reg.Client(), "https", slog.New(slog.DiscardHandler))
		if err := ri.check(t.Context(), ri.pools["p"]); (err == nil) != ok {
			t.Errorf("the linux/amd64 manifest after %d entries: %v", before, err)
		}
	}
}
