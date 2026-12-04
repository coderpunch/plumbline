// Package lifecycle is the job lifecycle controller of the
// plumbline-controller leader (Spec 5.1, Spec 5.5, Spec 5.9, Spec 5.10,
// Spec 5.11).
//
// The dispatcher claims a job and hands it to Controller.Start (the
// dispatch.Starter seam). Start runs the steps of Spec 5.1.5 after the
// claim: the job token and the preset token, the job API token, the job
// configuration, the Secret, the Pod, the owner patch and the write
// "starting". Controller.Run is the rest of one leader term: a client-go
// watch of the job Pods in plumbline-jobs drives each job through running
// and finishing to its history row; it follows the container log into
// stored chunks (Spec 5.11.1), runs the timers of Spec 5.1.6, acts on the
// cancel requests (NOTIFY plumbline_jobs 'cancel' and a poll), watches the
// Kata nodes for node loss (Spec 5.10.4) and adopts the Pods of an old
// leader (Spec 5.10.6).
//
// Each database write runs behind the fence of the term (Spec 5.10.5,
// ADR-005). A write whose fence fails ends the term: Run returns
// queue.ErrNotLeader, and the new leader adopts the jobs.
//
// Step 4 of Spec 5.1.5 creates the Valkey user plb-job-<jobId> through
// Options.KV (the depot-kv monitor, Spec 6.3) unless the effective
// depot.kv of the pool is off or depot-kv is down; a failed create lets the
// job run without RENOVATE_REDIS_URL. Each end of an attempt deletes the
// user in the same step as the token revoke, before the delete of the job
// Secret (endCredentials). Options.Governance gets the rate hooks of Spec
// 6.7 and Spec 6.10: the snapshot around the Pod with measurePerJob, the
// secondary hold before the write that frees the slot of the job, and the
// refresh after each job end. A nil KV or
// Governance keeps the M1 behaviour.
//
// Spec 5.1.7 gives the interface in a package "execution"; the names are a
// design decision of the spec. Here they are Launcher, ClaimedJob and
// CancelReason of the package lifecycle.
package lifecycle
