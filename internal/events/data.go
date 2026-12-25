package events

import "time"

// Timestamp is a time value of data, in TimeFormat (Spec 7.9 field rules;
// Design choice: M5 Q-43).
type Timestamp time.Time

// MarshalJSON implements json.Marshaler with TimeFormat.
func (t Timestamp) MarshalJSON() ([]byte, error) {
	return []byte(`"` + time.Time(t).UTC().Format(TimeFormat) + `"`), nil
}

// UnmarshalJSON implements json.Unmarshaler for RFC 3339 values.
func (t *Timestamp) UnmarshalJSON(b []byte) error {
	var v time.Time
	if err := v.UnmarshalJSON(b); err != nil {
		return err
	}
	*t = Timestamp(v)
	return nil
}

// TimestampOf returns a *Timestamp of v, or nil for the zero time.
func TimestampOf(v time.Time) *Timestamp {
	if v.IsZero() {
		return nil
	}
	t := Timestamp(v)
	return &t
}

// The data of each type, with the JSON names of Spec 7.9 "Typed event
// schema". A field whose value can be unknown (durationMs, node, queueName,
// notBefore, target) is a pointer without omitempty: it is present with the
// JSON value null (Design choice: M5 Q-43).

// JobQueued is the data of job.queued.
type JobQueued struct {
	Reason    string     `json:"reason"`
	Priority  int        `json:"priority"`
	Change    string     `json:"change"` // "inserted" or "updated"
	QueueName *string    `json:"queueName"`
	NotBefore *Timestamp `json:"notBefore"`
}

// The values of JobQueued.Change: the upsert results that write job.queued
// (Spec 7.9).
const (
	ChangeInserted = "inserted"
	ChangeUpdated  = "updated"
)

// JobStarted is the data of job.started.
type JobStarted struct {
	Pool      string  `json:"pool"`
	Class     string  `json:"class"`
	Node      *string `json:"node"`
	Attempt   int     `json:"attempt"`
	QueueName *string `json:"queueName"`
}

// JobFinished is the data of job.finished; DurationMs is null for a job
// that never ran (Spec 7.9).
type JobFinished struct {
	Status           string `json:"status"` // TerminationSummary
	PlumblineOutcome string `json:"plumblineOutcome"`
	Reason           string `json:"reason"`
	DurationMs       *int64 `json:"durationMs"`
	RepositoryStatus string `json:"repositoryStatus"`
}

// RepoStatusChanged is the data of repo.status_changed (OA
// RepositoryStatus values).
type RepoStatusChanged struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// PRCreated is the data of pr.created.
type PRCreated struct {
	PRNumber   int    `json:"prNumber"`
	PRTitle    string `json:"prTitle"`
	BranchName string `json:"branchName"`
	Link       string `json:"link"`
}

// PRMerged is the data of pr.merged; MergedAt is merged_at of the webhook
// payload, else updated_in_db of the cache row, else the time of the write
// (Spec 7.9 row layout; Design choice: M5 Q-44).
type PRMerged struct {
	PRNumber   int       `json:"prNumber"`
	BranchName string    `json:"branchName"`
	Link       string    `json:"link"`
	MergedAt   Timestamp `json:"mergedAt"`
}

// QueueChanged is the data of queue.changed; Target is the organization or
// repository of assigned and cleared, else null.
type QueueChanged struct {
	Queue  string  `json:"queue"`
	Action string  `json:"action"`
	Target *string `json:"target"`
}

// The values of QueueChanged.Action (Spec 7.9).
const (
	QueueCreated  = "created"
	QueueUpdated  = "updated"
	QueueDeleted  = "deleted"
	QueueAssigned = "assigned"
	QueueCleared  = "cleared"
)

// OrgInstallation is the data of org.installed and org.uninstalled.
//
// RepositorySelection is null while org.repository_selection is NULL.
type OrgInstallation struct {
	InstallationID      int64   `json:"installationId"`
	RepositorySelection *string `json:"repositorySelection"`
}
