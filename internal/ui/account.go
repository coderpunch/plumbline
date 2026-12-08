package ui

import (
	"net/http"
	"time"

	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// accountData is the data of the Account page.
type accountData struct {
	Subject, DisplayName, Mode string
	Avatar                     avatar // Spec 8.6 rules, EE-192
	Role                       string // the highest role, "" for none
	Groups                     []string
	ExpiresAt                  time.Time
	// GitHubMode: the session of the mode github, which is a GitHub
	// sign-in and has no account link.
	GitHubMode    bool
	Linked        bool   // the session has a GitHub token
	PlatformLogin string // the GitHub user name of the token
	LinkURL       string // the GET link of the account link, "" for none
	// NoAccess: the user has no role and no GitHub scope (Spec 8.5 "Group
	// map": "The UI then shows only the Account page").
	NoAccess bool
}

// accountResults are the result values of the Account page (Spec 8.6
// Post/Redirect/Get): the unlink of the uiauth service and the account
// link, whose return path is the Account page with the value linked.
var accountResults = map[string]string{
	"unlinked": "The GitHub account link is removed.",
	"linked":   "The GitHub account is linked.",
}

// account is GET /ui/account: the subject, the role, the groups and the
// GitHub account link of the session, with Link (a GET link), Unlink and
// Sign out (POST forms with the CSRF token) (Spec 8.5, Spec 8.6 Account
// row).
func (u *UI) account(w http.ResponseWriter, r *http.Request, _ Params) {
	s := u.session(r)
	if s == nil {
		u.unauthorized(w, r)
		return
	}
	d := accountData{
		Subject:       s.Subject,
		DisplayName:   s.DisplayName,
		Avatar:        u.userAvatar(s),
		Mode:          s.Mode,
		Role:          auth.HighestRole(s.Roles),
		Groups:        s.Groups,
		ExpiresAt:     s.ExpiresAt,
		GitHubMode:    s.Mode == modeGitHub,
		Linked:        s.HasPlatformToken,
		PlatformLogin: s.PlatformLogin,
		NoAccess:      u.noAccess(r),
	}
	if !d.GitHubMode && !d.Linked {
		d.LinkURL = u.o.Auth.LinkURL(accountPath + "?result=linked")
	}
	u.render(w, r, http.StatusOK, "account", Page{Title: "Account", Flash: resultText(r, accountResults), Data: d})
}

// noAccess reports a principal without a role and without a GitHub scope
// (Spec 8.4, Spec 8.6 rules): the Account page explains it. A fault of the
// GitHub read is not known to be no access, so the page then has no
// explanation.
func (u *UI) noAccess(r *http.Request) bool {
	ok, err := u.hasScope(r)
	return err == nil && !ok
}
