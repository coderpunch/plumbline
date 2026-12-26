package ui

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/restapi"
)

const packagesPath = "/ui/packages"

// Result values of the Packages run (Spec 8.6 "Packages run": queued with
// matched=<n>, none, and a fixed error value).
const (
	pkgResultQueued  = "queued"
	pkgResultNone    = "none"
	pkgResultInvalid = "invalid"
)

// packageResults are the fixed texts of the result values; queued adds
// the number of matched repositories (an integer of the query).
var packageResults = map[string]string{
	pkgResultQueued:  "Package jobs are queued.",
	pkgResultNone:    "No repository uses this package: no job is queued.",
	pkgResultInvalid: "The run is refused: datasource and package name are required, and each value must be text.",
}

// The views of the tables hold cut copies of the values of the package
// index (short), not the rows of the index (Spec 8.6 "Memory of the
// pages"): a hostile repository chooses the length and the number of the
// values, and the page holds its view until it is written.

// packageRow is one distinct package (triple) of the packages table with
// the link to its usages. The link has the full values.
type packageRow struct {
	Datasource, PackageName, RegistryURL string // cut
	UsagesPath                           string
}

// targetView is one update target of a usage.
type targetView struct {
	UpdateType, State string // cut; UpdateType "" for none
	To                string // toVersion, else toValue, else toDigest; cut
	PR                int64  // the pull request number, 0 for none
	PRLink            string // the pull request on the platform, "" without a number or LinkBuilder
}

// usageRow is one usage of the usages table.
type usageRow struct {
	Repository, RepoPath                 string // RepoPath: the Jobs screen of the repository
	BaseBranch, PackageFilePath, Manager string // cut
	CurrentValue, LockedVersion          string // cut; "" for none
	IndexedAt                            time.Time
	Targets                              []targetView // at most maxShownTargets
	MoreTargets                          int          // the number of the other targets
}

// packagesData is the data of the Packages screen (Spec 8.6 Packages row).
type packagesData struct {
	// Org is "" on /ui/packages (all organizations, System).
	Org, Path, RunPath string
	// The package search form (searchPackages): packageNameContains and
	// the three flags.
	Name                               string
	Abandoned, Deprecated, Replaceable bool
	Packages                           []packageRow
	// Usage view: the triple whose usages the screen shows (searchUsages).
	Usage                                bool
	Datasource, PackageName, RegistryURL string
	Usages                               []usageRow
	Pager                                Pager
	Matched                              int // the matched count of result=queued
}

// packages is GET /ui/packages: the Packages screen of all organizations
// (Spec 8.6; System).
func (u *UI) packages(w http.ResponseWriter, r *http.Request, _ Params) {
	u.packagesScreen(w, r, "")
}

// orgPackages is GET /ui/orgs/{org}/-/packages: the Packages screen of one
// organization (Spec 8.6; org:write).
func (u *UI) orgPackages(w http.ResponseWriter, r *http.Request, ps Params) {
	org, ok := param(ps, "org")
	if !ok {
		u.errorPage(w, r, http.StatusNotFound)
		return
	}
	u.packagesScreen(w, r, org)
}

// packagesFor returns the path of the Packages screen of org ("" for all
// organizations).
func packagesFor(org string) string {
	if org == "" {
		return packagesPath
	}
	return orgPath(org) + "/-/packages"
}

// optional returns a pointer to v, or nil for "": an empty form field is
// no filter (an HTML form always sends its empty fields).
func optional(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

// flag returns a pointer to true for a checked box ("1"), else nil.
func flag(v string) *bool {
	if v != "1" {
		return nil
	}
	t := true
	return &t
}

// packagesScreen renders the Packages screen of org (Spec 8.6 Packages
// row; Design choice: M5 Q-37): with the query datasource and packageName
// the usages of that package (searchUsages with its update targets, the
// optional registryUrl as an exact filter), else the distinct packages
// (searchPackages) with the search form (name: packageNameContains; the
// flags abandoned, deprecated and replacement). Both tables have
// ui.pageSize rows with the cursor of Spec 7.2, "First" and "Next" links
// and no total. The run form posts to the action of the same scope. Both
// tables show cut copies of the values of the index (Spec 8.6 "Memory of
// the pages"); the links and the run form keep the full values.
func (u *UI) packagesScreen(w http.ResponseWriter, r *http.Request, org string) {
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	d := packagesData{Org: org, Path: packagesFor(org), RunPath: packagesFor(org) + "/jobs"}
	d.Datasource, d.PackageName, d.RegistryURL = q.Get("datasource"), q.Get("packageName"), q.Get("registryUrl")
	ctx, p := r.Context(), u.principal(r)
	if d.Datasource != "" && d.PackageName != "" {
		d.Usage = true
		f := pkgindex.UsageFilter{Datasource: &d.Datasource, PackageName: &d.PackageName, RegistryURL: optional(d.RegistryURL)}
		page, err := svc.SearchUsages(ctx, p, org, f, cursorOf(r), u.pageSize())
		if err != nil {
			u.fail(w, r, err)
			return
		}
		d.Usages = make([]usageRow, 0, len(page.Items))
		for _, it := range page.Items {
			d.Usages = append(d.Usages, u.usageRowOf(it))
		}
		d.Pager = pagerFor(r, page.Next)
	} else {
		d.Name = q.Get("name")
		d.Abandoned, d.Deprecated, d.Replaceable = q.Get("abandoned") == "1", q.Get("deprecated") == "1", q.Get("replacement") == "1"
		f := pkgindex.PackageFilter{PackageNameContains: optional(d.Name), Abandoned: flag(q.Get("abandoned")),
			Deprecated: flag(q.Get("deprecated")), ReplacementAvailable: flag(q.Get("replacement"))}
		page, err := svc.SearchPackages(ctx, p, org, f, cursorOf(r), u.pageSize())
		if err != nil {
			u.fail(w, r, err)
			return
		}
		d.Packages = make([]packageRow, 0, len(page.Items))
		for _, it := range page.Items {
			v := url.Values{"datasource": {it.Datasource}, "packageName": {it.PackageName}, "registryUrl": {it.RegistryURL}}
			d.Packages = append(d.Packages, packageRow{Datasource: short(it.Datasource), PackageName: short(it.PackageName),
				RegistryURL: short(it.RegistryURL), UsagesPath: d.Path + "?" + v.Encode()})
		}
		d.Pager = pagerFor(r, page.Next)
	}
	flash := resultText(r, packageResults)
	if q.Get("result") == pkgResultQueued {
		// The count is an integer of the query; the page never shows the
		// raw query text.
		n, err := strconv.Atoi(q.Get("matched"))
		if err != nil || n < 0 {
			flash = ""
		} else {
			d.Matched = n
			flash = "Package jobs are queued for " + strconv.Itoa(n) + " repositories."
		}
	}
	title := "Packages"
	if org != "" {
		title = org + " packages"
	}
	u.render(w, r, http.StatusOK, "packages", Page{Title: title, Flash: flash, Data: d})
}

// usageRowOf returns the view of one usage: each value with at most
// maxShown characters and at most maxShownTargets update targets (Spec 8.6
// "Memory of the pages").
func (u *UI) usageRowOf(it pkgindex.Usage) usageRow {
	row := usageRow{Repository: it.Repository, RepoPath: repoScreen(it.Repository, "jobs"),
		BaseBranch: short(it.BaseBranch), PackageFilePath: short(it.PackageFilePath), Manager: short(it.Manager),
		CurrentValue: shortOf(it.CurrentValue), LockedVersion: shortOf(it.LockedVersion), IndexedAt: it.IndexedAt}
	shown := it.UpdateTargets
	if len(shown) > maxShownTargets {
		shown = shown[:maxShownTargets]
		row.MoreTargets = len(it.UpdateTargets) - maxShownTargets
	}
	for _, t := range shown {
		tv := targetView{UpdateType: shortOf(t.UpdateType), State: short(t.State)}
		switch {
		case t.ToVersion != nil:
			tv.To = short(*t.ToVersion)
		case t.ToValue != nil:
			tv.To = short(*t.ToValue)
		case t.ToDigest != nil:
			tv.To = short(*t.ToDigest)
		}
		if t.PRNumber != nil {
			tv.PR = *t.PRNumber
			if u.o.Links != nil {
				tv.PRLink = u.o.Links.PullRequestLink(it.Repository, int(tv.PR))
			}
		}
		row.Targets = append(row.Targets, tv)
	}
	return row
}

// runPackageJobs is POST /ui/packages/jobs: the Packages run of all
// organizations (Spec 8.6 "Packages run"; System; enqueueSystemPackageJobs
// through the service layer with its audit row package-jobs.enqueue).
func (u *UI) runPackageJobs(w http.ResponseWriter, r *http.Request, _ Params) {
	u.runPackages(w, r, "")
}

// runOrgPackageJobs is POST /ui/orgs/{org}/-/packages/jobs: the Packages
// run of one organization (Spec 8.6 "Packages run"; org:write;
// enqueueOrgPackageJobs through the service layer, no audit row).
func (u *UI) runOrgPackageJobs(w http.ResponseWriter, r *http.Request, ps Params) {
	org, ok := param(ps, "org")
	if !ok {
		u.errorPage(w, r, http.StatusNotFound)
		return
	}
	u.runPackages(w, r, org)
}

// packageTrigger returns the trigger filter of the run form (Spec 8.6
// "Packages run"): datasource and packageName, and the optional
// registryUrl, currentValue, currentDigest and lockedVersion; an empty
// optional field is no filter. The form has no organization field.
func packageTrigger(form url.Values) pkgindex.TriggerFilter {
	return pkgindex.TriggerFilter{
		Datasource: form.Get("datasource"), PackageName: form.Get("packageName"),
		RegistryURL: optional(form.Get("registryUrl")), CurrentValue: optional(form.Get("currentValue")),
		CurrentDigest: optional(form.Get("currentDigest")), LockedVersion: optional(form.Get("lockedVersion")),
	}
}

// runPackages runs the Packages run of org ("" for all organizations) and
// answers 303 to the screen with result=queued&matched=<n>, result=none
// for no match, or result=invalid for a refused value (apierr
// invalid-parameter). The dedup key of the fan-out task is the request ID
// of the request (Spec 7.7: package-fanout:<request ID>).
func (u *UI) runPackages(w http.ResponseWriter, r *http.Request, org string) {
	form, err := postForm(r)
	if err != nil {
		u.failForm(w, r, err)
		return
	}
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	back := packagesFor(org)
	n, err := svc.EnqueuePackageJobs(r.Context(), u.principal(r), org, packageTrigger(form), restapi.RequestIDFrom(r.Context()))
	var ae *apierr.Error
	switch {
	case errors.As(err, &ae) && ae.Code == apierr.CodeInvalidParameter:
		seeOther(w, r, back, pkgResultInvalid)
	case err != nil:
		u.fail(w, r, err)
	case n == 0:
		seeOther(w, r, back, pkgResultNone)
	default:
		http.Redirect(w, r, back+"?result="+pkgResultQueued+"&matched="+strconv.Itoa(n), http.StatusSeeOther)
	}
}
