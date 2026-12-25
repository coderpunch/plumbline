package main

// The mode mend (`fakes mend [flags]`) serves the fake Mend server of
// internal/testfake/mend on one TLS listener, for ET-14 on h3xinfra (Spec
// 13.1.3 "Fake Mend server", Spec 12.6.5 the ET-14 window; M5 Q-102: a mode
// of this test-only image, never pushed by the release workflow). The
// certificate comes from files, in the ET-14 window a certificate of the
// internal CA issuer, so depot-http trusts it through its client HTTPS `ca`
// (Spec 11.8). Besides the two Merge Confidence paths, the listener serves
// the control views of the test under /_fake/:
//
//	GET  /_fake/requests  the recorded requests; Authorization shows only
//	                      "<scheme> sha256:<hex>" of the credential
//	POST /_fake/reset     forget the recorded requests (the programmed answers
//	                      stay; PUT /_fake/answers {} clears them)
//	GET  /_fake/answers   the programmed answers
//	PUT  /_fake/answers   replace them: JSON {"<path below base>": Answer}
//
// depot-http forwards only the two paths of Spec 6.12, so a job never reaches
// /_fake/.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/coderpunch/plumbline/internal/testfake/mend"
)

// runMend is the mode mend. It returns only on a listener error.
func runMend(args []string) error {
	fs := flag.NewFlagSet("mend", flag.ContinueOnError)
	addr := fs.String("addr", ":8443", "listen address (TLS)")
	certFile := fs.String("cert", "/etc/fakes/tls/tls.crt", "TLS certificate")
	keyFile := fs.String("key", "/etc/fakes/tls/tls.key", "TLS key")
	base := fs.String("base", "/", "base path of the Merge Confidence API, as in depot.mergeConfidence.upstream")
	answers := fs.String("answers", "", "optional JSON file {\"<path below base>\": Answer} with the answers at the start")
	if err := fs.Parse(args); err != nil {
		return err
	}
	s := mend.New(*base)
	if *answers != "" {
		data, err := os.ReadFile(*answers)
		if err != nil {
			return fmt.Errorf("reading %s: %w", *answers, err)
		}
		m, err := decodeAnswers(bytes.NewReader(data))
		if err != nil {
			return fmt.Errorf("%s: %w", *answers, err)
		}
		s.SetAll(m)
	}
	srv := &http.Server{Addr: *addr, Handler: mendHandler(s), ReadHeaderTimeout: 10 * time.Second}
	log.Printf("fake Mend server, base path %s, on %s", s.Base(), *addr)
	return srv.ListenAndServeTLS(*certFile, *keyFile)
}

// decodeAnswers reads a JSON object of answers with no unknown field.
func decodeAnswers(r io.Reader) (map[string]mend.Answer, error) {
	var m map[string]mend.Answer
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("invalid answers: %w", err)
	}
	return m, nil
}

// mendHandler routes /_fake/ to the control views and every other path to
// the fake. GET /_fake/requests replaces each credential by its SHA-256, so
// the Mend key of the window never leaves the stub Pod (Spec 11.12: never
// log the key); ET-14 compares the hash with the one of the placeholder.
func mendHandler(s *mend.Server) http.Handler {
	admin := s.AdminHandler()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_fake/requests", func(w http.ResponseWriter, _ *http.Request) {
		reqs := s.Requests()
		for i := range reqs {
			reqs[i].Header = reqs[i].Header.Clone()
			for j, v := range reqs[i].Header.Values("Authorization") {
				reqs[i].Header["Authorization"][j] = CredentialHash(v)
			}
		}
		writeJSON(w, reqs)
	})
	mux.Handle("/_fake/", admin)
	mux.Handle("/", s)
	return mux
}

// CredentialHash turns an Authorization value "<scheme> <credential>" into
// "<scheme> sha256:<hex of the credential>". A value without a space is
// hashed whole, with the scheme "-".
func CredentialHash(v string) string {
	scheme, cred, ok := strings.Cut(v, " ")
	if !ok {
		scheme, cred = "-", v
	}
	sum := sha256.Sum256([]byte(cred))
	return scheme + " sha256:" + hex.EncodeToString(sum[:])
}
