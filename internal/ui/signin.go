package ui

import (
	"context"
	"net/http"
	"slices"

	"github.com/coderpunch/plumbline/internal/restapi"
)

// signInData is the data of the sign-in page.
type signInData struct {
	Links []SignInLink
	// CLIVersion is the CLI version of the default pool for the footer
	// ("pending" before the image check; "" when it is not known).
	CLIVersion string
}

// signIn is GET /ui/sign-in: one button for each sign-in mode, each a GET
// link (Spec 8.5, Spec 8.7: the buttons are links, not forms), and the
// footer with the Plumbline version and the CLI version of the default
// pool (Spec 8.6 Sign-in row). Mode gateway has no sign-in page: the 404
// page.
func (u *UI) signIn(w http.ResponseWriter, r *http.Request, _ Params) {
	if slices.Contains(u.o.Config.UI.SignInModes, modeGateway) {
		u.errorPage(w, r, http.StatusNotFound)
		return
	}
	d := signInData{CLIVersion: u.defaultPoolCLIVersion(r.Context())}
	if u.o.Auth != nil {
		d.Links = u.o.Auth.SignInLinks(r.URL.Query().Get("return"))
	}
	u.render(w, r, http.StatusOK, "sign_in", Page{Title: "Sign in", Data: d})
}

// pendingVersion is the CLI version text of a pool whose image the
// controller has not checked yet (Spec 8.6 rules).
const pendingVersion = "pending"

// defaultPoolCLIVersion is the CLI version of the pool default, else of the
// first pool (the rule of the System status, restapi.DefaultPool). The
// sign-in page must work while the database does not answer, so an error
// only leaves the version out; it is logged.
func (u *UI) defaultPoolCLIVersion(ctx context.Context) string {
	if u.o.Services == nil {
		return ""
	}
	pools, err := u.o.Services.PoolImages(ctx)
	if err != nil {
		u.o.Log.Warn("the sign-in page did not read the pools", "requestId", restapi.RequestIDFrom(ctx), "error", err.Error())
		return ""
	}
	if len(pools) == 0 {
		return ""
	}
	p := pools[0]
	for _, q := range pools {
		if q.Name == restapi.DefaultPool {
			p = q
			break
		}
	}
	if p.RenovateVersion == nil || *p.RenovateVersion == "" {
		return pendingVersion
	}
	return *p.RenovateVersion
}
