package ui

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// Spec 8.6 "Technology": a static file has a content hash in its name
// (SHA-256, the first 8 hexadecimal characters; M4 plan Section 1.5 item
// 3; `printf 'body{}' | sha256sum` starts with 7c98040a); a change of the content changes the name; two files with one name
// and an extension without a Content-Type fail.
func TestAssets(t *testing.T) {
	a := fstest.MapFS{
		"css/app.css":     {Data: []byte("body{}")},
		"js/theme.js":     {Data: []byte("x")},
		"img/icon.svg":    {Data: []byte("<svg/>")},
		"img/logo.png":    {Data: []byte{0x89}},
		"js/livelog.js":   {Data: []byte("y")},
		"css/print.woff2": {Data: []byte("z")},
	}
	s, err := loadAssets(a)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.hashed["app.css"]; got != "app.7c98040a.css" {
		t.Errorf("hashed app.css = %q", got)
	}
	b := fstest.MapFS{"css/app.css": {Data: []byte("body{color:red}")}}
	s2, err := loadAssets(b)
	if err != nil {
		t.Fatal(err)
	}
	if s2.hashed["app.css"] == s.hashed["app.css"] {
		t.Error("a change of the content keeps the name")
	}
	for name, fsys := range map[string]fstest.MapFS{
		"duplicate name": {"css/a.css": {Data: []byte("1")}, "other/a.css": {Data: []byte("2")}},
		"no type":        {"js/a.ts": {Data: []byte("1")}},
	} {
		if _, err := loadAssets(fsys); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// The embedded files: every name has the form <stem>.<8 hex>.<ext>.
	emb, err := assets()
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`^[a-z0-9-]+\.[0-9a-f]{8}\.(css|js|svg|png|woff2)$`)
	for _, want := range []string{"app.css", "icon.svg", "theme-init.js", "theme.js"} {
		if h, ok := emb.hashed[want]; !ok || !re.MatchString(h) {
			t.Errorf("embedded %s: %q", want, h)
		}
	}
}

// Spec 8.6 "Technology" and Spec 8.7 (supports ST-06): GET and HEAD of a
// static file with its exact hashed name give the fixed Content-Type and
// Cache-Control: public, max-age=31536000, immutable, without a session
// (no Auth); an unknown name, also the name without the hash, gets 404
// with Cache-Control: no-store. The security headers are on both.
func TestStaticHandler(t *testing.T) {
	h, _, _ := newUI(t, Options{})
	css, err := assetURL("app.css")
	if err != nil {
		t.Fatal(err)
	}
	js, _ := assetURL("theme.js")
	emb, _ := assets()
	for _, tc := range []struct {
		method, path string
		code         int
		ctype, cache string
		body         bool
	}{
		{http.MethodGet, css, http.StatusOK, "text/css; charset=utf-8", immutable, true},
		{http.MethodHead, css, http.StatusOK, "text/css; charset=utf-8", immutable, false},
		{http.MethodGet, js, http.StatusOK, "text/javascript; charset=utf-8", immutable, true},
		{http.MethodGet, "/ui/static/app.css", http.StatusNotFound, "text/html; charset=utf-8", "no-store", true},
		{http.MethodGet, "/ui/static/app.00000000.css", http.StatusNotFound, "text/html; charset=utf-8", "no-store", true},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		hd := w.Header()
		if w.Code != tc.code || hd.Get("Content-Type") != tc.ctype || hd.Get("Cache-Control") != tc.cache {
			t.Errorf("%s %s: %d %q %q", tc.method, tc.path, w.Code, hd.Get("Content-Type"), hd.Get("Cache-Control"))
		}
		if hd.Get("Content-Security-Policy") == "" || hd.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s %s: no security headers", tc.method, tc.path)
		}
		if got := w.Body.Len() > 0; got != tc.body {
			t.Errorf("%s %s: body %v, want %v", tc.method, tc.path, got, tc.body)
		}
		if tc.code == http.StatusOK {
			f := emb.files[strings.TrimPrefix(tc.path, staticPrefix)]
			if hd.Get("Content-Length") != strconv.Itoa(len(f.body)) {
				t.Errorf("%s %s: Content-Length %q", tc.method, tc.path, hd.Get("Content-Length"))
			}
		}
	}
}
