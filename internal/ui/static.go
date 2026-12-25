package ui

import (
	"net/http"
	"strconv"
)

// immutable is the Cache-Control of a static file (Spec 8.6 "Technology").
const immutable = "public, max-age=31536000, immutable"

// static is GET and HEAD /ui/static/{name}: the static files (Spec 8.6
// "Technology"). The name is the exact hashed name; the file has its
// Content-Type from a fixed list and Cache-Control: public,
// max-age=31536000, immutable. It needs no session in any mode (Spec 8.5;
// the Auth middleware lets it through). An unknown name gets the 404 page
// with Cache-Control: no-store, so a page of a new release that misses a
// file on an old replica during a rolling update is fixed by a reload.
func (u *UI) static(w http.ResponseWriter, r *http.Request, ps Params) {
	s, err := assets()
	if err != nil {
		u.fail(w, r, err)
		return
	}
	a, ok := s.files[ps["name"]]
	if !ok {
		u.errorPage(w, r, http.StatusNotFound)
		return
	}
	h := w.Header()
	h.Set("Content-Type", a.contentType)
	h.Set("Cache-Control", immutable)
	h.Set("Content-Length", strconv.Itoa(len(a.body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(a.body)
	}
}
