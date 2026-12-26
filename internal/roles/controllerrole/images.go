package controllerrole

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dispatch"
)

// ImageRecheckEvery is the wait before the controller reads an image again
// after a registry read failed. A refused image is not read again: its
// digest pins the content (Spec 5.3.2 step 5).
//
// Design choice: Spec 5.3.2 gives no retry interval; 60 s.
const ImageRecheckEvery = time.Minute

// Bounds of the memory of one check (Spec 5.3.2 step 1).
const (
	maxRegistryBody = 4 << 20 // a manifest, an index or an image configuration
	maxIndexEntries = 1000    // the entries of an index that the check examines
	maxLabelBytes   = 256     // a label of step 2
	maxTokenBody    = 64 << 10
)

// Media types of the registry API (OCI image spec, Docker manifest v2).
const (
	mediaOCIIndex       = "application/vnd.oci.image.index.v1+json"
	mediaDockerList     = "application/vnd.docker.distribution.manifest.list.v2+json"
	mediaOCIManifest    = "application/vnd.oci.image.manifest.v1+json"
	mediaDockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
)

// RegistryImages is the image check of Spec 5.3.2 (EE-061, U-38) for the
// gate job-image of the dispatcher and for the configuration check runner
// (dispatch.Images). At start it reads three objects of each pool image from
// the registry: the OCI index, the linux/amd64 manifest and the image
// configuration (step 1). It checks the labels with dispatch.CheckImage
// (steps 2 and 3). A pool whose image fails is image-refused: Supported is
// false, the dispatcher claims no job for it and the jobs wait (step 4). The
// result is kept for each digest (step 5).
//
// The reads are anonymous: version 1 has no registry token (Spec 5.3.2
// step 1, ADR-035, D-6). An image that the registry does not give without
// credentials is image-refused with a message that names the cause (step 4).
// Each body is checked against its digest.
type RegistryImages struct {
	client *http.Client
	scheme string
	log    *slog.Logger
	pools  map[string]string // pool -> pools[].image

	mu       sync.RWMutex
	byDigest map[string]digestResult // the objects of each digest (step 5)
	results  map[string]error        // pool -> result of the check; nil is usable
	failed   map[string]bool         // pools whose last read failed (retried)
}

// digestResult is what the registry gave for one digest: the labels, or the
// refusal of objects that are not valid.
type digestResult struct {
	labels map[string]string
	err    error
}

// NewRegistryImages returns the check of the pools of cfg. scheme is "https";
// the tests use the scheme of a test server.
func NewRegistryImages(cfg *config.Config, client *http.Client, scheme string, log *slog.Logger) *RegistryImages {
	r := &RegistryImages{client: client, scheme: scheme, log: log, pools: map[string]string{},
		byDigest: map[string]digestResult{}, results: map[string]error{}, failed: map[string]bool{}}
	for _, p := range cfg.Pools {
		r.pools[p.Name] = p.Image
	}
	return r
}

// Supported implements dispatch.Images: true only for a pool whose image
// passed the check.
func (r *RegistryImages) Supported(pool string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	res, ok := r.results[pool]
	return ok && res == nil
}

// ImageResult implements dispatch.ImageResults: the result of the image
// check of pool for its pool_state row (Spec 5.3.2 step 6, Spec 3.2.14).
// ok is false while the pool has no result (no check yet, or the last
// registry read failed before any result).
func (r *RegistryImages) ImageResult(pool string) (dispatch.ImageResult, bool) {
	ref, known := r.pools[pool]
	if !known {
		return dispatch.ImageResult{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	res, ok := r.results[pool]
	if !ok {
		return dispatch.ImageResult{}, false
	}
	out := dispatch.ImageResult{Image: ref, State: dispatch.ImageUsable}
	if res != nil {
		out.State = dispatch.ImageRefused
	}
	if _, digest, err := parseRef(ref); err == nil {
		out.RenovateVersion = r.byDigest[digest].labels[dispatch.LabelRenovateVersion]
	}
	return out, true
}

// Run checks each pool image at once and reads the images whose registry
// read failed again each ImageRecheckEvery, until ctx ends.
func (r *RegistryImages) Run(ctx context.Context) {
	r.checkAll(ctx, false)
	t := time.NewTicker(ImageRecheckEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.checkAll(ctx, true)
		}
	}
}

func (r *RegistryImages) checkAll(ctx context.Context, onlyFailed bool) {
	for pool, ref := range r.pools {
		r.mu.RLock()
		retry := r.failed[pool]
		r.mu.RUnlock()
		if onlyFailed && !retry {
			continue
		}
		err := r.check(ctx, ref)
		var refused *refusedError
		r.mu.Lock()
		switch {
		case err == nil:
			delete(r.failed, pool)
			r.results[pool] = nil
			r.log.Info("image check passed", "pool", pool, "image", ref)
		case errors.As(err, &refused):
			delete(r.failed, pool)
			r.results[pool] = err
			r.log.Error("image-refused: the pool claims no job until its image changes (Spec 5.3.2)",
				"pool", pool, "image", ref, "error", err.Error())
		default:
			r.failed[pool] = true
			if ctx.Err() == nil {
				r.log.Warn("image check: the registry read failed; it is tried again", "pool", pool, "image", ref, "error", err.Error())
			}
		}
		r.mu.Unlock()
	}
}

// refusedError is a result of the check: the image does not pass step 3, or
// its objects are not valid. It is kept for the digest.
type refusedError struct{ err error }

func (e *refusedError) Error() string { return e.err.Error() }
func (e *refusedError) Unwrap() error { return e.err }

func refuse(format string, args ...any) error { return &refusedError{fmt.Errorf(format, args...)} }

// needsCredentials is the refusal of an image that the registry gives only
// with credentials (Spec 5.3.2 step 4, ADR-035, D-6).
func needsCredentials(repo imageRepo, why string) error {
	return refuse("registry: the image %s/%s needs credentials (%s); version 1 reads pool images without credentials, so the image must be public (Spec 5.3.2)",
		repo.host, repo.name, why)
}

// check reads and checks one image reference. The objects of a digest are
// kept, a read error is not. The tag condition of step 3 belongs to the
// reference, so the check runs for each reference.
func (r *RegistryImages) check(ctx context.Context, ref string) error {
	repo, digest, err := parseRef(ref)
	if err != nil {
		return &refusedError{err}
	}
	r.mu.RLock()
	res, done := r.byDigest[digest]
	r.mu.RUnlock()
	if !done {
		labels, err := r.labels(ctx, repo, digest)
		var refused *refusedError
		if err != nil && !errors.As(err, &refused) {
			return err
		}
		res = digestResult{labels: labels, err: err}
		r.mu.Lock()
		r.byDigest[digest] = res
		r.mu.Unlock()
	}
	if res.err != nil {
		return res.err
	}
	if err := dispatch.CheckImage(ref, res.labels); err != nil {
		return &refusedError{err}
	}
	return nil
}

// imageRepo is "<host>/<name>" of a reference.
type imageRepo struct{ host, name string }

// parseRef splits "<host>/<name>[:<tag>]@sha256:<hex>" (the digest pattern
// of CHK-08).
func parseRef(ref string) (imageRepo, string, error) {
	nameTag, digest, ok := strings.Cut(ref, "@")
	if !ok || !strings.HasPrefix(digest, "sha256:") || len(digest) != len("sha256:")+64 {
		return imageRepo{}, "", fmt.Errorf("image %s has no sha256 digest", ref)
	}
	host, name, ok := strings.Cut(nameTag, "/")
	if !ok || host == "" || name == "" {
		return imageRepo{}, "", fmt.Errorf("image %s has no registry host", ref)
	}
	if i := strings.LastIndex(name, ":"); i >= 0 {
		name = name[:i]
	}
	return imageRepo{host: host, name: name}, digest, nil
}

type descriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Platform  *struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
	} `json:"platform"`
}

// manifest is an index or a manifest. The decode into the array skips the
// entries after the last element: a list of 4 MiB of {} needs 25 times that.
type manifest struct {
	MediaType string                       `json:"mediaType"`
	Manifests *[maxIndexEntries]descriptor `json:"manifests"`
	Config    descriptor                   `json:"config"`
}

// labels reads the index, the linux/amd64 manifest and the configuration of
// the image (Spec 5.3.2 step 1) and returns the labels (step 2).
func (r *RegistryImages) labels(ctx context.Context, repo imageRepo, digest string) (map[string]string, error) {
	a := &registryReads{}
	body, mt, err := r.get(ctx, a, repo, "manifests", digest)
	if err != nil {
		return nil, err
	}
	var m manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, refuse("image index %s: %v", digest, err)
	}
	if mt == "" {
		mt = m.MediaType
	}
	if mt == mediaOCIIndex || mt == mediaDockerList || m.Manifests != nil {
		var amd64 string
		if m.Manifests != nil {
			for _, d := range m.Manifests {
				if d.Platform != nil && d.Platform.OS == "linux" && d.Platform.Architecture == "amd64" {
					amd64 = d.Digest
					break
				}
			}
		}
		if amd64 == "" {
			return nil, refuse("image index %s has no linux/amd64 manifest in its first %d entries", digest, maxIndexEntries)
		}
		body, _, err = r.get(ctx, a, repo, "manifests", amd64)
		if err != nil {
			return nil, err
		}
		m = manifest{}
		if err := json.Unmarshal(body, &m); err != nil {
			return nil, refuse("image manifest %s: %v", amd64, err)
		}
	}
	if m.Config.Digest == "" {
		return nil, refuse("image manifest of %s has no configuration", digest)
	}
	body, _, err = r.get(ctx, a, repo, "blobs", m.Config.Digest)
	if err != nil {
		return nil, err
	}
	var c struct {
		Config struct {
			// Only the labels of step 2: a map of all labels can need 5 times
			// the bytes of the object, as long as the process runs.
			Labels struct {
				Protocol string `json:"plumbline.h3x.cat/job-protocol"`
				Version  string `json:"plumbline.h3x.cat/renovate-version"`
			} `json:"Labels"`
		} `json:"config"`
	}
	if err := json.Unmarshal(body, &c); err != nil {
		return nil, refuse("image configuration %s: %v", m.Config.Digest, err)
	}
	labels := map[string]string{
		dispatch.LabelJobProtocol: c.Config.Labels.Protocol, dispatch.LabelRenovateVersion: c.Config.Labels.Version,
	}
	for k, v := range labels {
		if len(v) > maxLabelBytes {
			return nil, refuse("image configuration %s: the label %s is longer than %d bytes", m.Config.Digest, k, maxLabelBytes)
		}
	}
	return labels, nil
}

// registryReads is the state of the reads of one image: the bearer token of
// the token service of the registry, and the one buffer for all objects.
type registryReads struct {
	token string
	body  bytes.Buffer
}

// get reads one object of the registry API (kind is "manifests" or "blobs")
// and checks its SHA-256 against digest. It answers a 401 with an anonymous
// token of the realm of the WWW-Authenticate header (the token flow of the
// distribution spec) one time. It returns the body, which is valid until the
// next read, and the media type.
func (r *RegistryImages) get(ctx context.Context, a *registryReads, repo imageRepo, kind, digest string) ([]byte, string, error) {
	if len(digest) != len("sha256:")+2*sha256.Size {
		return nil, "", refuse("registry: an object of the image %s/%s has no sha256 digest", repo.host, repo.name)
	}
	path := kind + "/" + digest
	u := r.scheme + "://" + repo.host + "/v2/" + repo.name + "/" + path
	for try := 0; try < 2; try++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, "", err
		}
		req.Header.Set("Accept", strings.Join([]string{mediaOCIIndex, mediaDockerList, mediaOCIManifest, mediaDockerManifest}, ", "))
		if a.token != "" {
			req.Header.Set("Authorization", "Bearer "+a.token)
		}
		resp, err := r.client.Do(req)
		if err != nil {
			return nil, "", err
		}
		a.body.Reset()
		a.body.Grow(maxRegistryBody + 1 + bytes.MinRead)
		_, rerr := a.body.ReadFrom(io.LimitReader(resp.Body, maxRegistryBody+1))
		_ = resp.Body.Close()
		body := a.body.Bytes()
		if resp.StatusCode == http.StatusUnauthorized && try == 0 {
			if err := r.authenticate(ctx, a, repo, resp.Header.Get("WWW-Authenticate")); err != nil {
				return nil, "", err
			}
			continue
		}
		switch {
		case rerr != nil:
			return nil, "", rerr
		case resp.StatusCode == http.StatusUnauthorized:
			// The anonymous token of the realm does not give the object.
			return nil, "", needsCredentials(repo, "the anonymous token was refused")
		case resp.StatusCode == http.StatusForbidden:
			return nil, "", needsCredentials(repo, "status 403")
		case resp.StatusCode == http.StatusNotFound:
			return nil, "", refuse("registry: %s/%s: not found", repo.name, path)
		case resp.StatusCode != http.StatusOK:
			return nil, "", fmt.Errorf("registry: GET %s/%s: status %d", repo.name, path, resp.StatusCode)
		case len(body) > maxRegistryBody:
			return nil, "", refuse("registry: %s/%s is larger than %d bytes", repo.name, path, maxRegistryBody)
		}
		sum := sha256.Sum256(body)
		if "sha256:"+hex.EncodeToString(sum[:]) != digest {
			return nil, "", refuse("registry: %s/%s does not match its digest", repo.name, path)
		}
		mt, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
		return body, strings.TrimSpace(mt), nil
	}
	return nil, "", needsCredentials(repo, "the anonymous token was refused")
}

// authenticate gets an anonymous pull token from the realm of a challenge
// `Bearer realm="...",service="...",scope="..."`. A challenge of another
// scheme (for example Basic), and a token service that answers 401 or 403,
// mean that the image needs credentials (D-6).
func (r *RegistryImages) authenticate(ctx context.Context, a *registryReads, repo imageRepo, challenge string) error {
	scheme, params, ok := strings.Cut(challenge, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return needsCredentials(repo, "the registry asks for authentication without a bearer challenge")
	}
	p := map[string]string{}
	for _, kv := range splitChallenge(params) {
		k, v, ok := strings.Cut(kv, "=")
		if ok {
			p[strings.ToLower(strings.TrimSpace(k))] = strings.Trim(strings.TrimSpace(v), `"`)
		}
	}
	realm, err := url.Parse(p["realm"])
	if err != nil || (realm.Scheme != "https" && realm.Scheme != r.scheme) || realm.Host == "" {
		return errors.New("registry: the bearer challenge has no valid realm")
	}
	q := realm.Query()
	for _, k := range []string{"service", "scope"} {
		if p[k] != "" {
			q.Set(k, p[k])
		}
	}
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return needsCredentials(repo, fmt.Sprintf("the token service answered %d", resp.StatusCode))
	default:
		return fmt.Errorf("registry: the token service answered %d", resp.StatusCode)
	}
	var t struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxTokenBody)).Decode(&t); err != nil {
		return fmt.Errorf("registry: the token answer: %w", err)
	}
	a.token = t.Token
	if a.token == "" {
		a.token = t.AccessToken
	}
	if a.token == "" {
		return errors.New("registry: the token answer has no token")
	}
	return nil
}

// splitChallenge splits the parameters of a challenge at the commas outside
// quotes.
func splitChallenge(s string) []string {
	var out []string
	quoted, start := false, 0
	for i, c := range s {
		switch c {
		case '"':
			quoted = !quoted
		case ',':
			if !quoted {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}
