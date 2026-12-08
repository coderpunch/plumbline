package ui

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coderpunch/plumbline/internal/restapi"
)

// keyRow is one API key of the API keys screen, without a secret (Spec 8.6
// API keys row: "Keys without secrets").
type keyRow struct {
	ID, Name, CreatedBy, RevokePath  string
	Scopes                           []string
	CreatedAt, ExpiresAt, LastUsedAt time.Time
	Revoked                          bool
	RevokedAt                        time.Time
}

// keysData is the data of the API keys screen.
type keysData struct {
	Keys []keyRow
}

// keyCreatedData is the data of the answer page of the key create: the key
// with its secret, shown this one time (Spec 8.3, Spec 8.6).
type keyCreatedData struct {
	Key    keyRow
	Secret string
}

// keysResults are the result values of the key actions.
var keysResults = map[string]string{"revoked": "The API key is revoked."}

const keysPath = "/ui/admin/api-keys"

// keyRowOf returns the row of k.
func keyRowOf(k restapi.APIKey) keyRow {
	return keyRow{
		ID: k.ID, Name: k.Name, CreatedBy: k.CreatedBy, RevokePath: keysPath + "/" + url.PathEscape(k.ID) + "/revoke", Scopes: k.Scopes,
		CreatedAt: time.Time(k.CreatedAt), ExpiresAt: time.Time(k.ExpiresAt), LastUsedAt: tm(k.LastUsedAt),
		Revoked: k.RevokedAt != nil, RevokedAt: tm(k.RevokedAt),
	}
}

// adminKeys is GET /ui/admin/api-keys: the API keys without secrets and
// the forms of create and revoke (Spec 8.6 API keys row, Spec 8.3; System).
func (u *UI) adminKeys(w http.ResponseWriter, r *http.Request, _ Params) {
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	keys, err := svc.ListAPIKeys(r.Context(), u.principal(r))
	if err != nil {
		u.fail(w, r, err)
		return
	}
	d := keysData{Keys: []keyRow{}}
	for _, k := range keys {
		d.Keys = append(d.Keys, keyRowOf(k))
	}
	u.render(w, r, http.StatusOK, "admin_keys", Page{Title: "API keys", Flash: resultText(r, keysResults), Data: d})
}

// createKey is POST /ui/admin/api-keys: createApiKey (Spec 8.3, Spec 7.4;
// System) with the fields name, scopes (separated by white space) and
// expiresIn (a duration, empty for the default). It is the exception of
// Post/Redirect/Get: the answer page shows the new key one time, never in
// a URL (Spec 8.6); the page has Cache-Control: no-store (Spec 8.7).
func (u *UI) createKey(w http.ResponseWriter, r *http.Request, _ Params) {
	form, err := postForm(r)
	if err != nil {
		u.failForm(w, r, err)
		return
	}
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	in := restapi.APIKeyInput{
		Name:      strings.TrimSpace(form.Get("name")),
		Scopes:    strings.Fields(form.Get("scopes")),
		ExpiresIn: strings.TrimSpace(form.Get("expiresIn")),
	}
	k, err := svc.CreateAPIKey(r.Context(), u.principal(r), in)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	u.render(w, r, http.StatusOK, "admin_key_created", Page{Title: "API key created", Data: keyCreatedData{Key: keyRowOf(k.APIKey), Secret: k.Secret}})
}

// revokeKey is POST /ui/admin/api-keys/{id}/revoke: revokeApiKey (Spec
// 8.3; System).
func (u *UI) revokeKey(w http.ResponseWriter, r *http.Request, ps Params) {
	id, ok := param(ps, "id")
	if !ok {
		u.errorPage(w, r, http.StatusNotFound)
		return
	}
	if _, err := postForm(r); err != nil {
		u.failForm(w, r, err)
		return
	}
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	if _, err := svc.RevokeAPIKey(r.Context(), u.principal(r), id); err != nil {
		u.fail(w, r, err)
		return
	}
	seeOther(w, r, keysPath, "revoked")
}
