// Command fakes serves the two outside services of the kind tests of
// Spec 13.2 (KT-01, KT-03, KT-04, KT-07) inside the cluster. Test only; it is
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
package main

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	fake "github.com/coderpunch/plumbline/internal/testfake/github"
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
	cfgFile := flag.String("config", "/etc/fakes/github/config.json", "installations (JSON of testfake/github.Config)")
	keyFile := flag.String("key", "/etc/fakes/app/private-key.pem", "App private key (PEM)")
	certFile := flag.String("cert", "/etc/fakes/tls/tls.crt", "TLS certificate for both listeners")
	tlsKeyFile := flag.String("tlskey", "/etc/fakes/tls/tls.key", "TLS key")
	addr := flag.String("addr", ":8443", "listen address of the GitHub API")
	regAddr := flag.String("registry-addr", ":9443", "listen address of the registry")
	regDir := flag.String("registry-dir", "/etc/fakes/registry", "directory with the registry objects, one file per sha256 hex digest")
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
	mux.Handle("/", s.Config.Handler)

	errc := make(chan error, 2)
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
	log.Fatal(<-errc)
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
