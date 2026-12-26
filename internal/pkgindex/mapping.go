package pkgindex

import (
	"fmt"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/coderpunch/plumbline/internal/ingest/pullreq"
	"github.com/coderpunch/plumbline/internal/restapi/cursor"
)

// UnknownRegistry is the registry_url of a usage without a registry URL
// (Spec 7.7 Usage table, GQL:L104-L107).
const UnknownRegistry = "__unknown__"

// StateUnknown is UpdateState.state of an update target whose branch is not
// a report branch (Spec 7.7 UpdateTarget table).
const StateUnknown = "unknown"

// The caps of the index write (Spec 7.7 "Index writes", ADR-039).
const (
	MaxDatasourceBytes = 64      // datasource
	MaxManagerBytes    = 100     // manager
	MaxNameBytes       = 300     // packageName and registryUrl: the cursor-safe caps of the triple
	MaxValueBytes      = 4096    // each other value
	MaxManagers        = 1000    // managers of packageFiles, whose list is outside the report budget (ADR-040)
	MaxUsages          = 100000  // usages of one repository
	MaxTargets         = 1000    // update targets of one usage (ordinal is a smallint)
	MaxTargetBytes     = 1 << 20 // the values of the update targets of one usage together
)

// cliResults are the cli_result values of a run without an error (Spec 7.7
// "Index writes", renovate/lib/workers/repository/result.ts:L54-L61).
var cliResults = map[string]bool{"done": true, "automerged": true, "onboarding": true}

// usageRow is one package_usage row of the write and its update targets.
type usageRow struct {
	packageFile, manager, depType                          string
	packageName, datasource, registryURL                   string
	depName, currentValue, currentDigest, lockedVersion    *string
	sourceURL, deprecationMessage, skipReason, replacement *string
	abandoned, deprecated                                  *bool
	targets                                                []targetRow
}

// targetRow is one package_update_target row.
type targetRow struct {
	updateType, toVersion, toDigest, toValue *string
	branchName                               string
	prNumber                                 *int32
	state                                    string
}

// bytes is the number of bytes of the values of the row and its targets.
func (r *usageRow) bytes() int {
	n := len(r.packageFile) + len(r.manager) + len(r.depType) + len(r.packageName) + len(r.datasource) +
		len(r.registryURL) + optLen(r.depName) + optLen(r.currentValue) + optLen(r.currentDigest) +
		optLen(r.lockedVersion) + optLen(r.sourceURL) + optLen(r.deprecationMessage) + optLen(r.skipReason) +
		optLen(r.replacement)
	for i := range r.targets {
		n += r.targets[i].bytes()
	}
	return n
}

// bytes is the number of bytes of the values of the target.
func (t *targetRow) bytes() int {
	return optLen(t.updateType) + optLen(t.toVersion) + optLen(t.toDigest) + optLen(t.toValue) +
		len(t.branchName) + len(t.state)
}

func optLen(s *string) int {
	if s == nil {
		return 0
	}
	return len(*s)
}

// warnf takes one warning of the write: the place of the value (manager,
// package file and dependency by position) and the rule, never a value of
// the report (it can hold a secret). The rule has a small number of texts.
type warnf func(where, rule string)

// textOK is the check of a stored value (Spec 7.7 "Index writes"): valid
// UTF-8 without U+0000, at most max bytes, not empty if required, and no
// control character if noControl.
func textOK(s string, max int, required, noControl bool) bool {
	if len(s) > max || (required && s == "") || !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return false
	}
	if noControl {
		for _, r := range s {
			if unicode.IsControl(r) {
				return false
			}
		}
	}
	return true
}

// member is one member of a report object: absent (or null), a string, or
// another JSON value.
type member struct {
	present, isString bool
	s                 string
	v                 any
}

// get is the member key of obj.
func get(obj Object, key string) member {
	v, _ := obj.Get(key)
	return value(v)
}

// value classifies one decoded JSON value.
func value(v any) member {
	if v == nil {
		return member{}
	}
	m := member{present: true, v: v}
	m.s, m.isString = v.(string)
	return m
}

// nullable is the value of a nullable text column: nil if absent, nil with
// a warning if it fails its check (Spec 7.7 "Index writes").
func nullable(obj Object, key, where string, warn warnf) *string {
	m := get(obj, key)
	if !m.present {
		return nil
	}
	if !m.isString || !textOK(m.s, MaxValueBytes, false, false) {
		warn(where, key+" fails its check; stored as NULL")
		return nil
	}
	s := m.s
	return &s
}

// object returns v as a JSON object; ok is false for another value.
func object(v any) (Object, bool) {
	obj, ok := v.(Object)
	return obj, ok
}

// list returns v as a JSON list; ok is false for another value. An absent
// or null value is an empty list.
func list(v any) ([]any, bool) {
	if v == nil {
		return nil, true
	}
	l, ok := v.([]any)
	return l, ok
}

// mapPackageFiles maps the report packageFiles of the base branch to the
// usages of the index (Spec 7.7 Usage and UpdateTarget tables) with the
// checks and caps of Spec 7.7 "Index writes", in the order of the report,
// so that the cap of the usages keeps the first entries. branches are the
// checked report branches by name. emit takes each usage in turn; an error
// of emit stops the mapping and is returned.
//
// Spec 7.6 step 2 and Spec 10.2.5 (ADR-037 "Each part of the memory of the
// ingest has a bound"): the mapping reads the report entry that the ingest
// decoded under its budget and keeps no copy of it. A row holds only
// strings of that entry, and the writer inserts the rows in batches, so
// the memory of step 8 is the memory of one batch, whatever the size of
// the report.
func mapPackageFiles(files []ManagerFiles, branches map[string]BranchState, warn warnf, emit func(usageRow) error) error {
	n := 0
	for mi, mf := range files {
		manager := mf.Manager
		mwhere := fmt.Sprintf("manager #%d", mi+1)
		pfs, isList := list(mf.Files)
		if !isList {
			warn(mwhere, "the package files are not a list; skipped")
			continue
		}
		managerOK := textOK(manager, MaxManagerBytes, true, false)
		for fi, pfv := range pfs {
			fwhere := fmt.Sprintf("%s file #%d", mwhere, fi+1)
			pf, isObj := object(pfv)
			if !isObj {
				warn(fwhere, "the package file is not an object; skipped")
				continue
			}
			depsv, _ := pf.Get("deps")
			deps, isList := list(depsv)
			if !isList {
				warn(fwhere, "deps is not a list; skipped")
				continue
			}
			pfile := get(pf, "packageFile")
			fileOK := pfile.isString && textOK(pfile.s, MaxValueBytes, true, false)
			for di, depv := range deps {
				where := fmt.Sprintf("%s dep #%d", fwhere, di+1)
				if !managerOK {
					warn(where, "manager fails its check; dependency skipped")
					continue
				}
				if !fileOK {
					warn(where, "packageFile fails its check; dependency skipped")
					continue
				}
				if n == MaxUsages {
					warn(where, fmt.Sprintf("more than %d usages; the first ones are indexed", MaxUsages))
					break
				}
				dep, isObj := object(depv)
				if !isObj {
					warn(where, "the dependency is not an object; skipped")
					continue
				}
				if row, keep := mapDep(dep, manager, pfile.s, branches, where, warn); keep {
					n++
					if err := emit(row); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// cursorFilterHash is a filter hash of the length of each real one (16
// hexadecimal digits) for the cursor size check of the write.
var cursorFilterHash = cursor.Hash("")

// mapDep maps one dependency; keep is false if a required field fails its
// check (Spec 7.7 "Index writes").
func mapDep(dep Object, manager, packageFile string, branches map[string]BranchState,
	where string, warn warnf) (usageRow, bool) {
	row := usageRow{packageFile: packageFile, manager: manager}

	// datasource: required (the index skips a dependency without it).
	ds := get(dep, "datasource")
	if !ds.isString || !textOK(ds.s, MaxDatasourceBytes, true, true) {
		warn(where, "datasource is absent or fails its check; dependency skipped")
		return row, false
	}
	row.datasource = ds.s

	// packageName, else depName: required.
	row.depName = nullable(dep, "depName", where, warn)
	name := get(dep, "packageName")
	if !name.present || (name.isString && name.s == "") {
		name = get(dep, "depName")
	}
	if !name.isString || !textOK(name.s, MaxNameBytes, true, true) {
		warn(where, "packageName and depName are absent or fail their check; dependency skipped")
		return row, false
	}
	row.packageName = name.s

	if t := get(dep, "depType"); t.present {
		if t.isString && textOK(t.s, MaxValueBytes, false, false) {
			row.depType = t.s
		} else {
			warn(where, "depType fails its check; stored as an empty string")
		}
	}
	row.currentValue = nullable(dep, "currentValue", where, warn)
	row.currentDigest = nullable(dep, "currentDigest", where, warn)
	row.lockedVersion = nullable(dep, "lockedVersion", where, warn)
	row.sourceURL = nullable(dep, "sourceUrl", where, warn)
	row.skipReason = nullable(dep, "skipReason", where, warn)
	row.deprecationMessage = nullable(dep, "deprecationMessage", where, warn)
	// deprecated: true if the reported message is not empty, also when the
	// stored message is NULL.
	if m := get(dep, "deprecationMessage"); m.isString && m.s != "" {
		t := true
		row.deprecated = &t
	}
	if a := get(dep, "isAbandoned"); a.present {
		if b, ok := a.v.(bool); ok {
			row.abandoned = &b
		} else {
			warn(where, "isAbandoned is not a boolean; stored as NULL")
		}
	}

	updatesv, _ := dep.Get("updates")
	updates, isList := list(updatesv)
	if !isList {
		warn(where, "updates is not a list; no update is used")
		updates = nil
	}
	var first Object
	targetsCapped, targetBytes := false, 0
	for ui, upv := range updates {
		uwhere := fmt.Sprintf("%s update #%d", where, ui+1)
		up, isObj := object(upv)
		if !isObj {
			warn(uwhere, "the update is not an object; skipped")
			continue
		}
		if ui == 0 {
			first = up
		}
		upType := get(up, "updateType")
		if upType.isString && upType.s == "replacement" && row.replacement == nil {
			// replacement: '' for a replacement update without a valid
			// newName (Spec 7.7, Spec 3.2).
			repl := ""
			if n := get(up, "newName"); n.present {
				if n.isString && textOK(n.s, MaxValueBytes, true, false) {
					repl = n.s
				} else {
					warn(uwhere, "newName fails its check; replacement stored without newName")
				}
			}
			row.replacement = &repl
		}
		bn := get(up, "branchName")
		if !bn.present {
			continue
		}
		if !bn.isString || !pullreq.ValidBranch(bn.s) {
			warn(uwhere, "branchName fails the branch check; update target skipped")
			continue
		}
		if len(row.targets) == MaxTargets || targetsCapped {
			targetsCapped = true
			continue
		}
		t := targetRow{
			updateType: nullable(up, "updateType", uwhere, warn),
			toVersion:  nullable(up, "newVersion", uwhere, warn),
			toDigest:   nullable(up, "newDigest", uwhere, warn),
			toValue:    nullable(up, "newValue", uwhere, warn),
			branchName: bn.s,
			state:      StateUnknown,
		}
		if b, ok := branches[bn.s]; ok {
			if textOK(b.Result, MaxValueBytes, true, false) {
				t.state = b.Result
			}
			if b.PRNumber != nil && pullreq.ValidNumber(*b.PRNumber) {
				n := int32(*b.PRNumber)
				t.prNumber = &n
			}
		}
		if targetBytes += t.bytes(); targetBytes > MaxTargetBytes {
			targetsCapped = true
			continue
		}
		row.targets = append(row.targets, t)
	}
	if targetsCapped {
		warn(where, fmt.Sprintf("more than %d update targets or %d bytes of their values; the first ones are indexed",
			MaxTargets, MaxTargetBytes))
	}

	// registryUrl: updates[0].registryUrl, else registryUrls[0].
	row.registryURL = registryURL(dep, first, where, warn)

	// The searchPackages cursor of the triple must stay at most 1024 bytes
	// (Spec 7.2, Spec 7.7 "Index writes").
	if cursor.EncodedLen("searchPackages", cursorFilterHash,
		[]string{row.datasource, row.packageName, row.registryURL}) > cursor.MaxBytes {
		warn(where, "the searchPackages cursor of the dependency is above 1024 bytes; dependency skipped")
		return row, false
	}
	return row, true
}

// registryURL is the registry_url of a dependency (Spec 7.7 Usage table):
// updates[0].registryUrl, else registryUrls[0]; without user and password;
// UnknownRegistry if absent, or with a warning if it fails its check.
func registryURL(dep, first Object, where string, warn warnf) string {
	var m member
	if first != nil {
		m = get(first, "registryUrl")
	}
	if !m.present {
		urlsv, _ := dep.Get("registryUrls")
		if urls, isList := list(urlsv); isList && len(urls) > 0 {
			m = value(urls[0])
		}
	}
	if !m.present || (m.isString && m.s == "") {
		return UnknownRegistry
	}
	if !m.isString || !textOK(m.s, len(m.s), true, true) {
		warn(where, "registryUrl fails its check; stored as "+UnknownRegistry)
		return UnknownRegistry
	}
	s := StripCredentials(m.s)
	if len(s) > MaxNameBytes {
		warn(where, "registryUrl is above its cap; stored as "+UnknownRegistry)
		return UnknownRegistry
	}
	return s
}

// StripCredentials removes the user and the password of a registry URL
// (Spec 7.7 "Index writes", ADR-039). A value that does not parse becomes
// UnknownRegistry. A value without user information and without "@" in its
// authority (for a value without a scheme: the text after any leading "/"
// and "\" up to the first "/", "\", "?" or "#") stays byte for byte. If
// the parser finds user information, exactly that text and its "@" leave
// the raw value; the value is not built again. If an "@" is still in the
// authority, or in the opaque part (user:pass@ghcr.io without a scheme),
// the value becomes UnknownRegistry. So does a value
// without a host for Go and with an "@" in its first segment after the
// scheme and the leading "/" and "\" (https:/user:pass@host or
// ///user:pass@host: WHATWG URL reads that segment as the authority). An
// "@" in the path (an npm scope) stays.
func StripCredentials(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return UnknownRegistry
	}
	s := raw
	if u.User != nil {
		i := strings.Index(s, "//")
		if i < 0 {
			return UnknownRegistry
		}
		start := i + 2
		end := len(s)
		if j := strings.IndexAny(s[start:], "/?#"); j >= 0 {
			end = start + j
		}
		at := strings.LastIndex(s[start:end], "@")
		if at < 0 {
			return UnknownRegistry
		}
		s = s[:start] + s[start+at+1:]
		if u, err = url.Parse(s); err != nil || u.User != nil {
			return UnknownRegistry
		}
	}
	if strings.Contains(u.Opaque, "@") {
		return UnknownRegistry
	}
	if u.Host == "" {
		// Go finds no host in https:/user:pass@host/x,
		// https:///user:pass@host/x or, without a scheme, in
		// ///user:pass@host/x and /user:pass@host/x, and puts the user
		// information in the path. WHATWG URL (Renovate) skips each "/"
		// and "\" after the scheme of a special scheme and reads the next
		// segment as the authority; Renovate prefixes a value without a
		// scheme with https:// (the docker datasource). So that segment
		// must not hold an "@".
		rest := s
		if u.Scheme != "" {
			rest = s[len(u.Scheme)+1:]
		}
		if atInAuthority(rest) {
			return UnknownRegistry
		}
	}
	return s
}

// atInAuthority reports whether the first segment of rest after its leading
// "/" and "\", up to the first "/", "\", "?" or "#", holds an "@" (the
// authority that WHATWG URL reads for a special scheme).
func atInAuthority(rest string) bool {
	rest = strings.TrimLeft(rest, `/\`)
	if i := strings.IndexAny(rest, `/\?#`); i >= 0 {
		rest = rest[:i]
	}
	return strings.Contains(rest, "@")
}
