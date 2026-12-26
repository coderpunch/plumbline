package kvadmin

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"sync"

	"github.com/coderpunch/plumbline/internal/metrics"
)

// ErrFakeDown is the error of a Fake that is down.
var ErrFakeDown = errors.New("kvadmin fake: depot-kv is down")

// Fake is an in-memory Admin for the tests of this package and of the role
// wiring. It keeps the ACL users with their rules, the key names and an INFO
// answer. Its methods are safe for concurrent use.
type Fake struct {
	mu sync.Mutex

	runID   string
	values  metrics.DepotKVInfo
	down    bool
	failSet bool
	failDel bool
	acl     map[string][]string // user: the rules of its last ACL SETUSER
	keys    map[string]bool
	calls   []string
	purges  []int
	cursors map[uint64]string // cursor: the last key name of its page
	next    uint64
}

// NewFake returns a Fake with the run_id "run-1", the admin user
// plumbline-admin and no job user.
func NewFake() *Fake {
	return &Fake{runID: "run-1", acl: map[string][]string{"plumbline-admin": nil},
		keys: map[string]bool{}, cursors: map[uint64]string{}}
}

// Restart models a Valkey restart (Spec 6.3, Spec 6.9): a new run_id, no job
// user (Plumbline saves no ACL file) and no key (no persistence).
func (f *Fake) Restart(runID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runID = runID
	for u := range f.acl {
		if strings.HasPrefix(u, UserPrefix) {
			delete(f.acl, u)
		}
	}
	f.keys = map[string]bool{}
}

// SetDown makes every call fail (true) or work again (false).
func (f *Fake) SetDown(down bool) {
	f.mu.Lock()
	f.down = down
	f.mu.Unlock()
}

// SetValues sets the INFO values.
func (f *Fake) SetValues(v metrics.DepotKVInfo) {
	f.mu.Lock()
	f.values = v
	f.mu.Unlock()
}

// FailSetUser makes ACL SETUSER fail (true) or work again (false).
func (f *Fake) FailSetUser(fail bool) {
	f.mu.Lock()
	f.failSet = fail
	f.mu.Unlock()
}

// FailDelUser makes ACL DELUSER fail (true) or work again (false).
func (f *Fake) FailDelUser(fail bool) {
	f.mu.Lock()
	f.failDel = fail
	f.mu.Unlock()
}

// User returns the rules of the last ACL SETUSER of a user.
func (f *Fake) User(user string) ([]string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.acl[user]
	return slices.Clone(r), ok
}

// AddUser adds a user without a call record (a user that another term made).
func (f *Fake) AddUser(user string, rules ...string) {
	f.mu.Lock()
	f.acl[user] = rules
	f.mu.Unlock()
}

// AddKeys adds key names.
func (f *Fake) AddKeys(keys ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range keys {
		f.keys[k] = true
	}
}

// KeyNames returns the sorted key names.
func (f *Fake) KeyNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return sortedKeys(f.keys)
}

// Calls returns the commands in order: "INFO", "ACL SETUSER <user>",
// "ACL DELUSER <user>", "ACL USERS", "PURGE <match> <batch>", "NAMES <match>
// <batch>".
func (f *Fake) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// ResetCalls clears the call record.
func (f *Fake) ResetCalls() {
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
}

// PurgeSizes returns the count of deleted keys of each page.
func (f *Fake) PurgeSizes() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.purges)
}

func (f *Fake) call(c string) error {
	f.calls = append(f.calls, c)
	if f.down {
		return ErrFakeDown
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func (f *Fake) Info(context.Context) (Info, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("INFO"); err != nil {
		return Info{}, err
	}
	return Info{RunID: f.runID, DepotKVInfo: f.values}, nil
}

func (f *Fake) SetUser(_ context.Context, user string, rules []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("ACL SETUSER " + user); err != nil {
		return err
	}
	if f.failSet {
		// The text repeats the rules, as a Valkey syntax error can.
		return redact(fmt.Errorf("kvadmin fake: ACL SETUSER %s %s: failed", user, strings.Join(rules, " ")))
	}
	f.acl[user] = slices.Clone(rules)
	return nil
}

func (f *Fake) DelUser(_ context.Context, user string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("ACL DELUSER " + user); err != nil {
		return err
	}
	if f.failDel {
		return errors.New("kvadmin fake: ACL DELUSER failed")
	}
	delete(f.acl, user)
	return nil
}

func (f *Fake) Users(context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("ACL USERS"); err != nil {
		return nil, err
	}
	return sortedKeys(f.acl), nil
}

// page returns the names of one page: at most batch names that match, in
// sorted order after the position of the cursor. A key deleted between two
// pages does not move the position: as in Valkey, a key that exists during
// the whole scan is returned. It supports only a pattern that ends with one
// '*' (a prefix), as the purge and the key count send.
func (f *Fake) page(call string, cursor uint64, match string, batch int) (uint64, []string, error) {
	if err := f.call(fmt.Sprintf("%s %s %d", call, match, batch)); err != nil {
		return 0, nil, err
	}
	prefix, ok := strings.CutSuffix(match, "*")
	if !ok || strings.ContainsAny(prefix, `*?[\`) {
		return 0, nil, fmt.Errorf("kvadmin fake: MATCH %q is not a prefix pattern", match)
	}
	after := ""
	if cursor != 0 {
		if after, ok = f.cursors[cursor]; !ok {
			return 0, nil, fmt.Errorf("kvadmin fake: unknown cursor %d", cursor)
		}
	}
	var out []string
	for _, k := range sortedKeys(f.keys) {
		if !strings.HasPrefix(k, prefix) || cursor != 0 && k <= after {
			continue
		}
		if len(out) == batch {
			f.next++
			f.cursors[f.next] = out[batch-1]
			return f.next, out, nil
		}
		out = append(out, k)
	}
	return 0, out, nil
}

func (f *Fake) PurgePage(_ context.Context, cursor uint64, match string, batch int) (uint64, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	next, keys, err := f.page("PURGE", cursor, match, batch)
	if err != nil {
		return 0, 0, err
	}
	f.purges = append(f.purges, len(keys))
	for _, k := range keys {
		delete(f.keys, k)
	}
	return next, int64(len(keys)), nil
}

func (f *Fake) NamesPage(_ context.Context, cursor uint64, match string, batch int) (uint64, []Name, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	next, keys, err := f.page("NAMES", cursor, match, batch)
	names := make([]Name, len(keys))
	for i, k := range keys {
		h := fnv.New64a()
		_, _ = h.Write([]byte(k))
		names[i] = Name{Start: k[:min(nameBytes, len(k))], Hash: h.Sum64()}
	}
	return next, names, err
}
