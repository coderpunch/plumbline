// Command fakes serves the outside services of the kind tests of Spec 13.2
// (KT-01, KT-03, KT-04, KT-07 and, from M4, KT-05 and ST-06) inside the
// cluster. Test only; it is
// not part of a release image.
//
//  1. The fake GitHub API of internal/testfake/github. That package has no
//     server main: it starts an httptest server on the loopback address for
//     one Go test. This command builds the same fake, replaces its random App
//     key with the key of the test Secret, and serves its handler on a TLS
//     listener. The controller reaches it as platform.endpoint.
//  2. A read-only registry for the image check of Spec 5.3.2. The
//     controller reads ghcr.io/coderpunch/plumbline-job; the cluster DNS of
//     the test sends ghcr.io to this listener. It serves the index, the
//     manifests and the image configurations that setup.sh copied out of the
//     `docker save` archive of the stub image, by digest. The layers are not
//     served: kind loads the image into the node from the same archive.
//
// Besides the GitHub routes, the first listener serves read-only views of the
// records under /_fake/ for the tests: mints, revoked, requests and
// token?value=<token>.
//
// M4 (KT-05, ST-06): ui.go adds three more TLS listeners with the
// certificate of -ui-cert: the test OIDC provider, the OAuth web flow of the
// fake GitHub (platform.webUrl) and the fake gateway in front of the release
// plumbline-gw, and their control views under /_fake/ of the first listener.
//
// SP-16 needs a repository that App Sync adds later. The fake of
// internal/testfake/github has a fixed set of repositories. Thus the flag
// -hidden names repositories of the configuration that the GitHub routes hide
// at the start: the repository list of an installation omits them, the
// installation of such a repository is 404, and a mint for it is 422 (the
// answers of GitHub for a repository that the installation does not have).
// POST /_fake/reveal?repo=<owner/name> adds one to the installation.
//
// M5 (ET-14, M5 Q-102): `fakes mend [flags]` runs only the fake Mend server
// of internal/testfake/mend on a TLS listener (mend.go).
package main

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	fake "github.com/coderpunch/plumbline/internal/testfake/github"
	oidcfake "github.com/coderpunch/plumbline/internal/testfake/oidc"
)

// tb is the testing.TB that fake.New needs outside a Go test. The embedded
// nil interface supplies the private method; New calls only the methods
// below.
type tb struct{ testing.TB }

func (tb) Helper()                         {}
func (tb) Cleanup(func())                  {}
func (tb) Fatal(args ...any)               { log.Fatal(args...) }
func (tb) Fatalf(format string, a ...any)  { log.Fatalf(format, a...) }
func (tb) Logf(format string, args ...any) { log.Printf(format, args...) }

func main() {
	// M5 (ET-14): the mode mend serves only the fake Mend server (mend.go).
	if len(os.Args) > 1 && os.Args[1] == "mend" {
		log.Fatal(runMend(os.Args[2:]))
	}
	cfgFile := flag.String("config", "/etc/fakes/github/config.json", "installations (JSON of testfake/github.Config)")
	keyFile := flag.String("key", "/etc/fakes/app/private-key.pem", "App private key (PEM)")
	certFile := flag.String("cert", "/etc/fakes/tls/tls.crt", "TLS certificate for both listeners")
	tlsKeyFile := flag.String("tlskey", "/etc/fakes/tls/tls.key", "TLS key")
	addr := flag.String("addr", ":8443", "listen address of the GitHub API")
	regAddr := flag.String("registry-addr", ":9443", "listen address of the registry")
	regDir := flag.String("registry-dir", "/etc/fakes/registry", "directory with the registry objects, one file per sha256 hex digest")
	hiddenList := flag.String("hidden", "", "comma-separated repositories (owner/name) that the installations do not have until POST /_fake/reveal")
	uiCert := flag.String("ui-cert", "/etc/fakes/ui-tls/tls.crt", "TLS certificate of the OIDC, OAuth and gateway listeners")
	uiKey := flag.String("ui-key", "/etc/fakes/ui-tls/tls.key", "TLS key of the OIDC, OAuth and gateway listeners")
	oidcAddr := flag.String("oidc-addr", ":8444", "listen address of the test OIDC provider")
	oidcIssuer := flag.String("oidc-issuer", "https://fake-oidc.kt-infra.svc:38444/realms/kt", "issuer URL of the test OIDC provider")
	oidcClientID := flag.String("oidc-client-id", "plumbline", "client ID of the test OIDC provider")
	oidcSecretFile := flag.String("oidc-client-secret-file", "/etc/fakes/ui/oidc-client-secret", "client secret of the test OIDC provider")
	oauthAddr := flag.String("oauth-addr", ":8445", "listen address of the GitHub OAuth web flow (platform.webUrl)")
	oauthClientID := flag.String("oauth-client-id", "Iv1.kt-ui-client", "client ID of the GitHub OAuth web flow")
	oauthSecretFile := flag.String("oauth-client-secret-file", "/etc/fakes/ui/github-client-secret", "client secret of the GitHub OAuth web flow")
	oauthExpiresIn := flag.Duration("oauth-expires-in", 8*time.Hour, "lifetime of a GitHub user token (0: no expiry)")
	gwAddr := flag.String("gateway-addr", ":8446", "listen address of the fake gateway")
	gwPublic := flag.String("gateway-public-url", "https://fake-gateway.kt-infra.svc:38446", "origin of the fake gateway for the browser")
	gwUpstream := flag.String("gateway-upstream", "http://plumbline-api.plumbline-gw.svc:8080", "the api role behind the fake gateway")
	gwHeader := flag.String("gateway-header", "X-Oidc-Id-Token", "the ID token header (ui.gateway.idTokenHeader)")
	flag.Parse()

	var cfg fake.Config
	data, err := os.ReadFile(*cfgFile)
	if err != nil {
		log.Fatalf("reading %s: %v", *cfgFile, err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		log.Fatalf("parsing %s: %v", *cfgFile, err)
	}
	key, keyPEM, err := readKey(*keyFile)
	if err != nil {
		log.Fatalf("reading %s: %v", *keyFile, err)
	}

	s := fake.New(tb{}, cfg)
	// The fake checks each App JWT with s.Key; the controller signs with the
	// key of the Secret plumbline-github-app.
	s.Key, s.KeyPEM = key, keyPEM

	mux := http.NewServeMux()
	mux.HandleFunc("GET /_fake/mints", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, s.Mints()) })
	mux.HandleFunc("GET /_fake/revoked", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, s.Revoked()) })
	mux.HandleFunc("GET /_fake/requests", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, s.Requests()) })
	mux.HandleFunc("GET /_fake/token", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]bool{"valid": s.TokenValid(r.URL.Query().Get("value"))})
	})
	h := newHider(*hiddenList)
	mux.HandleFunc("POST /_fake/reveal", func(w http.ResponseWriter, r *http.Request) {
		if !h.reveal(r.URL.Query().Get("repo")) {
			http.Error(w, "not a hidden repository", http.StatusNotFound)
			return
		}
		log.Printf("revealed the repository %s", r.URL.Query().Get("repo"))
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /_fake/hidden", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, h.list()) })
	mux.Handle("/", h.wrap(s.Config.Handler))

	// M4: the UI fakes (ui.go).
	oidcSecret, err := readSecret(*oidcSecretFile)
	if err != nil {
		log.Fatalf("reading %s: %v", *oidcSecretFile, err)
	}
	oauthSecret, err := readSecret(*oauthSecretFile)
	if err != nil {
		log.Fatalf("reading %s: %v", *oauthSecretFile, err)
	}
	idp, err := oidcfake.New(oidcfake.Config{Issuer: *oidcIssuer, ClientID: *oidcClientID, ClientSecret: oidcSecret,
		// Plumbline sends a PKCE challenge in the mode oidc (Spec 8.5); so
		// does the fake gateway.
		RequirePKCE: true})
	if err != nil {
		log.Fatal(err)
	}
	oauth := s.NewOAuth(fake.OAuthConfig{ClientID: *oauthClientID, ClientSecret: oauthSecret, ExpiresIn: *oauthExpiresIn})
	gw, err := newGateway(idp, *gwPublic, *gwUpstream, *gwHeader)
	if err != nil {
		log.Fatal(err)
	}
	uiAdmin(mux, idp, oauth, gw)

	errc := make(chan error, 5)
	go func() {
		srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		log.Printf("fake GitHub App %d (%s) on %s", s.AppID(), s.BotLogin(), *addr)
		errc <- srv.ListenAndServeTLS(*certFile, *tlsKeyFile)
	}()
	go func() {
		srv := &http.Server{Addr: *regAddr, Handler: registry(*regDir), ReadHeaderTimeout: 10 * time.Second}
		log.Printf("registry objects of %s on %s", *regDir, *regAddr)
		errc <- srv.ListenAndServeTLS(*certFile, *tlsKeyFile)
	}()
	for _, l := range []struct {
		name, addr string
		h          http.Handler
	}{
		{"test OIDC provider " + *oidcIssuer, *oidcAddr, idp},
		{"GitHub OAuth web flow", *oauthAddr, oauth},
		{"fake gateway " + *gwPublic + " -> " + *gwUpstream, *gwAddr, gw},
	} {
		go func() {
			srv := &http.Server{Addr: l.addr, Handler: l.h, ReadHeaderTimeout: 10 * time.Second}
			log.Printf("%s on %s", l.name, l.addr)
			errc <- srv.ListenAndServeTLS(*uiCert, *uiKey)
		}()
	}
	log.Fatal(<-errc)
}

// readSecret reads a secret file without the line end. It never logs the
// value.
func readSecret(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(b))
	if v == "" {
		return "", errors.New("the file is empty")
	}
	return v, nil
}

// hider hides the repositories of -hidden from the GitHub routes until a
// test reveals them (SP-16). Names compare without case, as on GitHub.
type hider struct {
	mu     sync.Mutex
	hidden map[string]bool // lower-case owner/name
}

func newHider(list string) *hider {
	h := &hider{hidden: map[string]bool{}}
	for _, n := range strings.Split(list, ",") {
		if n = strings.ToLower(strings.TrimSpace(n)); n != "" {
			h.hidden[n] = true
		}
	}
	return h
}

func (h *hider) reveal(full string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	full = strings.ToLower(full)
	ok := h.hidden[full]
	delete(h.hidden, full)
	return ok
}

func (h *hider) list() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.hidden))
	for n := range h.hidden {
		out = append(out, n)
	}
	return out
}

func (h *hider) isHidden(full string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hidden[strings.ToLower(full)]
}

// hiddenName reports whether a repository name without the owner (the form
// of a mint body) is the name of a hidden repository.
func (h *hider) hiddenName(name string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for full := range h.hidden {
		if _, n, _ := strings.Cut(full, "/"); n == strings.ToLower(name) {
			return true
		}
	}
	return false
}

// mintPath and installationPath are the GitHub routes that name a repository.
var (
	mintPath         = regexp.MustCompile(`^/app/installations/[0-9]+/access_tokens$`)
	installationPath = regexp.MustCompile(`^/repos/([^/]+/[^/]+)/installation$`)
)

func (h *hider) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/installation/repositories":
			h.listRepositories(next, w, r)
			return
		case r.Method == http.MethodGet && installationPath.MatchString(r.URL.Path):
			if h.isHidden(installationPath.FindStringSubmatch(r.URL.Path)[1]) {
				writeMessage(w, http.StatusNotFound, "Not Found")
				return
			}
		case r.Method == http.MethodPost && mintPath.MatchString(r.URL.Path):
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				writeMessage(w, http.StatusBadRequest, "read error")
				return
			}
			var body struct {
				Repositories []string `json:"repositories"`
			}
			// The fake checks the body itself; only the names matter here.
			_ = json.Unmarshal(raw, &body)
			for _, n := range body.Repositories {
				if h.hiddenName(n) {
					writeMessage(w, http.StatusUnprocessableEntity,
						"There is at least one repository that does not exist or is not accessible to the parent installation.")
					return
				}
			}
			r.Body = io.NopCloser(strings.NewReader(string(raw)))
		}
		next.ServeHTTP(w, r)
	})
}

// listRepositories removes the hidden repositories from the answer of GET
// /installation/repositories.
//
// Design choice: the kind installation has fewer repositories than one page
// of the controller (per_page=100), so total_count drops by the number of
// repositories removed from this page.
func (h *hider) listRepositories(next http.Handler, w http.ResponseWriter, r *http.Request) {
	rec := httptest.NewRecorder()
	next.ServeHTTP(rec, r)
	var body map[string]json.RawMessage
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
		return
	}
	var repos []json.RawMessage
	var total int
	_ = json.Unmarshal(body["repositories"], &repos)
	_ = json.Unmarshal(body["total_count"], &total)
	kept := make([]json.RawMessage, 0, len(repos))
	for _, raw := range repos {
		var rp struct {
			FullName string `json:"full_name"`
		}
		if json.Unmarshal(raw, &rp) == nil && h.isHidden(rp.FullName) {
			total--
			continue
		}
		kept = append(kept, raw)
	}
	body["repositories"], _ = json.Marshal(kept)
	body["total_count"], _ = json.Marshal(total)
	for k, v := range rec.Header() {
		if k != "Content-Length" {
			w.Header()[k] = v
		}
	}
	writeJSON(w, body)
}

func writeMessage(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": msg})
}

// registryPath is /v2/<name>/(manifests|blobs)/sha256:<hex>.
var registryPath = regexp.MustCompile(`^/v2/([a-z0-9._/-]+)/(manifests|blobs)/sha256:([0-9a-f]{64})$`)

// registry serves the objects of dir anonymously (distribution spec: GET
// /v2/ answers 200 without a challenge).
func registry(dir string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "read-only", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path == "/v2/" {
			w.WriteHeader(http.StatusOK)
			return
		}
		m := registryPath.FindStringSubmatch(r.URL.Path)
		if m == nil {
			http.NotFound(w, r)
			return
		}
		body, err := os.ReadFile(filepath.Join(dir, m[3]))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		ct := "application/octet-stream"
		if m[2] == "manifests" {
			var v struct {
				MediaType string `json:"mediaType"`
			}
			if json.Unmarshal(body, &v) == nil && v.MediaType != "" {
				ct = v.MediaType
			}
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Docker-Content-Digest", "sha256:"+m[3])
		_, _ = w.Write(body)
	})
}

func readKey(path string) (*rsa.PrivateKey, []byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, nil, errors.New("no PEM block")
	}
	if k, err := x509.ParsePKCS1PrivateKey(blk.Bytes); err == nil {
		return k, b, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, nil, err
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, nil, fmt.Errorf("the key is %T, not RSA", k)
	}
	return rk, b, nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
