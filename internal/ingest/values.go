package ingest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coderpunch/plumbline/internal/ingest/dashboard"
	"github.com/coderpunch/plumbline/internal/ingest/pullreq"
)

// Bounds of the value checks of Spec 7.6 "Ingest steps" (initial).
const (
	MaxBaseBranches     = 100
	MaxPackageFiles     = 10000
	MaxPackageFileBytes = 4096
	MaxAutomerge        = 1000
	MaxProblems         = 1000
	MaxDashboardBytes   = 4 << 20
	// MaxStoredJSONBytes bounds the JSON text of problems and of
	// libYearsWithStatus, the values that the ingest stores as they are
	// (Spec 7.6 "Ingest steps"). A value above it fails its check.
	//
	// Design decision, ADR-037: the JSON text is a copy outside the decode
	// limit of the entry, and it can be 3 times the text of the report
	// (MarshalLimit). 4 MiB is the limit of the dashboard, whose notes
	// hold the texts of the problems.
	MaxStoredJSONBytes = 4 << 20
	MaxManagerKeys     = 200
	MaxManagerKeyChars = 100
	// MaxLibYears bounds libYears.total and each libYears.managers value
	// (Spec 7.6 "LibYears"). Design choice: M3 round 4 R4-FP-02. The
	// organization and system values are sums (U-28): without a bound, two
	// reports near the float64 limit give a sum that is not finite or that
	// does not decode, and a hostile job could then hide the values of other
	// repositories. 1000000000 is far above any real value.
	MaxLibYears     = 1e9
	MaxBranchPrefix = 100
	// MaxCachePullRequests bounds the bot pull requests that the ingest
	// reads from the repository cache; above it, the ingest uses those with
	// the highest numbers, with a warning.
	//
	// Spec 7.6 "Ingest steps" (the checks; the payload is untrusted data of
	// up to 256 MiB, Spec 11.5.3 TM-14). Design choice: the CLI writes the
	// items in the order of their numbers, so the highest numbers are the
	// newest pull requests.
	MaxCachePullRequests = 10000
	// MaxReportItems bounds the list elements of the report entry that the
	// ingest converts for the dashboard and the pull requests (itemCap).
	//
	// Spec 7.6 "Ingest steps" (the checks). Design decision, ADR-037: the
	// decode limit counts about 40 bytes for an empty object, but its
	// conversion makes a struct of up to 272 bytes and copies of it, so
	// the decode limit alone does not bound the memory of the conversion.
	//
	// The cap gives a NULL dashboard only where the limit of 4 MiB
	// (MaxDashboardBytes) also gives it for a realistic report: almost all
	// elements of a large report are deps and their updates, and the
	// smallest dependency that the CLI writes (a datasource or a
	// skipReason, a depName and a currentValue) takes more than 42 bytes of
	// dashboard JSON, so 100000 of them are above 4 MiB
	// (TestReportItemsRealistic). Only a report with smaller elements, for
	// example deps with a depName only, can have more elements and a
	// dashboard below 4 MiB; the dashboard is then NULL. The fixture report
	// of 16 MiB of TestReportItemsValid has 94852 elements.
	//
	// A report with no base branch (no scan of the repository cache with
	// package files and no defaultBranch, for example a dry run with no
	// stored cache) has no deps in the dashboard (dashboard.Build), so the
	// ingest does not convert its deps and updates, and they do not count
	// against the cap (packageFiles with a nil cap).
	MaxReportItems = 100000
	MaxInt32       = 2147483647
)

// itemCap counts the list elements of the report entry that the ingest
// converts: the elements of branches, of the upgrades of each branch, with
// a base branch the members of packageFiles, their package files, the deps
// of each package file and the updates of each dep, and the problems with
// their warnings and files, in all. Above MaxReportItems, the
// conversion ignores the elements and sets cut.
type itemCap struct {
	left int
	cut  bool
}

func newItemCap() *itemCap { return &itemCap{left: MaxReportItems} }

// room is the capacity for a list of n elements: n, at most the elements
// that the cap leaves.
func (c *itemCap) room(n int) int { return min(n, c.left) }

// take counts one element; false means that the cap is reached and the
// element is ignored.
func (c *itemCap) take() bool {
	if c.left == 0 {
		c.cut = true
		return false
	}
	c.left--
	return true
}

// warnf collects the warnings of the checks for the log of the ingest.
type warnf func(msg string)

// validPath is the check of a package file and of a configuration file
// name: 1 to 4096 bytes of UTF-8 without a control character (Spec 7.6: at
// most 4096 bytes each).
//
// Design choice: Spec 7.6 gives no check of configFileName; it gets the
// check of a package file.
func validPath(s string) bool {
	if len(s) < 1 || len(s) > MaxPackageFileBytes || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// validBranchPrefix is the check of a branch prefix candidate of Spec 7.6
// "Branch prefix": a string of 1 to 100 characters with no space.
func validBranchPrefix(s string) bool {
	n := utf8.RuneCountInString(s)
	if n < 1 || n > MaxBranchPrefix || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// resultRe is the form of a branch result of the report: the pattern of
// cli_result (Spec 3.2).
var resultRe = cliResultRe

// number returns v as an integer from lo to hi.
func number(v any, lo, hi int64) (int64, bool) { return intIn(v, lo, hi) }

// libYearsValue reports whether v is a finite number from 0 to
// MaxLibYears.
func libYearsValue(v any) bool {
	n, ok := v.(json.Number)
	if !ok {
		return false
	}
	f, err := strconv.ParseFloat(n.String(), 64)
	return err == nil && !math.IsInf(f, 0) && !math.IsNaN(f) && f >= 0 && f <= MaxLibYears
}

// checkLibYears is the check of Spec 7.6 "LibYears" (design decision,
// ADR-037): libYears.total is a finite number from 0 to 1000000000
// (MaxLibYears); libYears.managers has at most 200 keys of at most 100
// characters, each with a value from 0 to 1000000000;
// dependencyStatus.outdated and dependencyStatus.total are integers from 0
// to 2147483647, and outdated is not above total. The value is
// stored as it is, so it must also be storable: no duplicated key at any
// depth, no U+0000, no number that PostgreSQL numeric cannot hold (ST-14;
// strconv.ParseFloat reads 1e-20000 as 0 without an error). The caller
// first checks the limit of its JSON text (storable).
func checkLibYears(v any) bool {
	root, ok := v.(Object)
	if !ok || !storable(v) {
		return false
	}
	ly, ok := root.Object("libYears")
	if !ok {
		return false
	}
	total, _ := ly.Get("total")
	if !libYearsValue(total) {
		return false
	}
	if mv, present := ly.Get("managers"); present {
		managers, ok := mv.(Object)
		if !ok || len(managers) > MaxManagerKeys {
			return false
		}
		for _, m := range managers {
			if utf8.RuneCountInString(m.Key) > MaxManagerKeyChars || !libYearsValue(m.Value) {
				return false
			}
		}
	}
	ds, ok := root.Object("dependencyStatus")
	if !ok {
		return false
	}
	ov, _ := ds.Get("outdated")
	tv, _ := ds.Get("total")
	outdated, ok1 := number(ov, 0, MaxInt32)
	all, ok2 := number(tv, 0, MaxInt32)
	return ok1 && ok2 && outdated <= all
}

// optString returns a present string member as a dashboard.Str; a null
// gives Null when nullable; any other type is absent.
func optString(o Object, key string, nullable bool) dashboard.Str {
	v, ok := o.Get(key)
	if !ok {
		return dashboard.Str{}
	}
	switch t := v.(type) {
	case string:
		return dashboard.S(t)
	case nil:
		if nullable {
			return dashboard.Null()
		}
	}
	return dashboard.Str{}
}

// stringList returns the strings of the list v; each element counts as an
// element of items.
func stringList(v any, items *itemCap) []string {
	list, _ := v.([]any)
	var out []string
	if n := items.room(len(list)); n > 0 {
		out = make([]string, 0, n)
	}
	for _, e := range list {
		if !items.take() {
			break
		}
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// truthy is the JavaScript truth of a JSON value (the CLI filter
// !problem.artifactErrors).
func truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case json.Number:
		f, err := strconv.ParseFloat(t.String(), 64)
		return err == nil && f != 0
	}
	return true
}

// problems converts the report problems for the dashboard notes.
func problems(list []any, items *itemCap) []dashboard.Problem {
	out := make([]dashboard.Problem, 0, items.room(len(list)))
	for _, e := range list {
		if !items.take() {
			break
		}
		o, ok := e.(Object)
		if !ok {
			continue
		}
		lv, _ := o.Get("level")
		level, _ := number(lv, 0, 100)
		msg, _ := o.String("msg")
		dep, _ := o.String("depName")
		file, _ := o.String("packageFile")
		w, _ := o.Get("warnings")
		f, _ := o.Get("files")
		ae, _ := o.Get("artifactErrors")
		out = append(out, dashboard.Problem{Level: level, Msg: msg, DepName: dep, PackageFile: file,
			Warnings: stringList(w, items), Files: stringList(f, items), ArtifactErrors: truthy(ae)})
	}
	return out
}

// branch is one checked report branch.
type branch struct {
	name   string // "" if absent or not valid
	title  string // "" if absent or not valid
	prNo   int64  // 0 if absent or not valid
	result string
	d      dashboard.Branch
}

// branches converts and checks the report branches (Spec 7.6: a branch
// name of 1 to 255 bytes valid as a Git reference, a pull request number
// from 1 to 2147483647, a title of 1 to 1024 characters). A value that fails
// its check is absent, with a warning.
//
// The fields of step 5 come first: each branch counts one element of
// items, and only then the upgrades of the branches count. Thus the
// upgrades, which only the dashboard reads, never take the elements that
// step 5 needs. all is false when the cap left out branches; step 5 then
// keeps the stored ignored flags (Spec 7.6 "Ingest steps", design decision,
// ADR-037).
func branches(list []any, items *itemCap, warn warnf) (out []branch, all bool) {
	// Each slice of the conversion has its final capacity at once (at
	// most the elements that the cap leaves): append of a large slice
	// grows it by a quarter, which allocates about 5 times the slice.
	out = make([]branch, 0, items.room(len(list)))
	taken := 0
	for _, e := range list {
		if !items.take() {
			break
		}
		taken++
		o, ok := e.(Object)
		if !ok {
			warn("a report branch is not an object; ignored")
			continue
		}
		var b branch
		if v, present := o.Get("branchName"); present {
			if s, ok := v.(string); ok && pullreq.ValidBranch(s) {
				b.name = s
				b.d.BranchName = dashboard.S(s)
			} else {
				warn("a report branch name fails its check; left out")
			}
		}
		if v, present := o.Get("prTitle"); present && v != nil {
			if s, ok := v.(string); ok && pullreq.ValidTitle(s) {
				b.title = s
				b.d.PrTitle = dashboard.S(s)
			} else {
				warn("a report pull request title fails its check; left out")
			}
		}
		if v, present := o.Get("prNo"); present && v != nil {
			if n, ok := number(v, 1, pullreq.MaxNumber); ok {
				b.prNo = n
				b.d.PrNo = n
			} else {
				warn("a report pull request number fails its check; left out")
			}
		}
		if s, ok := o.String("result"); ok && resultRe.MatchString(s) {
			b.result = s
			b.d.Result = s
		}
		if s, ok := o.String("prBlockedBy"); ok && len(s) <= 64 {
			b.d.PrBlockedBy = s
		}
		out = append(out, b)
	}
	// The upgrades of the branches. out has one branch for each object
	// of the elements that the cap took, in order.
	i := 0
	for _, e := range list[:taken] {
		o, ok := e.(Object)
		if !ok {
			continue
		}
		b := &out[i]
		i++
		ups, _ := o.Get("upgrades")
		list, _ := ups.([]any)
		if n := items.room(len(list)); n > 0 {
			b.d.Upgrades = make([]dashboard.Upgrade, 0, n)
		}
		for _, u := range list {
			if !items.take() {
				break
			}
			uo, ok := u.(Object)
			if !ok {
				continue
			}
			b.d.Upgrades = append(b.d.Upgrades, dashboard.Upgrade{
				DepName: optString(uo, "depName", false), PackageName: optString(uo, "packageName", false),
				CurrentValue: optString(uo, "currentValue", true), CurrentDigest: optString(uo, "currentDigest", false),
				Update: dashboard.Update{NewValue: optString(uo, "newValue", false), NewVersion: optString(uo, "newVersion", false),
					UpdateType: optString(uo, "updateType", false)},
			})
		}
		if items.cut {
			break
		}
	}
	return out, taken == len(list)
}

// packageFiles converts the report packageFiles (Record<manager,
// PackageFile[]>) for the dashboard deps and returns the sorted list of the
// packageFile values without duplicates (repo.package_files). ok is false
// when a value fails its check (at most 10000 package files of at most 4096
// bytes each). The conversion for the dashboard stops at the cap of items;
// the list of names does not depend on the cap, and it stops after
// MaxPackageFiles+1 names (the check then fails), so its memory is bounded
// too. A nil items gives only the names: the report has no base branch, so
// the dashboard has no deps (dashboard.Build) and the elements do not count
// against the cap.
func packageFiles(v any, items *itemCap) (mf []dashboard.ManagerFiles, names []string, ok bool) {
	managers, isObj := v.(Object)
	if !isObj {
		return nil, nil, false
	}
	seen := map[string]bool{}
	ok = true
	if items != nil {
		mf = make([]dashboard.ManagerFiles, 0, items.room(len(managers)))
	}
	for _, m := range managers {
		convert := items != nil && items.take()
		list, _ := m.Value.([]any)
		entry := dashboard.ManagerFiles{Manager: m.Key}
		if convert {
			if n := items.room(len(list)); n > 0 {
				entry.Files = make([]dashboard.PackageFile, 0, n)
			}
		}
		for _, e := range list {
			convertFile := convert && items.take()
			o, isObj := e.(Object)
			if !isObj {
				continue
			}
			name, _ := o.String("packageFile")
			if !validPath(name) {
				ok = false
				continue
			}
			if !seen[name] && len(names) <= MaxPackageFiles {
				seen[name] = true
				names = append(names, name)
			}
			if !convertFile {
				continue
			}
			deps, _ := o.Get("deps")
			dl, _ := deps.([]any)
			pf := dashboard.PackageFile{PackageFile: name, Deps: make([]dashboard.Dependency, 0, items.room(len(dl)))}
			for _, d := range dl {
				if !items.take() {
					break
				}
				do, isObj := d.(Object)
				if !isObj {
					continue
				}
				pf.Deps = append(pf.Deps, dependency(do, items))
			}
			entry.Files = append(entry.Files, pf)
		}
		if convert {
			mf = append(mf, entry)
		}
	}
	if len(names) > MaxPackageFiles {
		ok = false
	}
	slices.Sort(names)
	if names == nil {
		names = []string{}
	}
	return mf, names, ok
}

// dependency maps one report dependency into DashboardDependency
// (OA:L3446-L3478); an absent field stays absent.
func dependency(o Object, items *itemCap) dashboard.Dependency {
	d := dashboard.Dependency{
		Datasource: optString(o, "datasource", false), SourceURL: optString(o, "sourceUrl", true),
		DepName: optString(o, "depName", false), PackageName: optString(o, "packageName", false),
		CurrentValue: optString(o, "currentValue", true), CurrentDigest: optString(o, "currentDigest", false),
		LockedVersion: optString(o, "lockedVersion", false), SkipReason: optString(o, "skipReason", false),
		DeprecationMessage:  optString(o, "deprecationMessage", false),
		MostRecentTimestamp: optString(o, "mostRecentTimestamp", false),
	}
	if v, ok := o.Get("isAbandoned"); ok {
		if b, isBool := v.(bool); isBool {
			d.IsAbandoned = &b
		}
	}
	ups, _ := o.Get("updates")
	list, _ := ups.([]any)
	if n := items.room(len(list)); n > 0 {
		d.Updates = make([]dashboard.UpgradeJSON, 0, n)
	}
	for _, u := range list {
		if !items.take() {
			break
		}
		uo, ok := u.(Object)
		if !ok {
			continue
		}
		d.Updates = append(d.Updates, dashboard.UpgradeJSON{NewValue: optString(uo, "newValue", false),
			NewVersion: optString(uo, "newVersion", false), UpdateType: optString(uo, "updateType", false)})
	}
	return d
}

// cachePR is one checked item of platform.github.pullRequestsCache.items.
type cachePR struct {
	number           int64
	title, branch    string
	state            string
	created, updated time.Time
}

// cachePullRequests returns the checked bot pull requests of the repository
// cache (Spec 7.6 "Pull requests": number, title, sourceBranch, state,
// createdAt, and updated_at for the order rule), sorted by number, one per
// number. An item that fails a check is left out, with a warning; above
// MaxCachePullRequests, the items with the lowest numbers are left out, with
// a warning. decodeCachePayload checks the items as it reads them.
//
// Design choice: the update time of an item is updated_at of the CLI type
// GhPr (renovate/lib/modules/platform/github/types.ts), which the CLI keeps
// for its own page cache.
func cachePullRequests(c *Cache, warn warnf) []cachePR {
	if c == nil {
		return nil
	}
	if c.prFailed > 0 {
		warn(fmt.Sprintf("a pull request of the repository cache fails its check; ignored (%d items)", c.prFailed))
	}
	if c.prDropped > 0 {
		warn(fmt.Sprintf("the repository cache has %d pull requests above the limit of %d; those with the lowest numbers are ignored",
			c.prDropped, MaxCachePullRequests))
	}
	return c.pullRequests
}

// scanBranches returns the keys of the repository cache scan map in
// document order (repo.effective_base_branches) and the base branch of the
// report: the first key with a packageFiles value that is not empty (Spec
// 7.6 "Repository report"). ok is false without a scan object.
func scanBranches(c *Cache) (keys []string, base string, ok bool) {
	if c == nil || !c.HasScan {
		return nil, "", false
	}
	return c.ScanKeys, c.ScanBase, true
}

// indexBaseBranch is the base branch of the package index (step 8, Spec
// 7.7 "Index writes"), or "" without one: then the index writer writes
// nothing, and the rows stay.
//
//   - It is the base branch of the report (Spec 7.6 "Repository report": the
//     first scan key with package files) if that passes the branch check of
//     Spec 7.6. If it fails the check, there is no base branch (Spec 7.7: "A
//     base branch that fails the branch check of Section 7.6 counts as no
//     base branch"). This holds for the key "" too (Cache.ScanBaseFound):
//     a later key does not take its place.
//   - If no scan key has package files, it is the first scan key that passes
//     the branch check, else the report defaultBranch if that passes the
//     check (Spec 7.7: "no valid cache scan key and no valid report
//     defaultBranch"). Thus the report packageFiles {} of a repository whose
//     base branches have no package files deletes the rows.
//
// Spec 7.7 "Index writes" (ADR-039): unlike steps 6 and 7 (repository),
// this rule does not check the scan keys as one list: more than
// MaxBaseBranches keys, or a key that fails the branch check, keep the
// stored effective_base_branches and give the dashboard no base branch,
// but here only the key that fails is passed over.
func indexBaseBranch(c *Cache, rep Object) string {
	if c != nil && c.HasScan {
		switch {
		case c.ScanBaseFound && pullreq.ValidBranch(c.ScanBase):
			return c.ScanBase
		case c.ScanBaseFound:
			return ""
		case c.ScanValid != "":
			return c.ScanValid
		}
	}
	if v, ok := rep.String("defaultBranch"); ok && pullreq.ValidBranch(v) {
		return v
	}
	return ""
}

// automergeBranches returns the names of the repository cache branches with
// automerge: true (repo_report.automerge_branches; renovate/lib/util/cache/
// repository/types.ts:L68-L72). ok is false without a cache, or when the
// list fails a check (a branch name, at most 1000 branches).
func automergeBranches(c *Cache) (names []string, ok bool) {
	if c == nil {
		return nil, false
	}
	return c.Automerge, c.AutomergeOK
}

// storable is the check of a report or cache value that the ingest stores
// as it is (Spec 7.6 "Ingest steps"): no object at any depth has two
// members with one key, no key or string holds U+0000, and each number
// fits PostgreSQL numeric (numericStorable). The checks read the first
// member of a key (Object.Get), PostgreSQL jsonb keeps the last one, so a
// duplicated key would store a value that no check read (Spec
// 7.6 "LibYears": the query reads only checked values). PostgreSQL refuses
// U+0000 in jsonb and in text, and a number that numeric cannot hold, so
// the write would stop the transaction.
//
// Design choice: Spec 7.6 names the duplicated key and U+0000, not the
// number case; a number that fails fails the check of the whole value,
// which then keeps the stored value or becomes NULL with a warning, so the
// stored bytes stay the CLI value without change (C-8).
//
// Design decision, ADR-037: the caller first bounds the JSON text of v
// (MarshalLimit with MaxStoredJSONBytes). The key check of an object uses a
// sorted copy of its keys, 16 bytes for each member, and one copy at a
// time. A member has at least 4 bytes of JSON text ("":0), so the check
// uses at most 4 times that text (16 MiB), whatever the decode limit of the
// entry is.
func storable(v any) bool {
	var keys []string
	return storableValue(v, &keys)
}

// storableValue is storable with a buffer for the keys of an object, which
// the objects of v use one after the other.
func storableValue(v any, keys *[]string) bool {
	switch t := v.(type) {
	case string:
		return !strings.ContainsRune(t, 0)
	case json.Number:
		return numericStorable(t)
	case []any:
		for _, e := range t {
			if !storableValue(e, keys) {
				return false
			}
		}
	case Object:
		if !uniqueKeys(t, keys) {
			return false
		}
		for _, m := range t {
			if strings.ContainsRune(m.Key, 0) || !storableValue(m.Value, keys) {
				return false
			}
		}
	}
	return true
}

// uniqueKeys reports whether no two members of o have one key. A small
// object needs no memory; a larger one sorts a copy of its keys in the
// buffer keys, which has the capacity of the largest object so far.
func uniqueKeys(o Object, keys *[]string) bool {
	const small = 8
	if len(o) <= small {
		for i := 1; i < len(o); i++ {
			for j := range i {
				if o[i].Key == o[j].Key {
					return false
				}
			}
		}
		return true
	}
	k := *keys
	if cap(k) < len(o) {
		k = make([]string, 0, len(o))
	}
	k = k[:0]
	for _, m := range o {
		k = append(k, m.Key)
	}
	slices.Sort(k)
	*keys = k
	for i := 1; i < len(k); i++ {
		if k[i] == k[i-1] {
			return false
		}
	}
	return true
}

// escapesNUL reports whether a JSON text of encoding/json holds U+0000 in
// a string: the escape \u0000 (encoding/json writes U+0000 only so). A
// backslash outside an escape cannot occur, so each backslash starts one.
func escapesNUL(b []byte) bool {
	for i := 0; i < len(b); i++ {
		if b[i] == '\\' {
			if bytes.HasPrefix(b[i+1:], []byte("u0000")) {
				return true
			}
			i++ // the escaped character
		}
	}
	return false
}

// Bounds of PostgreSQL numeric, the type of a jsonb number: at most 131072
// digits before the decimal point (NUMERIC_WEIGHT_MAX), at most 16383
// digits after it (NUMERIC_DSCALE_MAX), and an exponent of at most
// 1073741823 (PG_INT32_MAX / 2) in the input. jsonb refuses a number
// outside them with SQLSTATE 22003.
const (
	pgNumericIntDigits = 131072
	pgNumericScale     = 16383
	pgNumericExponent  = math.MaxInt32 / 2
)

// numericStorable reports whether PostgreSQL jsonb accepts the JSON number
// n of Decode (Spec 7.6 "Ingest steps": a value that the ingest stores as
// it is must be storable). The scale is the count of digits after the
// decimal point minus the exponent; the digits before the decimal point
// count from the first digit that is not 0. A zero has no digits before
// the point.
func numericStorable(n json.Number) bool {
	s := strings.TrimPrefix(n.String(), "-")
	mant, exp := s, ""
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		mant, exp = s[:i], s[i+1:]
	}
	var e int64
	if exp != "" {
		neg := exp[0] == '-'
		digits := strings.TrimLeft(strings.TrimLeft(exp, "+-"), "0")
		if len(digits) > 10 {
			return false
		}
		if digits != "" {
			v, err := strconv.ParseInt(digits, 10, 64)
			if err != nil || v > pgNumericExponent {
				return false
			}
			e = v
		}
		if neg {
			e = -e
		}
	}
	intPart, frac, _ := strings.Cut(mant, ".")
	if int64(len(frac))-e > pgNumericScale {
		return false
	}
	lead := strings.IndexFunc(intPart+frac, func(r rune) bool { return r != '0' })
	if lead < 0 {
		return true
	}
	return int64(len(intPart)-lead)+e <= pgNumericIntDigits
}
