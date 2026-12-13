-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- kingres_cp 0061: change data capture from other databases, the permanent mirror (phase 25). The number is provisional: it is taken at the merge from the allocation
-- table of the integration plan (design cdc-phase25.md, section 14, "NNNN_p25_cdc").
-- Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.
--
-- Names are prefixed cdc_; they do not touch live_* (phase 24) or data_transfer. No secret is in any row: a source holds only the id and the generation of its sealed
-- file in the shared credential store (rule C12). The migration adds no exclusion trigger for the tasks of the feature (rule C14); its rows in the one exclusion matrix
-- are the refusals of other operations by a mirror record, added by their own migration. Nothing is written to cluster_setting: its cdc document is made at the first write.

CREATE TABLE kingres_cp.cdc_source (
    source_id      bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name           text   NOT NULL UNIQUE CHECK (name ~ '^[a-z0-9][a-z0-9_-]{0,62}$'),
    kind           text   NOT NULL CHECK (kind IN ('postgres', 'mysql', 'mariadb', 'sqlserver', 'oracle', 'db2')),
    host           text   NOT NULL,
    port           int    NOT NULL CHECK (port BETWEEN 1 AND 65535),
    database_name  text   NOT NULL,          -- the database, or for Oracle the service name or SID; for SQL Server one database
    container_name text,                     -- Oracle: the PDB
    instance_name  text,                     -- SQL Server: a named instance
    user_name      text   NOT NULL,
    sslmode        text   NOT NULL CHECK (sslmode IN ('verify-full', 'verify-ca')),
    ca_digest      text,
    secret_id      text,                     -- the sealed file of the shared credential store; kind 'cdc-source'
    secret_generation bigint NOT NULL DEFAULT 0,
    created_by text NOT NULL, created_by_oid bigint NOT NULL, created_at timestamptz NOT NULL DEFAULT now(),
    last_test_at timestamptz, last_test_code text, last_test_version text, last_used_at timestamptz
);

CREATE TABLE kingres_cp.cdc_mirror (
    mirror_id      bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name           text   NOT NULL UNIQUE CHECK (name ~ '^[a-z0-9][a-z0-9_-]{0,62}$'),
    source_id      bigint NOT NULL REFERENCES kingres_cp.cdc_source (source_id),
    database_name  text   NOT NULL,          -- the target database of the cluster (it exists; it is not a private database)
    state          text   NOT NULL CHECK (state IN ('draft','preflight','ready','preparing','snapshotting','streaming','degraded','paused',
                                                    'stopping','stopped','cutover','finishing','finished','broken','failed')),
    state_detail   text,                     -- a code and a short sentence, never a text of the other server
    name_case      text   NOT NULL DEFAULT 'lower' CHECK (name_case IN ('lower', 'exact')),
    on_truncate    text   NOT NULL DEFAULT 'block' CHECK (on_truncate IN ('apply', 'block')),   -- E4; decision P25-6: the default is 'block'; changeable on a running mirror (updateCdcMirrorSettings)
    on_blocked_table text NOT NULL DEFAULT 'pause' CHECK (on_blocked_table IN ('pause', 'skip')),   -- C4; decision P25-11: 'pause' is the default, 'skip' a per-mirror choice
    snapshot_mode  text   NOT NULL DEFAULT 'auto' CHECK (snapshot_mode IN ('auto', 'initial', 'incremental')),
    options        jsonb  NOT NULL,          -- the request: the acknowledgements (closed list of codes), limits; no secret
    preflight      jsonb,                    -- the report of section 9, with the digest of its input
    progress       jsonb,                    -- a summary for lists; the truth is in the progress row of the target and in the keeper
    source_identity text,                    -- the sourceId of the CCE Hello at the first start (C3, section 4)
    driver_digest  text,                     -- section 12
    runner_servers text[] NOT NULL DEFAULT '{}', -- the servers that ever hosted a runner of this mirror: asked to purge its state at a stop or a cutover (section 17)
    mapping_version int   NOT NULL DEFAULT 1,-- the version of the type mapping the mirror started with (section 23)
    term           bigint NOT NULL DEFAULT 0,-- raised by a new leader before it starts an applier (C3)
    restore_epoch  bigint NOT NULL DEFAULT 0,
    record_position jsonb,                   -- the last position that the keeper saw committed, written at each pass: the check against a restored target (section 22)
    record_seq     bigint NOT NULL DEFAULT 0,-- the commit_seq of the progress row at that time
    created_by text NOT NULL, created_by_oid bigint NOT NULL, created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(), started_at timestamptz, stopped_at timestamptz
);

CREATE TABLE kingres_cp.cdc_mirror_table (
    mirror_id      bigint NOT NULL REFERENCES kingres_cp.cdc_mirror ON DELETE CASCADE,
    source_schema  text   NOT NULL,
    source_table   text   NOT NULL,
    target_schema  text   NOT NULL,
    target_table   text   NOT NULL,
    kind           text   NOT NULL CHECK (kind IN ('local', 'reference', 'distributed', 'schema')),
    distribution   jsonb,
    state          text   NOT NULL CHECK (state IN ('pending','snapshotting','mirrored','blocked','failed','excluded','released')),
    snapshot_method text  CHECK (snapshot_method IN ('initial', 'incremental')),
    columns        jsonb  NOT NULL,          -- the descriptor list C8 compares (section 4)
    structure_digest text NOT NULL,
    insert_only    boolean NOT NULL DEFAULT false,
    blocked_code   text,                     -- structure_changed, truncate_seen, unexpected_duplicate, row_missing, change_not_carried
    blocked_at     jsonb,                    -- the position at which it was blocked
    skipped_events bigint NOT NULL DEFAULT 0,
    on_truncate    text   CHECK (on_truncate IN ('apply', 'block')),   -- the per-table override of the mirror's on_truncate; NULL = inherit
    truncate_approved jsonb,                 -- the one-shot approval of applyCdcTruncate: the position of the blocked transaction; consumed when it is applied
    rows_copied    bigint NOT NULL DEFAULT 0,
    rows_applied   bigint NOT NULL DEFAULT 0,
    snapshot_cursor jsonb,                   -- a copy for display of the last key of the last committed chunk; the only resume state is `snapshot_cursors` of the progress row (section 7)
    mirrored_at    jsonb,                    -- the position at which the table became mirrored: strict mode applies only above it (section 7)
    last_code      text,
    PRIMARY KEY (mirror_id, source_schema, source_table)
);
-- one mirror per target table of a database
CREATE UNIQUE INDEX cdc_mirror_table_target ON kingres_cp.cdc_mirror_table (target_schema, target_table, mirror_id);

-- everything a mirror creates, written before it is created (as phase 24's R13); a signal table is never here: the product creates none
CREATE TABLE kingres_cp.cdc_mirror_object (
    mirror_id bigint NOT NULL REFERENCES kingres_cp.cdc_mirror ON DELETE CASCADE,
    side      text   NOT NULL CHECK (side IN ('source', 'cluster', 'target')),
    kind      text   NOT NULL CHECK (kind IN ('publication', 'slot', 'role', 'schema', 'table', 'trigger', 'function', 'grant', 'progress_row', 'comment', 'identity', 'foreign_key')),
    name      text   NOT NULL,
    state     text   NOT NULL CHECK (state IN ('planned', 'created', 'dropped', 'left')),
    updated_at timestamptz NOT NULL DEFAULT now(),
    object_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY
);

-- the journal of what a person should see: bounded in count and in age
CREATE TABLE kingres_cp.cdc_mirror_event (
    event_id  bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    mirror_id bigint NOT NULL REFERENCES kingres_cp.cdc_mirror ON DELETE CASCADE,
    at        timestamptz NOT NULL DEFAULT now(),
    code      text   NOT NULL,               -- structure_changed, truncate_applied, position_lost, driver_changed, ...
    table_ref text,
    detail    jsonb                          -- bounded; a DDL text is cut at 8 KiB and shown escaped, never run
);

-- an administrator's acknowledgement of a changed driver (section 12)
CREATE TABLE kingres_cp.cdc_driver_ack (
    mirror_id bigint NOT NULL REFERENCES kingres_cp.cdc_mirror ON DELETE CASCADE,
    server_id text   NOT NULL,
    kind      text   NOT NULL,
    digest    text   NOT NULL,
    ack_by    text   NOT NULL, ack_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (mirror_id, server_id, kind, digest)
);

-- the plan and the cutover of a mirror (section 6); a row is written by planCdcCutover and completed by cutoverCdcMirror; no secret and no data value is in it
CREATE TABLE kingres_cp.cdc_cutover (
    cutover_id     bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    mirror_id      bigint NOT NULL REFERENCES kingres_cp.cdc_mirror ON DELETE CASCADE,
    phase          text   NOT NULL CHECK (phase IN ('plan','superseded','level','quiet','verify','sequences','foreign_keys','ready','finishing','finished','cancelled','failed')),   -- the steps in order; 'finishing' and 'finished' repeat the mirror's own state
    plan           jsonb  NOT NULL,          -- the report of planCdcCutover with its digest: the foreign keys (made, reported, to unmirrored tables), the sequences and identity columns, the estimate, what is not carried
    plan_digest    text   NOT NULL,
    planned_by     text   NOT NULL, planned_by_oid bigint NOT NULL, planned_at timestamptz NOT NULL DEFAULT now(),
    options        jsonb,                    -- NULL until the confirmation: verification level and per-table overrides, sequence margin, the acknowledgements (closed codes), the new owner role
    level_target   jsonb,                    -- the head P read after the confirmation (a position of the kind)
    level_reached  jsonb,                    -- the committed position at which LevelReached was applied, and when
    proof_at       timestamptz,              -- the time of the last accepted proof of the level (cdc.cutover.readyMaxMinutes)
    verification   jsonb,                    -- per table: level, rows on each side, the digests, the result; never a value
    confirmed_by   text, confirmed_by_oid bigint, confirmed_at timestamptz,   -- NULL until the confirmation
    finished_at    timestamptz,
    last_code      text                      -- cutover_not_level, verification_failed, fk_unresolved, ...
);
-- a new plan supersedes an older one that was never confirmed (the task sets that row 'superseded'); only one row per mirror is open
CREATE UNIQUE INDEX cdc_cutover_open ON kingres_cp.cdc_cutover (mirror_id) WHERE phase NOT IN ('superseded', 'finished', 'cancelled', 'failed');

-- The ids of secrets of the credential store (kind cdc-source) that are about to be written for a source and that no row names yet. An id is entered (and committed) before the
-- secret is written and leaves the table when the row names it and the write is done, or when the secret is removed again; a crash, a failed commit or a failed removal leaves
-- the id here, and the sweep of the keeper removes the secret when no row names it after the delay. No value is in it. (A table of its own: the sweep of phase 24 knows only the
-- rows of the live transfer and would remove the secret of a source.)
CREATE TABLE kingres_cp.cdc_secret_pending (
    secret_id  text PRIMARY KEY,
    created_at timestamptz NOT NULL DEFAULT now()
);

-- The credential store's index of secrets (0050, released) lists the kinds it may hold: the kind of a mirror source joins it. The constraint is replaced by one with the same name
-- and the old list plus 'cdc-source'; the rows that exist satisfy it.
ALTER TABLE kingres_cp.secret_ref DROP CONSTRAINT secret_ref_kind_check;
ALTER TABLE kingres_cp.secret_ref ADD CONSTRAINT secret_ref_kind_check
    CHECK (kind IN ('ldap.bind', 'backup.s3', 'backup.repokey', 'transfer.connection', 'transfer.role', 'cdc-source'));
