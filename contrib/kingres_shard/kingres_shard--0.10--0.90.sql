-- SPDX-License-Identifier: AGPL-3.0-only
-- Portions Copyright (c) 2026, RooyeKhat Media Co
--
-- kingres_shard--0.10--0.90.sql
--   Upgrade of the kingres_shard extension from version 0.10 to 0.90 (a placeholder number: phase 8 takes the next free version of the extension at its own
--   merge, owner decision R-INT-1, and this file, kingres_shard--0.90.sql and the control file are renamed then): atomic visibility of distributed
--   transactions, increment P8-1 part 1 (design/phase8-atomic-visibility.md, design/phase8-av-seams.md): the tables dtx_member, av_state, av_cluster and
--   dtx_incident, the clock, the settings hash and the eight functions that kingresd calls.  The recording itself is not built: the only mode is off.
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

-- Transactions with a part lost after an asynchronous failover (design 3.3, 7.1): ignored by validation, counted, shown.  Nothing writes it yet.
CREATE TABLE kingres.dtx_incident (
    dtx_id   text        NOT NULL,
    found_at timestamptz NOT NULL DEFAULT pg_catalog.now(),
    detail   text        NOT NULL DEFAULT '',
    CONSTRAINT dtx_incident_pkey PRIMARY KEY (dtx_id)
);
COMMENT ON TABLE kingres.dtx_incident IS
    'Atomic visibility: distributed transactions with a part that a failover lost; the stated exception of the guarantee';

REVOKE ALL ON kingres.dtx_member, kingres.av_state, kingres.av_cluster, kingres.dtx_incident FROM PUBLIC;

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
               (pg_catalog.extract(epoch FROM pg_catalog.clock_timestamp() OPERATOR(pg_catalog.-) p.prepared) OPERATOR(pg_catalog.*) 1000)::pg_catalog.int8 AS age_ms
          FROM pg_catalog.pg_prepared_xacts p
         WHERE kingres.internal_gid_class(p.gid) OPERATOR(pg_catalog.=) 'tagged') a
 WHERE a.age_ms OPERATOR(pg_catalog.>) min_age_ms
 ORDER BY a.gid;
$$;

-- The status of this node (seams document 2.1): one row, on any node.  recording is whether member rows are written for this database; in this version
-- never.  young counts from the start of the instance only (the promotion and the clock watch are not built); clock_anomaly, last_overrun_age_ms and
-- decided_pending_age_ms are not measured yet (false, NULL, NULL).
CREATE FUNCTION kingres.av_node_status()
    RETURNS TABLE (version text, mode text, scope text, recording boolean, kill boolean, window_action text, dtx_window_ms bigint, av_slop_ms bigint,
                   dtx_member_retention_ms bigint, settings_hash text, group_ready boolean, ready_age_ms bigint, group_note text, cluster_ready boolean,
                   expected_hash text, catalog_version bigint, young boolean, clock_anomaly boolean, last_overrun_age_ms bigint,
                   oldest_prepared_age_ms bigint, member_rows bigint, decided_pending_age_ms bigint, incident_rows bigint)
    LANGUAGE sql VOLATILE SECURITY DEFINER
    SET search_path = pg_catalog, kingres, pg_temp
    AS $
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
       kingres.av_uptime_us() OPERATOR(pg_catalog.<) (((2 OPERATOR(pg_catalog.*) (w.ms OPERATOR(pg_catalog.+) sl.ms)) OPERATOR(pg_catalog.+) w.ms) OPERATOR(pg_catalog.*) 1000),
       false,
       NULL::pg_catalog.int8,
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

-- The counters and gauges of this node (seams document 2.2): only what is measured in this version, the number of member rows.  Rows with other names are
-- ignored by kingresd, so the counters are added when the reader and the recording exist.
CREATE FUNCTION kingres.av_metrics()
    RETURNS TABLE (name text, labels jsonb, value double precision)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT 'dtx_member_rows'::pg_catalog.text, '{}'::pg_catalog.jsonb, (SELECT pg_catalog.count(*) FROM kingres.dtx_member)::pg_catalog.float8;
$$;

-- The mode and the scope of this database (seams document 2.4).  In this version only "off" is accepted: the recording is not built, and a node must not
-- say that it records.  A change between "off" and another mode is a gap (the code is here for the version that records).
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
    IF p_mode OPERATOR(pg_catalog.<>) 'off' THEN
        RAISE EXCEPTION 'atomic visibility cannot be switched on in this version of kingres_shard'
            USING ERRCODE = 'feature_not_supported',
                  DETAIL = 'The recording of the participants of a distributed transaction is not built yet (phase 8, increment P8-1), so the only mode is off.';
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
         WHERE NOT s.ready;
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

-- Nobody but superusers (and the service role of kingresd, a superuser) calls any of these (design 12.1).
REVOKE ALL ON FUNCTION kingres.mono_us(), kingres.av_boot_id(), kingres.av_uptime_us(),
    kingres.internal_av_settings_hash(boolean, bigint, bigint, bigint, text), kingres.internal_av_setting(text), kingres.internal_av_group(),
    kingres.internal_av_gap(text), kingres.av_node_status(), kingres.av_metrics(), kingres.av_prepared(bigint), kingres.av_set_mode(text, text),
    kingres.av_set_window_action(text), kingres.av_set_kill(boolean), kingres.av_set_ready(boolean, text), kingres.av_reset_ready(),
    kingres.av_push_cluster(boolean, text, bigint, text) FROM PUBLIC;

-- An update of the extension is a gap (seams document 4, rule 9): the group of this node is not ready until kingresd has restored it.  A downgrade script
-- must do the same.
SELECT kingres.internal_av_gap('extension changed');
