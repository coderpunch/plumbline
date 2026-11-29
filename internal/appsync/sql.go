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
	// row keeps its history (design choice).
	orgByKeySQL = `SELECT id FROM plumbline.org WHERE platform_key = $1`

	// orgInsertSQL is step 2 of Spec 4.2.2. org.platform_key is the GitHub
	// account ID as text (Spec 3.2.4).
	orgInsertSQL = `INSERT INTO plumbline.org
       (tenant_id, platform_key, name, installation_id, repository_selection, suspended, installed_at)
VALUES ($1, $2, $3, $4, $5, $6, now())
RETURNING id`

	// orgUpdateSQL writes the fields of Spec 4.2.3 at each sync. A row that
	// was removed comes back with a new installed_at.
	orgUpdateSQL = `UPDATE plumbline.org
   SET tenant_id = $2, platform_key = $3, name = $4, installation_id = $5, repository_selection = $6,
       installed_at = CASE WHEN removed_at IS NOT NULL OR installed_at IS NULL THEN now() ELSE installed_at END,
       removed_at = NULL, updated_at = now()
 WHERE id = $1
   AND (tenant_id, platform_key, name, installation_id, repository_selection, removed_at IS NULL)
       IS DISTINCT FROM ($2, $3, $4, $5, $6, true)`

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

	// orgHasInstalledReposSQL: the newness of an installation (see isNew).
	orgHasInstalledReposSQL = `SELECT EXISTS (SELECT 1 FROM plumbline.repo WHERE org_id = $1 AND state = 'installed')`

	// repoUpsertSQL is step 7: the upsert by the platform repository ID
	// (repo.platform_key), so a rename or a transfer keeps the history, the
	// queue assignment and the repository cache (Spec 4.2.2). The WHERE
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
          coalesce(old.archived, false)`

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
	repoRemoveAllSQL = `UPDATE plumbline.repo
   SET state = 'removed', removed_at = now(), enabled = false,
       disabled_reason = coalesce(disabled_reason, 'platform-disabled'), updated_at = now()
 WHERE org_id = $1 AND state = 'installed'`

	// enabledReposSQL lists the enabled repositories of one organization,
	// or of all organizations that are not suspended and not removed ($1 NULL).
	enabledReposSQL = `SELECT r.id, r.full_name
  FROM plumbline.repo r
  JOIN plumbline.org o ON o.id = r.org_id
 WHERE r.enabled AND r.state = 'installed' AND NOT o.suspended AND o.removed_at IS NULL
   AND ($1::bigint IS NULL OR r.org_id = $1)
 ORDER BY r.id`

	// purgeOrgSQL moves the pending entries of the removed, disabled or
	// suspended repositories of one organization into job_history with
	// outcome purged (Spec 4.3.1, Spec 4.3.4, Spec 4.3.5). It is the purge
	// statement of Spec 3.3.9 for one organization, with removed_at of the
	// organization.
	purgeOrgSQL = `WITH p AS (
    DELETE FROM plumbline.job j
     USING plumbline.repo r, plumbline.org o
     WHERE j.repo_id = r.id AND r.org_id = o.id AND j.state = 'pending' AND o.id = $2
       AND (r.state = 'removed' OR NOT r.enabled OR NOT o.enabled OR o.suspended OR o.removed_at IS NOT NULL)
    RETURNING j.*
)
INSERT INTO plumbline.job_history
       (id, repo_id, reason, priority, added_at, completed_at, attempts, checked_branches,
        requested_by, trigger_ref, outcome, termination, error_name)
SELECT id, repo_id, reason, priority, added_at, now(), attempts, checked_branches,
       $1::text, trigger_ref, 'purged', 'purged', 'purged'
  FROM p`

	// botSQL: Spec 4.1.2 step 3: App Sync writes the bot identity after it
	// finds the first installation, if the start check could not.
	botNeededSQL = `SELECT bot_user_id IS NULL FROM plumbline.platform WHERE id = 1`
	botSQL       = `UPDATE plumbline.platform SET bot_user_id = $1, bot_login = $2, updated_at = now()
 WHERE id = 1 AND bot_user_id IS NULL`

	// lastSchedulingSQL: step 9 (EE-031).
	lastSchedulingSQL = `UPDATE plumbline.scheduler_state SET last_scheduling = $2, updated_at = now()
 WHERE name = $1 AND (last_scheduling IS NULL OR last_scheduling < $2)`

	// The redelivery of Spec 4.2.6. The controller reads only delivery_id
	// of webhook_inbox (ADR-013).
	redeliveryAfterSQL = `SELECT redelivery_after FROM plumbline.platform WHERE id = 1`
	inboxIDsSQL        = `SELECT delivery_id FROM plumbline.webhook_inbox WHERE delivery_id = ANY($1::text[])`
	setRedeliverySQL   = `UPDATE plumbline.platform SET redelivery_after = $1, updated_at = now() WHERE id = 1`
)
