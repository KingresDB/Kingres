-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- kingres_cp 54 (phase 22): the tasks of the backup feature give way, and a restore is alone
-- (design: backup-restore-phase22.md, section 6.3; integration plan rows 8 to 11 and 18). Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.
--
-- One function and one trigger of their own: task_exclusion, task_exclusion_import and task_exclusion_preload are not replaced, because the other phases change
-- them too and a replaced function silently drops the rules of the phase that merged first. Under the same advisory lock as the other exclusions
-- (kingres_cp.lock_operations()), so that the check and the write are one step.
--
--   KX013  a task of kind backup.enable, backup.disable, backup.run, backup.restorepoint, backup.expire, backup.verify, backup.restore.table or
--          backup.restore.database is refused while a task of kind server.add, server.remove, server.leave, server.failover,
--          replication.restorePreferredPrimaries, config.restart, config.apply, preload.update, preload.check, rebalance, bucket.split, schema.move, wal.move,
--          cluster.upgrade, backup.restore.cluster, backup.restore.instance or backup.restore.rollback is pending, running or paused. A backup never refuses one of them (the
--          other direction is KX014 and only for a restore, and for wal.move below).
--   KX014  a task of kind cluster.upgrade, cluster.upgrade.image, server.add, server.remove, server.leave, config.restart, config.apply, preload.update, preload.check, rebalance, bucket.split,
--          schema.move or wal.move is refused while a backup.restore.cluster, a backup.restore.instance or a backup.restore.rollback is pending, running or paused; wal.move is also refused
--          while a backup.run, backup.verify, backup.restore.table or backup.restore.database is pending or running (a move stops the instance that a backup
--          reads). A stuck or paused backup never refuses a server operation, a configuration task or a rebalance.
--   KX015  a task of kind backup.restore.cluster, backup.restore.instance, backup.restore.rollback or backup.restore.cleanup is refused while any other task of this phase except
--          backup.archive.abandon, backup.repository.probe, backup.repository.credentials and backup.catalog.rebuild, or of the kinds of KX013 except cluster.upgrade (but with cluster.upgrade.image),
--          is pending, running or paused (a restore of a cluster is the exit of a failed upgrade of the package run, so an unfinished cluster.upgrade does not refuse it; the image run has no such exit: a restore of a cluster is not available in a container, so cluster.upgrade.image does).
--   KX013 also, by the state of the cluster and not by a task: a backup.run or a backup.restorepoint is refused while kingres_cp.cluster_upgrade_state (migration 0048, phase 19) is
--          mixed, whether or not a cluster.upgrade task exists (a failed run leaves the cluster mixed): a backup that straddles primaries restarted by the upgrade would end a
--          chain in the middle of it. The detail is the target version, as in 0048, so that the problem is "the cluster is mixed after an upgrade to X". A restore of a cluster is
--          not refused by the state: it is the documented exit.
--   KX016  server.failover and replication.restorePreferredPrimaries are refused while a backup.restore.cluster or a backup.restore.rollback is pending or running, or a backup.restore.instance
--          is pending or running whose group is one the failover concerns (the input of the failover names its groups; none named means every group). A failover of
--          another group is never refused by an instance restore, and a failover is never refused for a backup, expire, verification or restore-point task.
--
-- Never refused by any rule: backup.archive.abandon (the emergency exit), backup.repository.probe, backup.repository.credentials, backup.catalog.rebuild.
-- The state "mixed" of an upgrade (phase 19) is read when that phase lands: its table does not exist in this tree.

CREATE FUNCTION kingres_cp.backup_task_exclusion() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    other text;
    tgt   text;
BEGIN
    IF NEW.state NOT IN ('pending', 'running', 'paused') THEN
        RETURN NEW;
    END IF;
    -- only a task that becomes active is checked: a new one, or a paused one that is resumed
    IF TG_OP = 'UPDATE' AND NOT (OLD.state = 'paused' AND NEW.state IN ('pending', 'running')) THEN
        RETURN NEW;
    END IF;
    IF NEW.kind IN ('backup.enable', 'backup.disable', 'backup.run', 'backup.restorepoint', 'backup.expire', 'backup.verify', 'backup.restore.table', 'backup.restore.database') THEN
        PERFORM kingres_cp.lock_operations();
        SELECT kind INTO other FROM kingres_cp.task
            WHERE kind IN ('server.add', 'server.remove', 'server.leave', 'server.failover', 'replication.restorePreferredPrimaries', 'config.restart', 'config.apply',
                           'preload.update', 'preload.check', 'rebalance', 'bucket.split', 'schema.move', 'wal.move', 'cluster.upgrade', 'cluster.upgrade.image',
                           'backup.restore.cluster', 'backup.restore.instance', 'backup.restore.rollback')
              AND state IN ('pending', 'running', 'paused') AND id <> NEW.id LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'a task of kind % cannot start while a task of kind % is unfinished', NEW.kind, other
                USING ERRCODE = 'KX013', DETAIL = other;
        END IF;
        IF NEW.kind IN ('backup.run', 'backup.restorepoint') THEN
            SELECT target INTO tgt FROM kingres_cp.cluster_upgrade_state WHERE state = 'mixed';
            IF FOUND THEN
                RAISE EXCEPTION 'a task of kind % cannot start while the cluster is mixed after an upgrade to %', NEW.kind, tgt
                    USING ERRCODE = 'KX013', DETAIL = tgt;
            END IF;
        END IF;
    ELSIF NEW.kind IN ('backup.restore.cluster', 'backup.restore.instance', 'backup.restore.rollback', 'backup.restore.cleanup') THEN
        PERFORM kingres_cp.lock_operations();
        SELECT kind INTO other FROM kingres_cp.task
            WHERE kind IN ('server.add', 'server.remove', 'server.leave', 'server.failover', 'replication.restorePreferredPrimaries', 'config.restart', 'config.apply',
                           'preload.update', 'preload.check', 'rebalance', 'bucket.split', 'schema.move', 'wal.move',
                           'cluster.upgrade.image',
                           'backup.enable', 'backup.disable', 'backup.run', 'backup.restorepoint', 'backup.expire', 'backup.verify', 'backup.restore.table',
                           'backup.restore.database', 'backup.restore.cluster', 'backup.restore.instance', 'backup.restore.rollback', 'backup.restore.cleanup')
              AND state IN ('pending', 'running', 'paused') AND id <> NEW.id LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'a task of kind % cannot start while a task of kind % is unfinished', NEW.kind, other
                USING ERRCODE = 'KX015', DETAIL = other;
        END IF;
    ELSIF NEW.kind IN ('server.add', 'server.remove', 'server.leave', 'config.restart', 'config.apply', 'preload.update', 'preload.check', 'rebalance', 'bucket.split', 'cluster.upgrade', 'cluster.upgrade.image',
                       'schema.move', 'wal.move') THEN
        PERFORM kingres_cp.lock_operations();
        SELECT kind INTO other FROM kingres_cp.task
            WHERE ((kind IN ('backup.restore.cluster', 'backup.restore.instance', 'backup.restore.rollback') AND state IN ('pending', 'running', 'paused'))
                OR (NEW.kind = 'wal.move' AND kind IN ('backup.run', 'backup.verify', 'backup.restore.table', 'backup.restore.database') AND state IN ('pending', 'running')))
              AND id <> NEW.id LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'a task of kind % cannot start while a task of kind % is unfinished', NEW.kind, other
                USING ERRCODE = 'KX014', DETAIL = other;
        END IF;
    ELSIF NEW.kind IN ('server.failover', 'replication.restorePreferredPrimaries') THEN
        PERFORM kingres_cp.lock_operations();
        -- an instance restore names its group in the input as groupId; a failover names the groups it concerns in groups. A missing or empty list, or a restore
        -- that names no group, is read as "every group": the refusal errs on the side of the restore.
        SELECT t.kind INTO other FROM kingres_cp.task t
            WHERE t.state IN ('pending', 'running') AND t.id <> NEW.id
              AND (t.kind IN ('backup.restore.cluster', 'backup.restore.rollback')
                OR (t.kind = 'backup.restore.instance'
                    AND (jsonb_typeof(NEW.input -> 'groups') IS DISTINCT FROM 'array'
                         OR jsonb_array_length(NEW.input -> 'groups') = 0
                         OR t.input -> 'groupId' IS NULL
                         OR (NEW.input -> 'groups') @> jsonb_build_array(t.input -> 'groupId'))))
            LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'a task of kind % cannot start while a task of kind % is running', NEW.kind, other
                USING ERRCODE = 'KX016', DETAIL = other;
        END IF;
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER backup_task_exclusion BEFORE INSERT OR UPDATE OF state ON kingres_cp.task
    FOR EACH ROW EXECUTE FUNCTION kingres_cp.backup_task_exclusion();
