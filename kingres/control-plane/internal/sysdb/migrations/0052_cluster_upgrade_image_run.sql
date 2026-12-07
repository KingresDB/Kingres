-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co

-- The two functions below are the newest definitions of 0.4.0: migrations 0050 and 0051 do not replace either of them.
--
-- The image run of the upgrade (kind cluster.upgrade.image, design kubernetes-upgrade-image-run.md) takes part in the exclusions of migrations 0048 and 0049 exactly as the
-- package run (kind cluster.upgrade) does: the state mixed does not depend on the kind, but KX011 (a run for another target while the cluster is mixed) and KX012 (wal.move,
-- memory.apply and warmup.install against an unfinished upgrade, and the upgrade against a wal.move) are by kind. The two functions are replaced; the triggers stay.
-- Nothing else changes: no table, no column, no data.

CREATE OR REPLACE FUNCTION kingres_cp.task_exclusion_upgrade() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    st  text;
    tgt text;
BEGIN
    IF NEW.state NOT IN ('pending', 'running', 'paused') THEN
        RETURN NEW;
    END IF;
    IF TG_OP = 'UPDATE' AND NOT (OLD.state = 'paused' AND NEW.state IN ('pending', 'running')) THEN
        RETURN NEW;
    END IF;
    IF NEW.kind IN ('cluster.upgrade', 'cluster.upgrade.image') THEN
        PERFORM kingres_cp.lock_operations();
        SELECT state, target INTO st, tgt FROM kingres_cp.cluster_upgrade_state;
        IF st = 'mixed' AND COALESCE(NEW.input ->> 'version', '') <> tgt THEN
            RAISE EXCEPTION 'an upgrade to % cannot start while the cluster is mixed after an upgrade to %', NEW.input ->> 'version', tgt
                USING ERRCODE = 'KX011', DETAIL = tgt;
        END IF;
    ELSIF NEW.kind IN ('rebalance', 'bucket.split', 'schema.distribute', 'schema.move', 'schema.undistribute', 'table.distribute', 'table.undistribute',
                       'table.alter', 'table.partition', 'table.setStorage', 'partition.maintain', 'database.approximateAggregates', 'table.export', 'table.import',
                       'database.export', 'database.import', 'database.create', 'server.add', 'config.restart', 'preload.update', 'preload.check', 'extension.install',
                       'extension.update', 'extension.remove', 'ledger.upgrade', 'database.clone', 'database.reopen', 'backup.restore.table', 'backup.restore.database',
                       'backup.verify', 'backup.enable')
                   OR NEW.kind LIKE 'database.snapshot.%' OR NEW.kind LIKE 'table.snapshot.%' THEN
        PERFORM kingres_cp.lock_operations();
        SELECT state, target INTO st, tgt FROM kingres_cp.cluster_upgrade_state;
        IF st = 'mixed' THEN
            RAISE EXCEPTION 'a task of kind % cannot start while the cluster is mixed after an upgrade to %', NEW.kind, tgt
                USING ERRCODE = 'KX010', DETAIL = tgt;
        END IF;
    END IF;
    RETURN NEW;
END $$;

CREATE OR REPLACE FUNCTION kingres_cp.task_exclusion_warmup() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    other text;
    host  text;
    have_node boolean := to_regclass('kingres.node') IS NOT NULL;
    -- the groups that a failover names (the input of the task, resolved when the request was made); none means every group of its server
    fgroups int[];
BEGIN
    IF NEW.state NOT IN ('pending', 'running', 'paused') THEN
        RETURN NEW;
    END IF;
    -- only a task that becomes active is checked: a new one, or a paused one that is resumed
    IF TG_OP = 'UPDATE' AND NOT (OLD.state = 'paused' AND NEW.state IN ('pending', 'running')) THEN
        RETURN NEW;
    END IF;
    IF NEW.kind = 'wal.move' THEN
        PERFORM kingres_cp.lock_operations();
        -- KX004: a failover or a restore that is unfinished for a group with an instance on this server
        IF have_node THEN
            EXECUTE $q$SELECT t.kind FROM kingres_cp.task t
                WHERE t.kind IN ('server.failover', 'replication.restorePreferredPrimaries')
                  AND t.state IN ('pending', 'running', 'paused') AND t.id <> $2
                  AND (NOT EXISTS (SELECT 1 FROM kingres_cp.failover_group g WHERE g.task_id = t.id)
                       OR EXISTS (SELECT 1 FROM kingres_cp.failover_group g
                                  WHERE g.task_id = t.id AND g.state NOT IN ('done', 'failed', 'skipped')
                                    AND EXISTS (SELECT 1 FROM kingres.node n WHERE n.host = $1 AND n.group_id = g.group_id)))
                LIMIT 1$q$ INTO other USING NEW.subject_id, NEW.id;
        ELSE
            SELECT kind INTO other FROM kingres_cp.task
                WHERE kind IN ('server.failover', 'replication.restorePreferredPrimaries')
                  AND state IN ('pending', 'running', 'paused') AND id <> NEW.id LIMIT 1;
        END IF;
        IF other IS NOT NULL THEN
            RAISE EXCEPTION 'a wal.move cannot start while a task of kind % touches a group of server %', other, NEW.subject_id
                USING ERRCODE = 'KX004', DETAIL = other;
        END IF;
        -- KX012: instance tasks of this server, removal or leaving of this server
        IF have_node THEN
            EXECUTE $q$SELECT t.kind FROM kingres_cp.task t
                WHERE t.kind IN ('instance.stop', 'instance.restart', 'instance.start') AND t.subject_type = 'instance'
                  AND t.state IN ('pending', 'running') AND t.id <> $2
                  AND EXISTS (SELECT 1 FROM kingres.node n WHERE n.host = $1 AND n.node_id::text = t.subject_id)
                LIMIT 1$q$ INTO other USING NEW.subject_id, NEW.id;
        ELSE
            SELECT t.kind INTO other FROM kingres_cp.task t
                WHERE t.kind IN ('instance.stop', 'instance.restart', 'instance.start') AND t.subject_type = 'instance'
                  AND t.state IN ('pending', 'running') AND t.id <> NEW.id LIMIT 1;
        END IF;
        IF other IS NULL THEN
            SELECT t.kind INTO other FROM kingres_cp.task t
                WHERE t.kind IN ('server.remove', 'server.leave') AND t.subject_type = 'server' AND t.subject_id = NEW.subject_id
                  AND t.state IN ('pending', 'running') AND t.id <> NEW.id LIMIT 1;
        END IF;
        IF other IS NOT NULL THEN
            RAISE EXCEPTION 'a wal.move cannot start while a task of kind % is running on server %', other, NEW.subject_id
                USING ERRCODE = 'KX012', DETAIL = other;
        END IF;
        -- KX012: an unfinished upgrade of the cluster, paused included (a mixed cluster runs two versions)
        SELECT kind INTO other FROM kingres_cp.task
            WHERE kind IN ('cluster.upgrade', 'cluster.upgrade.image') AND state IN ('pending', 'running', 'paused') AND id <> NEW.id LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'a wal.move cannot start while a cluster upgrade is unfinished'
                USING ERRCODE = 'KX012', DETAIL = other;
        END IF;
        -- KX002: the cut-over of a rebalance, a split or a schema move to or from a stopped instance would hold table locks
        SELECT kind INTO other FROM kingres_cp.task
            WHERE kind IN ('rebalance', 'bucket.split', 'schema.move') AND state IN ('pending', 'running') AND id <> NEW.id LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'a wal.move cannot start while a task of kind % is running', other
                USING ERRCODE = 'KX002', DETAIL = other;
        END IF;
        -- KX008: the preload tasks stop instances and write the local settings
        SELECT kind INTO other FROM kingres_cp.task
            WHERE kind IN ('preload.update', 'preload.check') AND state IN ('pending', 'running', 'paused') AND id <> NEW.id LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'a wal.move cannot start while a task of kind % is unfinished', other
                USING ERRCODE = 'KX008', DETAIL = other;
        END IF;
    ELSIF NEW.kind = 'memory.apply' THEN
        PERFORM kingres_cp.lock_operations();
        SELECT kind INTO other FROM kingres_cp.task
            WHERE kind IN ('preload.update', 'preload.check') AND state IN ('pending', 'running', 'paused') AND id <> NEW.id LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'a memory.apply cannot start while a task of kind % is unfinished', other
                USING ERRCODE = 'KX008', DETAIL = other;
        END IF;
        IF COALESCE(NEW.input ->> 'mode', 'stage') <> 'revert' THEN
            SELECT kind INTO other FROM kingres_cp.task
                WHERE kind IN ('cluster.upgrade', 'cluster.upgrade.image') AND state IN ('pending', 'running', 'paused') AND id <> NEW.id LIMIT 1;
            IF FOUND THEN
                RAISE EXCEPTION 'a memory.apply cannot start while a cluster upgrade is unfinished'
                    USING ERRCODE = 'KX012', DETAIL = other;
            END IF;
        END IF;
    ELSIF NEW.kind = 'warmup.install' THEN
        PERFORM kingres_cp.lock_operations();
        SELECT kind INTO other FROM kingres_cp.task
            WHERE kind IN ('cluster.upgrade', 'cluster.upgrade.image') AND state IN ('pending', 'running', 'paused') AND id <> NEW.id LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'a warmup.install cannot start while a cluster upgrade is unfinished'
                USING ERRCODE = 'KX012', DETAIL = other;
        END IF;
    ELSIF NEW.kind IN ('server.failover', 'replication.restorePreferredPrimaries') THEN
        PERFORM kingres_cp.lock_operations();
        -- KX005: only a pending or running move refuses, and a failover only for a server with an instance in a group it touches
        other := NULL;
        IF have_node AND NEW.kind = 'server.failover' THEN
            IF jsonb_typeof(NEW.input -> 'groups') = 'array' THEN
                fgroups := ARRAY(SELECT jsonb_array_elements_text(NEW.input -> 'groups')::int);
            ELSE
                fgroups := ARRAY[]::int[];
            END IF;
            EXECUTE $q$SELECT t.kind FROM kingres_cp.task t
                WHERE t.kind = 'wal.move' AND t.state IN ('pending', 'running') AND t.id <> $2
                  AND EXISTS (SELECT 1 FROM kingres.node a JOIN kingres.node b ON b.group_id = a.group_id
                              WHERE a.host = $1 AND b.host = t.subject_id
                                AND (cardinality($3) = 0 OR a.group_id = ANY($3)))
                LIMIT 1$q$ INTO other USING NEW.subject_id, NEW.id, fgroups;
        ELSE
            SELECT kind INTO other FROM kingres_cp.task
                WHERE kind = 'wal.move' AND state IN ('pending', 'running') AND id <> NEW.id LIMIT 1;
        END IF;
        IF other IS NOT NULL THEN
            RAISE EXCEPTION 'a task of kind % cannot start while a wal.move is running', NEW.kind
                USING ERRCODE = 'KX005', DETAIL = other;
        END IF;
    ELSIF NEW.kind IN ('instance.stop', 'instance.restart', 'instance.start') AND NEW.subject_type = 'instance' THEN
        PERFORM kingres_cp.lock_operations();
        host := NULL;
        IF NEW.subject_id ~ '^[0-9]+$' AND have_node THEN
            EXECUTE 'SELECT host FROM kingres.node WHERE node_id = $1' INTO host USING NEW.subject_id::integer;
        END IF;
        IF EXISTS (SELECT 1 FROM kingres_cp.task t
                   WHERE t.kind = 'wal.move' AND t.state IN ('pending', 'running') AND t.id <> NEW.id
                     AND (host IS NULL OR t.subject_id = host)) THEN
            RAISE EXCEPTION 'a task of kind % cannot start while a wal.move of its server is running', NEW.kind
                USING ERRCODE = 'KX012', DETAIL = 'wal.move';
        END IF;
    ELSIF NEW.kind IN ('server.remove', 'server.leave') THEN
        PERFORM kingres_cp.lock_operations();
        IF EXISTS (SELECT 1 FROM kingres_cp.task t
                   WHERE t.kind = 'wal.move' AND t.state IN ('pending', 'running') AND t.id <> NEW.id
                     AND t.subject_id = NEW.subject_id) THEN
            RAISE EXCEPTION 'a task of kind % cannot start while a wal.move of that server is running', NEW.kind
                USING ERRCODE = 'KX012', DETAIL = 'wal.move';
        END IF;
    ELSIF NEW.kind IN ('rebalance', 'bucket.split', 'schema.move') AND NEW.state IN ('pending', 'running') THEN
        PERFORM kingres_cp.lock_operations();
        SELECT kind INTO other FROM kingres_cp.task
            WHERE kind = 'wal.move' AND state IN ('pending', 'running') AND id <> NEW.id LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'a task of kind % cannot start while a wal.move is running', NEW.kind
                USING ERRCODE = 'KX001', DETAIL = 'wal.move';
        END IF;
    ELSIF NEW.kind IN ('preload.update', 'preload.check') THEN
        PERFORM kingres_cp.lock_operations();
        SELECT kind INTO other FROM kingres_cp.task
            WHERE kind IN ('wal.move', 'memory.apply') AND state IN ('pending', 'running', 'paused') AND id <> NEW.id LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'a task of kind % cannot start while a task of kind % is unfinished', NEW.kind, other
                USING ERRCODE = 'KX009', DETAIL = other;
        END IF;
    ELSIF NEW.kind IN ('cluster.upgrade', 'cluster.upgrade.image') THEN
        PERFORM kingres_cp.lock_operations();
        SELECT kind INTO other FROM kingres_cp.task
            WHERE kind = 'wal.move' AND state IN ('pending', 'running') AND id <> NEW.id LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'a cluster upgrade cannot start while a wal.move is running'
                USING ERRCODE = 'KX012', DETAIL = other;
        END IF;
    END IF;
    RETURN NEW;
END $$;
