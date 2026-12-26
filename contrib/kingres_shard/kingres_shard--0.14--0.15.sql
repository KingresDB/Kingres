-- SPDX-License-Identifier: AGPL-3.0-only
-- Portions Copyright (c) 2026, RooyeKhat Media Co
--
-- kingres_shard--0.14--0.15.sql
--   Upgrade of the kingres_shard extension from version 0.14 to 0.15: the objects of the gates of kingres_shard.serializable_across_groups = enforce
--   (issue 99, ADR 0085): the role kingres_cross_group, the one-row table kingres.xg_gate that holds the epoch of the gate of the group, the view
--   kingres.xg_gate_lock that the gate lock is taken on, kingres.xg_enter(), kingres.xg_ready() and kingres.xg_status().  The result is identical to
--   installing kingres_shard--0.15.sql (the "upgrade" regression test compares the two).  kingres_shard--0.15.sql is the 0.14 install script with this
--   script appended; regenerate it with mk-install-script.sh when this file changes.

\echo Use "ALTER EXTENSION kingres_shard UPDATE TO '0.15'" to load this file. \quit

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


-- internal_check_node_versions(): asks for 0.15 (the cut-over of a bucket move takes the gates of the groups it works on in enforce mode, so every node needs them).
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
        IF v IS DISTINCT FROM '0.15' THEN
            RAISE EXCEPTION 'node % (%:%) has kingres_shard %, a bucket move needs 0.15 on every node',
                n.node_id, n.host, n.port, COALESCE(NULLIF(v, ''), '(not installed)')
                USING ERRCODE = 'object_not_in_prerequisite_state',
                      HINT = 'Run ALTER EXTENSION kingres_shard UPDATE on that node, after the new library is loaded there.';
        END IF;
    END LOOP;
END;
$$;

-- ---------------------------------------------------------------------------
-- The gate of a shard group (design/serializable-across-groups-issue99.md, section 5.1)
-- ---------------------------------------------------------------------------

-- The role that may run cross-group SERIALIZABLE transactions in enforce mode.  Roles are cluster-wide objects of a node: the operator grants it on every
-- node (the guide says how).  Made here when it does not exist yet.
DO $kgrole$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles r WHERE r.rolname OPERATOR(pg_catalog.=) 'kingres_cross_group') THEN
        CREATE ROLE kingres_cross_group NOLOGIN;
    END IF;
END
$kgrole$;

-- One row per node: the epoch of the gate of the group this node is the primary of.  Replicated to the standbys with the rest of the data, so the counter
-- and the locks of a prepared transaction survive a failover.  No grant, no index: only kingres.xg_enter() (C, under the gate lock) writes it, through a
-- sequential scan that takes no predicate lock; the heap holds one live row, and autovacuum keeps the dead versions away.
CREATE TABLE kingres.xg_gate (
    gate  pg_catalog.int4 NOT NULL,
    epoch pg_catalog.int8 NOT NULL
) WITH (autovacuum_vacuum_threshold = 10, autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_cost_delay = 0, fillfactor = 50);
INSERT INTO kingres.xg_gate (gate, epoch) VALUES (0, 0);
REVOKE ALL ON TABLE kingres.xg_gate FROM PUBLIC;
COMMENT ON TABLE kingres.xg_gate IS
    'Node-local: the epoch of the gate of this shard group (kingres_shard.serializable_across_groups = enforce); written only by kingres.xg_enter()';

-- The gate lock is taken on this view: LOCK TABLE ... IN EXCLUSIVE MODE locks the view and, through it, the table, and the view is not auto-updatable (DISTINCT),
-- so UPDATE on it is only a permission for the lock and changes nothing.  Granted to the role kingres_cross_group only.
CREATE VIEW kingres.xg_gate_lock AS SELECT DISTINCT g.gate FROM kingres.xg_gate g;
REVOKE ALL ON TABLE kingres.xg_gate_lock FROM PUBLIC;
GRANT UPDATE ON TABLE kingres.xg_gate_lock TO kingres_cross_group;

CREATE FUNCTION kingres.xg_enter()
    RETURNS pg_catalog.int8
    LANGUAGE C VOLATILE STRICT
    SET search_path = pg_catalog, pg_temp
    AS 'MODULE_PATHNAME', 'kingres_xg_enter';
REVOKE ALL ON FUNCTION kingres.xg_enter() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION kingres.xg_enter() TO kingres_cross_group;
COMMENT ON FUNCTION kingres.xg_enter() IS
    'Counts a cross-group transaction in the epoch of the gate; fails with 40001 when another gate holder committed here after the snapshot of this transaction; needs the gate lock';

-- Do the gate objects exist on this node (the apply path asks every server before it accepts the value enforce)?
CREATE FUNCTION kingres.xg_ready()
    RETURNS pg_catalog.bool
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, pg_temp
    AS $$
    SELECT pg_catalog.to_regclass('kingres.xg_gate') IS NOT NULL
       AND pg_catalog.to_regclass('kingres.xg_gate_lock') IS NOT NULL
       AND pg_catalog.to_regprocedure('kingres.xg_enter()') IS NOT NULL
       AND EXISTS (SELECT 1 FROM pg_catalog.pg_roles r WHERE r.rolname OPERATOR(pg_catalog.=) 'kingres_cross_group')
$$;
GRANT EXECUTE ON FUNCTION kingres.xg_ready() TO PUBLIC;

-- The counters of the gates of this node, in shared memory (C).
CREATE FUNCTION kingres.internal_xg_epoch()
    RETURNS pg_catalog.int8
    LANGUAGE C VOLATILE STRICT
    SET search_path = pg_catalog, pg_temp
    AS 'MODULE_PATHNAME', 'kingres_xg_epoch';
REVOKE ALL ON FUNCTION kingres.internal_xg_epoch() FROM PUBLIC;

CREATE FUNCTION kingres.internal_xg_counters(
    OUT gates_taken pg_catalog.int8,
    OUT late_gates pg_catalog.int8,
    OUT check_failures pg_catalog.int8,
    OUT busy_failures pg_catalog.int8,
    OUT timeouts pg_catalog.int8,
    OUT doomed pg_catalog.int8,
    OUT refusals pg_catalog.int8,
    OUT ungated_begins pg_catalog.int8,
    OUT longest_wait_ms pg_catalog.int8)
    RETURNS pg_catalog.record
    LANGUAGE C VOLATILE STRICT
    SET search_path = pg_catalog, pg_temp
    AS 'MODULE_PATHNAME', 'kingres_xg_counters';
REVOKE ALL ON FUNCTION kingres.internal_xg_counters() FROM PUBLIC;

-- The state of the gate of this node: the epoch, who holds the gate and for how long, who waits, the prepared transactions that hold it (in doubt until
-- recovery decides them), and the counters.  For superusers and members of pg_monitor.
CREATE FUNCTION kingres.xg_status(
    OUT node_id pg_catalog.int4,
    OUT group_id pg_catalog.int4,
    OUT mode pg_catalog.text,
    OUT epoch pg_catalog.int8,
    OUT holder_pid pg_catalog.int4,
    OUT holder_age pg_catalog.interval,
    OUT waiters pg_catalog.int4,
    OUT in_doubt pg_catalog.text,
    OUT gates_taken pg_catalog.int8,
    OUT late_gates pg_catalog.int8,
    OUT check_failures pg_catalog.int8,
    OUT busy_failures pg_catalog.int8,
    OUT timeouts pg_catalog.int8,
    OUT doomed pg_catalog.int8,
    OUT refusals pg_catalog.int8,
    OUT ungated_begins pg_catalog.int8,
    OUT longest_wait_ms pg_catalog.int8)
    RETURNS pg_catalog.record
    LANGUAGE plpgsql VOLATILE SECURITY DEFINER
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
#variable_conflict use_column
DECLARE
    v_rel pg_catalog.oid := pg_catalog.to_regclass('kingres.xg_gate')::pg_catalog.oid;
BEGIN
    SELECT l.node_id INTO node_id FROM kingres.local_node l;
    SELECT n.group_id INTO group_id FROM kingres.node n JOIN kingres.local_node l ON n.node_id OPERATOR(pg_catalog.=) l.node_id;
    mode := pg_catalog.current_setting('kingres_shard.serializable_across_groups');
    epoch := kingres.internal_xg_epoch();
    SELECT l.pid, pg_catalog.clock_timestamp() OPERATOR(pg_catalog.-) a.xact_start INTO holder_pid, holder_age
      FROM pg_catalog.pg_locks l LEFT JOIN pg_catalog.pg_stat_activity a ON a.pid OPERATOR(pg_catalog.=) l.pid
     WHERE l.locktype OPERATOR(pg_catalog.=) 'relation' AND l.relation OPERATOR(pg_catalog.=) v_rel AND l.mode OPERATOR(pg_catalog.=) 'ExclusiveLock'
       AND l.granted AND l.pid IS NOT NULL
     LIMIT 1;
    SELECT pg_catalog.count(*)::pg_catalog.int4 INTO waiters
      FROM pg_catalog.pg_locks l WHERE l.locktype OPERATOR(pg_catalog.=) 'relation' AND l.relation OPERATOR(pg_catalog.=) v_rel AND NOT l.granted;
    SELECT pg_catalog.string_agg(p.gid OPERATOR(pg_catalog.||) ' (' OPERATOR(pg_catalog.||) (pg_catalog.clock_timestamp() OPERATOR(pg_catalog.-) p.prepared)::pg_catalog.text OPERATOR(pg_catalog.||) ')', ', ' ORDER BY p.prepared)
      INTO in_doubt
      FROM pg_catalog.pg_prepared_xacts p
     WHERE EXISTS (SELECT 1 FROM pg_catalog.pg_locks l
                    WHERE l.locktype OPERATOR(pg_catalog.=) 'relation' AND l.relation OPERATOR(pg_catalog.=) v_rel AND l.granted AND l.pid IS NULL
                      AND EXISTS (SELECT 1 FROM pg_catalog.pg_locks x
                                   WHERE x.locktype OPERATOR(pg_catalog.=) 'transactionid' AND x.pid IS NULL AND x.virtualtransaction OPERATOR(pg_catalog.=) l.virtualtransaction
                                     AND x.transactionid OPERATOR(pg_catalog.=) p.transaction));
    SELECT c.gates_taken, c.late_gates, c.check_failures, c.busy_failures, c.timeouts, c.doomed, c.refusals, c.ungated_begins, c.longest_wait_ms
      INTO gates_taken, late_gates, check_failures, busy_failures, timeouts, doomed, refusals, ungated_begins, longest_wait_ms
      FROM kingres.internal_xg_counters() c;
END;
$$;
REVOKE ALL ON FUNCTION kingres.xg_status() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION kingres.xg_status() TO pg_monitor;

-- The effective value of kingres_shard.serializable_across_groups of every database of this node, from the per-database and per-role settings (a value set
-- with ALTER DATABASE on one server and not on the others is a hidden mixed mode: the guarantee starts when every server shows enforce).
CREATE FUNCTION kingres.xg_modes()
    RETURNS TABLE (datname pg_catalog.name, rolname pg_catalog.name, mode pg_catalog.text)
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, pg_temp
    AS $$
    SELECT COALESCE(d.datname, '*')::pg_catalog.name, COALESCE(r.rolname, '*')::pg_catalog.name,
           pg_catalog.substr(s.cfg, pg_catalog.length('kingres_shard.serializable_across_groups=') OPERATOR(pg_catalog.+) 1)
      FROM pg_catalog.pg_db_role_setting rs
      CROSS JOIN LATERAL pg_catalog.unnest(rs.setconfig) AS s(cfg)
      LEFT JOIN pg_catalog.pg_database d ON d.oid OPERATOR(pg_catalog.=) rs.setdatabase
      LEFT JOIN pg_catalog.pg_roles r ON r.oid OPERATOR(pg_catalog.=) rs.setrole
     WHERE s.cfg OPERATOR(pg_catalog.~~) 'kingres_shard.serializable_across_groups=%'
$$;
REVOKE ALL ON FUNCTION kingres.xg_modes() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION kingres.xg_modes() TO pg_monitor;
