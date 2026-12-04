package model

// PoolCheckState is the column pool_check.state (Spec 3.2.8, Spec 5.16.3, ADR-025).
type PoolCheckState string

const (
	PoolCheckPending PoolCheckState = "pending"
	PoolCheckRunning PoolCheckState = "running"
	PoolCheckPassed  PoolCheckState = "passed" // exit code 0; the gate config-check is open
	PoolCheckFailed  PoolCheckState = "failed" // exit code 1; stays until the checksum changes
	PoolCheckError   PoolCheckState = "error"  // each other end of an accepted Pod
)

// PoolCheckStates lists the values of the CHECK list of pool_check.state.
var PoolCheckStates = []PoolCheckState{PoolCheckPending, PoolCheckRunning, PoolCheckPassed, PoolCheckFailed, PoolCheckError}

// Valid reports whether s is a value of the CHECK list of pool_check.state.
func (s PoolCheckState) Valid() bool { return contains(PoolCheckStates, s) }

// GateOpen reports whether the state opens the dispatch gate config-check
// of the pool (Spec 3.2.8): only passed does.
func (s PoolCheckState) GateOpen() bool { return s == PoolCheckPassed }

// InboxResult is the column webhook_inbox.result (Spec 3.2.8, Spec 3.3.11).
type InboxResult string

const (
	InboxMapped  InboxResult = "mapped"  // an enqueue or a task insert ran (Spec 4.5.2 step 5)
	InboxIgnored InboxResult = "ignored" // no work; webhook_inbox.error names the rule
	InboxFailed  InboxResult = "failed"  // the map failed after the last attempt
)

// InboxResults lists the values of the CHECK list of webhook_inbox.result.
var InboxResults = []InboxResult{InboxMapped, InboxIgnored, InboxFailed}

// Valid reports whether r is a value of the CHECK list of webhook_inbox.result.
func (r InboxResult) Valid() bool { return contains(InboxResults, r) }

// Rules of an ignored delivery in webhook_inbox.error (Spec 3.2.8).
const (
	InboxErrorInvalidJSON = "invalid-json" // body not JSON or not an object at the top (ADR-029)
	InboxErrorNoTenant    = "no-tenant"    // installation account in no tenants[].orgs (ADR-026)
)
