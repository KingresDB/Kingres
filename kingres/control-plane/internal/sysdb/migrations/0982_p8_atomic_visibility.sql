-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- kingres_cp 981: atomic visibility of distributed transactions (phase 8, part 1, not released; the number is a placeholder that the integrator renumbers).
-- Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.

-- One row per database that has ever had a mode: the stage the last finished task reached and the cluster readiness of the database (design 4.1, N1).
-- cluster_ready is false from the moment a task or the keeper enters a gap until the readiness is restored; catalog_version grows with every cluster state that is
-- pushed to the nodes and expected_hash is the settings hash pushed with it. A database that has no row is off.
CREATE TABLE kingres_cp.av_database (
    database_name   text        PRIMARY KEY,
    mode            text        NOT NULL CHECK (mode IN ('off', 'record', 'observe', 'enforce')),
    scope           text        NOT NULL CHECK (scope IN ('autocommit', 'statements')),
    cluster_ready   boolean     NOT NULL,
    gap_reason      text        NOT NULL DEFAULT '',
    catalog_version bigint      NOT NULL CHECK (catalog_version >= 0),
    expected_hash   text        NOT NULL DEFAULT '',
    gap_gen         bigint      NOT NULL DEFAULT 0 CHECK (gap_gen >= 0),
    primaries       jsonb       NOT NULL DEFAULT '{}',
    updated_at      timestamptz NOT NULL DEFAULT now(),
    updated_by      text        NOT NULL DEFAULT ''
);

-- The cluster-wide kill switch (design 9.2): one row.
CREATE TABLE kingres_cp.av_kill (
    singleton boolean     PRIMARY KEY DEFAULT true CHECK (singleton),
    active    boolean     NOT NULL,
    since     timestamptz,
    by_actor  text        NOT NULL DEFAULT ''
);
