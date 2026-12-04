-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- kingres_cp 0049: warm tables, what the keeper last saw, the runs of the warm-up, the exclusion rules of the WAL move,
-- the memory apply and the install of the warm-up extensions (phase 20; ADR 0048; contract 0.41.0).
-- Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.

-- One row per warm table. The policy names the table by database, schema and name (what an administrator sees and what is resolved on every
-- instance at every pass) and remembers WHICH table that name meant when it was bound (bound_*), so that another table that later takes the name
-- is not adopted silently: see "How a policy recognises its table".
CREATE TABLE kingres_cp.warm_policy (
    id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    database_name    text    NOT NULL,
    schema_name      text    NOT NULL,
    table_name       text    NOT NULL,
    -- options (task 15)
    enabled          boolean NOT NULL DEFAULT true,          -- false: kept, not warmed (a pause of one table)
    warm_indexes     boolean NOT NULL DEFAULT true,
    warm_toast       boolean NOT NULL DEFAULT false,
    newest_partitions integer CHECK (newest_partitions IS NULL OR newest_partitions BETWEEN 1 AND 100000),
    priority         integer NOT NULL DEFAULT 100 CHECK (priority BETWEEN 1 AND 1000),   -- a higher number is warmed first
    target_percent   integer NOT NULL DEFAULT 95  CHECK (target_percent BETWEEN 50 AND 100),
    warm_standbys    boolean,                                -- null: follow the cluster setting keeper.warmStandbys
    -- the identity of the table the policy was made for
    bound_database_oid oid   NOT NULL,                       -- pg_database.oid on the map group primary
    bound_table_oid    oid   NOT NULL,                       -- pg_class.oid of the root on the map group primary
    bound_relkind      "char" NOT NULL,                      -- 'r' or 'p'
    bound_signature    text  NOT NULL,                       -- md5 of the ordered (attname, atttypid::regtype) of the root
    bound_at         timestamptz NOT NULL DEFAULT now(),
    bound_by         text    NOT NULL,                       -- the role of the administrator, or 'system' for a re-bind after a console operation
    -- state of the binding, written by the keeper and by the operations of the console
    binding          text    NOT NULL DEFAULT 'ok' CHECK (binding IN ('ok', 'tableMissing', 'tableChanged')),
    binding_checked_at timestamptz,
    revision         bigint  NOT NULL DEFAULT 1,             -- optimistic check of a PUT
    created_at       timestamptz NOT NULL DEFAULT now(),
    created_by       text    NOT NULL,
    updated_at       timestamptz NOT NULL DEFAULT now(),
    updated_by       text    NOT NULL,
    UNIQUE (database_name, schema_name, table_name)
);

-- What the keeper last saw of one policy on one instance. One row per (policy, instance); rewritten when a pass or a reading ends (not every tick).
CREATE TABLE kingres_cp.warm_observed (
    policy_id        bigint  NOT NULL REFERENCES kingres_cp.warm_policy (id) ON DELETE CASCADE,
    server_id        text    NOT NULL,
    instance_id      integer NOT NULL,                       -- node_id of the instance
    role             text    NOT NULL CHECK (role IN ('primary', 'standby')),
    state            text    NOT NULL CHECK (state IN ('unknown', 'off', 'absent', 'warming', 'warm', 'belowTarget', 'overBudget', 'waiting', 'tableMissing', 'tableChanged', 'failed')),
    reason           text,                                   -- for waiting, failed, overBudget: a fixed key and its argument
    relations        integer NOT NULL DEFAULT 0,
    expected_bytes   bigint  NOT NULL DEFAULT 0,
    expected_exact   boolean NOT NULL DEFAULT false,         -- false: estimated from pg_class.relpages
    resident_bytes   bigint,                                 -- null until read; always read from the buffers (R5), never estimated
    observed_at      timestamptz,                            -- time of the reading of resident_bytes
    last_pass_at     timestamptz,
    last_pass_reason text,                                   -- interval, start, promotion, moveEnd, newPartition, belowTarget
    consecutive_failures integer NOT NULL DEFAULT 0,
    next_pass_not_before timestamptz,                        -- the back-off
    plan_signature   text,                                   -- md5 of the sorted OIDs of the plan, from the server: a change is a new plan
    cursor           jsonb,                                  -- {planSignature, ordinal, block} of an unfinished pass, kept on the leader's side; the list stays on the server
    PRIMARY KEY (policy_id, server_id, instance_id)
);

-- What the keeper keeps per instance (not per policy): the re-warm allowance of the hour (section 12).
CREATE TABLE kingres_cp.warm_instance (
    server_id        text    NOT NULL,
    instance_id      integer NOT NULL,
    rewarm_hour      timestamptz,                            -- the hour of the re-warm allowance
    rewarm_bytes     bigint  NOT NULL DEFAULT 0,             -- bytes re-read in that hour, over every policy of the instance
    PRIMARY KEY (server_id, instance_id)
);

-- The databases for which an administrator switched Warm-up on (M12), and what the switch installed (section 14). A policy or a run of a database
-- that has no row here, or a row with enabled false, is refused with warmup_database_off.
CREATE TABLE kingres_cp.warm_database (
    database_name    text    PRIMARY KEY,
    enabled          boolean NOT NULL DEFAULT false,
    state            text    NOT NULL CHECK (state IN ('installing', 'on', 'off', 'failed')),
    reason           text,                                   -- for failed: a fixed key and the node it names
    install_task_id  bigint,                                 -- kingres_cp.task.id of the last warmup.install
    installed        jsonb   NOT NULL DEFAULT '[]',          -- [{server, instance, database, extension, schema, version, created: bool}]: what is there and what this switch created
    changed_at       timestamptz NOT NULL DEFAULT now(),
    changed_by       text    NOT NULL
);

-- Per-server overrides (budget, read limit, memory ceiling). A row exists only for a server that has an override.
CREATE TABLE kingres_cp.warm_server_setting (
    server_id        text    PRIMARY KEY,
    budget_percent   integer CHECK (budget_percent IS NULL OR budget_percent BETWEEN 5 AND 90),
    read_limit_mb_s  integer CHECK (read_limit_mb_s IS NULL OR read_limit_mb_s BETWEEN 1 AND 1024),
    ceiling_percent  integer CHECK (ceiling_percent IS NULL OR ceiling_percent BETWEEN 10 AND 60),   -- the memory ceiling of M15 for this server
    updated_at       timestamptz NOT NULL DEFAULT now(),
    updated_by       text    NOT NULL
);

-- A run that an administrator or an operator started, and what came of it. Its task is task_id (one task per run, no child tasks). The keeper's passes
-- are not runs: they are recorded in warm_observed and by the audit event warmupKeeperPass (section 12).
CREATE TABLE kingres_cp.warm_run (
    id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    task_id          bigint,                                 -- kingres_cp.task.id of the task memory.run
    scope            jsonb   NOT NULL,                       -- {"policies":[ids]|null,"servers":[ids]|null,"tables":[{database,schema,table}]|null}
    state            text    NOT NULL CHECK (state IN ('pending', 'running', 'paused', 'succeeded', 'partial', 'failed', 'canceled')),
    paused           boolean NOT NULL DEFAULT false,         -- the manual pause (not the task state)
    paused_at        timestamptz,                            -- a pause ends the run after limits.maxPauseMinutes (section 9)
    pause_reason     text,                                   -- null, or claimedByLoop when the task paused itself after the poll loop claimed it (section 9)
    started_by       text    NOT NULL,                       -- a role
    started_at       timestamptz NOT NULL DEFAULT now(),
    finished_at      timestamptz,
    relations        bigint  NOT NULL DEFAULT 0,
    blocks_read      bigint  NOT NULL DEFAULT 0,
    seconds_reading  double precision NOT NULL DEFAULT 0,
    chunks           bigint  NOT NULL DEFAULT 0,
    chunks_locked    bigint  NOT NULL DEFAULT 0,
    chunks_timeout   bigint  NOT NULL DEFAULT 0,
    seconds_gave_way double precision NOT NULL DEFAULT 0,
    error_code       text
);
CREATE INDEX warm_run_started ON kingres_cp.warm_run (started_at DESC);

-- The part of a run on one instance (worked by the goroutine of its server inside the step "Warm" of the run's task).
CREATE TABLE kingres_cp.warm_run_item (
    run_id           bigint  NOT NULL REFERENCES kingres_cp.warm_run (id) ON DELETE CASCADE,
    server_id        text    NOT NULL,
    instance_id      integer NOT NULL,
    state            text    NOT NULL CHECK (state IN ('pending', 'running', 'succeeded', 'skipped', 'failed', 'canceled', 'interrupted')),
    relations        integer NOT NULL DEFAULT 0,
    blocks_read      bigint  NOT NULL DEFAULT 0,
    millis           bigint  NOT NULL DEFAULT 0,
    skipped_locked   integer NOT NULL DEFAULT 0,
    waiting_reason   text,                                   -- the give-way reason now, or the last one
    cursor           jsonb,                                  -- {policyId, planSignature, ordinal, block}: where a resumed run goes on (section 10)
    error_code       text,
    PRIMARY KEY (run_id, server_id, instance_id)
);

-- Per relation, for the display of a run (at most 2000 rows per run, the first ones in the order of the plan; the resume does not need them: it uses the
-- cursor of the item).
CREATE TABLE kingres_cp.warm_run_relation (
    run_id           bigint  NOT NULL,
    server_id        text    NOT NULL,
    instance_id      integer NOT NULL,
    ordinal          integer NOT NULL,
    relation         text    NOT NULL,                       -- schema.name as the instance has it, with the leaf and the bucket suffix
    kind             text    NOT NULL CHECK (kind IN ('heap', 'index', 'toast', 'columnar')),
    blocks_total     bigint  NOT NULL,
    blocks_read      bigint  NOT NULL,
    millis           bigint  NOT NULL,
    outcome          text    NOT NULL CHECK (outcome IN ('done', 'locked', 'changed', 'timeout', 'conflict', 'failed', 'gaveWay')),
    PRIMARY KEY (run_id, server_id, instance_id, ordinal),
    FOREIGN KEY (run_id, server_id, instance_id) REFERENCES kingres_cp.warm_run_item (run_id, server_id, instance_id) ON DELETE CASCADE
);

-- The exclusion rules of phase 20, in a function and a trigger of their own: task_exclusion() and task_exclusion_preload() are not replaced, so a phase that
-- merges before or after this one cannot lose a rule of the other. Only a task that becomes active is checked (a new one, or a paused one that is resumed),
-- under the same advisory lock as every other exclusion.
--
--   wal.move is subject walmove/<server>; instance tasks are subject instance/<node_id>; a server task is subject server/<server>.
--   KX004  wal.move is refused while a failover or a restore of the preferred primaries is unfinished for a group that has an instance on the server of the move
--          (as instance.stop is, migration 0016).
--   KX005  a failover or a restore of the preferred primaries is refused while a wal.move is pending or running (a PAUSED move refuses none) for a server that has
--          an instance in a group the failover touches (a restore: any move). The groups a failover touches are the ones its input names ("groups"); an input
--          that names none (or a restore) is taken as every group of its server.
--   KX012  wal.move is refused while an instance task (stop, restart, start) of an instance on the server of the move, or server.remove or server.leave of that
--          server, is pending or running, and these are refused while a wal.move of that server is pending or running (a paused move refuses none).
--   KX012  wal.move, memory.apply (stage) and warmup.install are refused while cluster.upgrade is pending, running or paused, and cluster.upgrade is refused
--          while a wal.move is pending or running.
--   KX001  a rebalance, bucket.split or schema.move is refused while a wal.move is pending or running.
--   KX002  wal.move is refused while a rebalance, bucket.split or schema.move is pending or running.
--   KX008  wal.move and memory.apply are refused while a preload task is unfinished; KX009 a preload task is refused while one of them is unfinished (as
--          config.restart and config.apply, migration 0046).
-- memory.run takes part in none of them; warmup.install only in the upgrade row. The input of memory.apply carries "mode": "stage" or "revert" (a revert is
-- never refused by an upgrade, so that a staged change can always be taken back).
CREATE FUNCTION kingres_cp.task_exclusion_warmup() RETURNS trigger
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
            WHERE kind = 'cluster.upgrade' AND state IN ('pending', 'running', 'paused') AND id <> NEW.id LIMIT 1;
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
                WHERE kind = 'cluster.upgrade' AND state IN ('pending', 'running', 'paused') AND id <> NEW.id LIMIT 1;
            IF FOUND THEN
                RAISE EXCEPTION 'a memory.apply cannot start while a cluster upgrade is unfinished'
                    USING ERRCODE = 'KX012', DETAIL = other;
            END IF;
        END IF;
    ELSIF NEW.kind = 'warmup.install' THEN
        PERFORM kingres_cp.lock_operations();
        SELECT kind INTO other FROM kingres_cp.task
            WHERE kind = 'cluster.upgrade' AND state IN ('pending', 'running', 'paused') AND id <> NEW.id LIMIT 1;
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
    ELSIF NEW.kind = 'cluster.upgrade' THEN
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

CREATE TRIGGER task_exclusion_warmup BEFORE INSERT OR UPDATE OF state ON kingres_cp.task
    FOR EACH ROW EXECUTE FUNCTION kingres_cp.task_exclusion_warmup();
