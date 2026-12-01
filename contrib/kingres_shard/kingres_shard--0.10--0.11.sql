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
