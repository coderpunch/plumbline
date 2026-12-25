package ui

import (
	"net/http"
	"time"

	"github.com/coderpunch/plumbline/internal/restapi"
)

// auditRow is one audit row. Details is the JSON text of the details; the
// template writes it as escaped text (Spec 8.7 "Output").
type auditRow struct {
	ID, Actor, ActorKind, Action, Target, Result, Details string
	At                                                    time.Time
}

// auditData is the data of the Audit screen.
type auditData struct {
	Actor, Action, From, To string
	Rows                    []auditRow
	Pager                   Pager
}

// auditTime parses a time filter: RFC 3339, "" for no filter.
func auditTime(v string) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339, v)
}

// adminAudit is GET /ui/admin/audit: the audit log (Spec 8.6 Audit row,
// Spec 7.4 listAuditLog; System) with the filters actor, action, from and
// to as GET query parameters (from and to in RFC 3339; another form gets
// the 400 page) and ui.pageSize rows on each page (M4 Q-62).
func (u *UI) adminAudit(w http.ResponseWriter, r *http.Request, _ Params) {
	qv := r.URL.Query()
	d := auditData{Actor: qv.Get("actor"), Action: qv.Get("action"), From: qv.Get("from"), To: qv.Get("to"), Rows: []auditRow{}}
	from, err1 := auditTime(d.From)
	to, err2 := auditTime(d.To)
	if err1 != nil || err2 != nil {
		u.errorPage(w, r, http.StatusBadRequest)
		return
	}
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	q := restapi.AuditQuery{Actor: d.Actor, Action: d.Action, From: from, To: to, Cursor: cursorOf(r), Limit: u.pageSize()}
	page, err := svc.ListAudit(r.Context(), u.principal(r), q)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	d.Pager = pagerFor(r, page.Next)
	for _, it := range page.Items {
		d.Rows = append(d.Rows, auditRow{
			ID: it.ID, Actor: it.Actor, ActorKind: it.ActorKind, Action: it.Action, Target: str(it.Target),
			Result: it.Result, Details: string(it.Details), At: time.Time(it.At),
		})
	}
	u.render(w, r, http.StatusOK, "admin_audit", Page{Title: "Audit", Data: d})
}
