package lifecycle

import (
	"context"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/coderpunch/plumbline/internal/jobconfig"
)

// kvUserPrefix is the prefix of the Valkey user of a job: plb-job-<jobId>
// (Spec 5.1.5 step 4, Spec 6.3).
const kvUserPrefix = "plb-job-"

// kvUserName returns the Valkey user of a job, the fixed name of step 4 of
// Spec 5.1.5 (also the value of job.valkey_user, Spec 5.10.6).
func kvUserName(jobID string) string { return kvUserPrefix + jobID }

// envRedisURL starts the env line of the Valkey user (Spec 5.2.4, Spec 6.8).
const envRedisURL = "RENOVATE_REDIS_URL="

// kvCallTimeout bounds one ACL SETUSER or ACL DELUSER of the lifecycle.
//
// Design choice: Spec 6.3 gives no value. 5 s, the call timeout of the
// depot-kv monitor (kvadmin.DefaultCallTimeout): a Valkey that does not
// answer must not hold a start or an end of a job for long. A failed create
// lets the job run without depot-kv (Spec 5.1.5); a failed delete is done
// by the next ACL reconcile (Spec 6.3).
const kvCallTimeout = 5 * time.Second

// createKVUser is step 4 of Spec 5.1.5 (Spec 6.3 "Per-job ACL user"): it
// makes the password of the job, sends ACL SETUSER through Options.KV and
// returns the user for the job configuration. It returns nil, and the job
// gets no RENOVATE_REDIS_URL, when:
//
//   - Options.KV is nil (depot.kv.enabled false: no depot-kv monitor);
//   - the effective depot.kv of the pool is off (Spec 6.3 rule 1);
//   - depot-kv is down (Spec 6.9: the controller does not try step 4);
//     the job is still reported to the monitor with KVUsers.Started for
//     the cold-L1 rule (Spec 6.7 step 4);
//   - ACL SETUSER fails: the job starts without L1 and the controller logs
//     one warning; the monitor counts
//     plumbline_depot_kv_acl_operations_total{op="create",result="error"}
//     (Spec 5.1.5 failure table, Spec 6.3, ADR-036).
//
// The password goes only into the RENOVATE_REDIS_URL line of the env key
// and into the redact key of the job Secret (Spec 6.3); Valkey gets its
// SHA-256. It reaches Options.Redact before any log line about the job.
func (c *Controller) createKVUser(ctx context.Context, js *jobState, log logger) *jobconfig.KVUser {
	if c.o.KV == nil {
		return nil
	}
	job := js.job
	access, err := c.o.Builder.KVAccess(job.Pool, job.Tenant, job.Repository)
	if err != nil {
		// Design choice: the pool and the tenant were checked before the
		// mint, so this does not happen; the job runs without depot-kv.
		log.Warn("lifecycle: the depot-kv access of the job is not known; the job runs without depot-kv", "error", err.Error())
		return nil
	}
	if access == jobconfig.KVOff {
		return nil
	}
	domain := jobconfig.DomainID(job.Tenant, c.o.Builder.CredentialSetFiles(job.Repository))
	if c.o.KV.Down() {
		// Spec 6.7 cold-L1 rule details: the dispatcher started this job for
		// the domain, so it is "that first job" of a cold domain also without
		// a Valkey user; the end of its Pod makes the domain warm. kvUser
		// stays false: no ACL DELUSER while depot-kv is down (deleteKVUser).
		js.mu.Lock()
		js.kvDomain = domain
		js.mu.Unlock()
		c.o.KV.Started(js.id, domain)
		return nil
	}
	password, err := jobconfig.NewKVPassword()
	if err != nil {
		log.Warn("lifecycle: no Valkey password; the job runs without depot-kv", "error", err.Error())
		return nil
	}
	c.o.Redact([]byte(password))
	// Design choice: from here on, every end of the attempt sends ACL
	// DELUSER, also after a failed create: a SETUSER whose answer was lost
	// (a timeout) can have created the user. A missing user is no error
	// (Spec 6.3).
	//
	// The domain is kept before Create, so the end of the Pod reports the
	// job to the monitor also after a failed SETUSER (Spec 6.7 cold-L1
	// rule step 4: "that first job" is the job that the dispatcher started
	// for the domain after the cold mark; with the fail open of Spec 5.1.5
	// it starts and runs). The monitor ignores the end of a job that it did
	// not record (a Create refused before SETUSER).
	js.mu.Lock()
	js.kvUser = true
	js.kvDomain = domain
	js.mu.Unlock()
	cctx, cancel := context.WithTimeout(ctx, kvCallTimeout)
	err = c.o.KV.Create(cctx, js.id, domain, access, password)
	cancel()
	if err != nil {
		log.Warn("lifecycle: ACL SETUSER of the job failed; the job runs without depot-kv",
			"valkey_user", kvUserName(job.ID), "error", err.Error())
		return nil
	}
	return &jobconfig.KVUser{Name: kvUserName(job.ID), Password: password}
}

// endCredentials ends the credentials of one attempt in one step (Spec
// 5.1.5 step 12, Spec 5.10.1 steps 1 and 2, Spec 5.10.4 step 1): it revokes
// the job token and the preset token, then deletes the Valkey user. Each
// end path calls it before the delete of the job Secret (Spec 6.3: "Send
// ACL DELUSER plb-job-<jobId> in the same step as the token revoke, before
// the delete of the job Secret"). A second call does nothing.
func (c *Controller) endCredentials(ctx context.Context, js *jobState) {
	c.revokeTokens(ctx, js)
	c.deleteKVUser(ctx, js)
	c.dropBefore(js)
}

// dropBefore tells the governance that an attempt whose snapshot before the
// Pod was read ends without a Pod (Spec 6.10 step 2: "A job attempt without
// a Pod gets no line"; design choice M2 Q-57). Each end path calls
// endCredentials, so this covers the release at the lease end, a cancel
// before the Pod and a failed or refused Pod create. An attempt with a Pod
// ends with Governance.AfterPod instead (podEnded). A second call does
// nothing.
func (c *Controller) dropBefore(js *jobState) {
	if c.o.Governance == nil {
		return
	}
	js.mu.Lock()
	drop := js.measured && js.createdAt.IsZero()
	if drop {
		js.measured = false
	}
	js.mu.Unlock()
	if drop {
		c.o.Governance.DropBefore(js.id)
	}
}

// deleteKVUser sends ACL DELUSER plb-job-<jobId> once for each attempt that
// has or can have a Valkey user (Spec 6.3). A failed delete gets no own
// retry: the next ACL reconcile deletes the user (Spec 6.3, ADR-036). The
// first try does not end with the caller's context, as the token revoke
// (a term end cancels that context).
//
// Design choice: while depot-kv is down, no delete is sent; the ACL
// reconcile after the first good INFO read deletes each plb-job-* user
// without an active job (Spec 6.3), and a Valkey restart loses all users.
// When a new attempt of the job is claimed during the outage, the job is
// active again but the attempt has no user (createKVUser): the reconcile
// then deletes the user because the job Secret has no RENOVATE_REDIS_URL
// (kvadmin.Monitor, review finding m2r5 E2E-R5-01).
func (c *Controller) deleteKVUser(ctx context.Context, js *jobState) {
	if c.o.KV == nil || !js.takeKVUser() {
		return
	}
	if c.o.KV.Down() {
		c.o.Log.Info("lifecycle: depot-kv is down; the ACL reconcile deletes the Valkey user later",
			"job_id", js.job.ID, "valkey_user", kvUserName(js.job.ID))
		return
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), kvCallTimeout)
	defer cancel()
	if err := c.o.KV.Delete(dctx, js.id); err != nil {
		c.o.Log.Warn("lifecycle: ACL DELUSER of the job failed; the next ACL reconcile deletes the user",
			"job_id", js.job.ID, "valkey_user", kvUserName(js.job.ID), "error", err.Error())
	}
}

// takeKVUser reports whether the attempt can have a Valkey user and forgets
// it, so each user is deleted once.
func (js *jobState) takeKVUser() bool {
	js.mu.Lock()
	defer js.mu.Unlock()
	v := js.kvUser
	js.kvUser = false
	return v
}

// takeKVDomain returns the trust domain of the Valkey user of the attempt,
// or "", and forgets it, so the monitor hears of each end once.
func (js *jobState) takeKVDomain() string {
	js.mu.Lock()
	defer js.mu.Unlock()
	d := js.kvDomain
	js.kvDomain = ""
	return d
}

// secretHasKVUser reports whether a job Secret has the RENOVATE_REDIS_URL
// line in its env key: the job then has a Valkey user (Spec 5.2.4, Spec
// 6.3). Adoption reads it, because the controller that started the job may
// be another replica.
func secretHasKVUser(s *corev1.Secret) bool {
	if s == nil {
		return false
	}
	for line := range strings.SplitSeq(string(s.Data[jobconfig.KeyEnv]), "\n") {
		if strings.HasPrefix(line, envRedisURL) {
			return true
		}
	}
	return false
}

// adoptedKV sets the Valkey user of an adopted job (Spec 5.10.6): the job
// has one when its row has job.valkey_user or its Secret has
// RENOVATE_REDIS_URL. The domain is the trust domain of the repository
// (Spec 6.3); the monitor of this term created no user for the job, so the
// end of the job does not make its domain warm (Spec 6.7).
func (c *Controller) adoptedKV(js *jobState, rowUser string, sec *corev1.Secret) {
	if c.o.KV == nil || (rowUser == "" && !secretHasKVUser(sec)) {
		return
	}
	js.kvUser = true
	js.kvDomain = jobconfig.DomainID(js.job.Tenant, c.o.Builder.CredentialSetFiles(js.job.Repository))
}
