-- SPDX-License-Identifier: AGPL-3.0-only
-- Portions Copyright (c) 2026, RooyeKhat Media Co
--
-- kingres_shard--0.13--0.14.sql
--   Upgrade of the kingres_shard extension from version 0.13 to 0.14: the cleanup of a bucket move waits for the prepared transactions of the switch again.
--   Two functions only.  The result is identical to installing kingres_shard--0.14.sql (the "upgrade" regression test compares the two).  kingres_shard--0.14.sql is the 0.13
--   install script with this script appended; regenerate it with mk-install-script.sh when this file changes.

\echo Use "ALTER EXTENSION kingres_shard UPDATE TO '0.14'" to load this file. \quit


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

-- internal_check_node_versions(): asks for 0.14.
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
        IF v IS DISTINCT FROM '0.14' THEN
            RAISE EXCEPTION 'node % (%:%) has kingres_shard %, a bucket move needs 0.14 on every node',
                n.node_id, n.host, n.port, COALESCE(NULLIF(v, ''), '(not installed)')
                USING ERRCODE = 'object_not_in_prerequisite_state',
                      HINT = 'Run ALTER EXTENSION kingres_shard UPDATE on that node, after the new library is loaded there.';
        END IF;
    END LOOP;
END;
$$;


-- internal_continue_cleaning(): waits for the prepared transactions of the switch under the names that 0.5 and later give them (the 0.4 form only, before).
CREATE OR REPLACE FUNCTION kingres.internal_continue_cleaning(p_move bigint, p_owner bool, p_force bool)
    RETURNS text
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    m       kingres.bucket_move%ROWTYPE;
    v_src   pg_catalog.int4;
    v_tgt   pg_catalog.int4;
    v_sql   pg_catalog.text;
    v_blk   pg_catalog.text;
    v_grp   pg_catalog.text;
BEGIN
    PERFORM kingres.internal_require_superuser();
    PERFORM kingres.internal_require_map_group();
    IF NOT p_owner AND kingres.internal_move_alive(p_move) THEN
        RETURN 'skipped';
    END IF;
    SELECT * INTO m FROM kingres.bucket_move b WHERE b.move_id OPERATOR(pg_catalog.=) p_move FOR UPDATE SKIP LOCKED;
    IF NOT FOUND THEN
        RETURN 'skipped';
    END IF;
    IF m.phase OPERATOR(pg_catalog.<>) 'cleaning' THEN
        RETURN m.phase;
    END IF;
    v_src := kingres.internal_group_node(m.source_group);
    v_tgt := kingres.internal_group_node(m.target_group);
    IF v_src IS NULL OR v_tgt IS NULL THEN
        RETURN 'waiting';
    END IF;

    IF NOT m.replication_dropped THEN
        PERFORM kingres.internal_drop_move_replication(p_move, v_src, v_tgt);
        UPDATE kingres.bucket_move b SET replication_dropped = true, updated_at = pg_catalog.clock_timestamp()
         WHERE b.move_id OPERATOR(pg_catalog.=) p_move;
    END IF;

    IF NOT p_force AND pg_catalog.clock_timestamp() OPERATOR(pg_catalog.<) m.cleanup_after THEN
        RETURN 'waiting';
    END IF;

    -- No transaction of this group may still be prepared on the source or the target:
    -- a participant of the switch that is not committed has not detached (or
    -- attached) yet, and the orphan tables do not exist before it has.  The switch
    -- runs on the primary of the map group, which names its transactions after its
    -- group: kingres_h<group>_... since 0.5 (kingres_g<group>_... in the first 0.5),
    -- and kingres_<node>_... before (0.4).  0.13 and older looked for the form of
    -- 0.4 only, so the wait never waited.
    -- internal_require_map_group() passed, so this is the map group (0) when the row of this node cannot be read.
    v_grp := COALESCE((SELECT n.group_id::pg_catalog.text FROM kingres.node n JOIN kingres.local_node l ON n.node_id OPERATOR(pg_catalog.=) l.node_id), '0');
    v_sql := pg_catalog.format('SELECT pg_catalog.count(*) FROM pg_catalog.pg_prepared_xacts WHERE gid LIKE %L OR gid LIKE %L OR gid LIKE %L',
                               'kingres\_h' OPERATOR(pg_catalog.||) v_grp OPERATOR(pg_catalog.||) '\_%',
                               'kingres\_g' OPERATOR(pg_catalog.||) v_grp OPERATOR(pg_catalog.||) '\_%',
                               'kingres\_' OPERATOR(pg_catalog.||) (SELECT l.node_id::pg_catalog.text FROM kingres.local_node l) OPERATOR(pg_catalog.||) '\_%');
    IF kingres.internal_exec_scalar(v_src, v_sql, 20000) IS DISTINCT FROM '0'
       OR kingres.internal_exec_scalar(v_tgt, v_sql, 20000) IS DISTINCT FROM '0' THEN
        RETURN 'waiting';
    END IF;

    BEGIN
        IF EXISTS (SELECT 1 FROM kingres.colocation c WHERE c.colocation_id OPERATOR(pg_catalog.=) m.colocation_id AND c.kind OPERATOR(pg_catalog.=) 'schema') THEN
            -- the old copy of a distributed schema: its tables on the source, emptied (bounded lock wait); not when that group holds the schema again
            IF NOT EXISTS (SELECT 1 FROM kingres.bucket_map bm WHERE bm.colocation_id OPERATOR(pg_catalog.=) m.colocation_id AND bm.bucket OPERATOR(pg_catalog.=) 0
                              AND bm.group_id OPERATOR(pg_catalog.=) m.source_group) THEN
                PERFORM kingres.internal_node_exec(v_src, pg_catalog.format('SELECT kingres.internal_schema_shells(%s, false)', m.colocation_id), 60000);
            END IF;
        ELSE
            PERFORM kingres.internal_node_exec(v_src, pg_catalog.format('SELECT kingres.internal_drop_orphans(%s)', p_move), 60000);
            -- the orphans that objects of their owner depend on were not dropped: say which objects
            v_blk := kingres.internal_exec_scalar(v_src, pg_catalog.format('SELECT kingres.internal_orphan_blockers(%L)', pg_catalog.format('orphan_%s_', p_move)), 20000);
        END IF;
    EXCEPTION WHEN lock_not_available OR query_canceled THEN
        UPDATE kingres.bucket_move b SET detail = CASE WHEN b.detail OPERATOR(pg_catalog.~~) 'the old copy cannot be dropped%' THEN b.detail ELSE 'waiting for readers of the old partitions to finish' END, updated_at = pg_catalog.clock_timestamp()
         WHERE b.move_id OPERATOR(pg_catalog.=) p_move;
        RETURN 'waiting';
    END;
    IF v_blk IS NOT NULL THEN
        UPDATE kingres.bucket_move b
           SET detail = pg_catalog.left('the old copy cannot be dropped, objects of its owner depend on it: ' OPERATOR(pg_catalog.||) v_blk, 1500),
               updated_at = pg_catalog.clock_timestamp()
         WHERE b.move_id OPERATOR(pg_catalog.=) p_move;
        RETURN 'blocked';
    END IF;
    PERFORM kingres.internal_fault_point('move_cleanup_after_orphans');
    UPDATE kingres.bucket_move b
       SET phase = 'done', detail = NULL, updated_at = pg_catalog.clock_timestamp(), finished_at = pg_catalog.clock_timestamp()
     WHERE b.move_id OPERATOR(pg_catalog.=) p_move;
    RETURN 'done';
END;
$$;
