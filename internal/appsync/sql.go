package appsync

// The SQL of App Sync (Spec 4.2.2, Spec 4.2.3, Spec 4.3). Spec 4.2 gives the
// steps and the columns; the statements are the simplest ones that do them.
// Each runs in a fenced transaction of the leader (Spec 3.4.3).
const (
	// tenantSQL makes sure that the tenant row of a new organization exists
	// (the leader also writes the tenant rows at each lease take, Spec 3.4.6).
	tenantSQL = `INSERT INTO plumbline.tenant (id) VALUES ($1) ON CONFLICT (id) DO NOTHING`

	// orgsSQL reads the organization rows of the installations.
	orgsSQL = `SELECT id, name, installation_id, suspended, removed_at IS NOT NULL
  FROM plumbline.org
 WHERE installation_id IS NOT NULL`

	// orgByKeySQL finds the row of an account whose installation changed
	// (a reinstall) by org.platform_key, the account ID (Spec 3.2.4): the
	// row keeps its history (design choice). It also reads suspended: a
	// row that was suspended before its removal stays suspended until the
	// unsuspend of step 5 (Spec 4.2.2 step 5, Spec 4.3.4).
	orgByKeySQL = `SELECT id, suspended FROM plumbline.org WHERE platform_key = $1`

	// orgInsertSQL is step 2 of Spec 4.2.2. org.platform_key is the GitHub
	// account ID as text (Spec 3.2.4).
	orgInsertSQL = `INSERT INTO plumbline.org
       (tenant_id, platform_key, name, installation_id, repository_selection, suspended, installed_at)
VALUES ($1, $2, $3, $4, $5, $6, now())
RETURNING id`

	// orgUpdateSQL writes the fields of Spec 4.2.3 at each sync. A row that
	// was removed, or whose account has a new installation (a reinstall),
	// comes back with a new installed_at: installedAt is the time of the
	// first App Sync that found the installation (Spec 4.2.3).
	orgUpdateSQL = `UPDATE plumbline.org
   SET tenant_id = $2, platform_key = $3, name = $4, installation_id = $5, repository_selection = $6,
       installed_at = CASE WHEN removed_at IS NOT NULL OR installed_at IS NULL
                            OR installation_id IS DISTINCT FROM $5 THEN now() ELSE installed_at END,
       removed_at = NULL, updated_at = now()
 WHERE id = $1
   AND (tenant_id, platform_key, name, installation_id, repository_selection, removed_at IS NULL)
       IS DISTINCT FROM ($2, $3, $4, $5, $6, true)`

	// orgRepoLockSQL locks the repo rows of the organization $1, in ID
	// order, when the configuration moves the organization to another
	// tenant $2. It runs before orgCacheTenantSQL, so that the locks hold
	// from before the DELETE until the commit (Spec 6.3 rule I9, Spec 4.2.2).
	//
	// Design choice: M2 Q-43. The write transaction of a repository cache
	// upload reads the repo row FOR SHARE before it reads the tenant (job
	// API). FOR NO KEY UPDATE conflicts with that lock, so an upload either
	// commits before the DELETE, which then deletes its row, or reads the
	// new tenant after the commit and stores nothing. A transfer of one
	// repository needs no such statement: the upsert (repoUpsertSQL) holds
	// the repo row. The lock does not conflict with the FOR KEY SHARE of a
	// foreign key (job inserts, uploads), and it comes before the UPDATE of
	// the org row, as in the transfer: the claim locks no repo row.
	orgRepoLockSQL = `SELECT r.id FROM plumbline.repo r
 WHERE r.org_id = $1
   AND EXISTS (SELECT 1 FROM plumbline.org o WHERE o.id = $1 AND o.tenant_id IS DISTINCT FROM $2)
 ORDER BY r.id
   FOR NO KEY UPDATE OF r`

	// orgCacheTenantSQL deletes the repo_cache rows of the repositories of
	// the organization $1 when the configuration moves the organization to
	// another tenant $2, in the transaction of orgUpdateSQL (Spec 6.3 rule
	// I9, Spec 4.2.2; design decision ADR-036).
	orgCacheTenantSQL = `DELETE FROM plumbline.repo_cache c
 USING plumbline.repo r, plumbline.org o
 WHERE c.repo_id = r.id AND r.org_id = o.id AND o.id = $1 AND o.tenant_id IS DISTINCT FROM $2`

	// orgRemoveSQL: step 3 and Spec 4.3.5 "Installation not in the list".
	orgRemoveSQL = `UPDATE plumbline.org SET removed_at = now(), updated_at = now()
 WHERE id = $1 AND removed_at IS NULL`

	// orgSuspendSQL and orgUnsuspendSQL: Spec 4.3.4.
	orgSuspendSQL   = `UPDATE plumbline.org SET suspended = true, updated_at = now() WHERE id = $1 AND NOT suspended`
	orgUnsuspendSQL = `UPDATE plumbline.org SET suspended = false, updated_at = now() WHERE id = $1 AND suspended`

	// orgEnabledSQL: Spec 4.2.3 enabled: false if every repository of the
	// organization is not enabled; else true.
	orgEnabledSQL = `UPDATE plumbline.org o
   SET enabled = e.enabled, updated_at = now()
  FROM (SELECT EXISTS (SELECT 1 FROM plumbline.repo
                        WHERE org_id = $1 AND enabled AND state = 'installed') AS enabled) e
 WHERE o.id = $1 AND o.enabled IS DISTINCT FROM e.enabled`

	// orgNewSQL: the newness of an installation (see installation): true if
	// no complete repository list of the organization ended at or after
	// org.installed_at. orgUpdateSQL sets a new org.installed_at at a
	// reinstall; orgListedSQL sets repos_listed_at in step 8.
	orgNewSQL = `SELECT NOT coalesce(repos_listed_at >= installed_at, false)
  FROM plumbline.org WHERE id = $1`

	// orgListedSQL: step 8 after a complete list of steps 6 and 7.
	orgListedSQL = `UPDATE plumbline.org SET repos_listed_at = now() WHERE id = $1`

	// repoUpsertSQL is step 7: the upsert by the platform repository ID
	// (repo.platform_key), so a rename or a transfer keeps the history, the
	// queue assignment and the repository cache (Spec 4.2.2); a transfer to
	// another tenant deletes the repository cache (repoCacheTenantSQL). The WHERE
	// clause skips a row without a change; RETURNING old gives the values
	// before the change (PostgreSQL 18).
	repoUpsertSQL = `INSERT INTO plumbline.repo AS r
       (org_id, platform_key, full_name, name, enabled, disabled_reason, is_fork, archived, private,
        default_branch, installed_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, now())
ON CONFLICT (platform_key) DO UPDATE
   SET org_id = EXCLUDED.org_id, full_name = EXCLUDED.full_name, name = EXCLUDED.name,
       enabled = EXCLUDED.enabled, disabled_reason = EXCLUDED.disabled_reason, is_fork = EXCLUDED.is_fork,
       archived = EXCLUDED.archived, private = EXCLUDED.private,
       default_branch = coalesce(EXCLUDED.default_branch, r.default_branch),
       state = 'installed', removed_at = NULL,
       installed_at = CASE WHEN r.state = 'removed' OR r.installed_at IS NULL THEN now() ELSE r.installed_at END,
       updated_at = now()
 WHERE (r.org_id, r.full_name, r.enabled, r.disabled_reason, r.is_fork, r.archived, r.private, r.state,
        r.default_branch)
       IS DISTINCT FROM
       (EXCLUDED.org_id, EXCLUDED.full_name, EXCLUDED.enabled, EXCLUDED.disabled_reason, EXCLUDED.is_fork,
        EXCLUDED.archived, EXCLUDED.private, 'installed', coalesce(EXCLUDED.default_branch, r.default_branch))
RETURNING r.id, old.id IS NULL AS inserted, coalesce(old.state, ''), coalesce(old.full_name, ''),
          coalesce(old.archived, false), coalesce(old.org_id, 0)`

	// repoCacheTenantSQL deletes the repo_cache rows of the repository $1
	// after a transfer from the organization $2 to the organization $3 of
	// another tenant, in the transaction of the upsert (Spec 6.3 rule I9,
	// Spec 4.2.2; design decision ADR-036). A transfer inside one tenant
	// keeps the repository cache.
	repoCacheTenantSQL = `DELETE FROM plumbline.repo_cache
 WHERE repo_id = $1
   AND (SELECT tenant_id FROM plumbline.org WHERE id = $2)
       IS DISTINCT FROM (SELECT tenant_id FROM plumbline.org WHERE id = $3)`

	// repoRemoveSQL is step 8 and Spec 4.3.5 "Repository not in the list":
	// state = removed, removed_at = now, enabled = false. $2 holds the
	// platform keys of the list.
	//
	// Design choice: the CHECK of repo needs a disabled_reason for
	// enabled = false; a removed row keeps its reason, or gets
	// platform-disabled.
	repoRemoveSQL = `UPDATE plumbline.repo
   SET state = 'removed', removed_at = now(), enabled = false,
       disabled_reason = coalesce(disabled_reason, 'platform-disabled'), updated_at = now()
 WHERE org_id = $1 AND state = 'installed' AND NOT (platform_key = ANY($2::text[]))
RETURNING id, full_name`

	// repoRemoveAllSQL removes each repository of a removed organization.
	// RETURNING id gives the repositories whose package index rows App Sync
	// deletes after the removal (Spec 7.7 "Index writes"; Design choice: M5
	// Q-20).
	repoRemoveAllSQL = `UPDATE plumbline.repo
   SET state = 'removed', removed_at = now(), enabled = false,
       disabled_reason = coalesce(disabled_reason, 'platform-disabled'), updated_at = now()
 WHERE org_id = $1 AND state = 'installed'
RETURNING id`

	// removedPackagesSQL deletes one batch of at most $1 package_usage
	// rows (and, by cascade, their package_update_target rows) of
	// repositories with state = 'removed': the leftovers of a package
	// delete that failed after its removal committed (Spec 3.6.2; Design
	// choice: M5 Q-20). Until the delete, the package reads filter on
	// repo.state (Spec 7.7). The plumbline-controller role reads only id
	// and repo_id of package_usage (Spec 3.5).
	removedPackagesSQL = `DELETE FROM plumbline.package_usage
 WHERE id IN (SELECT u.id FROM plumbline.package_usage u
                JOIN plumbline.repo r ON r.id = u.repo_id
               WHERE r.state = 'removed'
               LIMIT $1)`

	// orgEventSQL reads the fields of org.installed and org.uninstalled
	// (Spec 7.9 "Writers of the outbox").
	orgEventSQL = `SELECT installation_id, repository_selection FROM plumbline.org WHERE id = $1`

	// pendingLockSQL locks the pending job rows of one organization ($1)
	// in the order of their IDs, before App Sync changes the org row (see
	// orgChange). $2 true selects every pending row; else the rows that the
	// purge (purgeOrgSQL of internal/queue) moves with the repo rows that
	// the transaction changed before: the org row changes of step 8 make an
	// organization disabled only if no repository of it is enabled.
	pendingLockSQL = `SELECT j.id
  FROM plumbline.job j
  JOIN plumbline.repo r ON r.id = j.repo_id
  JOIN plumbline.org  o ON o.id = r.org_id
 WHERE o.id = $1 AND j.state = 'pending'
   AND ($2 OR r.state = 'removed' OR NOT r.enabled OR NOT o.enabled OR o.suspended
        OR o.removed_at IS NOT NULL)
 ORDER BY j.id
   FOR UPDATE OF j`

	// removedOrgsActiveSQL and removedReposActiveSQL list the removed
	// organizations, and the removed repositories of one organization ($1),
	// that still have an active job without a job_cancel row: the targets
	// of the system stop with the reason removed (Spec 4.3.5, Spec 3.3.9).
	// An active job is a job row that is not pending (systemCancelSQL of
	// internal/queue).
	removedOrgsActiveSQL = `SELECT DISTINCT r.org_id
  FROM plumbline.job j
  JOIN plumbline.repo r ON r.id = j.repo_id
  JOIN plumbline.org o ON o.id = r.org_id
 WHERE o.removed_at IS NOT NULL AND j.state <> 'pending'
   AND NOT EXISTS (SELECT 1 FROM plumbline.job_cancel c WHERE c.job_id = j.id)
 ORDER BY r.org_id`
	removedReposActiveSQL = `SELECT DISTINCT r.id
  FROM plumbline.job j
  JOIN plumbline.repo r ON r.id = j.repo_id
 WHERE r.org_id = $1 AND r.state = 'removed' AND j.state <> 'pending'
   AND NOT EXISTS (SELECT 1 FROM plumbline.job_cancel c WHERE c.job_id = j.id)
 ORDER BY r.id`

	// enabledReposSQL lists the enabled repositories of one organization
	// ($1), or of all organizations that are not suspended and not removed
	// ($1 NULL). The list of one organization ignores org.suspended: the
	// unsuspend of step 5 enqueues before it clears the flag (see
	// installation). The third column is the vulnerable flag of the
	// remediate boost of Spec 4.6 (Design choice: M5 Q-85).
	enabledReposSQL = `SELECT r.id, r.full_name, r.vulnerable_at IS NOT NULL
  FROM plumbline.repo r
  JOIN plumbline.org o ON o.id = r.org_id
 WHERE r.enabled AND r.state = 'installed' AND o.removed_at IS NULL
   AND CASE WHEN $1::bigint IS NULL THEN NOT o.suspended ELSE r.org_id = $1 END
 ORDER BY r.id`

	// botSQL: Spec 4.1.2 step 3: App Sync writes the bot identity after it
	// finds the first installation, if the start check could not.
	botNeededSQL = `SELECT bot_user_id IS NULL FROM plumbline.platform WHERE id = 1`
	botSQL       = `UPDATE plumbline.platform SET bot_user_id = $1, bot_login = $2, updated_at = now()
 WHERE id = 1 AND bot_user_id IS NULL`

	// fireOpenSQL: true while another child of the batch fire $3 is in the
	// task table, or a child that ended at or after the fire failed (see
	// complete). $2 is the ID of the child that asks.
	fireOpenSQL = `SELECT EXISTS (SELECT 1 FROM plumbline.task
                WHERE action = $1 AND id <> $2 AND payload ? 'parentFireAt'
                  AND (payload->>'parentFireAt')::timestamptz = $3)
    OR EXISTS (SELECT 1 FROM plumbline.task_history
                WHERE action = $1 AND payload ? 'parentFireAt' AND result <> 'success'
                  AND completed_at >= $3)`

	// lastSchedulingSQL: step 9 (EE-031).
	lastSchedulingSQL = `UPDATE plumbline.scheduler_state SET last_scheduling = $2, updated_at = now()
 WHERE name = $1 AND (last_scheduling IS NULL OR last_scheduling < $2)`

	// The redelivery of Spec 4.2.6. The controller reads only delivery_id
	// of webhook_inbox (ADR-013).
	redeliveryAfterSQL = `SELECT redelivery_after FROM plumbline.platform WHERE id = 1`
	inboxIDsSQL        = `SELECT delivery_id FROM plumbline.webhook_inbox WHERE delivery_id = ANY($1::text[])`
	setRedeliverySQL   = `UPDATE plumbline.platform SET redelivery_after = $1, updated_at = now() WHERE id = 1`
)
