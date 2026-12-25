package ui

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"sync"
)

// staticFS holds the static files of the UI (Spec 8.6 "Technology"): the
// style sheet, the images and the JavaScript that tsc compiles from
// web/ui/src. The binary embeds them, so the UI loads nothing from a CDN.
//
//go:embed static
var staticFS embed.FS

// staticPrefix is the path of the static files (Spec 8.6).
const staticPrefix = "/ui/static/"

// contentTypes is the fixed Content-Type of each file extension of the
// static files. A file with another extension fails the start (loadAssets)
// and the test TestAssets.
var contentTypes = map[string]string{
	".css":   "text/css; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".woff2": "font/woff2",
}

// asset is one static file under its hashed name.
type asset struct {
	body        []byte
	contentType string
}

// assetSet maps the logical names (the base name, for example app.css) to
// the hashed names, and the hashed names to the files.
type assetSet struct {
	hashed map[string]string // app.css -> app.3f9c0a7e.css
	files  map[string]asset  // app.3f9c0a7e.css -> file
}

// hashedName is the name of a static file with its content hash (Spec 8.6:
// "Static files have a content hash in the name, for example
// /ui/static/app.3f9c0a7e.js"): the first 8 hexadecimal characters of the
// SHA-256 of the content before the extension.
//
// Design choice: M4 plan Section 1.5 item 3 (8 hex characters of SHA-256).
func hashedName(name string, body []byte) string {
	sum := sha256.Sum256(body)
	ext := path.Ext(name)
	return strings.TrimSuffix(name, ext) + "." + hex.EncodeToString(sum[:4]) + ext
}

// loadAssets reads the embedded static files. The logical name of a file is
// its base name, so two files with one base name are an error, as is an
// extension without a Content-Type.
func loadAssets(fsys fs.FS) (*assetSet, error) {
	s := &assetSet{hashed: map[string]string{}, files: map[string]asset{}}
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name := path.Base(p)
		ct, ok := contentTypes[path.Ext(name)]
		if !ok {
			return fmt.Errorf("static file %s: no Content-Type for its extension", p)
		}
		if _, dup := s.hashed[name]; dup {
			return fmt.Errorf("static file %s: the name %s is there twice", p, name)
		}
		body, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		h := hashedName(name, body)
		s.hashed[name] = h
		s.files[h] = asset{body: body, contentType: ct}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s, nil
}

// assets are the static files of the binary, read once.
var assets = sync.OnceValues(func() (*assetSet, error) {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, err
	}
	return loadAssets(sub)
})

// assetURL is the template function asset: the URL of a static file by its
// logical name ({{asset "app.css"}}). An unknown name is a template error,
// so the template test finds it.
func assetURL(name string) (string, error) {
	s, err := assets()
	if err != nil {
		return "", err
	}
	h, ok := s.hashed[name]
	if !ok {
		return "", fmt.Errorf("ui: no static file %q", name)
	}
	return staticPrefix + h, nil
}
