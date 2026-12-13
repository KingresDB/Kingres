-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- kingres_cp 0062: the rows of the shared exclusion matrix that a mirror record (not a task) adds (phase 25, design cdc-phase25.md section 22). The number and the codes
-- are provisional: they are taken at the merge from the next free in the block (KX031 to KX033 stand for KX-P25-A, KX-P25-B and KX-P25-C).
-- Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.
--
-- A function and a trigger of their own, under kingres_cp.lock_operations(), as phases 20, 22 and 23 do. No task of the feature (cdc.*) is in a row against a failover, and
-- no row here refuses a failover or a restorePreferredPrimaries (rule C14). The Go copy of the rules is internal/cdcnames.Refuses; a test runs both on the same cases.
--   KX031 (KX-P25-A)  a mirror that is active in database D refuses the tasks that close or copy D or load into it, and every cluster or instance restore without endMirrors;
--   KX032 (KX-P25-B)  an active mirror refuses a table operation on a table it mirrors;
--   KX033 (KX-P25-C)  a mirror in cutover or finishing refuses the operations that move buckets or tables it mirrors.

CREATE FUNCTION kingres_cp.p25_active_state(state text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
    SELECT state NOT IN ('draft', 'preflight', 'ready', 'stopped', 'finished', 'failed')
$$;

-- row A, per database
CREATE FUNCTION kingres_cp.p25_row_a(kind text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
    SELECT kind IN ('database.drop', 'database.update', 'database.clone', 'database.snapshot.create', 'database.snapshot.revert', 'database.snapshot.delete',
                    'table.snapshot.create', 'table.snapshot.revert', 'table.snapshot.delete', 'database.reopen', 'backup.restore.database', 'backup.restore.table')
$$;

-- row A, every database
CREATE FUNCTION kingres_cp.p25_row_a_all(kind text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
    SELECT kind IN ('backup.restore.cluster', 'backup.restore.instance')
$$;

-- row B
CREATE FUNCTION kingres_cp.p25_row_b(kind text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
    SELECT kind IN ('table.distribute', 'table.alter', 'table.undistribute', 'table.distribute.online', 'table.alter.online', 'table.undistribute.online', 'partition.maintain')
$$;

-- row C
CREATE FUNCTION kingres_cp.p25_row_c(kind text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
    SELECT kind IN ('bucket.move', 'bucket.split', 'rebalance', 'server.drain', 'schema.move', 'table.distribute', 'table.alter', 'table.undistribute')
$$;

-- The tasks that move buckets of the whole cluster touch every mirrored table; a schema move touches the tables of the mirrors of its database; a table task touches its table.
CREATE FUNCTION kingres_cp.p25_touches(t kingres_cp.task, m kingres_cp.cdc_mirror) RETURNS boolean
LANGUAGE sql STABLE AS $$
    SELECT CASE
        WHEN t.kind IN ('rebalance', 'server.drain', 'bucket.move', 'bucket.split') THEN true
        WHEN t.kind = 'schema.move' THEN m.database_name = ANY (kingres_cp.task_databases(t))
        ELSE EXISTS (SELECT 1 FROM kingres_cp.cdc_mirror_table x
                      WHERE x.mirror_id = m.mirror_id AND x.state NOT IN ('excluded', 'released')
                        AND t.subject_type = 'table'
                        AND t.subject_id = m.database_name || '/' || x.target_schema || '.' || x.target_table)
    END
$$;

CREATE FUNCTION kingres_cp.task_exclusion_p25() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    m kingres_cp.cdc_mirror;
    n_row_a boolean;
    n_row_b boolean;
    n_row_c boolean;
    n_all boolean;
BEGIN
    IF NEW.state NOT IN ('pending', 'running', 'paused') THEN
        RETURN NEW;
    END IF;
    IF TG_OP = 'UPDATE' AND NOT (OLD.state = 'paused' AND NEW.state IN ('pending', 'running')) THEN
        RETURN NEW;
    END IF;
    -- a failover and the tasks of the feature itself are in no row (C14)
    IF NEW.kind IN ('server.failover', 'replication.restorePreferredPrimaries') OR NEW.kind LIKE 'cdc.%' THEN
        RETURN NEW;
    END IF;
    n_row_a := kingres_cp.p25_row_a(NEW.kind);
    n_all := kingres_cp.p25_row_a_all(NEW.kind) AND COALESCE(NEW.input ->> 'endMirrors', '') <> 'true';
    n_row_b := kingres_cp.p25_row_b(NEW.kind);
    n_row_c := kingres_cp.p25_row_c(NEW.kind);
    IF NOT (n_row_a OR n_all OR n_row_b OR n_row_c) THEN
        RETURN NEW;
    END IF;
    PERFORM kingres_cp.lock_operations();
    FOR m IN SELECT * FROM kingres_cp.cdc_mirror WHERE kingres_cp.p25_active_state(state) LOOP
        IF n_all THEN
            RAISE EXCEPTION 'a task of kind % cannot start while the mirror % is active', NEW.kind, m.name USING ERRCODE = 'KX031', DETAIL = 'mirror_active';
        END IF;
        IF n_row_a AND m.database_name = ANY (kingres_cp.task_databases(NEW)) THEN
            RAISE EXCEPTION 'a task of kind % cannot start while the mirror % of the database is active', NEW.kind, m.name USING ERRCODE = 'KX031', DETAIL = 'mirror_active';
        END IF;
        IF n_row_b AND kingres_cp.p25_touches(NEW, m) THEN
            RAISE EXCEPTION 'a task of kind % cannot start on a table of the mirror %', NEW.kind, m.name USING ERRCODE = 'KX032', DETAIL = 'mirror_active';
        END IF;
        IF n_row_c AND m.state IN ('cutover', 'finishing') AND kingres_cp.p25_touches(NEW, m) THEN
            RAISE EXCEPTION 'a task of kind % cannot start while the mirror % is in %', NEW.kind, m.name, m.state USING ERRCODE = 'KX033', DETAIL = 'mirror_active';
        END IF;
    END LOOP;
    RETURN NEW;
END $$;

CREATE TRIGGER task_exclusion_p25 BEFORE INSERT OR UPDATE OF state ON kingres_cp.task
    FOR EACH ROW EXECUTE FUNCTION kingres_cp.task_exclusion_p25();
