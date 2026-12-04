// Package kvadmin is the depot-kv part of plumbline-controller (Spec 6.2,
// Spec 6.3, Spec 6.5, Spec 6.7, Spec 10.1.3, Spec 10.4.5): the admin
// connection to Valkey, the per-job ACL users, the INFO read with its
// metrics, the cold-L1 state, the ACL reconcile, the depot-kv-purge task and
// the key count of the measurement plan (Spec 6.10 step 9).
//
// Only the controller uses this package (ADR-013). It never reads or writes
// the value of a cache key of Renovate; it reads key names only for the
// prefix deletion and the key count (Spec 6.2).
package kvadmin

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/jobconfig"
)

// UserPrefix is the prefix of the name of each job ACL user (Spec 6.3).
const UserPrefix = "plb-job-"

// UserName returns the ACL user of a job: plb-job-<jobId> with the lower
// case job ID (Spec 6.3). The name is the same for each attempt.
func UserName(jobID uuid.UUID) string { return UserPrefix + jobID.String() }

// KeyPrefix returns the key prefix of a trust domain: plb:<domainId>:
// (Spec 6.3, Spec 6.4).
func KeyPrefix(domainID string) string { return "plb:" + domainID + ":" }

// PasswordHash returns the SHA-256 of a password as 64 lowercase hex
// digits, the only hash form that Valkey accepts after '#' (Spec 6.2).
func PasswordHash(password string) string {
	s := sha256.Sum256([]byte(password))
	return hex.EncodeToString(s[:])
}

// writeCommands is the fixed write set of Spec 6.3: the read-only user gets
// depot.kv.jobCommands without these entries (design decision, ADR-036).
var writeCommands = []string{"set", "del"}

// ReadOnlyCommands returns jobCommands without the write set of Spec 6.3
// (set, del), in the same order.
func ReadOnlyCommands(jobCommands []string) []string {
	out := make([]string, 0, len(jobCommands))
	for _, c := range jobCommands {
		if !slices.Contains(writeCommands, c) {
			out = append(out, c)
		}
	}
	return out
}

// ErrInvalidDomain is the error of a domain ID that does not match
// jobconfig.DomainPattern. The check comes before an ID reaches an ACL key
// pattern or a SCAN MATCH pattern (design choice: M2 Q-11).
var ErrInvalidDomain = errors.New("kvadmin: the trust domain ID is not valid")

// UserRules returns the arguments of ACL SETUSER after the user name for a
// job user of the domain (Spec 6.3 "Initial commands"):
//
//	rw: on resetpass #<hash> resetkeys ~plb:<domainId>:* resetchannels -@all +<command>...
//	ro: on resetpass #<hash> resetkeys %R~plb:<domainId>:* resetchannels -@all +<command>...
//
// The read-and-write user gets one +<command> for each entry of
// depot.kv.jobCommands; the read-only user gets the list without set and
// del (ReadOnlyCommands) and the read key pattern %R~. resetpass comes
// before #<hash>, so that a second ACL SETUSER of the same user removes the
// password of an earlier attempt (Spec 6.3, test IT-12). access is
// jobconfig.KVReadWrite or jobconfig.KVReadOnly.
func UserRules(domainID, access string, jobCommands []string, passwordHash string) ([]string, error) {
	if !jobconfig.ValidDomainID(domainID) {
		return nil, ErrInvalidDomain
	}
	if !hashRe.MatchString(passwordHash) {
		return nil, errors.New("kvadmin: the password hash is not 64 lowercase hex digits")
	}
	var keys string
	commands := jobCommands
	switch access {
	case jobconfig.KVReadWrite:
		keys = "~" + KeyPrefix(domainID) + "*"
	case jobconfig.KVReadOnly:
		keys = "%R~" + KeyPrefix(domainID) + "*"
		commands = ReadOnlyCommands(jobCommands)
	default:
		return nil, fmt.Errorf("kvadmin: access %q is not %q or %q", access, jobconfig.KVReadWrite, jobconfig.KVReadOnly)
	}
	if len(commands) == 0 {
		return nil, errors.New("kvadmin: the job command list is empty")
	}
	out := []string{"on", "resetpass", "#" + passwordHash, "resetkeys", keys, "resetchannels", "-@all"}
	for _, c := range commands {
		out = append(out, "+"+c)
	}
	return out, nil
}

// hashRe is the SHA-256 form of Spec 6.2; anyHexRe finds such a value in a
// server answer, so that no error text carries a password hash.
var (
	hashRe   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	anyHexRe = regexp.MustCompile(`[0-9a-fA-F]{64}`)
)

// redactedError hides each 64 hex digit value of an error text: an answer
// of Valkey to ACL SETUSER can repeat the rule that holds the password hash.
type redactedError struct{ err error }

func (e redactedError) Error() string { return anyHexRe.ReplaceAllString(e.err.Error(), "[redacted]") }
func (e redactedError) Unwrap() error { return e.err }

func redact(err error) error {
	if err == nil {
		return nil
	}
	return redactedError{err: err}
}
