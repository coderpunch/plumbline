package ui

import (
	"bytes"
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

//go:embed templates/*.html
var templateFS embed.FS

// layoutName is the layout of every page (M4 plan Section 2.6): it has the
// blocks title, head, main, footer and scripts.
const layoutName = "layout"

// pages are the parsed templates: each page file is parsed over a clone of
// the layout, by its name without .html.
type pages struct {
	byName map[string]*template.Template
}

// funcs are the template functions of every page:
//   - asset: the URL of a static file with its content hash (Spec 8.6),
//     for example {{asset "app.css"}};
//   - utc: a time in UTC as RFC 3339 text for a <time datetime> element
//     (Spec 8.6: "It shows each time in UTC as RFC 3339 text in a <time
//     datetime> element").
var funcs = template.FuncMap{
	"asset": assetURL,
	"utc":   utc,
}

// utc formats t in UTC as RFC 3339 ("" for the zero time).
func utc(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// parsePages parses the layout and every page of templates/.
func parsePages() (*pages, error) {
	base, err := template.New(layoutName).Funcs(funcs).ParseFS(templateFS, "templates/"+layoutName+".html")
	if err != nil {
		return nil, err
	}
	files, err := fs.Glob(templateFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	p := &pages{byName: map[string]*template.Template{layoutName: base}}
	for _, f := range files {
		name := strings.TrimSuffix(path.Base(f), ".html")
		if name == layoutName {
			continue
		}
		c, err := base.Clone()
		if err != nil {
			return nil, err
		}
		if _, err := c.ParseFS(templateFS, f); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		p.byName[name] = c
	}
	return p, nil
}

// parsedPages are the templates of the binary, parsed once (the UI handler
// and ErrorPage share them).
var parsedPages = sync.OnceValues(parsePages)

// renderer writes the pages. ErrorPage uses it without a UI.
type renderer struct {
	pages   *pages
	version string
	gateway bool // ui.signInModes is [gateway]: the 401 page has a reload link
	log     *slog.Logger
}

func newRenderer(cfg *config.Config, version string, log *slog.Logger) (*renderer, error) {
	p, err := parsedPages()
	if err != nil {
		return nil, err
	}
	return &renderer{pages: p, version: version, gateway: slices.Contains(cfg.UI.SignInModes, modeGateway), log: log}, nil
}

// execute writes the page name with status. It executes into a buffer
// first, so a template error gives a plain 500 and never a half page.
func (rd *renderer) execute(w http.ResponseWriter, r *http.Request, status int, name string, data Page) {
	if data.Version == "" {
		data.Version = rd.version
	}
	t, ok := rd.pages.byName[name]
	var buf bytes.Buffer
	err := fmt.Errorf("ui: no template %q", name)
	if ok {
		err = t.ExecuteTemplate(&buf, layoutName+".html", data)
	}
	if err != nil {
		rd.log.Error("ui template failed", logAttrs(w, r, "template", name, "error", err.Error())...)
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

// render writes the page name with status. It fills the common fields of
// the layout that data leaves empty: the version, the CSRF token of the
// session (Spec 8.7: the meta tag and the _csrf field of the forms), the
// session with the avatar of its user (Spec 8.6 rules, EE-192) and the
// navigation by the grants of the principal.
func (u *UI) render(w http.ResponseWriter, r *http.Request, status int, name string, data Page) {
	if u.o.Auth != nil {
		ctx := r.Context()
		if data.CSRFToken == "" {
			data.CSRFToken = u.o.Auth.CSRFTokenFrom(ctx)
		}
		if data.Session == nil {
			data.Session = u.o.Auth.SessionFrom(ctx)
		}
		if data.UserAvatar == nil && data.Session != nil {
			a := u.userAvatar(data.Session)
			data.UserAvatar = &a
		}
		if data.Nav == nil && data.Session != nil {
			data.Nav = navFor(u.o.Auth.PrincipalFrom(ctx), u.knownScope(r), r.URL.Path)
		}
	}
	u.rd.execute(w, r, status, name, data)
}

// principal is the principal of the session of the request, or nil.
func (u *UI) principal(r *http.Request) *auth.Principal {
	if u.o.Auth == nil {
		return nil
	}
	return u.o.Auth.PrincipalFrom(r.Context())
}

// session is the session of the request, or nil.
func (u *UI) session(r *http.Request) *auth.Session {
	if u.o.Auth == nil {
		return nil
	}
	return u.o.Auth.SessionFrom(r.Context())
}
