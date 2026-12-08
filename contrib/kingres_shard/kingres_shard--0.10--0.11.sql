-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
--
-- kingres_shard--0.10--0.11.sql
--   Upgrade of the kingres_shard extension from version 0.10 to 0.11: the lock of a table on every node
--   (phase 23, design/clone-snapshot-phase23.md section 15.3, decision C-n).  kingres.lock_table_everywhere()
--   takes ACCESS EXCLUSIVE on a distributed or reference table on every node in the caller's transaction; the
--   going back of a table is a reload under that lock.  The result is identical to installing
--   kingres_shard--0.11.sql (the "upgrade" regression test compares the two).  kingres_shard--0.11.sql is the
--   0.10 install script with this script appended; regenerate it with mk-install-script.sh when this file changes.

\echo Use "ALTER EXTENSION kingres_shard UPDATE TO '0.11'" to load this file. \quit

-- The schema of the extension must not be one that a role that is not a superuser holds or can create objects in: that role would own what the service role, a
-- superuser, reads and runs.  The check is the same in every script of the extension, the install scripts of the older versions and the upgrade scripts too (a
-- schema that was made, or given away, after the install is met by ALTER EXTENSION ... UPDATE).  A schema that does not exist yet is made by the script.
DO $kgchk$
DECLARE
    v_schema pg_catalog.text := 'kingres';
    v_owner  pg_catalog.name;
BEGIN
    SELECT r.rolname INTO v_owner
      FROM pg_catalog.pg_namespace n JOIN pg_catalog.pg_roles r ON r.oid OPERATOR(pg_catalog.=) n.nspowner
     WHERE n.nspname OPERATOR(pg_catalog.=) v_schema AND NOT r.rolsuper;
    IF v_owner IS NOT NULL THEN
        RAISE EXCEPTION 'the schema % already exists and is owned by %, which is not a superuser', v_schema, v_owner
            USING ERRCODE = 'insufficient_privilege',
                  HINT = 'Drop the schema, or make a superuser its owner, before CREATE EXTENSION or ALTER EXTENSION ... UPDATE.';
    END IF;
    IF EXISTS (SELECT 1
                 FROM pg_catalog.pg_namespace n,
                      LATERAL pg_catalog.aclexplode(COALESCE(n.nspacl, pg_catalog.acldefault('n', n.nspowner))) a
                WHERE n.nspname OPERATOR(pg_catalog.=) v_schema
                  AND a.privilege_type OPERATOR(pg_catalog.=) 'CREATE'
                  AND (a.grantee OPERATOR(pg_catalog.=) 0
                       OR NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles g WHERE g.oid OPERATOR(pg_catalog.=) a.grantee AND g.rolsuper))) THEN
        RAISE EXCEPTION 'the schema % grants CREATE to a role that is not a superuser (or to PUBLIC)', v_schema
            USING ERRCODE = 'insufficient_privilege',
                  HINT = 'Revoke CREATE on the schema before CREATE EXTENSION or ALTER EXTENSION ... UPDATE.';
    END IF;
END
$kgchk$;

-- ---------------------------------------------------------------------------
-- The version handshake
-- ---------------------------------------------------------------------------

-- internal_check_node_versions(): asks for 0.11.
CREATE OR REPLACE FUNCTION kingres.internal_check_node_versions()
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    n pg_catalog.record;
    v pg_catalog.text;
BEGIN
    PERFORM kingres.internal_require_superuser();
    FOR n IN SELECT nd.node_id, nd.host, nd.port FROM kingres.node nd
              WHERE nd.is_active AND nd.role OPERATOR(pg_catalog.=) 'primary' ORDER BY nd.node_id
    LOOP
        BEGIN
            v := kingres.internal_exec_scalar(n.node_id,
                'SELECT COALESCE((SELECT e.extversion FROM pg_catalog.pg_extension e WHERE e.extname OPERATOR(pg_catalog.=) ''kingres_shard''), '''')', 20000);
        EXCEPTION WHEN OTHERS THEN
            -- The node may be reachable and refuse the claim of the session of this node (it runs
            -- another version of the library): ask for the version without a claim, so that the
            -- error names both versions (review finding S6-06).
            v := kingres.internal_remote_extension_version(n.host, n.port);
            IF v IS NULL THEN
                RAISE EXCEPTION 'node % (%:%) cannot be asked for its kingres_shard version: %', n.node_id, n.host, n.port, SQLERRM
                    USING ERRCODE = 'object_not_in_prerequisite_state';
            END IF;
        END;
        IF v IS DISTINCT FROM '0.11' THEN
            RAISE EXCEPTION 'node % (%:%) has kingres_shard %, a bucket move needs 0.11 on every node',
                n.node_id, n.host, n.port, COALESCE(NULLIF(v, ''), '(not installed)')
                USING ERRCODE = 'object_not_in_prerequisite_state',
                      HINT = 'Run ALTER EXTENSION kingres_shard UPDATE on that node, after the new library is loaded there.';
        END IF;
    END LOOP;
END;
$$;


-- ---------------------------------------------------------------------------
-- The lock of a table on every node (phase 23)
-- ---------------------------------------------------------------------------

-- One try, without waiting, to lock a table and its partitions on this node in ACCESS EXCLUSIVE mode.  It runs as the caller (SECURITY INVOKER), so it
-- needs the privilege of LOCK TABLE (UPDATE, DELETE or TRUNCATE) and gives nothing that LOCK TABLE ... NOWAIT does not.  The lock is taken in a
-- subtransaction, so a refusal leaves nothing taken and the transaction usable.  NULL: locked.  Otherwise: the sessions that hold the table or one
-- of its partitions on this node, as 'pid 123, pid 456' (empty when they are gone already).
CREATE FUNCTION kingres.internal_try_lock_table(p_relation pg_catalog.regclass)
    RETURNS pg_catalog.text
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
BEGIN
    BEGIN
        EXECUTE pg_catalog.format('LOCK TABLE %s IN ACCESS EXCLUSIVE MODE NOWAIT', p_relation::pg_catalog.text);
        RETURN NULL;
    EXCEPTION WHEN lock_not_available THEN
        RETURN COALESCE((SELECT pg_catalog.string_agg(DISTINCT 'pid ' OPERATOR(pg_catalog.||) l.pid::pg_catalog.text, ', ')
                           FROM pg_catalog.pg_locks l
                          WHERE l.locktype OPERATOR(pg_catalog.=) 'relation'
                            AND l.granted
                            AND l.pid OPERATOR(pg_catalog.<>) pg_catalog.pg_backend_pid()
                            AND l.database OPERATOR(pg_catalog.=) (SELECT d.oid FROM pg_catalog.pg_database d WHERE d.datname OPERATOR(pg_catalog.=) pg_catalog.current_database())
                            AND l.relation OPERATOR(pg_catalog.=) ANY (SELECT t.relid FROM pg_catalog.pg_partition_tree(p_relation) t)), '');
    END;
END;
$$;
-- Callable by every role (it locks only what the caller may lock); the pair makes the privileges of the function the same whether the extension is installed or updated.
REVOKE ALL ON FUNCTION kingres.internal_try_lock_table(pg_catalog.regclass) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION kingres.internal_try_lock_table(pg_catalog.regclass) TO PUBLIC;

-- kingres.lock_table_everywhere(relation, wait_ms): ACCESS EXCLUSIVE on the table here and on every other node (a table and its partitions, or the copy of a
-- reference table), in the caller's transaction and held to its end.  This node first, then the others in node id order; each node is tried without queueing
-- for at most wait_ms (default 200), and a node that stays busy ends the call with lock_not_available ("lock_busy", naming the node and the holders) and
-- releases what was taken.  Refused outside a transaction block and on a standby.  A table that is neither distributed nor a reference table is locked on
-- this node only.  See table_lock.c.
CREATE FUNCTION kingres.lock_table_everywhere(relation pg_catalog.regclass, wait_ms pg_catalog.int4 DEFAULT 200)
    RETURNS void
    AS 'MODULE_PATHNAME', 'kingres_lock_table_everywhere'
    LANGUAGE C
    SET search_path = pg_catalog, kingres, pg_temp;

REVOKE ALL ON FUNCTION kingres.lock_table_everywhere(pg_catalog.regclass, pg_catalog.int4) FROM PUBLIC;


-- ---------------------------------------------------------------------------
-- The cut of a snapshot of a distributed table (phase 23, design 14.3)
-- ---------------------------------------------------------------------------

-- Held sessions (src/bucket_move.c): a session to a node that stays open, with its transaction, until it is closed or the transaction of the
-- caller ends.  The cut needs a REPEATABLE READ transaction on every node whose snapshot is taken while the barrier is up and that is used for
-- the copy after the barrier is lowered; a control session of internal_node_exec cannot do that (it is replaced when it is left in a transaction).
CREATE FUNCTION kingres.internal_session_open(p_node pg_catalog.int4)
    RETURNS pg_catalog.int4
    AS 'MODULE_PATHNAME', 'kingres_internal_session_open'
    LANGUAGE C STRICT
    SET search_path = pg_catalog, kingres, pg_temp;

CREATE FUNCTION kingres.internal_session_exec(p_handle pg_catalog.int4, p_sql pg_catalog.text, p_timeout_ms pg_catalog.int4 DEFAULT NULL)
    RETURNS pg_catalog.jsonb
    AS 'MODULE_PATHNAME', 'kingres_internal_session_exec'
    LANGUAGE C
    SET search_path = pg_catalog, kingres, pg_temp;

CREATE FUNCTION kingres.internal_session_close(p_handle pg_catalog.int4)
    RETURNS void
    AS 'MODULE_PATHNAME', 'kingres_internal_session_close'
    LANGUAGE C STRICT
    SET search_path = pg_catalog, kingres, pg_temp;

CREATE FUNCTION kingres.internal_session_close_all()
    RETURNS void
    AS 'MODULE_PATHNAME', 'kingres_internal_session_close_all'
    LANGUAGE C
    SET search_path = pg_catalog, kingres, pg_temp;

REVOKE ALL ON FUNCTION kingres.internal_session_open(pg_catalog.int4) FROM PUBLIC;
REVOKE ALL ON FUNCTION kingres.internal_session_exec(pg_catalog.int4, pg_catalog.text, pg_catalog.int4) FROM PUBLIC;
REVOKE ALL ON FUNCTION kingres.internal_session_close(pg_catalog.int4) FROM PUBLIC;
REVOKE ALL ON FUNCTION kingres.internal_session_close_all() FROM PUBLIC;

-- kingres.copy_table_cut(source, target, attempts): copy the rows of a hash-distributed table into an EMPTY table of the same colocation group (the
-- snapshot table), each node copying its own buckets, from a state of the source that no distributed transaction is half in.  The sequence is the one of
-- create_restore_point(): (1) the barrier is raised on every primary (a transaction about to prepare waits) and the call waits until none is in flight;
-- (2) inside the barrier every node is asked for the prepared transactions of the database: one that is still prepared (a second phase that failed or was
-- left to recovery) is "over for the barrier" and could be committed on one node and not on another, so any row ends the attempt; (3) on every node a
-- REPEATABLE READ transaction is begun in a held session and takes its snapshot; (4) every barrier is lowered and its generation checked (a barrier that
-- another caller replaced or that expired invalidates the cut); (5) each node copies its own rows with kingres_shard.enable_routing = off, in the same
-- transaction, compares the number of rows it copied with the number it reads, and commits.  An attempt that ends in step 2 or 4 is dropped and repeated, at most
-- p_attempts times (default 3), after kingres.recover_prepared_transactions() when it ended in step 2; then the error is in_doubt_transactions or
-- barrier_contended.  Superuser only.  The rows of the source are not changed and the writers of the source do not wait for the copy, only for the
-- milliseconds of the barrier.  The commits of the nodes are not one atomic act: when one node fails after another has committed, the caller drops the target.
CREATE FUNCTION kingres.copy_table_cut(p_source pg_catalog.regclass, p_target pg_catalog.regclass, p_attempts pg_catalog.int4 DEFAULT 3)
    RETURNS TABLE (node_id pg_catalog.int4, group_id pg_catalog.int4, rows_copied pg_catalog.int8)
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
#variable_conflict use_column
DECLARE
    v_src_col  pg_catalog.int4;
    v_tgt_col  pg_catalog.int4;
    v_src      pg_catalog.text;
    v_tgt      pg_catalog.text;
    v_db       pg_catalog.text := pg_catalog.current_database();
    v_nodes    pg_catalog.int4[];
    v_groups   pg_catalog.int4[];
    v_gens     pg_catalog.int8[];
    v_handles  pg_catalog.int4[];
    v_counts   pg_catalog.int8[];
    v_wait     pg_catalog.int4;
    v_ttl      pg_catalog.int4;
    v_deadline pg_catalog.timestamptz;
    v_busy     pg_catalog.bool;
    v_st       pg_catalog.jsonb;
    v_reason   pg_catalog.text;
    v_last     pg_catalog.text;
    v_lost     pg_catalog.int4[];
    v_n        pg_catalog.int8;
    v_s        pg_catalog.int8;
    v_attempt  pg_catalog.int4;
    i          pg_catalog.int4;
BEGIN
    PERFORM kingres.internal_require_superuser();
    IF p_source IS NULL OR p_target IS NULL OR p_attempts IS NULL OR p_attempts < 1 OR p_attempts > 10 THEN
        RAISE EXCEPTION 'copy_table_cut needs a source, a target and a number of attempts from 1 to 10'
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    SELECT dt.colocation_id INTO v_src_col FROM kingres.dist_table dt WHERE dt.relid OPERATOR(pg_catalog.=) p_source AND dt.method OPERATOR(pg_catalog.=) 'hash';
    SELECT dt.colocation_id INTO v_tgt_col FROM kingres.dist_table dt WHERE dt.relid OPERATOR(pg_catalog.=) p_target AND dt.method OPERATOR(pg_catalog.=) 'hash';
    IF v_src_col IS NULL OR v_tgt_col IS NULL OR v_src_col IS DISTINCT FROM v_tgt_col OR p_source OPERATOR(pg_catalog.=) p_target THEN
        RAISE EXCEPTION 'the source and the target must be two hash-distributed tables of the same colocation group'
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    SELECT pg_catalog.format('%I.%I', n.nspname, c.relname) INTO v_src FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) c.relnamespace WHERE c.oid OPERATOR(pg_catalog.=) p_source;
    SELECT pg_catalog.format('%I.%I', n.nspname, c.relname) INTO v_tgt FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) c.relnamespace WHERE c.oid OPERATOR(pg_catalog.=) p_target;
    v_wait := (SELECT s.setting::pg_catalog.int4 FROM pg_catalog.pg_settings s WHERE s.name OPERATOR(pg_catalog.=) 'kingres_shard.node_timeout');
    v_ttl := (v_wait * 2 + 10) * 1000;

    FOR v_attempt IN 1 .. p_attempts LOOP
        v_gens := '{}'::pg_catalog.int8[];
        v_handles := '{}'::pg_catalog.int4[];
        v_lost := '{}'::pg_catalog.int4[];
        v_reason := NULL;
        -- The nodes are read again at every attempt: a primary promoted in between is another node.
        SELECT pg_catalog.array_agg(nd.node_id ORDER BY nd.node_id), pg_catalog.array_agg(nd.group_id ORDER BY nd.node_id)
          INTO v_nodes, v_groups
          FROM kingres.node nd WHERE nd.is_active AND nd.role OPERATOR(pg_catalog.=) 'primary';
        BEGIN
            FOR i IN 1 .. pg_catalog.array_length(v_nodes, 1) LOOP
                v_st := kingres.internal_exec_scalar(v_nodes[i],
                    pg_catalog.format('SELECT kingres.internal_restore_barrier(''on'', %s)::pg_catalog.text', v_ttl),
                    v_wait * 1000)::pg_catalog.jsonb;
                v_gens := pg_catalog.array_append(v_gens, (v_st ->> 'generation')::pg_catalog.int8);
                PERFORM kingres.internal_note_barrier(v_nodes[i], (v_st ->> 'generation')::pg_catalog.int8);
            END LOOP;
            PERFORM kingres.internal_fault_point('cut_barrier_up');

            v_deadline := pg_catalog.clock_timestamp() + pg_catalog.make_interval(secs => v_wait);
            LOOP
                v_busy := false;
                FOR i IN 1 .. pg_catalog.array_length(v_nodes, 1) LOOP
                    v_st := kingres.internal_exec_scalar(v_nodes[i],
                        'SELECT kingres.internal_restore_barrier(''state'')::pg_catalog.text', v_wait * 1000)::pg_catalog.jsonb;
                    IF (v_st ->> 'inflight')::pg_catalog.int4 > 0 THEN
                        v_busy := true;
                    END IF;
                END LOOP;
                EXIT WHEN NOT v_busy;
                IF pg_catalog.clock_timestamp() > v_deadline THEN
                    RAISE EXCEPTION 'in_doubt_transactions: distributed transactions did not finish their second phase within % seconds', v_wait
                        USING ERRCODE = 'lock_not_available',
                              HINT = 'Resolve the stuck transactions (kingres.recover_prepared_transactions()) and try again.';
                END IF;
                PERFORM pg_catalog.pg_sleep(0.02);
            END LOOP;

            -- Inside the barrier, before any snapshot: a prepared transaction of the database that is left is half in.
            FOR i IN 1 .. pg_catalog.array_length(v_nodes, 1) LOOP
                v_n := kingres.internal_exec_scalar(v_nodes[i],
                    pg_catalog.format('SELECT pg_catalog.count(*)::pg_catalog.text FROM pg_catalog.pg_prepared_xacts WHERE database OPERATOR(pg_catalog.=) %L', v_db),
                    v_wait * 1000)::pg_catalog.int8;
                IF v_n > 0 THEN
                    v_reason := 'in_doubt';
                    v_last := pg_catalog.format('node %s holds %s prepared transaction(s) of the database', v_nodes[i], v_n);
                END IF;
            END LOOP;

            IF v_reason IS NULL THEN
                FOR i IN 1 .. pg_catalog.array_length(v_nodes, 1) LOOP
                    v_handles := pg_catalog.array_append(v_handles, kingres.internal_session_open(v_nodes[i]));
                    PERFORM kingres.internal_session_exec(v_handles[i], 'BEGIN ISOLATION LEVEL REPEATABLE READ', v_wait * 1000);
                    PERFORM kingres.internal_session_exec(v_handles[i], 'SELECT pg_catalog.pg_current_snapshot()::pg_catalog.text', v_wait * 1000);
                END LOOP;
            END IF;
            PERFORM kingres.internal_fault_point('cut_snapshots_taken');

            -- Lower every barrier and check that it was up the whole time on every node.
            FOR i IN 1 .. pg_catalog.array_length(v_nodes, 1) LOOP
                v_st := kingres.internal_exec_scalar(v_nodes[i],
                    pg_catalog.format('SELECT kingres.internal_restore_barrier(''off'', NULL, %s)::pg_catalog.text', v_gens[i]),
                    v_wait * 1000)::pg_catalog.jsonb;
                PERFORM kingres.internal_note_barrier(v_nodes[i], 0);
                IF NOT (v_st ->> 'held')::pg_catalog.bool THEN
                    v_lost := pg_catalog.array_append(v_lost, v_nodes[i]);
                END IF;
            END LOOP;
            v_gens := '{}'::pg_catalog.int8[];
            IF v_reason IS NULL AND pg_catalog.array_length(v_lost, 1) > 0 THEN
                v_reason := 'contended';
                v_last := pg_catalog.format('the barrier of node(s) %s did not stay up (another caller raised it, or it expired)', v_lost);
            END IF;
        EXCEPTION WHEN OTHERS THEN
            FOR i IN 1 .. COALESCE(pg_catalog.array_length(v_gens, 1), 0) LOOP
                BEGIN
                    PERFORM kingres.internal_exec_scalar(v_nodes[i],
                        pg_catalog.format('SELECT kingres.internal_restore_barrier(''off'', NULL, %s)::pg_catalog.text', v_gens[i]), 5000);
                    PERFORM kingres.internal_note_barrier(v_nodes[i], 0);
                EXCEPTION WHEN OTHERS THEN
                    NULL;
                END;
            END LOOP;
            PERFORM kingres.internal_session_close_all();
            RAISE;
        END;

        IF v_reason IS NOT NULL THEN
            -- This cut is dropped: its transactions are rolled back, and a deferred second phase is finished before the next attempt.
            PERFORM kingres.internal_session_close_all();
            IF v_reason OPERATOR(pg_catalog.=) 'in_doubt' THEN
                BEGIN
                    PERFORM kingres.recover_prepared_transactions();
                EXCEPTION WHEN OTHERS THEN
                    NULL;
                END;
            END IF;
            PERFORM pg_catalog.pg_sleep(0.1);
            CONTINUE;
        END IF;

        -- The copy, in the transactions that took the snapshots.
        v_counts := '{}'::pg_catalog.int8[];
        BEGIN
            FOR i IN 1 .. pg_catalog.array_length(v_nodes, 1) LOOP
                PERFORM kingres.internal_session_exec(v_handles[i], 'SET LOCAL kingres_shard.enable_routing = off', v_wait * 1000);
                IF (kingres.internal_session_exec(v_handles[i], pg_catalog.format('SELECT EXISTS (SELECT 1 FROM %s)::pg_catalog.text', v_tgt), NULL) -> 0 ->> 0)::pg_catalog.bool THEN
                    RAISE EXCEPTION 'the target % is not empty on node %', v_tgt, v_nodes[i]
                        USING ERRCODE = 'object_not_in_prerequisite_state';
                END IF;
                v_n := (kingres.internal_session_exec(v_handles[i],
                    pg_catalog.format('WITH i AS (INSERT INTO %s SELECT * FROM %s RETURNING 1) SELECT pg_catalog.count(*)::pg_catalog.text FROM i', v_tgt, v_src),
                    NULL) -> 0 ->> 0)::pg_catalog.int8;
                v_s := (kingres.internal_session_exec(v_handles[i], pg_catalog.format('SELECT pg_catalog.count(*)::pg_catalog.text FROM %s', v_src), NULL) -> 0 ->> 0)::pg_catalog.int8;
                IF v_n IS DISTINCT FROM v_s THEN
                    RAISE EXCEPTION 'node % copied % rows and reads % in the same transaction', v_nodes[i], v_n, v_s
                        USING ERRCODE = 'data_exception';
                END IF;
                v_counts := pg_catalog.array_append(v_counts, v_n);
            END LOOP;
            FOR i IN 1 .. pg_catalog.array_length(v_nodes, 1) LOOP
                PERFORM kingres.internal_session_exec(v_handles[i], 'COMMIT', v_wait * 1000);
            END LOOP;
        EXCEPTION WHEN OTHERS THEN
            PERFORM kingres.internal_session_close_all();
            RAISE;
        END;
        PERFORM kingres.internal_session_close_all();

        FOR i IN 1 .. pg_catalog.array_length(v_nodes, 1) LOOP
            node_id := v_nodes[i];
            group_id := v_groups[i];
            rows_copied := v_counts[i];
            RETURN NEXT;
        END LOOP;
        RETURN;
    END LOOP;

    IF v_reason OPERATOR(pg_catalog.=) 'in_doubt' THEN
        RAISE EXCEPTION 'in_doubt_transactions: %', v_last
            USING ERRCODE = 'object_not_in_prerequisite_state',
                  HINT = 'Resolve the stuck transactions (kingres.recover_prepared_transactions()) and take the snapshot again.';
    END IF;
    RAISE EXCEPTION 'barrier_contended: %', v_last
        USING ERRCODE = 'lock_not_available',
              HINT = 'Another caller of the commit barrier (a restore point, a backup point or another cut) was running; take the snapshot again.';
END;
$$;

REVOKE ALL ON FUNCTION kingres.copy_table_cut(pg_catalog.regclass, pg_catalog.regclass, pg_catalog.int4) FROM PUBLIC;

-- kingres.node_extension_versions(): the version of kingres_shard on every active primary, asked from the node that runs this function, so that a caller that has a
-- session on one node only (the control plane) can say which group must be updated before a call that reaches every node (the cut, the lock on every node).
-- version is '' when the extension is not installed there and NULL when the node cannot be asked.
CREATE FUNCTION kingres.node_extension_versions()
    RETURNS TABLE (node_id pg_catalog.int4, group_id pg_catalog.int4, version pg_catalog.text)
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
#variable_conflict use_column
DECLARE
    n pg_catalog.record;
BEGIN
    PERFORM kingres.internal_require_superuser();
    FOR n IN SELECT nd.node_id, nd.group_id, nd.host, nd.port FROM kingres.node nd
              WHERE nd.is_active AND nd.role OPERATOR(pg_catalog.=) 'primary' ORDER BY nd.node_id
    LOOP
        node_id := n.node_id;
        group_id := n.group_id;
        BEGIN
            version := kingres.internal_exec_scalar(n.node_id,
                'SELECT COALESCE((SELECT e.extversion FROM pg_catalog.pg_extension e WHERE e.extname OPERATOR(pg_catalog.=) ''kingres_shard''), '''')', 20000);
        EXCEPTION WHEN OTHERS THEN
            BEGIN
                version := kingres.internal_remote_extension_version(n.host, n.port);
            EXCEPTION WHEN OTHERS THEN
                version := NULL;
            END;
        END;
        RETURN NEXT;
    END LOOP;
END;
$$;

REVOKE ALL ON FUNCTION kingres.node_extension_versions() FROM PUBLIC;
