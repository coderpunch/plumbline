package ui

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// This file holds the Organizations screen and the helpers that the
// screens of group G6 share (M4 plan Section 1.8).

// orgStates are the values of the state filter of the Organizations screen:
// the states of getOrgs (Spec 7.3.5 "State filters"), installed first as
// the default (Spec 8.6 rules; M4 Q-69).
var orgStates = []string{"installed", "active", "suspended", "uninstalled", "all"}

// repoStatuses are the eight RepositoryStatus values (Spec 7.3.5, EE-084):
// the status filter of the Repositories screen and the status counts.
var repoStatuses = []string{"activated", "onboarded", "onboarding", "disabled", "failed", "resource-limit", "timeout", "unknown"}

// filterLink is one value of a filter that the screen shows as a link, so
// the filter works without JavaScript and without a form (Spec 8.6).
type filterLink struct {
	Label, Href string
	Active      bool
}

// filterLinks returns one link for each value of the query parameter key on
// the page of r: the other filters stay, the cursor and the result value
// go (a new filter starts at the first page). The value def is the default
// and has no parameter.
func filterLinks(r *http.Request, key, def string, values []string) []filterLink {
	cur := r.URL.Query().Get(key)
	if cur == "" {
		cur = def
	}
	out := make([]filterLink, 0, len(values))
	for _, v := range values {
		q := r.URL.Query()
		q.Del("cursor")
		q.Del("result")
		q.Del(key)
		if v != def {
			q.Set(key, v)
		}
		href := r.URL.EscapedPath()
		if len(q) > 0 {
			href += "?" + q.Encode()
		}
		label := v
		if v == "" {
			label = "all"
		}
		out = append(out, filterLink{Label: label, Href: href, Active: v == cur})
	}
	return out
}

// avatar is the image of a user or an organization: the image of the
// platform (URL), or generated initials when ui.enableAlternativeAvatars is
// true or no LinkBuilder is set (Spec 8.6 rules, EE-192; M4 Q-64).
type avatar struct {
	URL      string
	Initials string
}

// avatarOf returns the avatar of the login.
func (u *UI) avatarOf(login string) avatar {
	if u.o.Links != nil && !u.o.Config.UI.EnableAlternativeAvatars {
		return avatar{URL: u.o.Links.AvatarURL(login)}
	}
	return avatar{Initials: initials(login)}
}

// userAvatar returns the avatar of the user of the session s (Spec 8.6
// rules, EE-192; M4 Q-64 (b)): the platform image of the GitHub login of
// the session (mode github or a linked account), or the initials of the
// display name, the login or the subject when the session has no platform
// login or ui.enableAlternativeAvatars is true.
func (u *UI) userAvatar(s *auth.Session) avatar {
	if s.PlatformLogin != "" && u.o.Links != nil && !u.o.Config.UI.EnableAlternativeAvatars {
		return avatar{URL: u.o.Links.AvatarURL(s.PlatformLogin)}
	}
	for _, name := range []string{s.DisplayName, s.PlatformLogin} {
		if name != "" {
			return avatar{Initials: initials(name)}
		}
	}
	return avatar{Initials: initials(subjectName(s.Subject))}
}

// subjectName is the part of a subject that names the user: the text after
// the first "#" (oidc:<issuer>#<sub>; an issuer has no fragment), else
// after the first ":" (github:<id>).
func subjectName(subject string) string {
	if _, sub, ok := strings.Cut(subject, "#"); ok {
		return sub
	}
	if _, sub, ok := strings.Cut(subject, ":"); ok {
		return sub
	}
	return subject
}

// initials are the first two letters or digits of a login, in upper case
// ("?" for none).
func initials(login string) string {
	var b strings.Builder
	for _, c := range login {
		if unicode.IsLetter(c) || unicode.IsDigit(c) {
			b.WriteRune(unicode.ToUpper(c))
			if utf8.RuneCountInString(b.String()) == 2 {
				break
			}
		}
	}
	if b.Len() == 0 {
		return "?"
	}
	return b.String()
}

// orgLink and repoLink are the web pages of the platform, "" without a
// LinkBuilder (Spec 8.6 Organizations and Repositories rows).
func (u *UI) orgLink(org string) string {
	if u.o.Links == nil {
		return ""
	}
	return u.o.Links.OrgLink(org)
}

func (u *UI) repoLink(fullName string) string {
	if u.o.Links == nil {
		return ""
	}
	return u.o.Links.RepoLink(fullName)
}

// tm is the time of an API value; the zero time for nil (the templates show
// nothing for it, the function utc).
func tm(t *restapi.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return time.Time(*t)
}

// orgPath is the path of the Repositories screen of org.
func orgPath(org string) string { return "/ui/orgs/" + url.PathEscape(org) }

// repoScreen is the path of a screen of the repository orgRepo ("jobs",
// "dashboard", "pulls", "libyears", "jobs/<id>", ...): each segment of the
// name is escaped (Spec 7.2 rule 3).
func repoScreen(orgRepo, screen string) string {
	segs := strings.Split(orgRepo, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return "/ui/repos/" + strings.Join(segs, "/") + "/-/" + screen
}

// services returns the service layer, or answers the 500 page of a wiring
// error.
func (u *UI) services(w http.ResponseWriter, r *http.Request) (Services, bool) {
	if u.o.Services == nil {
		u.fail(w, r, errNoServices)
		return nil, false
	}
	return u.o.Services, true
}

// can reports whether the principal of r holds req: the screens show an
// action only then (Spec 8.6 "Screens": all screens show only what the
// principal can access, EE-191). The hidden control is not the check; the
// action checks the grant again. Any error hides the action.
func (u *UI) can(r *http.Request, req auth.Requirement) bool {
	p := u.principal(r)
	if p == nil || u.o.Services == nil {
		return false
	}
	return u.o.Services.Authorize(r.Context(), p, req) == nil
}

// canOrgWrite and canRepoWrite are the checks of the links and actions that
// need org:write on org, or repo:write or org:write on orgRepo.
func (u *UI) canOrgWrite(r *http.Request, org string) bool {
	return u.can(r, auth.Requirement{AnyOf: []auth.Scope{auth.ScopeOrgWrite}, Org: org})
}

func (u *UI) canRepoWrite(r *http.Request, org, repo string) bool {
	return u.can(r, auth.Requirement{AnyOf: []auth.Scope{auth.ScopeRepoWrite, auth.ScopeOrgWrite}, Org: org, Repo: repo})
}

// errBadForm is a form that the action cannot use: the 400 page.
var errBadForm = errors.New("ui: the form is not valid")

// orgRow is one row of the Organizations screen.
type orgRow struct {
	Name, Path, State, Link, Queue string
	InstalledAt                    time.Time
	Avatar                         avatar
	// Counts is nil without org:read or org:write on the organization:
	// the screen shows a dash (Spec 8.4 "List filters"; M4 Q-3).
	Counts []statusCount
	Total  int64
}

// statusCount is the count of one RepositoryStatus.
type statusCount struct {
	Status string
	Count  int64
}

// countsOf returns the eight status counts in the order of repoStatuses,
// nil for nil.
func countsOf(s *restapi.RenovateRepositoryStatuses) []statusCount {
	if s == nil {
		return nil
	}
	v := []int64{s.Activated, s.Onboarded, s.Onboarding, s.Disabled, s.Failed, s.ResourceLimit, s.Timeout, s.Unknown}
	out := make([]statusCount, len(repoStatuses))
	for i, st := range repoStatuses {
		out[i] = statusCount{Status: st, Count: v[i]}
	}
	return out
}

// orgsData is the data of the Organizations screen.
type orgsData struct {
	States []filterLink
	Rows   []orgRow
	Pager  Pager
}

// stateOf is the installation state of an organization for the screen.
func stateOf(o restapi.OrgMeta) string {
	switch {
	case o.RemovedAt != nil:
		return "uninstalled"
	case o.Suspended:
		return "suspended"
	}
	return "installed"
}

// orgs is GET /ui/: the Organizations screen (Spec 8.6 Organizations row):
// the organizations where the principal has any scope (Spec 8.4 "List
// filters", EE-191), with the name, the install date, the state, the
// status counts and the link to the platform; the state filter installed
// by default (M4 Q-69); ui.pageSize rows on each page with the cursor of
// Spec 7.2 (M4 Q-62).
func (u *UI) orgs(w http.ResponseWriter, r *http.Request, _ Params) {
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	q := restapi.OrgListQuery{State: r.URL.Query().Get("state"), Cursor: cursorOf(r), Limit: u.pageSize()}
	page, err := svc.OrgsForUI(r.Context(), u.principal(r), q)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	d := orgsData{States: filterLinks(r, "state", orgStates[0], orgStates), Pager: pagerFor(r, page.Next), Rows: []orgRow{}}
	for _, o := range page.Items {
		row := orgRow{
			Name: o.Name, Path: orgPath(o.Name), State: stateOf(o.OrgMeta), Link: u.orgLink(o.Name), Queue: o.QueueName,
			InstalledAt: tm(o.InstalledAt), Avatar: u.avatarOf(o.Name), Counts: countsOf(o.Statuses),
		}
		if o.Statuses != nil {
			row.Total = o.Statuses.Total
		}
		d.Rows = append(d.Rows, row)
	}
	u.render(w, r, http.StatusOK, "orgs", Page{Title: "Organizations", Data: d})
}
