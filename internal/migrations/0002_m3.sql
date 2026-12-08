-- plumbline:min-binary-schema 1
-- plumbline:transaction on
--
-- Migration 0002: the expand-only changes of milestone M3 (Spec 3.7.4: added
-- objects only; the binaries of schema 1 keep running, so min-binary-schema
-- stays 1). Design choice: M3 Q-46, Q-57 and Q-83 until the Spec 3.2 text
-- lands (Spec 3.2.6, Spec 3.2.12, Spec 7.2, Spec 7.4).
-- Forward-only: never edit this file after a release; its SHA-256 is stored (Spec 3.7.1).

-- Q-57: the dry-run flag of each claim. The dispatcher writes it from
-- pools[].dryRun at the claim; the ingest of a dry-run attempt skips step 5
-- of Spec 7.6 and the vulnerable_at clear.
ALTER TABLE plumbline.job_attempt ADD COLUMN dry_run boolean NOT NULL DEFAULT false;

-- Q-46: the keyset of getRepoJobs (Spec 7.2), newest first.
CREATE INDEX job_history_repo_added ON plumbline.job_history (repo_id, added_at DESC, id DESC);

-- Q-83: the pool state that the controller leader publishes for
-- GET /plumbline/v1/pools (Spec 7.4).
CREATE TABLE plumbline.pool_state (
    pool             text        PRIMARY KEY,
    config_checksum  text        NOT NULL,
    image            text        NOT NULL,
    renovate_version text,
    image_state      text        NOT NULL DEFAULT 'pending'
                     CHECK (image_state IN ('pending', 'usable', 'image-refused')),
    updated_at       timestamptz NOT NULL DEFAULT now()
);

-- Spec 3.2.12 grants of the new table.
GRANT SELECT, INSERT, UPDATE, DELETE ON plumbline.pool_state TO plumbline_controller;
GRANT SELECT ON plumbline.pool_state TO plumbline_api;
