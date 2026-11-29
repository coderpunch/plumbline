package model

import (
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// JobState is the column job.state (Spec 3.2.6, Spec 3.3.1, Spec 5.1.4).
type JobState string

const (
	// JobPending waits for a claim (Spec 4.7).
	JobPending JobState = "pending"
	// JobClaimed: the dispatcher claimed the job; the controller mints the credentials.
	JobClaimed JobState = "claimed"
	// JobStarting: the Secret and the Pod exist; the Pod is not Running yet.
	JobStarting JobState = "starting"
	// JobRunning: the Pod phase is Running.
	JobRunning JobState = "running"
	// JobFinishing: the container ended, or a cancel, a node loss or maxPending stopped the job.
	JobFinishing JobState = "finishing"
)

// JobStates lists the values in the order of the CHECK list of job.state.
var JobStates = []JobState{JobPending, JobClaimed, JobStarting, JobRunning, JobFinishing}

// Valid reports whether s is a value of the CHECK list of job.state.
func (s JobState) Valid() bool { return contains(JobStates, s) }

// Active reports whether s is one of the active states claimed, starting,
// running and finishing (Spec 3.2.6 column rule of job.state, ADR-004).
func (s JobState) Active() bool { return s.Valid() && s != JobPending }

// ActiveJobStatus is the EE ActiveJobStatus of the state (Spec 5.9.5,
// EE-076): "pending" for pending, "running" for each active state.
func (s JobState) ActiveJobStatus() string {
	if s == JobPending {
		return "pending"
	}
	return "running"
}

// JobID is the ID of a job in its string form: the lower-case canonical
// form of the uuid of job.id (Spec 3.2.1; the EE schema JobId is a string
// with the format uuid, EE-096). Pod and Secret names use this form
// (Spec 5.2.1, Spec 5.1.7 ClaimedJob.ID "lower case").
type JobID string

// NewJobID returns a new random job ID (Spec 3.3.2 parameter $1).
func NewJobID() JobID { return JobIDFromUUID(uuid.New()) }

// JobIDFromUUID returns the string form of u.
func JobIDFromUUID(u uuid.UUID) JobID { return JobID(u.String()) }

// ParseJobID parses a job ID from the API or a label. It accepts only the
// canonical 36-character form of a uuid, in any letter case, and returns the
// lower-case form.
//
// Design choice: the other forms that uuid.Parse accepts (braces, "urn:uuid:",
// 32 hex characters) are refused, so that one job has exactly one name.
func ParseJobID(s string) (JobID, error) {
	if len(s) != 36 {
		return "", fmt.Errorf("job ID %q: not a canonical uuid", s)
	}
	u, err := uuid.Parse(s)
	if err != nil {
		return "", fmt.Errorf("job ID %q: %w", s, err)
	}
	return JobIDFromUUID(u), nil
}

// UUID returns the uuid of the ID. It panics if id is not a valid job ID.
// Use it only for IDs that come from ParseJobID, NewJobID or JobIDFromUUID.
func (id JobID) UUID() uuid.UUID { return uuid.MustParse(string(id)) }

// Valid reports whether id is in the lower-case canonical form.
func (id JobID) Valid() bool {
	p, err := ParseJobID(string(id))
	return err == nil && p == id
}

// String returns the ID as text.
func (id JobID) String() string { return string(id) }

func contains[T comparable](list []T, v T) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// joinValues lists the values of a set for the errors of the parse helpers.
func joinValues[T ~string](list []T) string {
	s := make([]string, len(list))
	for i, v := range list {
		s[i] = string(v)
	}
	return strings.Join(s, ", ")
}

// parseEnum returns v as T if it is in list, else an error that names the set.
func parseEnum[T ~string](set string, list []T, v string) (T, error) {
	t := T(v)
	if contains(list, t) {
		return t, nil
	}
	return "", fmt.Errorf("%s %q: not one of %s", set, v, joinValues(list))
}
