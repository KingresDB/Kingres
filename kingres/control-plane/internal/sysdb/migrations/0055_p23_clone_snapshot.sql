-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- kingres_cp 0055 (phase 23): snapshots of databases and of tables, the closure record, the clone history, the databases
-- a task acts in, and the exclusion rules of clone and snapshot (phase 23, design/clone-snapshot-phase23.md sections 5 and 5.4).
-- Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.
--
-- The switches and the limits of the phase are not columns: they are one JSON document in kingres_cp.cluster_setting under the key cloneSnapshot (section 6).
--
-- The exclusion codes: KX017 (KX-P23-A), KX018 (KX-P23-B) and KX019 (KX-P23-C) of the integration plan
-- (design/releases-0.3-0.4-integration.md, section 2.3).

-- ---------------------------------------------------------------------------------------------------------------------------------------------------------------
-- The snapshot of a database (5.1)
-- ---------------------------------------------------------------------------------------------------------------------------------------------------------------
CREATE TABLE kingres_cp.db_snapshot (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    database_name  text        NOT NULL,
    label          text        NOT NULL DEFAULT '' CHECK (char_length(label) <= 80),
    kind           text        NOT NULL CHECK (kind IN ('manual', 'beforeGoBack')),
    state          text        NOT NULL CHECK (state IN ('creating', 'ready', 'failed', 'deleting', 'incomplete')),
    physical_name  text        NOT NULL UNIQUE,
    marker         text        NOT NULL,
    taken_at       timestamptz,
    taken_by       text        NOT NULL,
    task_id        bigint,
    expires_at     timestamptz,
    note           text        NOT NULL DEFAULT '' CHECK (char_length(note) <= 500),
    topology       jsonb       NOT NULL DEFAULT '{}',
    settings       jsonb       NOT NULL DEFAULT '{}',
    sizes          jsonb       NOT NULL DEFAULT '{}',
    closed_ms      integer,
    created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX db_snapshot_database ON kingres_cp.db_snapshot (database_name, id DESC);

-- ---------------------------------------------------------------------------------------------------------------------------------------------------------------
-- The snapshot of a table (5.2)
-- ---------------------------------------------------------------------------------------------------------------------------------------------------------------
CREATE TABLE kingres_cp.table_snapshot (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    database_name   text        NOT NULL,
    schema_name     text        NOT NULL,
    table_name      text        NOT NULL,
    label           text        NOT NULL DEFAULT '' CHECK (char_length(label) <= 80),
    state           text        NOT NULL CHECK (state IN ('creating', 'ready', 'failed', 'deleting', 'sourceMissing', 'sourceChanged')),
    table_class     text        NOT NULL CHECK (table_class IN ('ordinary', 'reference', 'distributed')),
    snapshot_table  text        NOT NULL,
    rows_total      bigint,
    bytes_total     bigint,
    signature       text        NOT NULL,
    bound_table_oid oid         NOT NULL,
    colocation_id   integer,
    bucket_count    integer,
    taken_at        timestamptz,
    taken_by        text        NOT NULL,
    task_id         bigint,
    expires_at      timestamptz,
    note            text        NOT NULL DEFAULT '' CHECK (char_length(note) <= 500),
    created_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX table_snapshot_table ON kingres_cp.table_snapshot (database_name, schema_name, table_name, id DESC);

-- ---------------------------------------------------------------------------------------------------------------------------------------------------------------
-- The closure record and the history of clones (5.3)
-- ---------------------------------------------------------------------------------------------------------------------------------------------------------------
-- The record that a database was closed by a task and what to put back (rule 2). One row per closed database; a row per group holds the original state (the ACL
-- is never changed by a closure, so it is not recorded).
CREATE TABLE kingres_cp.db_closure (
    database_name  text        PRIMARY KEY,
    task_id        bigint      NOT NULL,
    reason         text        NOT NULL CHECK (reason IN ('clone', 'snapshot', 'goBack')),
    closed_at      timestamptz NOT NULL DEFAULT now(),
    deadline_at    timestamptz NOT NULL,
    stage          text        NOT NULL CHECK (stage IN ('door', 'quiet', 'copying', 'copied', 'opening')),
    nonce          text        NOT NULL DEFAULT '',
    -- the strict fingerprint of the topology at the closure (8.3), so that a resumed task compares against what the closure was made on
    fingerprint    jsonb       NOT NULL DEFAULT '{}'
);
CREATE TABLE kingres_cp.db_closure_group (
    database_name  text        NOT NULL REFERENCES kingres_cp.db_closure (database_name) ON DELETE CASCADE,
    group_id       integer     NOT NULL,
    instance_id    integer     NOT NULL,
    orig_connlimit integer     NOT NULL,
    orig_allowconn boolean     NOT NULL,
    orig_comment   text,
    state          text        NOT NULL CHECK (state IN ('open', 'door', 'quiet', 'copying')),
    PRIMARY KEY (database_name, group_id)
);

CREATE TABLE kingres_cp.db_clone (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    source_name     text        NOT NULL,
    source_snapshot bigint,
    target_name     text        NOT NULL,
    mode            text        NOT NULL CHECK (mode IN ('data', 'structure')),
    strategy        jsonb       NOT NULL DEFAULT '{}',
    closed_ms       integer,
    state           text        NOT NULL CHECK (state IN ('running', 'done', 'failed', 'canceled')),
    detail          text        NOT NULL DEFAULT '',
    task_id         bigint,
    created_by      text        NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    finished_at     timestamptz
);
CREATE INDEX db_clone_target ON kingres_cp.db_clone (target_name);

-- ---------------------------------------------------------------------------------------------------------------------------------------------------------------
-- The databases a task acts in (5.4, "The input field")
-- ---------------------------------------------------------------------------------------------------------------------------------------------------------------
-- Every exclusion of this phase reads this function and nothing else: task_one_active_per_subject relates database/<db>, transfer/<db> and table/<db>/... to nothing.
-- The databases are the one of the subject (a database or a transfer: the id; a table or an extension: the first part of the id, "<db>/..."), and the fields database
-- and source of the task input (a clone: database is the new name, source the one that is copied), and for a restore of a table or a database the database and the new name in the plan of the input. An empty name is no database.
CREATE FUNCTION kingres_cp.task_databases(t kingres_cp.task) RETURNS text[]
LANGUAGE sql STABLE AS $$
    SELECT COALESCE(array_agg(DISTINCT d ORDER BY d) FILTER (WHERE d IS NOT NULL AND d <> ''), ARRAY[]::text[])
      FROM (VALUES
          (CASE WHEN t.subject_type IN ('database', 'transfer') THEN t.subject_id END),
          (CASE WHEN t.subject_type IN ('table', 'extension') THEN split_part(t.subject_id, '/', 1) END),
          (t.input ->> 'database'),
          (t.input ->> 'source'),
          -- a restore of a table or of a database has the subject of the cluster; the database it loads into and the new database of a restore of a database are in the plan
          (CASE WHEN t.kind IN ('backup.restore.table', 'backup.restore.database') THEN t.input #>> '{plan,request,database}' END),
          (CASE WHEN t.kind = 'backup.restore.database' THEN t.input #>> '{plan,request,newName}' END)
      ) v(d)
$$;

-- The kinds that act in a database or in a table of it (D(db)): found in the tree by listing every kind of the contract (the Go test TestP23TaskKindClassification fails
-- when a kind is added without a decision). The snapshot deletes are not in the set: they are related only to the going back and the clone that use the snapshot.
CREATE FUNCTION kingres_cp.p23_acts_in_database(kind text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
    SELECT kind IN ('database.create', 'database.update', 'database.drop', 'database.approximateAggregates', 'database.export', 'database.import',
                    'database.clone', 'database.reopen', 'database.snapshot.create', 'database.snapshot.revert',
                    'table.distribute', 'table.undistribute', 'table.alter', 'table.partition', 'table.setStorage', 'table.export', 'table.import',
                    'table.snapshot.create', 'table.snapshot.revert',
                    'extension.install', 'extension.update', 'extension.remove', 'partition.maintain',
                    'ledger.verify', 'ledger.bundle.create', 'ledger.epoch.start', 'ledger.upgrade',
                    'backup.restore.table', 'backup.restore.database', 'database.adopt')
        OR kind LIKE 'transfer.%'
$$;

-- The kinds that close a database or cut a distributed table (the tasks of this phase that the layout tasks must not meet).
CREATE FUNCTION kingres_cp.p23_closing(kind text, input jsonb) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
    SELECT kind IN ('database.clone', 'database.reopen', 'database.snapshot.create', 'database.snapshot.revert', 'table.snapshot.revert')
        OR (kind = 'table.snapshot.create' AND COALESCE(input ->> 'tableClass', '') IN ('distributed', 'reference'))
$$;

-- The layout set S: the tasks that change the layout or stop or change instances, or take a cluster-wide state. server.remove and server.leave of a server that is
-- down (input field serverDown, set by the task that is made for a server that has no instance running) are in no row: a closure does not depend on it.
CREATE FUNCTION kingres_cp.p23_layout_set(kind text, input jsonb) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE
        WHEN kind IN ('server.remove', 'server.leave') AND COALESCE(input ->> 'serverDown', '') = 'true' THEN false
        ELSE kind IN ('rebalance', 'server.add', 'server.remove', 'server.leave', 'schema.distribute', 'schema.move', 'schema.undistribute', 'bucket.split',
                      'table.distribute', 'table.undistribute', 'table.alter', 'table.partition', 'database.import',
                      'cluster.upgrade', 'cluster.upgrade.image', 'wal.move', 'backup.run', 'backup.verify', 'backup.restore.cluster', 'backup.restore.instance', 'backup.restore.rollback')
    END
$$;

-- ---------------------------------------------------------------------------------------------------------------------------------------------------------------
-- The exclusion rules (5.4): a function and a trigger of their own, under kingres_cp.lock_operations()
-- ---------------------------------------------------------------------------------------------------------------------------------------------------------------
--   KX017  a closing task (p23_closing) is refused while a task of the layout set is pending, running or paused;
--   KX018  a task of the layout set is refused while a closing task is pending or running, or paused with its closure row still there (a paused task whose database
--          is open holds nothing);
--   KX019  a closing task is refused while another task that acts in one of its databases is unfinished, and a task that acts in a database is refused while a
--          closing task of that database is unfinished (a snapshot of an ordinary table closes nothing and is refused only by a closing task); a snapshot delete is
--          refused by the going back, the clone from that snapshot and the table going back that use it (input field snapshot), and refuses them.
-- A failover, a planned switchover, an instance restart and a configuration restart are never refused because of these tasks.
CREATE FUNCTION kingres_cp.task_exclusion_p23() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    other text;
    n_dbs text[];
    n_closing boolean;
BEGIN
    IF NEW.state NOT IN ('pending', 'running', 'paused') THEN
        RETURN NEW;
    END IF;
    -- only a task that becomes active is checked: a new one, or a paused one that is resumed
    IF TG_OP = 'UPDATE' AND NOT (OLD.state = 'paused' AND NEW.state IN ('pending', 'running')) THEN
        RETURN NEW;
    END IF;
    n_closing := kingres_cp.p23_closing(NEW.kind, NEW.input);
    n_dbs := kingres_cp.task_databases(NEW);

    IF n_closing THEN
        PERFORM kingres_cp.lock_operations();
        SELECT t.kind INTO other FROM kingres_cp.task t
            WHERE t.id <> NEW.id AND t.state IN ('pending', 'running', 'paused') AND kingres_cp.p23_layout_set(t.kind, t.input) LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'a task of kind % cannot start while a task of kind % is unfinished', NEW.kind, other
                USING ERRCODE = 'KX017', DETAIL = other;
        END IF;
    END IF;

    IF kingres_cp.p23_layout_set(NEW.kind, NEW.input) THEN
        PERFORM kingres_cp.lock_operations();
        SELECT t.kind INTO other FROM kingres_cp.task t
            WHERE t.id <> NEW.id AND kingres_cp.p23_closing(t.kind, t.input)
              AND (t.state IN ('pending', 'running')
                   OR (t.state = 'paused' AND EXISTS (SELECT 1 FROM kingres_cp.db_closure c WHERE c.task_id = t.id)))
            LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'a task of kind % cannot start while a task of kind % is unfinished', NEW.kind, other
                USING ERRCODE = 'KX018', DETAIL = other;
        END IF;
    END IF;

    IF cardinality(n_dbs) > 0 AND (n_closing OR kingres_cp.p23_acts_in_database(NEW.kind)) THEN
        PERFORM kingres_cp.lock_operations();
        IF n_closing THEN
            -- a closing task: refused by any task that acts in one of its databases
            SELECT t.kind INTO other FROM kingres_cp.task t
                WHERE t.id <> NEW.id AND t.state IN ('pending', 'running', 'paused')
                  AND kingres_cp.p23_acts_in_database(t.kind) AND kingres_cp.task_databases(t) && n_dbs LIMIT 1;
        ELSE
            -- a task that acts in a database (a snapshot of an ordinary table among them: it closes nothing): refused only by a closing task of that database
            SELECT t.kind INTO other FROM kingres_cp.task t
                WHERE t.id <> NEW.id AND t.state IN ('pending', 'running', 'paused')
                  AND kingres_cp.p23_closing(t.kind, t.input) AND kingres_cp.task_databases(t) && n_dbs LIMIT 1;
        END IF;
        IF FOUND THEN
            RAISE EXCEPTION 'a task of kind % cannot start while a task of kind % is unfinished in the same database', NEW.kind, other
                USING ERRCODE = 'KX019', DETAIL = other;
        END IF;
    END IF;

    -- the delete of a snapshot and the tasks that use it
    IF NEW.kind IN ('database.snapshot.delete', 'table.snapshot.delete') AND COALESCE(NEW.input ->> 'snapshot', '') <> '' THEN
        PERFORM kingres_cp.lock_operations();
        SELECT t.kind INTO other FROM kingres_cp.task t
            WHERE t.id <> NEW.id AND t.state IN ('pending', 'running', 'paused')
              AND t.kind IN ('database.snapshot.revert', 'database.clone', 'table.snapshot.revert')
              AND t.input ->> 'snapshot' = NEW.input ->> 'snapshot'
              AND ((NEW.kind = 'database.snapshot.delete' AND t.kind IN ('database.snapshot.revert', 'database.clone'))
                   OR (NEW.kind = 'table.snapshot.delete' AND t.kind = 'table.snapshot.revert')) LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'a task of kind % cannot start while a task of kind % uses the snapshot', NEW.kind, other
                USING ERRCODE = 'KX019', DETAIL = other;
        END IF;
    ELSIF NEW.kind IN ('database.snapshot.revert', 'database.clone', 'table.snapshot.revert') AND COALESCE(NEW.input ->> 'snapshot', '') <> '' THEN
        PERFORM kingres_cp.lock_operations();
        SELECT t.kind INTO other FROM kingres_cp.task t
            WHERE t.id <> NEW.id AND t.state IN ('pending', 'running', 'paused')
              AND t.kind IN ('database.snapshot.delete', 'table.snapshot.delete')
              AND t.input ->> 'snapshot' = NEW.input ->> 'snapshot'
              AND ((t.kind = 'database.snapshot.delete' AND NEW.kind IN ('database.snapshot.revert', 'database.clone'))
                   OR (t.kind = 'table.snapshot.delete' AND NEW.kind = 'table.snapshot.revert')) LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'a task of kind % cannot start while a task of kind % deletes the snapshot', NEW.kind, other
                USING ERRCODE = 'KX019', DETAIL = other;
        END IF;
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER task_exclusion_p23 BEFORE INSERT OR UPDATE OF state ON kingres_cp.task
    FOR EACH ROW EXECUTE FUNCTION kingres_cp.task_exclusion_p23();
