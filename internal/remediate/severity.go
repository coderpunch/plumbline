// Package remediate holds the rules of the OSV remediate scheduler (Spec
// 4.11): the severity rule of the CLI (Spec 4.11.5), the datasource to
// ecosystem map and the name rules (Spec 4.11.6). The scan task is in the
// sub-package scan, the archive reader in osv.
package remediate

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	gocvss30 "github.com/pandatix/go-cvss/30"
	gocvss31 "github.com/pandatix/go-cvss/31"
	gocvss40 "github.com/pandatix/go-cvss/40"

	"github.com/coderpunch/plumbline/internal/remediate/osv"
)

// Severity values (Spec 4.11.5): the CVSS ratings, the GitHub advisory
// names and UNKNOWN.
const (
	SeverityNone     = "NONE"
	SeverityLow      = "LOW"
	SeverityMedium   = "MEDIUM"
	SeverityModerate = "MODERATE"
	SeverityHigh     = "HIGH"
	SeverityCritical = "CRITICAL"
	SeverityUnknown  = "UNKNOWN"
)

// MaxVectorBytes is the length limit of a CVSS vector. A longer vector is
// a parse failure, which gives UNKNOWN (Design choice: M5 Q-74; a vector of
// all CVSS 4.0 metrics has about 200 bytes).
const MaxVectorBytes = 512

// ErrVector is the error of a vector that VectorSeverity cannot rate.
var ErrVector = errors.New("remediate: CVSS vector without a base severity")

// VectorSeverity rates a CVSS 3.0, 3.1 or 4.0 vector with
// github.com/pandatix/go-cvss and the rating bands of FIRST: NONE (0.0),
// LOW, MEDIUM, HIGH, CRITICAL (Spec 4.11.5). The version comes from the
// prefix of the vector, as in the CLI (ae-cvss-calculator fromVector). A
// vector without a known prefix, a vector that does not parse and an
// over-long vector return ErrVector. As in the CLI, a CVSS 3.x vector is
// rated by its base score (temporal and environmental metrics do not
// count), and a CVSS 4.0 vector by its score with all metrics that it has
// (the baseScore of ae-cvss-calculator for 4.0 includes the threat and
// environmental metrics; testdata/cvss_golden.jsonl pins both).
func VectorSeverity(v string) (string, error) {
	if len(v) > MaxVectorBytes {
		return "", ErrVector
	}
	var (
		rating string
		err    error
	)
	switch {
	case strings.HasPrefix(v, "CVSS:3.0/"):
		var c *gocvss30.CVSS30
		if c, err = gocvss30.ParseVector(v); err == nil {
			rating, err = gocvss30.Rating(c.BaseScore())
		}
	case strings.HasPrefix(v, "CVSS:3.1/"):
		var c *gocvss31.CVSS31
		if c, err = gocvss31.ParseVector(v); err == nil {
			rating, err = gocvss31.Rating(c.BaseScore())
		}
	case strings.HasPrefix(v, "CVSS:4.0/"):
		var c *gocvss40.CVSS40
		if c, err = gocvss40.ParseVector(v); err == nil {
			rating, err = gocvss40.Rating(c.Score())
		}
	default:
		return "", ErrVector
	}
	if err != nil || rating == "" {
		return "", ErrVector
	}
	return rating, nil
}

// AdvisorySeverity is the rule of the CLI for one advisory and one
// affected entry (Spec 4.11.5; renovate/lib/workers/repository/process/
// vulnerabilities.ts extractSeverityDetails): the first vector that is
// present of severity[type CVSS_V4].score, severity[type CVSS_V3].score
// and affected.database_specific.cvss decides; a parse failure gives
// UNKNOWN and never falls through. Without a vector, a GHSA- advisory with
// database_specific.severity gives that value in upper case. Else UNKNOWN.
//
// "Present" follows the JavaScript of the CLI: a missing or null score
// passes to the next source (the ?? operator), and a present but falsy
// score (an empty string, 0, false) ends the vector chain without a vector,
// so the GHSA rule applies.
func AdvisorySeverity(rec *osv.Record, a osv.Affected) string {
	vector, ok := firstVector(rec, a)
	if ok && truthy(vector) {
		var s string
		if err := json.Unmarshal(vector, &s); err != nil {
			return SeverityUnknown // a number or an object: no CVSS vector
		}
		sev, err := VectorSeverity(s)
		if err != nil {
			return SeverityUnknown
		}
		return sev
	}
	if strings.HasPrefix(rec.ID, "GHSA-") && truthy(rec.DatabaseSpecificSeverity) {
		var s string
		if err := json.Unmarshal(rec.DatabaseSpecificSeverity, &s); err != nil {
			return SeverityUnknown
		}
		return strings.ToUpper(s)
	}
	return SeverityUnknown
}

// firstVector returns V4 ?? V3 ?? database_specific.cvss; ok is false if
// all three are missing or null.
func firstVector(rec *osv.Record, a osv.Affected) (json.RawMessage, bool) {
	for _, typ := range []string{"CVSS_V4", "CVSS_V3"} {
		for _, it := range rec.Severity {
			if it.Null || it.Type != typ {
				continue
			}
			// find() returns the first item of the type; its score decides
			// whether the chain goes on.
			if !nullish(it.Score) {
				return it.Score, true
			}
			break
		}
	}
	var ds struct {
		CVSS json.RawMessage `json:"cvss"`
	}
	if bytes.HasPrefix(bytes.TrimSpace(a.DatabaseSpecific), []byte("{")) && json.Unmarshal(a.DatabaseSpecific, &ds) == nil && !nullish(ds.CVSS) {
		return ds.CVSS, true
	}
	return nil, false
}

// nullish is the JavaScript null or undefined.
func nullish(v json.RawMessage) bool {
	v = bytes.TrimSpace(v)
	return len(v) == 0 || bytes.Equal(v, []byte("null"))
}

// truthy is the JavaScript truth of a JSON value.
func truthy(v json.RawMessage) bool {
	v = bytes.TrimSpace(v)
	if nullish(v) {
		return false
	}
	switch string(v) {
	case `""`, "false", "0", "-0", "0.0":
		return false
	}
	if v[0] >= '0' && v[0] <= '9' || v[0] == '-' {
		var f float64
		if json.Unmarshal(v, &f) == nil && f == 0 {
			return false
		}
	}
	return true
}

// rank is the order of Spec 4.11.5 (renovate/lib/util/vulnerability/
// utils.ts severityOrder): MEDIUM and MODERATE share a rank, UNKNOWN has the
// highest rank, NONE is below LOW. Design choice: another value (a GitHub
// severity that the CLI does not know) ranks as UNKNOWN: an over-trigger is
// safe, a miss is not.
func rank(sev string) int {
	switch strings.ToUpper(sev) {
	case SeverityNone:
		return 0
	case SeverityLow:
		return 1
	case SeverityMedium, SeverityModerate:
		return 2
	case SeverityHigh:
		return 3
	case SeverityCritical:
		return 4
	default:
		return 5
	}
}

// Meets reports whether an advisory severity meets the minimum severity of
// an organization (the table of Spec 4.11.5). NONE meets no minimum;
// UNKNOWN meets each minimum.
func Meets(sev, minSeverity string) bool {
	r := rank(sev)
	return r > 0 && r >= rank(minSeverity)
}
