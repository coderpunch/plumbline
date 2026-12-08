package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
)

// MarshalLimit encodes d as json.Marshal(d) does, but stops at limit bytes:
// ok is false, and b is nil, when the JSON text is above limit (Spec 7.6:
// a dashboard of at most 4 MiB as JSON). It encodes the dashboard one
// element at a time (a string of the notes, a dependency, an update of a
// dependency, a branch, an upgrade of a branch), so that it never holds
// more than limit bytes and the text of one element.
//
// Design decision, ADR-037: json.Marshal holds the whole text before the
// size check, and the escapes of a hostile report can make the text much
// larger than the report.
//
// A dashboard whose notes Build stopped at Input.Limit is above that limit
// as JSON: MarshalLimit then gives ok false at once.
func MarshalLimit(d Dashboard, limit int) (b []byte, ok bool, err error) {
	if d.over {
		return nil, false, nil
	}
	w := &limitWriter{limit: limit}
	if err := w.dashboard(d); err != nil {
		return nil, false, err
	}
	if w.over {
		return nil, false, nil
	}
	return w.b, true, nil
}

// limitWriter collects a JSON text up to limit bytes; over is true when a
// write did not fit, and the writer then writes nothing more.
type limitWriter struct {
	b     []byte
	limit int
	over  bool
}

func (w *limitWriter) raw(p []byte) {
	if w.over {
		return
	}
	if len(w.b)+len(p) > w.limit {
		w.over = true
		w.b = nil
		return
	}
	w.b = append(w.b, p...)
}

func (w *limitWriter) str(s string) { w.raw([]byte(s)) }

// value writes json.Marshal(v).
func (w *limitWriter) value(v any) error {
	if w.over {
		return nil
	}
	p, err := json.Marshal(v)
	if err != nil {
		return err
	}
	w.raw(p)
	return nil
}

// list writes xs as json.Marshal writes a slice: null for nil, else each
// element with elem.
func list[T any](w *limitWriter, xs []T, elem func(T) error) error {
	if xs == nil {
		w.str("null")
		return nil
	}
	w.str("[")
	for i, x := range xs {
		if w.over {
			return nil
		}
		if i > 0 {
			w.str(",")
		}
		if err := elem(x); err != nil {
			return err
		}
	}
	w.str("]")
	return nil
}

// sortedKeys returns the keys of m in the order of json.Marshal.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// object writes m as json.Marshal writes a map: null for nil, else the
// members in the order of their keys, each value with elem.
func object[V any](w *limitWriter, m map[string]V, elem func(V) error) error {
	if m == nil {
		w.str("null")
		return nil
	}
	w.str("{")
	for i, k := range sortedKeys(m) {
		if w.over {
			return nil
		}
		if i > 0 {
			w.str(",")
		}
		if err := w.value(k); err != nil {
			return err
		}
		w.str(":")
		if err := elem(m[k]); err != nil {
			return err
		}
	}
	w.str("}")
	return nil
}

func (w *limitWriter) dashboard(d Dashboard) error {
	str := func(s string) error { return w.value(s) }
	w.str(`{"notes":{"repoProblems":`)
	if err := list(w, d.Notes.RepoProblems, str); err != nil {
		return err
	}
	w.str(`,"warningMessages":`)
	if err := list(w, d.Notes.WarningMessages, str); err != nil {
		return err
	}
	w.str(`,"warningAffectedFiles":`)
	if err := list(w, d.Notes.WarningAffectedFiles, str); err != nil {
		return err
	}
	w.str(`},"deps":`)
	err := object(w, d.Deps, func(m map[string][]PackageFile) error {
		return object(w, m, func(files []PackageFile) error { return list(w, files, w.packageFile) })
	})
	if err != nil {
		return err
	}
	u := d.Updates
	for i, l := range []struct {
		name string
		list []DashboardUpdate
	}{
		{"pendingApproval", u.PendingApproval}, {"awaitingSchedule", u.AwaitingSchedule}, {"errored", u.Errored},
		{"prCreationApprovalRequired", u.PrCreationApprovalRequired}, {"editedOrBlocked", u.EditedOrBlocked},
		{"pendingStatusChecks", u.PendingStatusChecks}, {"ignoredOrBlocked", u.IgnoredOrBlocked},
		{"rateLimited", u.RateLimited}, {"pendingBranchAutomerge", u.PendingBranchAutomerge},
		{"otherBranches", u.OtherBranches}, {"open", u.Open},
	} {
		if i == 0 {
			w.str(`,"updates":{`)
		} else {
			w.str(",")
		}
		w.str(`"` + l.name + `":`)
		if err := list(w, l.list, w.update); err != nil {
			return err
		}
	}
	w.str("}}")
	return nil
}

func (w *limitWriter) packageFile(f PackageFile) error {
	w.str(`{"packageFile":`)
	if err := w.value(f.PackageFile); err != nil {
		return err
	}
	w.str(`,"deps":`)
	if err := list(w, f.Deps, w.dependency); err != nil {
		return err
	}
	w.str("}")
	return nil
}

// dependency writes a Dependency: the fields without updates, then the
// updates (the last field, omitempty) one at a time.
func (w *limitWriter) dependency(d Dependency) error {
	updates := d.Updates
	d.Updates = nil
	if len(updates) == 0 {
		return w.value(d)
	}
	if w.over {
		return nil
	}
	p, err := json.Marshal(d)
	if err != nil {
		return err
	}
	p = p[:len(p)-1] // without the closing brace
	if len(p) > 1 {
		p = append(p, ',')
	}
	w.raw(p)
	w.str(`"updates":`)
	if err := list(w, updates, func(u UpgradeJSON) error { return w.value(u) }); err != nil {
		return err
	}
	w.str("}")
	return nil
}

// nullUpgrades is the end of a DashboardUpdate with nil Upgrades.
var nullUpgrades = []byte(`"upgrades":null}`)

// update writes a DashboardUpdate: the fields without the upgrades, then
// the upgrades (the last field) one at a time.
func (w *limitWriter) update(du DashboardUpdate) error {
	upgrades := du.Upgrades
	du.Upgrades = nil
	if w.over {
		return nil
	}
	p, err := json.Marshal(du)
	if err != nil {
		return err
	}
	if !bytes.HasSuffix(p, nullUpgrades) {
		return errors.New("dashboard: unexpected encoding of DashboardUpdate")
	}
	w.raw(p[:len(p)-len(nullUpgrades)])
	w.str(`"upgrades":`)
	if err := list(w, upgrades, func(u BranchUpgrade) error { return w.value(u) }); err != nil {
		return err
	}
	w.str("}")
	return nil
}
