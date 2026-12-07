-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- kingres_cp 0051: adoption of an existing database (GitHub issue 59, release 0.4.0; ADR 0070). NOT RELEASED. The exclusion codes below are KX022 (KX-I59-A) and KX023 (KX-I59-B),
-- the next free after the codes that phases 22 to 24 hold in the integration plan.
-- Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.
--
-- One new table, no change of an existing table: how a database came under control of the control plane (the evidence; no operation reads it).
CREATE TABLE kingres_cp.database_adoption (
    database_name   text        PRIMARY KEY REFERENCES kingres_cp.database_setting (database_name) ON DELETE CASCADE,
    adopted_at      timestamptz NOT NULL DEFAULT now(),
    adopted_by      text        NOT NULL,
    task_id         bigint,
    preflight       jsonb       NOT NULL DEFAULT '[]',    -- the checks as they were, with their codes and severities
    acknowledged    text[]      NOT NULL DEFAULT '{}',
    ledger_chain_id bytea,                               -- the identity of the chain at adoption, for a ledger that was present or installed
    owner_before    text,
    owner_after     text
);

-- The database that a task works in, for the kinds that the adoption of that database excludes and is excluded by (D(db) of the design): the kinds of a
-- database, a table, a schema, an extension, the ledger, the maintenance of a partition policy, the restore of a database or a table, and (later) the
-- transfers. NULL for every other task.
CREATE FUNCTION kingres_cp.task_adopt_database(kind text, subject_type text, subject_id text, input jsonb DEFAULT NULL) RETURNS text
LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE
        WHEN kind LIKE 'database.%' OR kind LIKE 'table.%' OR kind LIKE 'schema.%' OR kind LIKE 'extension.%' OR kind LIKE 'ledger.%'
          OR kind = 'partition.maintain' OR kind IN ('backup.restore.table', 'backup.restore.database') OR kind LIKE 'transfer.%'
        THEN CASE
            -- a restore of a table or of a database has the subject of the cluster (the restore); the database it loads into is in the plan of its input
            WHEN kind IN ('backup.restore.table', 'backup.restore.database') THEN NULLIF(input #>> '{plan,request,database}', '')
            WHEN subject_type IN ('database', 'ledgerVerification') THEN subject_id
            WHEN subject_type IN ('table', 'extension', 'schema') THEN split_part(subject_id, '/', 1)
        END
    END
$$;

-- The new database that a restore of a database creates (plan.request.newName); NULL for every other task. An adoption of that name is refused beside the restore too.
CREATE FUNCTION kingres_cp.task_adopt_database_new(kind text, input jsonb) RETURNS text
LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN kind = 'backup.restore.database' THEN NULLIF(input #>> '{plan,request,newName}', '') END
$$;

-- A function and a trigger of their own, so that it does not depend on the text of the other exclusion functions.
--
--   KX022 (KX-I59-A, both ways): a database.adopt of a database is refused while a task of D(db) of the same database is unfinished, and a task of D(db) is refused
--   while a database.adopt of the same database is unfinished. The adoption installs an extension and writes the row that those tasks read.
--
--   KX023 (KX-I59-B, one way: the adoption gives way): a database.adopt is refused while a failover, the restore of the preferred primaries, the addition, the
--   removal or the leaving of a server, a rebalance, a move of the WAL, the restore of a cluster or of an instance, or an upgrade of the cluster (either run) is unfinished,
--   or the state of the cluster is mixed. NONE of these is ever refused for an adoption, and database.adopt is not one of the kinds that a failover excludes:
--   the adoption creates and drops no database on any server, so the set of databases that a failover walks does not change under it.
CREATE FUNCTION kingres_cp.task_exclusion_adopt() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    other text;
    db    text;
    st    text;
    tgt   text;
BEGIN
    IF NEW.state NOT IN ('pending', 'running', 'paused') THEN
        RETURN NEW;
    END IF;
    -- only a task that becomes active is checked: a new one, or a paused one that is resumed
    IF TG_OP = 'UPDATE' AND NOT (OLD.state = 'paused' AND NEW.state IN ('pending', 'running')) THEN
        RETURN NEW;
    END IF;
    IF NEW.kind = 'database.adopt' THEN
        PERFORM kingres_cp.lock_operations();
        SELECT t.kind INTO other FROM kingres_cp.task t
            WHERE t.id <> NEW.id AND t.state IN ('pending', 'running', 'paused')
              AND NEW.subject_id IN (kingres_cp.task_adopt_database(t.kind, t.subject_type, t.subject_id, t.input), kingres_cp.task_adopt_database_new(t.kind, t.input))
            LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'a database.adopt of % cannot start while a task of kind % of the same database is unfinished', NEW.subject_id, other
                USING ERRCODE = 'KX022', DETAIL = other;
        END IF;
        SELECT t.kind INTO other FROM kingres_cp.task t
            WHERE t.id <> NEW.id
              AND ((t.kind IN ('server.failover', 'replication.restorePreferredPrimaries', 'server.add', 'server.remove', 'server.leave', 'cluster.upgrade', 'cluster.upgrade.image', 'wal.move',
                               'backup.restore.cluster', 'backup.restore.instance') AND t.state IN ('pending', 'running', 'paused'))
                   OR (t.kind = 'rebalance' AND t.state IN ('pending', 'running')))
            LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'a database.adopt cannot start while a task of kind % is unfinished', other
                USING ERRCODE = 'KX023', DETAIL = other;
        END IF;
        SELECT s.state, s.target INTO st, tgt FROM kingres_cp.cluster_upgrade_state s;
        IF st = 'mixed' THEN
            RAISE EXCEPTION 'a database.adopt cannot start while the cluster is mixed after an upgrade to %', tgt
                USING ERRCODE = 'KX023', DETAIL = tgt;
        END IF;
    ELSE
        db := kingres_cp.task_adopt_database(NEW.kind, NEW.subject_type, NEW.subject_id, NEW.input);
        IF db IS NOT NULL OR kingres_cp.task_adopt_database_new(NEW.kind, NEW.input) IS NOT NULL THEN
            PERFORM kingres_cp.lock_operations();
            SELECT t.kind INTO other FROM kingres_cp.task t
                WHERE t.kind = 'database.adopt' AND t.subject_id IN (db, kingres_cp.task_adopt_database_new(NEW.kind, NEW.input)) AND t.state IN ('pending', 'running', 'paused') AND t.id <> NEW.id
                LIMIT 1;
            IF FOUND THEN
                RAISE EXCEPTION 'a task of kind % of database % cannot start while its adoption is unfinished', NEW.kind, coalesce(db, kingres_cp.task_adopt_database_new(NEW.kind, NEW.input))
                    USING ERRCODE = 'KX022', DETAIL = other;
            END IF;
        END IF;
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER task_exclusion_adopt BEFORE INSERT OR UPDATE OF state ON kingres_cp.task
    FOR EACH ROW EXECUTE FUNCTION kingres_cp.task_exclusion_adopt();
