package ui

import (
	"strings"

	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// navEntry is one possible entry of the navigation.
type navEntry struct {
	id, label, path string
	// need reports whether the entry shows for p; scoped is the answer of
	// UI.knownScope for the request.
	need func(p *auth.Principal, scoped bool) bool
}

func always(*auth.Principal, bool) bool { return true }

func system(p *auth.Principal, _ bool) bool { return p != nil && p.System }

func anyScope(_ *auth.Principal, scoped bool) bool { return scoped }

// navEntries are the screens of Spec 8.6 in the order of the navigation.
// The navigation shows an entry only when the principal can hold its grant:
// the Organizations and About screens with any scope, the admin screens
// with the system grant (Spec 8.6 rules: a user without a role and without
// a GitHub scope has only the Account page). A hidden entry is not the control; the server checks each
// grant (Spec 8.6 "Screens").
//
// The Packages entry (/ui/packages, all organizations) shows with the
// system grant; a user with org:write reaches /ui/orgs/{org}/-/packages
// from the Repositories screen (Spec 8.6; Design choice: M5 Q-37).
var navEntries = []navEntry{
	{"orgs", "Organizations", "/ui/", anyScope},
	{"packages", "Packages", packagesPath, system},
	{"queues", "Queues and pools", "/ui/admin/queues", system},
	{"limits", "Rate limits and depot", "/ui/admin/limits", system},
	{"api-keys", "API keys", "/ui/admin/api-keys", system},
	{"sessions", "Sessions", "/ui/admin/sessions", system},
	{"audit", "Audit", "/ui/admin/audit", system},
	{"account", "Account", accountPath, always},
	{"about", "About", "/ui/about", anyScope},
}

// navFor returns the navigation of a page of path for p; scoped reports
// that p holds a scope (UI.knownScope). The entry of the current screen is
// active; the Organizations entry is also active on the organization and
// repository screens.
func navFor(p *auth.Principal, scoped bool, path string) []NavItem {
	out := []NavItem{}
	for _, e := range navEntries {
		if !e.need(p, scoped) {
			continue
		}
		active := path == e.path || (e.path != "/ui/" && strings.HasPrefix(path, e.path+"/"))
		if e.path == "/ui/" {
			active = path == "/ui/" || strings.HasPrefix(path, "/ui/orgs/") || strings.HasPrefix(path, "/ui/repos/")
		}
		out = append(out, NavItem{ID: e.id, Label: e.label, Path: e.path, Active: active})
	}
	return out
}
