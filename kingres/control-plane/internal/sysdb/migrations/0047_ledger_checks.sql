-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026 RooyeKhat Media Co
-- kingres_cp 70 (a placeholder number, renumbered when the branch is merged): the reports of the checks of a ledger verification (anchors) and of
-- the scheduled audit of the publication, the settings and the progress of that audit (contract 0.36.0, phase 18 task 1).
-- Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.

-- One stored result of a check. document is the JSON of the check (api.LedgerAnchorsCheck or api.LedgerPublicationCheck); it holds no secret and no row of a
-- user database. task_id is the task of the verification that made it (null for the scheduled audit).
CREATE TABLE kingres_cp.ledger_check_report (
    id            bigserial   PRIMARY KEY,
    database_name text        NOT NULL,
    kind          text        NOT NULL CHECK (kind IN ('anchors', 'publication')),
    source        text        NOT NULL CHECK (source IN ('task', 'scheduled', 'requested', 'acknowledged')),
    task_id       bigint,
    result        text        NOT NULL CHECK (result IN ('ok', 'failed', 'incomplete')),
    summary       text        NOT NULL DEFAULT '',
    document      jsonb       NOT NULL,
    started_at    timestamptz NOT NULL,
    finished_at   timestamptz NOT NULL
);
CREATE INDEX ledger_check_report_database ON kingres_cp.ledger_check_report (database_name, id DESC);
CREATE INDEX ledger_check_report_task ON kingres_cp.ledger_check_report (task_id) WHERE task_id IS NOT NULL;

-- The settings of the scheduled audit: one row. run_requested_at is set by "audit now" and read by the job on the leader.
CREATE TABLE kingres_cp.ledger_audit_setting (
    singleton        boolean     PRIMARY KEY DEFAULT true CHECK (singleton),
    enabled          boolean     NOT NULL DEFAULT true,
    interval_seconds integer     NOT NULL DEFAULT 86400 CHECK (interval_seconds BETWEEN 300 AND 604800),
    run_requested_at timestamptz,
    updated_at       timestamptz NOT NULL DEFAULT now()
);
INSERT INTO kingres_cp.ledger_audit_setting (singleton) VALUES (true);

-- The cycle of the audit of one database: a cycle audits every log of the database once, in passes of bounded work, and ends with a report.
-- A new leader continues the cycle that the old one left.
CREATE TABLE kingres_cp.ledger_audit_cycle (
    database_name text        PRIMARY KEY,
    cycle         bigint      NOT NULL DEFAULT 0,
    started_at    timestamptz,
    finished_at   timestamptz,
    source        text        NOT NULL DEFAULT 'scheduled' CHECK (source IN ('scheduled', 'requested')),
    last_result   text        NOT NULL DEFAULT '' CHECK (last_result IN ('', 'ok', 'failed', 'incomplete')),
    last_report   bigint
);

-- The progress and the result of the audit of one log. result is what the last audit of the log found (it stays until the log is audited again, so an
-- alert is derived from the rows and survives a restart and a leader change). next_height is where the comparison with the database's own chain continues.
CREATE TABLE kingres_cp.ledger_audit_log (
    log_id        bigint      PRIMARY KEY,
    database_name text        NOT NULL,
    origin        text        NOT NULL,
    kind          text        NOT NULL CHECK (kind IN ('chain', 'aggregate')),
    shard_group   integer,
    cycle         bigint      NOT NULL DEFAULT 0,
    stage_a_done  boolean     NOT NULL DEFAULT false,
    next_height   bigint      NOT NULL DEFAULT 0,
    compared      bigint      NOT NULL DEFAULT 0,
    done          boolean     NOT NULL DEFAULT false,
    finding       text        NOT NULL DEFAULT '' CHECK (finding IN ('', 'altered', 'behind', 'unreadable')),
    detail        text        NOT NULL DEFAULT '',
    document      jsonb,
    unreadable_cycles integer NOT NULL DEFAULT 0,
    checked_at    timestamptz,
    -- the stage A audit of this cycle: the checkpoint being audited (size and root), the leaves audited so far and the frontier of those leaves, so that a
    -- pass that is cut resumes where it stopped
    audit_size     bigint      NOT NULL DEFAULT 0,
    audit_root     bytea,
    audit_pos      bigint      NOT NULL DEFAULT 0,
    audit_frontier bytea,
    -- the high-water mark: the largest checkpoint of the log that an audit verified (size and root); it is never lowered, so a publication that shrinks, is
    -- emptied or is rolled back to an older state is found, and an acknowledgement is the only thing that resets it
    high_size      bigint      NOT NULL DEFAULT 0,
    high_root      bytea,
    -- the first altered finding that nobody has acknowledged; it keeps the critical alert whatever a later audit finds
    altered_detail text        NOT NULL DEFAULT '',
    altered_at     timestamptz,
    -- whether a signature that counts (a key not revoked, active when it signed, not retired below the size) was verified on the checkpoint under audit
    audit_signed   boolean     NOT NULL DEFAULT false,
    -- raised by every acknowledgement of the log; a pass writes the finding and the mark only if the epoch is still the one it read, so an acknowledgement is
    -- never overwritten by a pass that started before it
    ack_epoch      bigint      NOT NULL DEFAULT 0
);
CREATE INDEX ledger_audit_log_database ON kingres_cp.ledger_audit_log (database_name, log_id);

-- What an administrator acknowledged: who, when, why, the finding and the high-water mark that was reset. One row for each log of each acknowledgement.
CREATE TABLE kingres_cp.ledger_audit_ack (
    id            bigserial   PRIMARY KEY,
    database_name text        NOT NULL,
    log_id        bigint      NOT NULL,
    origin        text        NOT NULL,
    shard_group   integer,
    acked_at      timestamptz NOT NULL,
    acked_by      text        NOT NULL,
    reason        text        NOT NULL,
    finding       text        NOT NULL,
    old_high_size bigint      NOT NULL,
    old_high_root bytea,
    report_id     bigint
);
CREATE INDEX ledger_audit_ack_database ON kingres_cp.ledger_audit_ack (database_name, id DESC);
