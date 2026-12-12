-- SPDX-License-Identifier: AGPL-3.0-only
-- Portions Copyright (c) 2026, RooyeKhat Media Co
--
-- kingres_shard--0.12--0.13.sql
--   Upgrade of the kingres_shard extension from version 0.12 to 0.13: the move of a distributed schema keeps a guarded table (phase 25, the guard of a mirror).
--   Two functions only.  The result is identical to installing kingres_shard--0.13.sql (the "upgrade" regression test compares the two).  kingres_shard--0.13.sql is the 0.12
--   install script with this script appended; regenerate it with mk-install-script.sh when this file changes.

\echo Use "ALTER EXTENSION kingres_shard UPDATE TO '0.13'" to load this file. \quit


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

-- internal_check_node_versions(): asks for 0.13.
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
        IF v IS DISTINCT FROM '0.13' THEN
            RAISE EXCEPTION 'node % (%:%) has kingres_shard %, a bucket move needs 0.13 on every node',
                n.node_id, n.host, n.port, COALESCE(NULLIF(v, ''), '(not installed)')
                USING ERRCODE = 'object_not_in_prerequisite_state',
                      HINT = 'Run ALTER EXTENSION kingres_shard UPDATE on that node, after the new library is loaded there.';
        END IF;
    END LOOP;
END;
$$;


-- internal_create_move_subscription(): the subscription of a move applies as its owner (run_as_owner = true).  Since PostgreSQL 16 a subscription applies each change, and
-- the table synchronization copies each table, with the privileges of the OWNER OF THE TABLE; the owner of a guarded table (phase 25) has no privilege on it by design, so
-- the copy of a schema move failed with "permission denied" and the move stayed in catching_up for ever.  The owner of the subscription is the superuser that the
-- extension runs as, and the subscription is dropped when the move ends; the guard trigger (kind O) does not fire for an apply worker (session_replication_role =
-- replica), and no role but the move's own subscription gets more than it had.
CREATE OR REPLACE FUNCTION kingres.internal_create_move_subscription(p_name text, p_host text, p_port int)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
BEGIN
    PERFORM kingres.internal_require_superuser();
    IF EXISTS (SELECT 1 FROM pg_catalog.pg_subscription s WHERE s.subname OPERATOR(pg_catalog.=) p_name) THEN
        RETURN;
    END IF;
    EXECUTE pg_catalog.format('CREATE SUBSCRIPTION %I CONNECTION %L PUBLICATION %I '
                              'WITH (connect = true, create_slot = false, slot_name = %L, copy_data = true, '
                              'enabled = true, synchronous_commit = ''local'', streaming = ''off'', '
                              'binary = false, origin = ''any'', disable_on_error = false, run_as_owner = true)',
                              p_name, kingres.internal_subscription_conninfo(p_host, p_port), p_name, p_name);
END;
$$;

-- internal_schema_shells(): the TRUNCATE of the shells runs with session_replication_role = replica, so that the guard trigger of a mirrored table (kind O, phase 25)
-- does not refuse the extension's own emptying of the old copy of a moved schema.  Only this function, run by a superuser inside the move, does it; the setting lasts to
-- the end of the transaction of the call.
CREATE OR REPLACE FUNCTION kingres.internal_schema_shells(p_colocation int, p_empty bool)
    RETURNS text
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    r      pg_catalog.record;
    v_has  pg_catalog.bool;
    v_rels pg_catalog.text;
BEGIN
    PERFORM kingres.internal_require_superuser();
    PERFORM pg_catalog.set_config('kingres_shard.enable_routing', 'off', true);
    IF p_empty THEN
        FOR r IN SELECT pg_catalog.format('%I.%I', t.schema_name, t.table_name) AS q FROM kingres.internal_schema_move_tables(p_colocation) t ORDER BY t.ord LOOP
            EXECUTE pg_catalog.format('SELECT EXISTS (SELECT 1 FROM %s)', r.q) INTO v_has;
            IF v_has THEN
                RETURN r.q;
            END IF;
        END LOOP;
        RETURN NULL;
    END IF;
    PERFORM pg_catalog.set_config('lock_timeout', '5s', true);
    PERFORM pg_catalog.set_config('session_replication_role', 'replica', true);
    SELECT pg_catalog.string_agg(pg_catalog.format('%I.%I', t.schema_name, t.table_name), ', ' ORDER BY t.ord) INTO v_rels
      FROM kingres.internal_schema_move_tables(p_colocation) t;
    IF v_rels IS NOT NULL THEN
        EXECUTE 'TRUNCATE ' OPERATOR(pg_catalog.||) v_rels;
    END IF;
    RETURN v_rels;
END;
$$;
