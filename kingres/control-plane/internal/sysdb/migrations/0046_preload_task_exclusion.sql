-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026 RooyeKhat Media Co
-- kingres_cp 46: the tasks of the preload list and the tasks that change the servers and the configuration exclude each other; a failover never waits for a preload task
-- (contract 0.35.0, phase 15). Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.
--
-- A preload change writes a list on every server and restarts every instance in an order that depends on who is a primary and who is a standby. A failover that
-- promotes a standby meanwhile, a server that joins or leaves, and a configuration change or restart that touches the same instances would break that order, so the
-- tasks exclude each other in the database, under the same advisory lock as the other exclusions (the check of the control plane is only the first line):
--
--   preload.update and preload.check are refused (KX008) while a task of kind server.add, server.remove, server.leave, server.failover,
--   replication.restorePreferredPrimaries, config.restart or config.apply is pending, running or paused;
--   a task of kind server.add, server.remove, server.leave, config.restart or config.apply is refused (KX009) while a preload task is unfinished.
--
-- The exclusion is not symmetric on purpose: a failover (automatic or started by an operator) and the restore of the preferred primaries are never refused for a
-- preload task, paused or wedged as it may be, because they are what keeps the cluster available.  A preload task copes with it: before it restarts an instance it
-- reads the topology again, and an instance whose role changed (a promoted standby) or that left the catalog is not restarted; the task rolls back to the previous
-- list (ops.checkInstanceRole, rollbackRestart).  A preload task that is paused or running while a failover runs cannot be started again over it (KX008), and an
-- operator can cancel it.
--
-- Two preload tasks never run together either: every one of them has the subject cluster/preload, which task_one_active_per_subject allows once.

CREATE FUNCTION kingres_cp.task_exclusion_preload() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    other text;
BEGIN
    IF NEW.state NOT IN ('pending', 'running', 'paused') THEN
        RETURN NEW;
    END IF;
    -- only a task that becomes active is checked: a new one, or a paused one that is resumed
    IF TG_OP = 'UPDATE' AND NOT (OLD.state = 'paused' AND NEW.state IN ('pending', 'running')) THEN
        RETURN NEW;
    END IF;
    IF NEW.kind IN ('preload.update', 'preload.check') THEN
        PERFORM kingres_cp.lock_operations();
        SELECT kind INTO other FROM kingres_cp.task
            WHERE kind IN ('server.add', 'server.remove', 'server.leave', 'server.failover', 'replication.restorePreferredPrimaries', 'config.restart', 'config.apply')
              AND state IN ('pending', 'running', 'paused') AND id <> NEW.id LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'a task of kind % cannot start while a task of kind % is unfinished', NEW.kind, other
                USING ERRCODE = 'KX008', DETAIL = other;
        END IF;
    ELSIF NEW.kind IN ('server.add', 'server.remove', 'server.leave', 'config.restart', 'config.apply') THEN
        PERFORM kingres_cp.lock_operations();
        SELECT kind INTO other FROM kingres_cp.task
            WHERE kind IN ('preload.update', 'preload.check')
              AND state IN ('pending', 'running', 'paused') AND id <> NEW.id LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'a task of kind % cannot start while a task of kind % is unfinished', NEW.kind, other
                USING ERRCODE = 'KX009', DETAIL = other;
        END IF;
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER task_exclusion_preload BEFORE INSERT OR UPDATE OF state ON kingres_cp.task
    FOR EACH ROW EXECUTE FUNCTION kingres_cp.task_exclusion_preload();
