package ui

import (
	"net/http"
	"net/url"
)

// defaultPageSize is the EE default of ui.pageSize (Spec 8.6 "Settings").
const defaultPageSize = 20

// pageSize is ui.pageSize: the rows of each table with pages (Spec 8.6;
// M4 Q-62). The log viewer has its own page size.
func (u *UI) pageSize() int {
	if n := u.o.Config.UI.PageSize; n > 0 {
		return n
	}
	return defaultPageSize
}

// cursorOf is the cursor of the page: the query parameter cursor, the
// opaque cursor of Spec 7.2 ("" for the first page).
func cursorOf(r *http.Request) string { return r.URL.Query().Get("cursor") }

// Pager holds the links of a table with pages (Spec 8.6: a "Next" link and a
// "First" link, no total count). First is "" on the first page, Next is ""
// on the last page.
type Pager struct {
	First, Next string
}

// pagerFor returns the links of the page of r when the service gave the
// cursor next ("" on the last page). The links keep the other query
// parameters (the filters), without the result value of an action.
func pagerFor(r *http.Request, next string) Pager {
	q := r.URL.Query()
	q.Del("result")
	link := func(cursor string) string {
		v := url.Values{}
		for k, vs := range q {
			v[k] = vs
		}
		v.Del("cursor")
		if cursor != "" {
			v.Set("cursor", cursor)
		}
		if len(v) == 0 {
			return r.URL.EscapedPath()
		}
		return r.URL.EscapedPath() + "?" + v.Encode()
	}
	var p Pager
	if q.Get("cursor") != "" {
		p.First = link("")
	}
	if next != "" {
		p.Next = link(next)
	}
	return p
}

// resultText returns the text of the result value of an action (Spec 8.6
// Post/Redirect/Get: "a result value from a fixed list in the query"), or
// "" for no value or a value that allowed does not list. The page never
// shows the query value itself.
func resultText(r *http.Request, allowed map[string]string) string {
	return allowed[r.URL.Query().Get("result")]
}
