// Package osv reads the OSV export of one ecosystem for the remediate scan
// (Spec 4.11.3 "Data source"): the record fields that the scan uses, and
// the reader of the untrusted archive <ECOSYSTEM>/all.zip with its caps.
package osv

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Record is one OSV advisory with only the fields of Spec 4.11.3 "Data
// source": id, modified, withdrawn, affected[].package.ecosystem,
// affected[].package.name, affected[].ranges, affected[].database_specific,
// severity and database_specific.severity. The decode is not strict: an
// unknown member is ignored (OSV records carry many more fields).
type Record struct {
	ID       string
	Modified time.Time
	// Withdrawn is the JavaScript truth of the member withdrawn (Truthy),
	// as the CLI reads it: a withdrawn time or another truthy value (Spec
	// 4.11.3 step 3: the scan skips withdrawn advisories).
	Withdrawn bool
	Affected  []Affected
	// Severity is the list severity[] as raw JSON items (Spec 4.11.5 rules
	// 1 and 2). Each item keeps its raw form, so the severity rule can
	// follow the JavaScript rule of the CLI for odd values.
	Severity []SeverityItem
	// DatabaseSpecificSeverity is database_specific.severity (raw), or nil
	// (Spec 4.11.5 rule 4).
	DatabaseSpecificSeverity json.RawMessage
}

// Affected is one entry of affected[].
type Affected struct {
	Ecosystem, Name string
	// Ranges is affected[].ranges. The scan reads it but does not use it
	// for the match and stores no range (Spec 4.11.3).
	Ranges json.RawMessage
	// DatabaseSpecific is affected[].database_specific (raw); its member
	// cvss is rule 3 of Spec 4.11.5 (RUSTSEC).
	DatabaseSpecific json.RawMessage
}

// SeverityItem is one item of severity[]: its type and its raw score.
type SeverityItem struct {
	Type  string
	Score json.RawMessage
	// Null is true for an item that is not an object (JSON null or another
	// value): the CLI's find() cannot read its type.
	Null bool
}

// ErrBrokenRecord is returned by ParseRecord for an entry that is not an
// OSV record the scan can use: not a JSON object, no string id of 1 to 256
// bytes, an id with U+0000 (a text column of PostgreSQL cannot hold it, so
// the seen set write would fail on each run), no RFC 3339 modified time,
// or an affected member that is not a list of objects. Spec 4.11.3: the scan skips such a record and counts it
// in the task log.
var ErrBrokenRecord = errors.New("osv: broken record")

// MaxIDBytes is the length limit of an advisory ID: the CHECK of
// remediate_advisory_seen.advisory_id (Spec 3.2.15). Design choice: a
// longer ID is a broken record, because the seen set cannot hold it.
const MaxIDBytes = 256

type rawRecord struct {
	ID               json.RawMessage `json:"id"`
	Modified         json.RawMessage `json:"modified"`
	Withdrawn        json.RawMessage `json:"withdrawn"`
	Affected         json.RawMessage `json:"affected"`
	Severity         json.RawMessage `json:"severity"`
	DatabaseSpecific json.RawMessage `json:"database_specific"`
}

type rawAffected struct {
	Package          json.RawMessage `json:"package"`
	Ranges           json.RawMessage `json:"ranges"`
	DatabaseSpecific json.RawMessage `json:"database_specific"`
}

type rawPackage struct {
	Ecosystem json.RawMessage `json:"ecosystem"`
	Name      json.RawMessage `json:"name"`
}

// ParseRecord decodes one archive entry. Members with an unexpected JSON
// type are read as absent where the rule of the CLI allows it (the
// severity members, the package of an affected entry); see ErrBrokenRecord
// for the cases that skip the record.
func ParseRecord(b []byte) (*Record, error) {
	var raw rawRecord
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, ErrBrokenRecord
	}
	var rec Record
	if err := json.Unmarshal(raw.ID, &rec.ID); err != nil || rec.ID == "" || len(rec.ID) > MaxIDBytes || strings.IndexByte(rec.ID, 0) >= 0 {
		return nil, ErrBrokenRecord
	}
	var mod string
	if err := json.Unmarshal(raw.Modified, &mod); err != nil {
		return nil, ErrBrokenRecord
	}
	t, err := time.Parse(time.RFC3339Nano, mod)
	if err != nil {
		return nil, ErrBrokenRecord
	}
	// The precision of remediate_advisory_seen.modified (timestamptz) is a
	// microsecond, and pgx cuts a stored time the same way: the cut keeps
	// the seen check (Spec 4.11.3 step 3) equal to the stored value.
	rec.Modified = t.UTC().Truncate(time.Microsecond)
	// Spec 4.11.3 step 3 copies the rule of the CLI
	// (renovate/lib/workers/repository/process/vulnerabilities.ts L252:
	// `if (osvVulnerability.withdrawn)`): only a truthy value withdraws the
	// advisory. A falsy value (null, "", false, 0) keeps the record in the
	// scan, as the CLI fixes such an advisory in the job; a miss is worse
	// than an over-trigger (Spec 4.11.5).
	rec.Withdrawn = Truthy(raw.Withdrawn)
	if !Nullish(raw.Affected) {
		var list []json.RawMessage
		if err := json.Unmarshal(raw.Affected, &list); err != nil {
			return nil, ErrBrokenRecord
		}
		for _, item := range list {
			var ra rawAffected
			if err := json.Unmarshal(item, &ra); err != nil {
				return nil, ErrBrokenRecord
			}
			a := Affected{Ranges: ra.Ranges, DatabaseSpecific: ra.DatabaseSpecific}
			var p rawPackage
			if json.Unmarshal(ra.Package, &p) == nil {
				// A package that is not an object, or a member that is not
				// a string, gives an entry that matches nothing.
				_ = json.Unmarshal(p.Ecosystem, &a.Ecosystem)
				_ = json.Unmarshal(p.Name, &a.Name)
			}
			rec.Affected = append(rec.Affected, a)
		}
	}
	var items []json.RawMessage
	if json.Unmarshal(raw.Severity, &items) == nil {
		for _, item := range items {
			var si struct {
				Type  json.RawMessage `json:"type"`
				Score json.RawMessage `json:"score"`
			}
			if bytes.HasPrefix(bytes.TrimSpace(item), []byte("{")) && json.Unmarshal(item, &si) == nil {
				s := SeverityItem{Score: si.Score}
				_ = json.Unmarshal(si.Type, &s.Type)
				rec.Severity = append(rec.Severity, s)
				continue
			}
			rec.Severity = append(rec.Severity, SeverityItem{Null: true})
		}
	}
	var ds struct {
		Severity json.RawMessage `json:"severity"`
	}
	if bytes.HasPrefix(bytes.TrimSpace(raw.DatabaseSpecific), []byte("{")) && json.Unmarshal(raw.DatabaseSpecific, &ds) == nil {
		rec.DatabaseSpecificSeverity = ds.Severity
	}
	return &rec, nil
}

// Nullish reports the JavaScript null or undefined of a JSON member: the
// member is absent or null. The CLI reads the OSV records with JSON.parse,
// so each rule of the scan that copies a rule of the CLI reads the values
// as JavaScript does (Spec 4.11.3 step 3, Spec 4.11.5).
func Nullish(v json.RawMessage) bool {
	v = bytes.TrimSpace(v)
	return len(v) == 0 || bytes.Equal(v, []byte("null"))
}

// Truthy reports the JavaScript truth of a JSON value v (a member of a
// record that json.Unmarshal read): false for an absent member, null,
// false, the empty string and each number that JSON.parse reads as 0 (0,
// -0, 0.0, 0e0, and a number below the smallest float, such as 1e-400);
// true for each other value, also a string such as "0", [] and {}.
func Truthy(v json.RawMessage) bool {
	v = bytes.TrimSpace(v)
	switch {
	case Nullish(v), string(v) == `""`, string(v) == "false":
		return false
	case v[0] == '-' || '0' <= v[0] && v[0] <= '9':
		// A number above the largest float is Infinity in JavaScript, which
		// is truthy; json.Unmarshal refuses it.
		var f float64
		return json.Unmarshal(v, &f) != nil || f != 0
	}
	return true
}
