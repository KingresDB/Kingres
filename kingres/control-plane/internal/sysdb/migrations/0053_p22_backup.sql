-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- kingres_cp 53 (phase 22): the catalogue of backups, restore points, schedules, verifications and restores
-- (design: backup-restore-phase22.md, section 6.1).
-- Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.
--
-- The repository is the truth for backups, lineages and restore points: backup_lineage, backup_backup and backup_restore_point are caches of what the repository holds
-- (a catalogue object lies beside each of them) and the task backup.catalog.rebuild fills them again from the repository. No table holds a secret: the credentials of a
-- repository are sealed files on the servers and the table keeps only a generation.
-- The switch and the settings are rows of cluster_setting (backup.enabled, backup.paused, backup.settings), not columns.

CREATE TABLE kingres_cp.backup_repository (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name            text        NOT NULL UNIQUE CHECK (name ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$'),
    kind            text        NOT NULL CHECK (kind IN ('s3', 'directory')),
    config          jsonb       NOT NULL,
    cred_generation bigint      NOT NULL DEFAULT 0 CHECK (cred_generation >= 0),
    -- what the table keeps of the credentials: the number of changes the repository shows, the ids of its two secrets in the shared credential store (backup.s3 and
    -- backup.repokey, ADR 0067), who changed them and when, and which servers held them the last time the task that checks them ran. Never a secret.
    s3_secret_id    text        NOT NULL DEFAULT '',
    key_secret_id   text        NOT NULL DEFAULT '',
    cred_changed_by text        NOT NULL DEFAULT '',
    cred_changed_at timestamptz,
    cred_servers    jsonb       NOT NULL DEFAULT '[]'::jsonb,
    key_sheet_checked_at timestamptz,
    encryption      jsonb       NOT NULL DEFAULT '{"mode": "none"}'::jsonb,
    identity        text        NOT NULL,
    state           text        NOT NULL DEFAULT 'new' CHECK (state IN ('new', 'probing', 'ready', 'unreachable', 'full', 'retired')),
    state_detail    text        NOT NULL DEFAULT '',
    last_probe_at   timestamptz,
    last_probe      jsonb,
    cluster_default boolean     NOT NULL DEFAULT false,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    actor           text        NOT NULL
);
-- At most one repository is the default of the schedules.
CREATE UNIQUE INDEX backup_repository_one_default ON kingres_cp.backup_repository ((true)) WHERE cluster_default;

CREATE TABLE kingres_cp.backup_lineage (
    id                bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    repository_id     bigint      NOT NULL REFERENCES kingres_cp.backup_repository (id) ON DELETE RESTRICT,
    group_id          integer     NOT NULL CHECK (group_id >= 0),
    system_identifier text        NOT NULL,
    state             text        NOT NULL DEFAULT 'new' CHECK (state IN ('new', 'archiving', 'chain_broken', 'retired')),
    first_timeline    integer,
    current_timeline  integer,
    archive           jsonb       NOT NULL DEFAULT '{}'::jsonb,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    actor             text        NOT NULL,
    UNIQUE (repository_id, group_id, system_identifier)
);

CREATE TABLE kingres_cp.backup_run (
    id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    task_id          bigint,
    trigger          text        NOT NULL CHECK (trigger IN ('manual', 'schedule')),
    schedule_id      bigint,
    kind             text        NOT NULL CHECK (kind IN ('full', 'incremental')),
    repository_id    bigint      NOT NULL REFERENCES kingres_cp.backup_repository (id) ON DELETE RESTRICT,
    restore_point_id bigint,
    state            text        NOT NULL DEFAULT 'running' CHECK (state IN ('running', 'complete', 'partial', 'failed', 'canceled')),
    started_at       timestamptz NOT NULL DEFAULT now(),
    finished_at      timestamptz,
    totals           jsonb       NOT NULL DEFAULT '{}'::jsonb,
    control_files    jsonb,
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    actor            text        NOT NULL
);

CREATE TABLE kingres_cp.backup_verification (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    backup_id   bigint,
    mode        text        NOT NULL,
    state       text        NOT NULL DEFAULT 'running',
    scratch     jsonb,
    result      jsonb,
    started_at  timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    actor       text        NOT NULL
);

CREATE TABLE kingres_cp.backup_backup (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    run_id          bigint      REFERENCES kingres_cp.backup_run (id) ON DELETE SET NULL,
    lineage_id      bigint      NOT NULL REFERENCES kingres_cp.backup_lineage (id) ON DELETE RESTRICT,
    label           text        NOT NULL,
    kind            text        NOT NULL CHECK (kind IN ('full', 'incremental')),
    parent_label    text,
    source_instance integer,
    source_role     text,
    start_lsn       pg_lsn,
    end_lsn         pg_lsn,
    timeline        integer,
    wal_start       text,
    wal_end         text,
    size_bytes      bigint      NOT NULL DEFAULT 0,
    stored_bytes    bigint      NOT NULL DEFAULT 0,
    files           bigint      NOT NULL DEFAULT 0,
    pg_major        integer     NOT NULL,
    state           text        NOT NULL DEFAULT 'running' CHECK (state IN ('running', 'complete', 'failed', 'expired', 'verifying', 'verified', 'verify_failed')),
    failure         jsonb,
    verified_at     timestamptz,
    verification_id bigint      REFERENCES kingres_cp.backup_verification (id) ON DELETE SET NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    actor           text        NOT NULL,
    UNIQUE (lineage_id, label),
    -- an incremental has its parent, a full has none (P6: PostgreSQL does not know the chain, the catalogue does)
    CHECK ((kind = 'full') = (parent_label IS NULL))
);
CREATE INDEX backup_backup_run_idx ON kingres_cp.backup_backup (run_id);

CREATE TABLE kingres_cp.backup_restore_point (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name          text        NOT NULL UNIQUE,
    taken_at      timestamptz NOT NULL DEFAULT now(),
    trigger       text        NOT NULL,
    schedule_id   bigint,
    map_version   bigint,
    nodes         jsonb       NOT NULL,
    moves         jsonb,
    prepared      jsonb,
    state         text        NOT NULL DEFAULT 'taken' CHECK (state IN ('taken', 'failed', 'expired')),
    repository_id bigint      REFERENCES kingres_cp.backup_repository (id) ON DELETE SET NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    actor         text        NOT NULL
);

CREATE TABLE kingres_cp.backup_schedule (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name          text        NOT NULL UNIQUE,
    enabled       boolean     NOT NULL DEFAULT true,
    cron          text        NOT NULL,
    timezone      text        NOT NULL DEFAULT 'UTC',
    kind          text        NOT NULL CHECK (kind IN ('full', 'incremental', 'restorePoint', 'expire')),
    repository_id bigint      REFERENCES kingres_cp.backup_repository (id) ON DELETE SET NULL,
    options       jsonb       NOT NULL DEFAULT '{}'::jsonb,
    next_run_at   timestamptz,
    last_run_at   timestamptz,
    last_run_id   bigint,
    -- why the last due time did not start a task (excluded, paused, repository not ready ...); empty when it started one
    last_skip     text        NOT NULL DEFAULT '',
    last_skip_at  timestamptz,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    actor         text        NOT NULL
);

CREATE TABLE kingres_cp.backup_retention (
    repository_id bigint      PRIMARY KEY REFERENCES kingres_cp.backup_repository (id) ON DELETE CASCADE,
    policy        jsonb       NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    actor         text        NOT NULL
);

CREATE TABLE kingres_cp.backup_restore (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    task_id        bigint,
    kind           text        NOT NULL CHECK (kind IN ('cluster', 'instance', 'database', 'table')),
    target         jsonb       NOT NULL,
    plan           jsonb,
    confirm_digest text,
    state          text        NOT NULL DEFAULT 'planned',
    started_at     timestamptz,
    finished_at    timestamptz,
    result         jsonb,
    journal_ref    text,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    actor          text        NOT NULL
);

-- The gate of the commit barrier (design 11.2a): one row for every hold, the total of the last minute is what the cap counts.
CREATE TABLE kingres_cp.backup_barrier_hold (
    id        bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    caller    text        NOT NULL,
    raised_at timestamptz NOT NULL,
    held_ms   integer     NOT NULL CHECK (held_ms >= 0)
);
CREATE INDEX backup_barrier_hold_raised_idx ON kingres_cp.backup_barrier_hold (raised_at);

-- The generation of the control-file keys, the last catalogue write of each lineage, the cluster id of the repositories' identity files.
CREATE TABLE kingres_cp.backup_state (
    key        text PRIMARY KEY,
    value      jsonb       NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);
