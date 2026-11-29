// Package dispatch is the dispatcher of the plumbline-controller leader
// (Spec 4.8, Spec 4.9, Spec 5.12): the claim loop with its gates and caps.
//
// Only the controller leader dispatches (ADR-004): the controller calls
// Dispatcher.Run from leader.Handler.Lead with the fence of its term. The
// loop wakes at NOTIFY plumbline_jobs (I-06), at Wake (a Pod event that
// frees a slot, the end of a hold) and at a poll each 5 s (ADR-004). A pass
// reads the active entries, computes the free slots of the cluster, the
// pools and the tenants, and claims one entry for each pool in YAML order
// until no pool has a free slot or no entry is claimable (Spec 4.9.1).
//
// The dispatcher creates no Pod: each claimed entry goes to the Starter of
// the lifecycle controller (Spec 5.1.5). Its result feeds the gates quota
// and kube-api (Spec 4.9.2, ADR-026).
//
// The patterns of prototype:internal/pgqueue are kept (Spec 2.8.3): the
// wake channel with a poll ticker, and the back-off after a database error.
// The local slots, the in-process run, the heartbeat, the stale recovery and
// the drain are gone: the caps replace the slots (ADR-006), and each job
// runs in its own Pod.
package dispatch
