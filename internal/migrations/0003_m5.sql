-- plumbline:min-binary-schema 1
-- plumbline:transaction on
--
-- Migration 0003: the remediate scan state of milestone M5 (Spec 4.11.3).
-- Design choice: M5 Q-69 and C-1 until the Spec 3.2.15 text lands. One
-- watermark for each OSV ecosystem, and the advisories that the scan handled
-- inside the lookback window, so that the overlap never enqueues twice.
-- The binaries of schema 1 and 2 never read remediate_state (no release
-- wrote it, because no scan ran before M5). Thus the DROP is allowed by
-- Spec 3.7.4 and min-binary-schema stays 1: the api and webhook of the
-- release before keep running on this schema. The api of M5 checks the
-- schema version before the scan uses these tables (C-1).
-- Forward-only: never edit this file after a release; its SHA-256 is stored (Spec 3.7.1).

CREATE TABLE plumbline.remediate_ecosystem (
    ecosystem          text        PRIMARY KEY CHECK (octet_length(ecosystem) BETWEEN 1 AND 64), -- an OSV ecosystem of 4.11.6 (no list: the map can grow without DDL)
    last_modified_seen timestamptz NOT NULL,  -- newest OSV "modified" time read for this ecosystem
    last_scan_at       timestamptz NOT NULL
);

CREATE TABLE plumbline.remediate_advisory_seen (
    ecosystem   text        NOT NULL REFERENCES plumbline.remediate_ecosystem (ecosystem) ON DELETE CASCADE,
    advisory_id text        NOT NULL CHECK (octet_length(advisory_id) BETWEEN 1 AND 256),
    modified    timestamptz NOT NULL,
    seen_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (ecosystem, advisory_id)
);

DROP TABLE plumbline.remediate_state;  -- never written before M5 (no scan ran)

-- Spec 3.2.12 grants of the new tables: the remediate-scan task runs in the
-- api role (Spec 4.10.2).
GRANT SELECT, INSERT, UPDATE, DELETE ON plumbline.remediate_ecosystem, plumbline.remediate_advisory_seen TO plumbline_api;
