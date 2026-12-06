-- SPDX-License-Identifier: AGPL-3.0-only
-- Portions Copyright (c) 2026, RooyeKhat Media Co
--
-- kingres_shard--0.10--0.90.sql
--   Upgrade of the kingres_shard extension from version 0.10 to 0.90 (a placeholder number: phase 8 takes the next free version of the extension at its own
--   merge, owner decision R-INT-1, and this file, kingres_shard--0.90.sql and the control file are renamed then): atomic visibility of distributed
--   transactions, increment P8-1 part 1 (design/phase8-atomic-visibility.md, design/phase8-av-seams.md): the tables dtx_member, av_state, av_cluster and
--   (dtx_incident exists already), the clock, the settings hash and the eight functions that kingresd calls.  The recording itself is not built: the only mode is off.
--   The result is identical to installing kingres_shard--0.90.sql (the "upgrade" regression test compares the two).  kingres_shard--0.90.sql is the 0.10
--   install script with this script appended; regenerate it with mk-install-script.sh when this file changes.

\echo Use "ALTER EXTENSION kingres_shard UPDATE TO '0.90'" to load this file. \quit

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

-- internal_check_node_versions(): asks for 0.90.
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
        IF v IS DISTINCT FROM '0.90' THEN
            RAISE EXCEPTION 'node % (%:%) has kingres_shard %, a bucket move needs 0.90 on every node',
                n.node_id, n.host, n.port, COALESCE(NULLIF(v, ''), '(not installed)')
                USING ERRCODE = 'object_not_in_prerequisite_state',
                      HINT = 'Run ALTER EXTENSION kingres_shard UPDATE on that node, after the new library is loaded there.';
        END IF;
    END LOOP;
END;
$$;


-- ---------------------------------------------------------------------------
-- Atomic visibility of distributed transactions (phase 8, increment P8-1 part 1)
-- ---------------------------------------------------------------------------
--
-- The objects that kingresd looks for (design phase8-av-seams.md, 1.1): four tables and eight functions, and the clock.  What is built in this version
-- is the interface: the tables, the readiness and cluster state, the settings, the clock and the status.  The recording of member rows in the prepare
-- batch is not built: kingres.av_set_mode() accepts only "off", and the setting kingres_shard.atomic_visibility refuses any other value, so no node
-- claims to record what it does not write.  av_state and av_cluster are written only through the functions below; ordinary roles have no privilege.

-- One row per participant of a distributed transaction at this node, written inside the transaction before PREPARE (design 4.1).  Nothing writes it yet.
CREATE TABLE kingres.dtx_member (
    dtx_id  text   NOT NULL,
    parts   int[]  NOT NULL,
    xid     xid8   NOT NULL,
    boot_id bigint NOT NULL,
    mono_us bigint NOT NULL,
    CONSTRAINT dtx_member_pkey PRIMARY KEY (dtx_id)
);
CREATE INDEX dtx_member_boot_mono_idx ON kingres.dtx_member (boot_id, mono_us);
CREATE INDEX dtx_member_xid_idx ON kingres.dtx_member (xid);
COMMENT ON TABLE kingres.dtx_member IS
    'Atomic visibility: the member row of a distributed transaction at this node (design 4.1); written by the extension only';

-- One row per group: whether the evidence of the group is continuous.  ready_boot_id and ready_mono_us say when, on this node's clock and boot, the group
-- last became ready, so that the age is measured here and never compared with another node (a restart makes the age unknown, which reads as 0).
CREATE TABLE kingres.av_state (
    group_id      int         NOT NULL,
    ready         boolean     NOT NULL,
    note          text,
    changed_at    timestamptz,
    ready_boot_id bigint,
    ready_mono_us bigint,
    CONSTRAINT av_state_pkey PRIMARY KEY (group_id),
    CONSTRAINT av_state_group_check CHECK (group_id >= 0)
);
COMMENT ON TABLE kingres.av_state IS
    'Atomic visibility: readiness of the evidence of each group; changed only by kingres.av_set_ready, av_set_mode, av_reset_ready and the update script';

-- The cluster state, pushed to every primary by kingresd: one row.
CREATE TABLE kingres.av_cluster (
    id              boolean NOT NULL DEFAULT true,
    ready           boolean NOT NULL,
    settings_hash   text    NOT NULL,
    catalog_version bigint  NOT NULL,
    note            text,
    CONSTRAINT av_cluster_pkey PRIMARY KEY (id),
    CONSTRAINT av_cluster_single_row CHECK (id)
);
COMMENT ON TABLE kingres.av_cluster IS
    'Atomic visibility: the cluster state as last pushed by kingresd (kingres.av_push_cluster)';

-- kingres.dtx_incident exists since version 0.5 (transactions with a part lost after an asynchronous failover; columns gid, node_id, ...): it is the incident
-- of design 3.3 and 7.1 and is not created here; validation matches its gid column against the dtx_id of a transaction.

REVOKE ALL ON kingres.dtx_member, kingres.av_state, kingres.av_cluster FROM PUBLIC;

-- The clock, the boot id and the age of the library in this instance (src/atomic_vis.c).
CREATE FUNCTION kingres.mono_us()
    RETURNS bigint
    AS 'MODULE_PATHNAME', 'kingres_mono_us'
    LANGUAGE C VOLATILE PARALLEL SAFE
    SET search_path = pg_catalog, kingres, pg_temp;
CREATE FUNCTION kingres.av_boot_id()
    RETURNS bigint
    AS 'MODULE_PATHNAME', 'kingres_av_boot_id'
    LANGUAGE C STABLE PARALLEL SAFE
    SET search_path = pg_catalog, kingres, pg_temp;
CREATE FUNCTION kingres.av_uptime_us()
    RETURNS bigint
    AS 'MODULE_PATHNAME', 'kingres_av_uptime_us'
    LANGUAGE C VOLATILE PARALLEL SAFE
    SET search_path = pg_catalog, kingres, pg_temp;
COMMENT ON FUNCTION kingres.mono_us() IS 'CLOCK_BOOTTIME of this machine in microseconds; compared only with a value of the same boot_id';

-- The settings hash (design phase8-av-seams.md, section 3): the same text and the same hash as kingresd.
CREATE FUNCTION kingres.internal_av_settings_hash(p_record boolean, p_window_ms bigint, p_slop_ms bigint, p_retention_ms bigint, p_action text)
    RETURNS text
    LANGUAGE sql IMMUTABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT pg_catalog.substr(pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(
           'kingres-av-settings/3' || pg_catalog.chr(10)
        || 'record=' || CASE WHEN p_record THEN 'on' ELSE 'off' END || pg_catalog.chr(10)
        || 'dtx_window_ms=' || p_window_ms::pg_catalog.text || pg_catalog.chr(10)
        || 'av_slop_ms=' || p_slop_ms::pg_catalog.text || pg_catalog.chr(10)
        || 'dtx_member_retention_ms=' || p_retention_ms::pg_catalog.text || pg_catalog.chr(10)
        || 'dtx_window_action=' || p_action || pg_catalog.chr(10), 'UTF8')), 'hex'), 1, 32);
$$;

-- A setting in its base unit (milliseconds for the times).
CREATE FUNCTION kingres.internal_av_setting(p_name text)
    RETURNS bigint
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT s.setting::pg_catalog.int8 FROM pg_catalog.pg_settings s WHERE s.name OPERATOR(pg_catalog.=) p_name;
$$;

-- The group of this node, NULL until the node has been added to a cluster.
CREATE FUNCTION kingres.internal_av_group()
    RETURNS int
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT n.group_id FROM kingres.node n JOIN kingres.local_node l ON l.node_id OPERATOR(pg_catalog.=) n.node_id;
$$;

-- A gap of the evidence: the group of this node is not ready until av_set_ready(true).  Without a group (a node that is not in a cluster yet) there is
-- nothing to mark.  The row of a group that is not ready already keeps its note and its time (the first cause stays).
CREATE FUNCTION kingres.internal_av_gap(p_note text)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    g pg_catalog.int4 := kingres.internal_av_group();
BEGIN
    IF g IS NULL THEN
        RETURN;
    END IF;
    INSERT INTO kingres.av_state AS s (group_id, ready, note, changed_at)
         VALUES (g, false, p_note, pg_catalog.now())
    ON CONFLICT (group_id) DO UPDATE
       SET ready = false, note = EXCLUDED.note, changed_at = EXCLUDED.changed_at, ready_boot_id = NULL, ready_mono_us = NULL
     WHERE s.ready;
END;
$$;

-- The prepared transactions whose name the extension made (the keyed tag verifies) and whose age is greater than min_age_ms (seams document 2.3).
CREATE FUNCTION kingres.av_prepared(min_age_ms bigint)
    RETURNS TABLE (gid text, age_ms bigint)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT a.gid, a.age_ms
  FROM (SELECT p.gid::pg_catalog.text AS gid,
               (pg_catalog.date_part('epoch', pg_catalog.clock_timestamp() OPERATOR(pg_catalog.-) p.prepared) OPERATOR(pg_catalog.*) 1000)::pg_catalog.int8 AS age_ms
          FROM pg_catalog.pg_prepared_xacts p
         WHERE kingres.internal_gid_class(p.gid) OPERATOR(pg_catalog.=) 'tagged') a
 WHERE a.age_ms OPERATOR(pg_catalog.>) min_age_ms
 ORDER BY a.gid;
$$;

-- The status of this node (seams document 2.1): one row, on any node.  recording is whether member rows are written for this database.  young is true
-- after the start of the instance, a promotion or a jump of the clocks for Wt + dtx_window, and clock_anomaly while the divergence of the boot clock from
-- the monotonic clock jumped less than Wt ago (the watcher process, src/atomic_vis.c); last_overrun_age_ms is the last prepare phase of this origin
-- that was longer than dtx_window.  decided_pending_age_ms is not measured (NULL): a participant does not know a decision of another node.
CREATE FUNCTION kingres.av_node_status()
    RETURNS TABLE (version text, mode text, scope text, recording boolean, kill boolean, window_action text, dtx_window_ms bigint, av_slop_ms bigint,
                   dtx_member_retention_ms bigint, settings_hash text, group_ready boolean, ready_age_ms bigint, group_note text, cluster_ready boolean,
                   expected_hash text, catalog_version bigint, young boolean, clock_anomaly boolean, last_overrun_age_ms bigint,
                   oldest_prepared_age_ms bigint, member_rows bigint, decided_pending_age_ms bigint, incident_rows bigint)
    LANGUAGE sql VOLATILE SECURITY DEFINER
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT (SELECT e.extversion FROM pg_catalog.pg_extension e WHERE e.extname OPERATOR(pg_catalog.=) 'kingres_shard')::pg_catalog.text,
       pg_catalog.current_setting('kingres_shard.atomic_visibility'),
       pg_catalog.current_setting('kingres_shard.atomic_visibility_scope'),
       pg_catalog.current_setting('kingres_shard.atomic_visibility') OPERATOR(pg_catalog.<>) 'off',
       pg_catalog.current_setting('kingres_shard.atomic_visibility_kill')::pg_catalog.bool,
       pg_catalog.current_setting('kingres_shard.dtx_window_action'),
       w.ms, sl.ms, r.ms,
       kingres.internal_av_settings_hash(pg_catalog.current_setting('kingres_shard.atomic_visibility') OPERATOR(pg_catalog.<>) 'off', w.ms, sl.ms, r.ms,
                                         pg_catalog.current_setting('kingres_shard.dtx_window_action')),
       COALESCE(st.ready, false),
       CASE WHEN COALESCE(st.ready, false) AND st.ready_boot_id OPERATOR(pg_catalog.=) kingres.av_boot_id()
            THEN GREATEST(0, (kingres.mono_us() OPERATOR(pg_catalog.-) st.ready_mono_us) OPERATOR(pg_catalog./) 1000)
            ELSE 0 END::pg_catalog.int8,
       COALESCE(st.note, '')::pg_catalog.text,
       COALESCE(cl.ready, false),
       COALESCE(cl.settings_hash, '')::pg_catalog.text,
       COALESCE(cl.catalog_version, 0)::pg_catalog.int8,
       kingres.internal_av_young(),
       kingres.internal_av_clock_anomaly(),
       kingres.internal_av_last_overrun_age_ms(),
       (SELECT pg_catalog.max(p.age_ms) FROM kingres.av_prepared(-1) p)::pg_catalog.int8,
       (SELECT pg_catalog.count(*) FROM kingres.dtx_member),
       NULL::pg_catalog.int8,
       (SELECT pg_catalog.count(*) FROM kingres.dtx_incident)
  FROM (SELECT kingres.internal_av_setting('kingres_shard.dtx_window') AS ms) w,
       (SELECT kingres.internal_av_setting('kingres_shard.av_slop') AS ms) sl,
       (SELECT kingres.internal_av_setting('kingres_shard.dtx_member_retention') AS ms) r
  LEFT JOIN kingres.av_state st ON st.group_id OPERATOR(pg_catalog.=) kingres.internal_av_group()
  LEFT JOIN kingres.av_cluster cl ON true;
$$;

-- The counters and gauges of this node (seams document 2.2).  The counters are in shared memory (src/atomic_vis.c, the enum KsAvCounter: the numbers
-- below are its values) and count from the start of the instance.  av_decided_pending_age_seconds is not measured.
CREATE FUNCTION kingres.av_metrics()
    RETURNS TABLE (name text, labels jsonb, value double precision)
    LANGUAGE sql VOLATILE SECURITY DEFINER
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT 'dtx_member_rows'::pg_catalog.text, '{}'::pg_catalog.jsonb, (SELECT pg_catalog.count(*) FROM kingres.dtx_member)::pg_catalog.float8
UNION ALL
SELECT m.n, m.l, kingres.internal_av_counter(m.i)::pg_catalog.float8
  FROM (VALUES
        (0, 'av_validations_total', '{"result": "ok"}'::pg_catalog.jsonb),
        (1, 'av_validations_total', '{"result": "retaken"}'),
        (2, 'av_validations_total', '{"result": "failed"}'),
        (3, 'av_statements_not_covered_total', '{"reason": "transaction has written"}'),
        (4, 'av_statements_not_covered_total', '{"reason": "single group"}'),
        (5, 'av_statements_not_covered_total', '{"reason": "cursor"}'),
        (6, 'av_statements_not_covered_total', '{"reason": "user function"}'),
        (7, 'av_statements_not_covered_total', '{"reason": "repartitioned join"}'),
        (8, 'av_statements_not_covered_total', '{"reason": "isolation level"}'),
        (9, 'av_statements_not_covered_total', '{"reason": "kill switch"}'),
        (10, 'av_rounds_sum', '{}'),
        (11, 'av_rounds_count', '{}'),
        (13, 'av_wait_seconds_count', '{}'),
        (14, 'av_errors_total', '{"sqlstate": "KS023"}'),
        (15, 'av_errors_total', '{"sqlstate": "KS024"}'),
        (16, 'av_errors_total', '{"sqlstate": "KS025"}'),
        (17, 'av_shadow_violations_total', '{}'),
        (18, 'dtx_window_overrun_total', '{}'),
        (19, 'dtx_commit_overrun_total', '{}')) AS m(i, n, l)
UNION ALL
SELECT 'av_wait_seconds_sum'::pg_catalog.text, '{}'::pg_catalog.jsonb, (kingres.internal_av_counter(12)::pg_catalog.float8 OPERATOR(pg_catalog./) 1000000.0);
$$;

-- The mode and the scope of this database (seams document 2.4).  A change between "off" and another mode is a gap.
CREATE FUNCTION kingres.av_set_mode(p_mode text, p_scope text)
    RETURNS void
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
BEGIN
    IF p_mode IS NULL OR p_mode NOT IN ('off', 'record', 'observe', 'enforce') THEN
        RAISE EXCEPTION 'the mode must be off, record, observe or enforce' USING ERRCODE = 'invalid_parameter_value';
    END IF;
    IF p_scope IS NULL OR p_scope NOT IN ('autocommit', 'statements') THEN
        RAISE EXCEPTION 'the scope must be autocommit or statements' USING ERRCODE = 'invalid_parameter_value';
    END IF;
    IF p_mode OPERATOR(pg_catalog.=) 'enforce' AND pg_catalog.current_setting('kingres_shard.dtx_window_action') OPERATOR(pg_catalog.<>) 'rollback' THEN
        RAISE EXCEPTION 'the mode enforce needs kingres_shard.dtx_window_action = rollback on this node'
            USING ERRCODE = 'object_not_in_prerequisite_state',
                  HINT = 'Set the action with kingres.av_set_window_action(rollback) on every node while the mode is observe (design 4.1, N2); the writers of the cluster then refuse a transaction whose prepare phase is longer than dtx_window.';
    END IF;
    IF (pg_catalog.current_setting('kingres_shard.atomic_visibility') OPERATOR(pg_catalog.=) 'off') IS DISTINCT FROM (p_mode OPERATOR(pg_catalog.=) 'off') THEN
        PERFORM kingres.internal_av_gap('recording changed');
    END IF;
    EXECUTE pg_catalog.format('ALTER DATABASE %I SET kingres_shard.atomic_visibility = %L', pg_catalog.current_database(), p_mode);
    EXECUTE pg_catalog.format('ALTER DATABASE %I SET kingres_shard.atomic_visibility_scope = %L', pg_catalog.current_database(), p_scope);
END;
$$;

-- The two instance settings (seams documents 2.5 and 2.6): ALTER SYSTEM and a reload, on any node (src/atomic_vis.c).
CREATE FUNCTION kingres.av_set_window_action(p_action text)
    RETURNS void
    AS 'MODULE_PATHNAME', 'kingres_av_set_window_action'
    LANGUAGE C SECURITY DEFINER
    SET search_path = pg_catalog, kingres, pg_temp;
CREATE FUNCTION kingres.av_set_kill(p_on boolean)
    RETURNS void
    AS 'MODULE_PATHNAME', 'kingres_av_set_kill'
    LANGUAGE C SECURITY DEFINER
    SET search_path = pg_catalog, kingres, pg_temp;

-- The readiness of the group of this node (seams document 2.7): true after false starts the age; true when it already is, and false when it already is,
-- change nothing.
CREATE FUNCTION kingres.av_set_ready(p_ready boolean, p_note text)
    RETURNS void
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, kingres, pg_temp
AS $$
DECLARE
    g pg_catalog.int4 := kingres.internal_av_group();
BEGIN
    IF p_ready IS NULL THEN
        RAISE EXCEPTION 'ready must be true or false' USING ERRCODE = 'invalid_parameter_value';
    END IF;
    IF g IS NULL THEN
        RAISE EXCEPTION 'this node is not in a cluster yet, so it has no group' USING ERRCODE = 'object_not_in_prerequisite_state';
    END IF;
    IF p_ready THEN
        INSERT INTO kingres.av_state AS s (group_id, ready, note, changed_at, ready_boot_id, ready_mono_us)
             VALUES (g, true, NULLIF(p_note, ''), pg_catalog.now(), kingres.av_boot_id(), kingres.mono_us())
        ON CONFLICT (group_id) DO UPDATE
           SET ready = true, note = EXCLUDED.note, changed_at = EXCLUDED.changed_at, ready_boot_id = EXCLUDED.ready_boot_id, ready_mono_us = EXCLUDED.ready_mono_us
         -- a row that this instance did not stamp (a restart, or a promotion: the row came with the write-ahead log of another boot) is stamped again, so that
         -- its age is measured here (a ready row of another boot has the age 0, which no covered statement accepts)
         WHERE NOT s.ready OR s.ready_boot_id IS DISTINCT FROM EXCLUDED.ready_boot_id;
    ELSE
        INSERT INTO kingres.av_state AS s (group_id, ready, note, changed_at)
             VALUES (g, false, NULLIF(p_note, ''), pg_catalog.now())
        ON CONFLICT (group_id) DO UPDATE
           SET ready = false, note = EXCLUDED.note, changed_at = EXCLUDED.changed_at, ready_boot_id = NULL, ready_mono_us = NULL
         WHERE s.ready OR s.note IS DISTINCT FROM EXCLUDED.note;
    END IF;
END;
$$;

-- An operator's reset after suspected tampering (design 4.1): the group of this node is not ready until kingresd restores it.  Superusers only.
CREATE FUNCTION kingres.av_reset_ready()
    RETURNS void
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, kingres, pg_temp
AS $$
BEGIN
    IF NOT (SELECT r.rolsuper FROM pg_catalog.pg_roles r WHERE r.rolname OPERATOR(pg_catalog.=) SESSION_USER) THEN
        RAISE EXCEPTION 'permission denied for function av_reset_ready' USING ERRCODE = 'insufficient_privilege';
    END IF;
    RAISE LOG 'kingres.av_reset_ready() was called by %', SESSION_USER;
    PERFORM kingres.internal_av_gap('reset by an operator');
END;
$$;

-- The cluster state (seams document 2.8): written when catalog_version is not lower than the stored one; a lower one is ignored and the call succeeds.
CREATE FUNCTION kingres.av_push_cluster(p_ready boolean, p_settings_hash text, p_catalog_version bigint, p_note text)
    RETURNS void
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, kingres, pg_temp
AS $$
BEGIN
    IF p_ready IS NULL OR p_settings_hash IS NULL OR p_catalog_version IS NULL OR p_catalog_version OPERATOR(pg_catalog.<) 0 THEN
        RAISE EXCEPTION 'the cluster state needs ready, a settings hash and a catalog version of 0 or more' USING ERRCODE = 'invalid_parameter_value';
    END IF;
    INSERT INTO kingres.av_cluster AS c (id, ready, settings_hash, catalog_version, note)
         VALUES (true, p_ready, p_settings_hash, p_catalog_version, NULLIF(p_note, ''))
    ON CONFLICT (id) DO UPDATE
       SET ready = EXCLUDED.ready, settings_hash = EXCLUDED.settings_hash, catalog_version = EXCLUDED.catalog_version, note = EXCLUDED.note
     WHERE c.catalog_version OPERATOR(pg_catalog.<=) EXCLUDED.catalog_version;
END;
$$;

-- ---------------------------------------------------------------------------
-- The writer side of the evidence, the counters and the garbage collection (phase 8, increment P8-1 rest)
-- ---------------------------------------------------------------------------

-- The member row of a participant: written by the origin in the batch of the PREPARE of the participant (node_conn.c), in the transaction of the
-- participant, so that it commits with the part and is visible exactly when the transaction is.  Executable by every role on purpose, like
-- internal_dtx_applied: the remote transaction runs as the role of the user whose statement it is; the function refuses everyone but a node session and a
-- superuser.
CREATE FUNCTION kingres.internal_av_record(p_dtx_id text, p_parts int[])
    RETURNS void
    AS 'MODULE_PATHNAME', 'kingres_internal_av_record'
    LANGUAGE C STRICT
    SET search_path = pg_catalog, kingres, pg_temp;

-- The counters, the clock state and the horizon (src/atomic_vis.c).
CREATE FUNCTION kingres.internal_av_counter(p_which int)
    RETURNS bigint
    AS 'MODULE_PATHNAME', 'kingres_internal_av_counter'
    LANGUAGE C STRICT
    SET search_path = pg_catalog, kingres, pg_temp;
CREATE FUNCTION kingres.internal_av_young()
    RETURNS boolean
    AS 'MODULE_PATHNAME', 'kingres_internal_av_young'
    LANGUAGE C
    SET search_path = pg_catalog, kingres, pg_temp;
CREATE FUNCTION kingres.internal_av_clock_anomaly()
    RETURNS boolean
    AS 'MODULE_PATHNAME', 'kingres_internal_av_clock_anomaly'
    LANGUAGE C
    SET search_path = pg_catalog, kingres, pg_temp;
CREATE FUNCTION kingres.internal_av_last_overrun_age_ms()
    RETURNS bigint
    AS 'MODULE_PATHNAME', 'kingres_internal_av_last_overrun_age_ms'
    LANGUAGE C
    SET search_path = pg_catalog, kingres, pg_temp;
CREATE FUNCTION kingres.internal_av_last_prepare_us()
    RETURNS bigint
    AS 'MODULE_PATHNAME', 'kingres_internal_av_last_prepare_us'
    LANGUAGE C
    SET search_path = pg_catalog, kingres, pg_temp;
CREATE FUNCTION kingres.internal_av_horizon()
    RETURNS xid8
    AS 'MODULE_PATHNAME', 'kingres_internal_av_horizon'
    LANGUAGE C
    SET search_path = pg_catalog, kingres, pg_temp;

-- The participants and the dtx_id that the name of a prepared transaction carries (src/recovery.c); NULL for a name that is not ours, whose tag does not
-- verify, or that carries none.
CREATE FUNCTION kingres.internal_gid_parts(p_gid text)
    RETURNS int[]
    AS 'MODULE_PATHNAME', 'kingres_internal_gid_parts'
    LANGUAGE C STRICT
    SET search_path = pg_catalog, kingres, pg_temp;
CREATE FUNCTION kingres.internal_gid_dtx_id(p_gid text)
    RETURNS text
    AS 'MODULE_PATHNAME', 'kingres_internal_gid_dtx_id'
    LANGUAGE C STRICT
    SET search_path = pg_catalog, kingres, pg_temp;

-- Is the caller allowed to read the evidence: a superuser or a session of another node (the reader's sessions, design 12.1)?  For the functions that are
-- executable by every role and check this themselves.
CREATE FUNCTION kingres.internal_av_session_ok()
    RETURNS boolean
    AS 'MODULE_PATHNAME', 'kingres_internal_av_session_ok'
    LANGUAGE C
    SET search_path = pg_catalog, kingres, pg_temp;

-- What a participant answers about the member rows of some transactions (design 4.1, garbage, F1): for each dtx_id one of
--   prepared  a prepared transaction with this dtx_id exists here (do not delete),
--   passed    the row is here and its xid is below this node's horizon (every open snapshot has seen it as decided),
--   wait      the row is here and its xid is not below the horizon yet,
--   none      no row (it already passed the test here and was deleted).
-- Horizons only advance, so "passed" stays true.  Superusers and node sessions only.
CREATE FUNCTION kingres.internal_av_confirm(p_ids text[])
    RETURNS TABLE (dtx_id text, answer text)
    LANGUAGE plpgsql VOLATILE SECURITY DEFINER
    SET search_path = pg_catalog, kingres, pg_temp
AS $$
DECLARE
    h pg_catalog.xid8 := kingres.internal_av_horizon();
BEGIN
    IF NOT kingres.internal_av_session_ok() THEN
        RAISE EXCEPTION 'permission denied for function internal_av_confirm' USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN QUERY
    SELECT i.id::pg_catalog.text,
           (CASE WHEN EXISTS (SELECT 1 FROM pg_catalog.pg_prepared_xacts p WHERE p.database OPERATOR(pg_catalog.=) pg_catalog.current_database() AND kingres.internal_gid_dtx_id(p.gid) OPERATOR(pg_catalog.=) i.id) THEN 'prepared'
                 WHEN m.xid IS NULL THEN 'none'
                 WHEN m.xid OPERATOR(pg_catalog.<) h THEN 'passed'
                 ELSE 'wait' END)::pg_catalog.text
      FROM pg_catalog.unnest(p_ids) AS i(id)
      LEFT JOIN kingres.dtx_member m ON m.dtx_id OPERATOR(pg_catalog.=) i.id;
END;
$$;

-- The row cap, first half (design 4.1, N4 and F3): when this node holds more member rows than kingres_shard.dtx_member_max_rows the group is marked not ready, in
-- a transaction of its own, before any row is removed for the cap.  The count is the estimate of the statistics (an exact count of five million rows on every
-- pass would cost more than the pass).  Called by the recovery worker.
CREATE FUNCTION kingres.internal_av_cap_mark()
    RETURNS boolean
    LANGUAGE plpgsql VOLATILE SECURITY DEFINER
    SET search_path = pg_catalog, kingres, pg_temp
AS $$
DECLARE
    n pg_catalog.float8;
BEGIN
    IF NOT kingres.internal_av_session_ok() THEN
        RAISE EXCEPTION 'permission denied for function internal_av_cap_mark' USING ERRCODE = 'insufficient_privilege';
    END IF;
    SELECT c.reltuples INTO n FROM pg_catalog.pg_class c WHERE c.oid OPERATOR(pg_catalog.=) 'kingres.dtx_member'::pg_catalog.regclass;
    IF n OPERATOR(pg_catalog.>) kingres.internal_av_setting('kingres_shard.dtx_member_max_rows') THEN
        PERFORM kingres.internal_av_gap('dtx_member row cap');
        RETURN true;
    END IF;
    RETURN false;
END;
$$;

-- The garbage collector (design 4.1, M1, M8, F1, N4): removes the member rows that are older than the retention (never less than 2 * Wt), whose transaction is not
-- prepared here, and that EVERY participant, this node included, has confirmed: no prepared transaction there, and the xid of the row below the horizon of
-- the participant.  A participant that does not answer (or has no primary) keeps the rows.  Rows of an earlier boot count as old once this instance has run
-- longer than the retention.  With the group marked not ready for the cap (internal_av_cap_mark, in a transaction that has committed) the oldest rows beyond the
-- cap are removed without the confirmation.  Returns the number of rows removed.  Called by the recovery worker of every database.
CREATE FUNCTION kingres.internal_av_gc()
    RETURNS bigint
    LANGUAGE plpgsql VOLATILE SECURITY DEFINER
    SET search_path = pg_catalog, kingres, pg_temp
AS $$
DECLARE
    w_ms      pg_catalog.int8 := kingres.internal_av_setting('kingres_shard.dtx_window');
    sl_ms     pg_catalog.int8 := kingres.internal_av_setting('kingres_shard.av_slop');
    ret_us    pg_catalog.int8 := GREATEST(kingres.internal_av_setting('kingres_shard.dtx_member_retention'), 2 OPERATOR(pg_catalog.*) 2 OPERATOR(pg_catalog.*) (w_ms OPERATOR(pg_catalog.+) sl_ms)) OPERATOR(pg_catalog.*) 1000;
    ids       pg_catalog.text[];
    bad       pg_catalog.text[] := '{}';
    subset    pg_catalog.text[];
    g         pg_catalog.int4;
    mine      pg_catalog.int4 := kingres.internal_av_group();
    node      pg_catalog.int4;
    res       pg_catalog.text;
    removed   pg_catalog.int8 := 0;
    n         pg_catalog.int8;
    cap       pg_catalog.int8 := kingres.internal_av_setting('kingres_shard.dtx_member_max_rows');
    rows_now  pg_catalog.int8;
BEGIN
    IF NOT kingres.internal_av_session_ok() THEN
        RAISE EXCEPTION 'permission denied for function internal_av_gc' USING ERRCODE = 'insufficient_privilege';
    END IF;
    -- the cap: only after the group was marked not ready for it, in an earlier transaction
    IF EXISTS (SELECT 1 FROM kingres.av_state s WHERE s.group_id OPERATOR(pg_catalog.=) mine AND NOT s.ready AND s.note OPERATOR(pg_catalog.=) 'dtx_member row cap') THEN
        SELECT pg_catalog.count(*) INTO rows_now FROM kingres.dtx_member;
        IF rows_now OPERATOR(pg_catalog.>) cap THEN
            DELETE FROM kingres.dtx_member d
             WHERE d.dtx_id OPERATOR(pg_catalog.=) ANY (SELECT m.dtx_id FROM kingres.dtx_member m
                                                          WHERE NOT EXISTS (SELECT 1 FROM pg_catalog.pg_prepared_xacts p WHERE p.database OPERATOR(pg_catalog.=) pg_catalog.current_database() AND kingres.internal_gid_dtx_id(p.gid) OPERATOR(pg_catalog.=) m.dtx_id)
                                                          ORDER BY m.mono_us LIMIT (rows_now OPERATOR(pg_catalog.-) cap));
            GET DIAGNOSTICS n = ROW_COUNT;
            removed := removed OPERATOR(pg_catalog.+) n;
        END IF;
    END IF;
    SELECT pg_catalog.array_agg(c.dtx_id) INTO ids
      FROM (SELECT m.dtx_id
              FROM kingres.dtx_member m
             WHERE ((m.boot_id OPERATOR(pg_catalog.=) kingres.av_boot_id() AND m.mono_us OPERATOR(pg_catalog.<) (kingres.mono_us() OPERATOR(pg_catalog.-) ret_us))
                    OR (m.boot_id OPERATOR(pg_catalog.<>) kingres.av_boot_id() AND kingres.av_uptime_us() OPERATOR(pg_catalog.>) ret_us))
               AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_prepared_xacts p WHERE p.database OPERATOR(pg_catalog.=) pg_catalog.current_database() AND kingres.internal_gid_dtx_id(p.gid) OPERATOR(pg_catalog.=) m.dtx_id)
             ORDER BY m.mono_us
             LIMIT 500) c;
    IF ids IS NULL THEN
        RETURN removed;
    END IF;
    -- this node's own answer (the horizon of this node)
    SELECT COALESCE(pg_catalog.array_agg(c.dtx_id), '{}') INTO bad
      FROM kingres.internal_av_confirm(ids) c WHERE c.answer NOT IN ('passed', 'none');
    -- the other participants, one question for each group
    FOR g IN SELECT DISTINCT pg_catalog.unnest(m.parts) FROM kingres.dtx_member m WHERE m.dtx_id OPERATOR(pg_catalog.=) ANY (ids)
    LOOP
        IF g IS NOT DISTINCT FROM mine THEN
            CONTINUE;
        END IF;
        SELECT pg_catalog.array_agg(m.dtx_id) INTO subset FROM kingres.dtx_member m WHERE m.dtx_id OPERATOR(pg_catalog.=) ANY (ids) AND g OPERATOR(pg_catalog.=) ANY (m.parts);
        node := kingres.internal_group_node(g);
        IF node IS NULL THEN
            bad := bad OPERATOR(pg_catalog.||) subset;
            CONTINUE;
        END IF;
        BEGIN
            res := kingres.internal_exec_scalar(node,
                pg_catalog.format('SELECT COALESCE(pg_catalog.string_agg(c.dtx_id, %L), %L) FROM kingres.internal_av_confirm(%L::pg_catalog.text[]) c WHERE c.answer NOT IN (%L, %L)',
                                  ',', '', subset, 'passed', 'none'), 10000);
            IF res IS NULL THEN
                bad := bad OPERATOR(pg_catalog.||) subset;
            ELSIF res OPERATOR(pg_catalog.<>) '' THEN
                bad := bad OPERATOR(pg_catalog.||) pg_catalog.string_to_array(res, ',');
            END IF;
        EXCEPTION WHEN OTHERS THEN
            bad := bad OPERATOR(pg_catalog.||) subset;
        END;
    END LOOP;
    DELETE FROM kingres.dtx_member d WHERE d.dtx_id OPERATOR(pg_catalog.=) ANY (ids) AND NOT (d.dtx_id OPERATOR(pg_catalog.=) ANY (bad));
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN removed OPERATOR(pg_catalog.+) n;
END;
$$;

-- ---------------------------------------------------------------------------
-- The report of a group and the lookup of the reader (phase 8, increment P8-2, design 4.2 and 4.3)
-- ---------------------------------------------------------------------------

-- A transaction id as a full id (src/atomic_report.c), and what the LATEST snapshot shows (the readiness at the call and the rows that committed after the
-- snapshot of the caller).
CREATE FUNCTION kingres.internal_xid8(p_xid xid)
    RETURNS xid8
    AS 'MODULE_PATHNAME', 'kingres_internal_xid8'
    LANGUAGE C STRICT STABLE
    SET search_path = pg_catalog, kingres, pg_temp;
CREATE FUNCTION kingres.internal_av_latest(p_xmin xid8, p_group int)
    RETURNS jsonb
    AS 'MODULE_PATHNAME', 'kingres_internal_av_latest'
    LANGUAGE C STRICT STABLE
    SET search_path = pg_catalog, kingres, pg_temp;

-- The report of this group, read in the snapshot that the caller holds (design 4.2): the reader runs it as the first statement of a REPEATABLE READ READ ONLY
-- transaction on the primary of a remote group, and by SPI under its candidate snapshot at its own group.  STABLE, so every query of it uses that snapshot.
--   mono_now, boot_id    this node's clock and the instance it belongs to
--   ready, ready_now     av_state.ready of the group under the snapshot, and with the latest snapshot at the call (both must hold, F3)
--   ready_age_ms         how long the group has been ready, measured here, 0 when not ready or after a restart or promotion
--   cluster_ready, settings_hash, expected_hash   the cluster state as pushed (N1) and this node's own settings
--   young, clock_anomaly, recording               the node's own state
--   cand_*               the member rows of this boot visible under the snapshot that are not older than the window: dtx_id, participants ("0.1.2"), age in microseconds
--   pend_*               every prepared transaction of the extension that is invisible in the snapshot (the participants come from its name, F4 and F5) and every member
--                        row visible with the latest snapshot and invisible in this one (the gap)
--   inc_ids              the dtx_id of the transactions in kingres.dtx_incident
-- Executable by every role (the session of the reader runs as the role of the user whose statement it is); it refuses everyone but a node session and a superuser.
CREATE FUNCTION kingres.av_report(p_window_us bigint)
    RETURNS TABLE (group_id int, mono_now bigint, boot_id bigint, ready boolean, ready_now boolean, ready_age_ms bigint, cluster_ready boolean,
                   settings_hash text, expected_hash text, young boolean, clock_anomaly boolean, recording boolean,
                   cand_ids text[], cand_parts text[], cand_ages bigint[], pend_ids text[], pend_parts text[], inc_ids text[], window_action text)
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path = pg_catalog, kingres, pg_temp
AS $$
DECLARE
    now_us   pg_catalog.int8 := kingres.mono_us();
    g        pg_catalog.int4 := kingres.internal_av_group();
    snap     pg_catalog.pg_snapshot := pg_catalog.pg_current_snapshot();
    boot     pg_catalog.int8 := kingres.av_boot_id();
    st       kingres.av_state%ROWTYPE;
    cl       kingres.av_cluster%ROWTYPE;
    mode_on  pg_catalog.bool := pg_catalog.current_setting('kingres_shard.atomic_visibility') OPERATOR(pg_catalog.<>) 'off';
    v_age    pg_catalog.int8 := 0;
    c_ids    pg_catalog.text[] := '{}';
    c_parts  pg_catalog.text[] := '{}';
    c_ages   pg_catalog.int8[] := '{}';
    p_ids    pg_catalog.text[] := '{}';
    p_parts  pg_catalog.text[] := '{}';
    i_ids    pg_catalog.text[] := '{}';
    latest   pg_catalog.jsonb;
    m        pg_catalog.record;
    ready_now pg_catalog.bool := false;
BEGIN
    IF NOT kingres.internal_av_session_ok() THEN
        RAISE EXCEPTION 'permission denied for function av_report' USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF g IS NULL THEN
        RAISE EXCEPTION 'this node is not in a cluster yet, so it has no group' USING ERRCODE = 'object_not_in_prerequisite_state';
    END IF;
    SELECT * INTO st FROM kingres.av_state s WHERE s.group_id OPERATOR(pg_catalog.=) g;
    SELECT * INTO cl FROM kingres.av_cluster c WHERE c.id;
    IF COALESCE(st.ready, false) AND st.ready_boot_id OPERATOR(pg_catalog.=) boot THEN
        v_age := GREATEST(0, (now_us OPERATOR(pg_catalog.-) st.ready_mono_us) OPERATOR(pg_catalog./) 1000);
    END IF;
    -- the candidates: nothing was prepared here during the window, nothing to read (design 4.2, last-prepare mark)
    IF kingres.internal_av_last_prepare_us() OPERATOR(pg_catalog.>=) (now_us OPERATOR(pg_catalog.-) p_window_us) THEN
        SELECT COALESCE(pg_catalog.array_agg(d.dtx_id), '{}'), COALESCE(pg_catalog.array_agg(pg_catalog.array_to_string(d.parts, '.')), '{}'),
               COALESCE(pg_catalog.array_agg(now_us OPERATOR(pg_catalog.-) d.mono_us), '{}')
          INTO c_ids, c_parts, c_ages
          FROM kingres.dtx_member d
         WHERE d.boot_id OPERATOR(pg_catalog.=) boot AND d.mono_us OPERATOR(pg_catalog.>=) (now_us OPERATOR(pg_catalog.-) p_window_us);
        IF pg_catalog.cardinality(c_ids) OPERATOR(pg_catalog.>) kingres.internal_av_setting('kingres_shard.av_max_report_rows') THEN
            RAISE EXCEPTION 'this group has % member rows in the window of the report, more than kingres_shard.av_max_report_rows', pg_catalog.cardinality(c_ids)
                USING ERRCODE = 'KS024', HINT = 'The collector is behind, or a participant is down: look at kingres.av_node_status().';
        END IF;
    END IF;
    -- pending, first kind: a prepared transaction of the extension that this snapshot does not see (not taken from xip: one at or above xmax is not in it, F4)
    SELECT COALESCE(pg_catalog.array_agg(x.id), '{}'), COALESCE(pg_catalog.array_agg(x.parts), '{}')
      INTO p_ids, p_parts
      FROM (SELECT DISTINCT kingres.internal_gid_dtx_id(p.gid) AS id, pg_catalog.array_to_string(kingres.internal_gid_parts(p.gid), '.') AS parts
              FROM pg_catalog.pg_prepared_xacts p
             WHERE kingres.internal_gid_parts(p.gid) IS NOT NULL AND p.database OPERATOR(pg_catalog.=) pg_catalog.current_database()
               AND NOT pg_catalog.pg_visible_in_snapshot(kingres.internal_xid8(p.transaction), snap)) x;
    -- pending, second kind, and the readiness at the call: read with the latest snapshot
    latest := kingres.internal_av_latest(pg_catalog.pg_snapshot_xmin(snap), g);
    ready_now := (latest OPERATOR(pg_catalog.->>) 'ready_now')::pg_catalog.bool;
    FOR m IN SELECT e OPERATOR(pg_catalog.->>) 'id' AS id, e OPERATOR(pg_catalog.->>) 'parts' AS parts, (e OPERATOR(pg_catalog.->>) 'xid')::pg_catalog.xid8 AS xid
               FROM pg_catalog.jsonb_array_elements(latest OPERATOR(pg_catalog.->) 'members') e
    LOOP
        IF NOT pg_catalog.pg_visible_in_snapshot(m.xid, snap) AND NOT (m.id OPERATOR(pg_catalog.=) ANY (p_ids)) THEN
            p_ids := p_ids OPERATOR(pg_catalog.||) m.id;
            p_parts := p_parts OPERATOR(pg_catalog.||) m.parts;
        END IF;
    END LOOP;
    SELECT COALESCE(pg_catalog.array_agg(x.id), '{}') INTO i_ids
      FROM (SELECT DISTINCT kingres.internal_gid_dtx_id(i.gid) AS id FROM kingres.dtx_incident i ORDER BY 1 LIMIT 1000) x WHERE x.id IS NOT NULL;
    RETURN QUERY SELECT g, now_us, boot, COALESCE(st.ready, false), ready_now, v_age, COALESCE(cl.ready, false),
        kingres.internal_av_settings_hash(mode_on, kingres.internal_av_setting('kingres_shard.dtx_window'), kingres.internal_av_setting('kingres_shard.av_slop'),
                                          kingres.internal_av_setting('kingres_shard.dtx_member_retention'), pg_catalog.current_setting('kingres_shard.dtx_window_action')),
        COALESCE(cl.settings_hash, '')::pg_catalog.text, kingres.internal_av_young(), kingres.internal_av_clock_anomaly(), mode_on,
        c_ids, c_parts, c_ages, p_ids, p_parts, i_ids, pg_catalog.current_setting('kingres_shard.dtx_window_action');
END;
$$;

-- Which of these dtx_ids are visible in the member table under the caller's snapshot (design 4.3, step 3: the unresolved lookups).  Executable by every role;
-- refuses everyone but a node session and a superuser.
CREATE FUNCTION kingres.av_lookup(p_ids text[])
    RETURNS text[]
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path = pg_catalog, kingres, pg_temp
AS $$
BEGIN
    IF NOT kingres.internal_av_session_ok() THEN
        RAISE EXCEPTION 'permission denied for function av_lookup' USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN (SELECT COALESCE(pg_catalog.array_agg(d.dtx_id), '{}') FROM kingres.dtx_member d WHERE d.dtx_id OPERATOR(pg_catalog.=) ANY (p_ids));
END;
$$;

-- The rule of M5 and the validation of the reader as functions, for the tests (superusers only).
CREATE FUNCTION kingres.internal_av_record_check(p_dtx_id text, p_label text)
    RETURNS boolean
    AS 'MODULE_PATHNAME', 'kingres_internal_av_record_check'
    LANGUAGE C STRICT
    SET search_path = pg_catalog, kingres, pg_temp;
CREATE FUNCTION kingres.internal_av_validate(p_reports jsonb, p_wt_us bigint)
    RETURNS text
    AS 'MODULE_PATHNAME', 'kingres_internal_av_validate'
    LANGUAGE C STRICT
    SET search_path = pg_catalog, kingres, pg_temp;

-- Nobody but superusers (and the service role of kingresd, a superuser) calls any of these (design 12.1).
REVOKE ALL ON FUNCTION kingres.mono_us(), kingres.av_boot_id(), kingres.av_uptime_us(),
    kingres.internal_av_settings_hash(boolean, bigint, bigint, bigint, text), kingres.internal_av_setting(text), kingres.internal_av_group(),
    kingres.internal_av_gap(text), kingres.av_node_status(), kingres.av_metrics(), kingres.av_prepared(bigint), kingres.av_set_mode(text, text),
    kingres.av_set_window_action(text), kingres.av_set_kill(boolean), kingres.av_set_ready(boolean, text), kingres.av_reset_ready(),
    kingres.av_push_cluster(boolean, text, bigint, text), kingres.internal_av_counter(int), kingres.internal_av_young(), kingres.internal_av_clock_anomaly(),
    kingres.internal_av_last_overrun_age_ms(), kingres.internal_av_last_prepare_us(), kingres.internal_av_horizon(), kingres.internal_gid_parts(text),
    kingres.internal_gid_dtx_id(text), kingres.internal_av_session_ok(), kingres.internal_av_confirm(text[]), kingres.internal_av_cap_mark(), kingres.internal_av_gc(), kingres.internal_xid8(xid), kingres.internal_av_latest(xid8, int), kingres.internal_av_record_check(text, text), kingres.internal_av_validate(jsonb, bigint)
    FROM PUBLIC;

-- An update of the extension is a gap (seams document 4, rule 9): the group of this node is not ready until kingresd has restored it.  A downgrade script
-- must do the same.
SELECT kingres.internal_av_gap('extension changed');
