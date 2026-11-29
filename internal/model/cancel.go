package model

// CancelRequestReason is the column job_cancel.reason (Spec 3.2.6, Spec 3.3.9,
// ADR-026): why a cancel request for an active job exists.
type CancelRequestReason string

const (
	// CancelRequestUser is a request of a user through the API or the UI (rule 1 of Spec 5.9.3).
	CancelRequestUser CancelRequestReason = "user"
	// CancelRequestSuspend is a system stop of App Sync for a suspended organization (rule 2).
	CancelRequestSuspend CancelRequestReason = "suspend"
	// CancelRequestRemoved is a system stop of App Sync for a removed organization or repository (rule 2).
	CancelRequestRemoved CancelRequestReason = "removed"
)

// CancelRequestReasons lists the values of the CHECK list of job_cancel.reason.
var CancelRequestReasons = []CancelRequestReason{CancelRequestUser, CancelRequestSuspend, CancelRequestRemoved}

// Valid reports whether r is a value of the CHECK list of job_cancel.reason.
func (r CancelRequestReason) Valid() bool { return contains(CancelRequestReasons, r) }

// System reports whether r is a system stop (suspend or removed): rule 2 of
// Spec 5.9.3. The requester of a system stop is SystemAppSync.
func (r CancelRequestReason) System() bool {
	return r == CancelRequestSuspend || r == CancelRequestRemoved
}

// SystemAppSync is job_cancel.requested_by of a system stop (Spec 3.2.6, Spec 5.10.1).
const SystemAppSync = "system:app-sync"

// CancelReason is why the controller stops an active job (Spec 5.1.7,
// Launcher.Cancel). It is not stored: job_cancel.reason is CancelRequestReason.
type CancelReason string

const (
	CancelByUser     CancelReason = "user"       // API or UI; job_cancel reason "user"
	CancelMaxPending CancelReason = "maxpending" // Spec 5.1.6
	CancelNodeLost   CancelReason = "node-lost"  // Spec 5.10
	CancelSystem     CancelReason = "system"     // App Sync; job_cancel reason "suspend" or "removed" (Spec 4.3)
)

// CancelReasons lists the values of Spec 5.1.7.
var CancelReasons = []CancelReason{CancelByUser, CancelMaxPending, CancelNodeLost, CancelSystem}

// Valid reports whether r is one of the values of Spec 5.1.7.
func (r CancelReason) Valid() bool { return contains(CancelReasons, r) }
