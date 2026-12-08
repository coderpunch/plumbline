package ui

import (
	"encoding/base64"
	"net/http"
	"time"
)

// sessionRow is one active session of the Sessions screen.
type sessionRow struct {
	Subject, Name, Mode, DeletePath  string
	CreatedAt, LastSeenAt, ExpiresAt time.Time
}

// sessionsData is the data of the Sessions screen.
type sessionsData struct {
	Rows  []sessionRow
	Pager Pager
}

// sessionsResults are the result values of the session delete.
var sessionsResults = map[string]string{"deleted": "The session is deleted."}

const sessionsPath = "/ui/admin/sessions"

// adminSessions is GET /ui/admin/sessions: the active sessions with the
// subject, the mode, the creation and the last request (Spec 8.6 Sessions
// row; System), ui.pageSize rows on each page (M4 Q-62), and a delete form
// for each. The handle of the action is the base64url form of id_hash
// (unpadded, as uiauth.Handle), never the cookie value (Spec 8.6).
func (u *UI) adminSessions(w http.ResponseWriter, r *http.Request, _ Params) {
	if u.o.Auth == nil {
		u.fail(w, r, errNoAuth)
		return
	}
	list, next, err := u.o.Auth.ListSessions(r.Context(), cursorOf(r), u.pageSize())
	if err != nil {
		u.fail(w, r, err)
		return
	}
	d := sessionsData{Rows: []sessionRow{}, Pager: pagerFor(r, next)}
	for _, s := range list {
		d.Rows = append(d.Rows, sessionRow{
			Subject: s.Subject, Name: s.DisplayName, Mode: s.Mode,
			DeletePath: sessionsPath + "/" + base64.RawURLEncoding.EncodeToString(s.IDHash) + "/delete",
			CreatedAt:  s.CreatedAt, LastSeenAt: s.LastSeenAt, ExpiresAt: s.ExpiresAt,
		})
	}
	u.render(w, r, http.StatusOK, "admin_sessions", Page{Title: "Sessions", Flash: resultText(r, sessionsResults), Data: d})
}

// deleteSession is POST /ui/admin/sessions/{handle}/delete: the delete of a
// session (Spec 8.5, Spec 8.6; System). The uiauth service checks the
// grant and writes the session.delete audit row (Spec 8.3): a caller
// without system gets the 403 page, a handle without a row the 404 page.
func (u *UI) deleteSession(w http.ResponseWriter, r *http.Request, ps Params) {
	handle, ok := param(ps, "handle")
	if !ok {
		u.errorPage(w, r, http.StatusNotFound)
		return
	}
	if _, err := postForm(r); err != nil {
		u.failForm(w, r, err)
		return
	}
	if u.o.Auth == nil {
		u.fail(w, r, errNoAuth)
		return
	}
	if err := u.o.Auth.DeleteSession(r.Context(), u.principal(r), handle); err != nil {
		u.fail(w, r, err)
		return
	}
	seeOther(w, r, sessionsPath, "deleted")
}
