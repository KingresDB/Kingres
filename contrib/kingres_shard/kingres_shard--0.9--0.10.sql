-- SPDX-License-Identifier: AGPL-3.0-only
-- Portions Copyright (c) 2026, RooyeKhat Media Co
--
-- kingres_shard--0.9--0.10.sql
--   Upgrade of the kingres_shard extension from version 0.9 to 0.10: management of third-party extensions
--   (phase 15, design/extension-management-phase15.md, ADR 0029; increments 1, 2 and 3b).  The registry is compiled
--   into the library, CREATE / ALTER / DROP EXTENSION of a listed extension is made on every node in one
--   transaction, kingres.extension_registry records what is installed, and an extension can lock KingresDB
--   features in a database (kingres.feature_set).  The result is identical to installing kingres_shard--0.10.sql
--   (the "upgrade" regression test compares the two).  kingres_shard--0.10.sql is the 0.9 install script with this
--   script appended; regenerate it with mk-install-script.sh when this file changes.

\echo Use "ALTER EXTENSION kingres_shard UPDATE TO '0.10'" to load this file. \quit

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

-- internal_check_node_versions(): asks for 0.10.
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
        IF v IS DISTINCT FROM '0.10' THEN
            RAISE EXCEPTION 'node % (%:%) has kingres_shard %, a bucket move needs 0.10 on every node',
                n.node_id, n.host, n.port, COALESCE(NULLIF(v, ''), '(not installed)')
                USING ERRCODE = 'object_not_in_prerequisite_state',
                      HINT = 'Run ALTER EXTENSION kingres_shard UPDATE on that node, after the new library is loaded there.';
        END IF;
    END LOOP;
END;
$$;

-- ---------------------------------------------------------------------------
-- The registry (phase 15): compiled into the library, read here
-- ---------------------------------------------------------------------------

-- The revision of the compiled registry; kingresd embeds the same file and compares the two.
CREATE FUNCTION kingres.extension_registry_version()
    RETURNS text
    AS 'MODULE_PATHNAME', 'kingres_extension_registry_version'
    LANGUAGE C STABLE
    SET search_path = pg_catalog, kingres, pg_temp;

-- The entries of the compiled registry as one jsonb array (the fixtures that the developer setting names are in it too).
CREATE FUNCTION kingres.internal_registry()
    RETURNS jsonb
    AS 'MODULE_PATHNAME', 'kingres_internal_registry'
    LANGUAGE C STABLE
    SET search_path = pg_catalog, kingres, pg_temp;

-- True in a session that another node of the cluster opened: it never checks or propagates what the origin has done.
CREATE FUNCTION kingres.internal_session_forwarded()
    RETURNS bool
    AS 'MODULE_PATHNAME', 'kingres_internal_session_forwarded'
    LANGUAGE C STABLE
    SET search_path = pg_catalog, kingres, pg_temp;

-- Makes the other primaries do what this node has done to an extension ('create', 'update' or 'drop'), in the
-- transaction of the caller; the answer is the number of nodes that were changed.  See ext_manage.c.
CREATE FUNCTION kingres.internal_ext_apply(op text, name text)
    RETURNS int
    AS 'MODULE_PATHNAME', 'kingres_internal_ext_apply'
    LANGUAGE C
    SET search_path = pg_catalog, kingres, pg_temp;

-- The feature lock: shared for the actions that use a feature, exclusive for the operations that change what an extension locks.  p_fresh says that the caller reads
-- data after the lock: a transaction with one snapshot (REPEATABLE READ, SERIALIZABLE) cannot, and is refused (25001).  A lock on an object of
-- the extension, never an advisory lock (any login could take that key); the wait is bounded by kingres_shard.feature_lock_timeout.  See ext_manage.c.
CREATE FUNCTION kingres.internal_feature_lock(p_exclusive bool, p_fresh bool)
    RETURNS void
    AS 'MODULE_PATHNAME', 'kingres_internal_feature_lock'
    LANGUAGE C
    SET search_path = pg_catalog, kingres, pg_temp;

-- The entry of the registry for one extension name, or NULL.
CREATE FUNCTION kingres.internal_registry_entry(p_name text)
    RETURNS jsonb
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT e.entry
  FROM pg_catalog.jsonb_array_elements(kingres.internal_registry()) AS e(entry)
 WHERE (e.entry OPERATOR(pg_catalog.->>) 'name') OPERATOR(pg_catalog.=) p_name
 LIMIT 1;
$$;

-- The refused entry that refuses a name, by its own name or by a pattern of alsoRefuses (an exact name, or a prefix with a trailing *), or NULL.
CREATE FUNCTION kingres.internal_registry_refusing(p_name text)
    RETURNS jsonb
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT e.entry
  FROM pg_catalog.jsonb_array_elements(kingres.internal_registry()) AS e(entry)
 WHERE (e.entry OPERATOR(pg_catalog.->>) 'status') OPERATOR(pg_catalog.=) 'refused'
   AND ((e.entry OPERATOR(pg_catalog.->>) 'name') OPERATOR(pg_catalog.=) p_name
        OR EXISTS (SELECT 1
                     FROM pg_catalog.jsonb_array_elements_text(e.entry OPERATOR(pg_catalog.->) 'alsoRefuses') AS a(pat)
                    WHERE a.pat OPERATOR(pg_catalog.=) p_name
                       OR (pg_catalog.right(a.pat, 1) OPERATOR(pg_catalog.=) '*'
                           AND pg_catalog.left(p_name, pg_catalog.length(a.pat) OPERATOR(pg_catalog.-) 1) OPERATOR(pg_catalog.=) pg_catalog.left(a.pat, pg_catalog.length(a.pat) OPERATOR(pg_catalog.-) 1))))
 ORDER BY e.entry OPERATOR(pg_catalog.->>) 'name'
 LIMIT 1;
$$;

-- The registry as a user sees it.
CREATE VIEW kingres.supported_extensions AS
SELECT e.entry OPERATOR(pg_catalog.->>) 'name' AS name,
       e.entry OPERATOR(pg_catalog.->>) 'status' AS status,
       e.entry OPERATOR(pg_catalog.->>) 'placement' AS placement,
       (e.entry OPERATOR(pg_catalog.->>) 'testedVersion') AS tested_version,
       (SELECT pg_catalog.string_agg(v.value, ', ' ORDER BY v.ord)
          FROM pg_catalog.jsonb_array_elements(e.entry OPERATOR(pg_catalog.->) 'versions') AS m(item),
               LATERAL pg_catalog.jsonb_array_elements_text(m.item OPERATOR(pg_catalog.->) 'versions') WITH ORDINALITY AS v(value, ord)
         WHERE (m.item OPERATOR(pg_catalog.->>) 'major')::pg_catalog.int4 OPERATOR(pg_catalog.=)
               (pg_catalog.current_setting('server_version_num')::pg_catalog.int4 OPERATOR(pg_catalog./) 10000)) AS versions,
       (e.entry OPERATOR(pg_catalog.->>) 'reason') AS reason,
       (e.entry OPERATOR(pg_catalog.->>) 'overlaps') AS overlaps_with,
       (SELECT pg_catalog.string_agg(l.value, ',') FROM pg_catalog.jsonb_array_elements_text(e.entry OPERATOR(pg_catalog.->) 'locks') AS l(value)) AS locks,
       (SELECT pg_catalog.string_agg(l.value, ',') FROM pg_catalog.jsonb_array_elements_text(e.entry OPERATOR(pg_catalog.->) 'needsFree') AS l(value)) AS needs_free
  FROM pg_catalog.jsonb_array_elements(kingres.internal_registry()) AS e(entry);

GRANT SELECT ON kingres.supported_extensions TO PUBLIC;

COMMENT ON VIEW kingres.supported_extensions IS
    'The registry of the extensions that can be switched on (compiled into the library); a refused entry has the reason';

-- ---------------------------------------------------------------------------
-- What is installed: kingres.extension_registry
-- ---------------------------------------------------------------------------

-- One row per extension of the database that is not one of KingresDB's own: managed (listed, the same on every node), unmanaged (made on one node
-- only, or not listed), partial (an operation left a node behind) or pending-removal.  Every node has its own copy; the operations write them in the
-- same transaction as the extension DDL.  The rows are written by kingres.internal_ext_sync() only.
CREATE TABLE kingres.extension_registry (
    name         pg_catalog.name        NOT NULL,
    version      pg_catalog.text        NOT NULL,
    schema_name  pg_catalog.name        NOT NULL,
    state        pg_catalog.text        NOT NULL,
    locks        pg_catalog.text[]      NOT NULL DEFAULT '{}',
    lock_reason  pg_catalog.text,
    installed_at pg_catalog.timestamptz NOT NULL DEFAULT pg_catalog.clock_timestamp(),
    installed_by pg_catalog.name        NOT NULL DEFAULT current_user,
    CONSTRAINT extension_registry_pkey PRIMARY KEY (name),
    CONSTRAINT extension_registry_state_check CHECK (state IN ('managed', 'unmanaged', 'partial', 'pending-removal'))
);
REVOKE ALL ON kingres.extension_registry FROM PUBLIC;
GRANT SELECT ON kingres.extension_registry TO PUBLIC;

COMMENT ON TABLE kingres.extension_registry IS
    'The extensions of this database that KingresDB does not own, and what each one locks; one copy per node, written in the transaction of the extension DDL';

-- The extensions of KingresDB itself are not recorded: they have their own install paths.
CREATE FUNCTION kingres.internal_ext_is_own(p_name text)
    RETURNS bool
    LANGUAGE sql IMMUTABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT p_name OPERATOR(pg_catalog.=) ANY (ARRAY['kingres_shard', 'kingres_columnar', 'kingres_ledger', 'kingres_timepart', 'kingres_sketch']);
$$;

-- Makes the row of one extension say what this node has: the row of an extension that exists is written (managed when the registry lists it and its version),
-- the row of one that does not exist is removed.  It reads pg_extension and the compiled registry only, so a caller cannot make it write anything else;
-- that is why it is SECURITY DEFINER (the role that runs CREATE EXTENSION of a trusted extension has no privilege on the table).
CREATE FUNCTION kingres.internal_ext_sync(p_name text)
    RETURNS void
    LANGUAGE plpgsql
    SECURITY DEFINER
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_ext     pg_catalog.record;
    v_entry   pg_catalog.jsonb;
    v_state   pg_catalog.text := 'unmanaged';
    v_locks   pg_catalog.text[] := '{}';
    v_old     pg_catalog.text;
    v_reason  pg_catalog.text;
    v_major   pg_catalog.int4 := pg_catalog.current_setting('server_version_num')::pg_catalog.int4 OPERATOR(pg_catalog./) 10000;
BEGIN
    IF kingres.internal_ext_is_own(p_name) THEN
        RETURN;
    END IF;
    -- a row that an operation left behind (partial) or is removing (pending-removal) is for the recovery of that operation: a caller that is not a superuser does not
    -- make it say managed again (review L5)
    SELECT x.state INTO v_old FROM kingres.extension_registry x WHERE x.name OPERATOR(pg_catalog.=) p_name;
    IF v_old OPERATOR(pg_catalog.=) ANY (ARRAY['partial', 'pending-removal'])
       AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles r WHERE r.rolsuper AND pg_catalog.pg_has_role(session_user, r.oid, 'SET')) THEN
        RETURN;
    END IF;
    SELECT e.extversion, n.nspname INTO v_ext
      FROM pg_catalog.pg_extension e JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) e.extnamespace
     WHERE e.extname OPERATOR(pg_catalog.=) p_name;
    IF NOT FOUND THEN
        DELETE FROM kingres.extension_registry r WHERE r.name OPERATOR(pg_catalog.=) p_name;
        RETURN;
    END IF;
    v_entry := kingres.internal_registry_entry(p_name);
    IF v_entry IS NOT NULL AND (v_entry OPERATOR(pg_catalog.->>) 'status') OPERATOR(pg_catalog.<>) 'refused'
       AND EXISTS (SELECT 1
                     FROM pg_catalog.jsonb_array_elements(v_entry OPERATOR(pg_catalog.->) 'versions') m(item)
                    WHERE (m.item OPERATOR(pg_catalog.->>) 'major')::pg_catalog.int4 OPERATOR(pg_catalog.=) v_major
                      AND (m.item OPERATOR(pg_catalog.->) 'versions') OPERATOR(pg_catalog.?) v_ext.extversion) THEN
        v_state := 'managed';
        SELECT COALESCE(pg_catalog.array_agg(l.value), '{}') INTO v_locks
          FROM pg_catalog.jsonb_array_elements_text(v_entry OPERATOR(pg_catalog.->) 'locks') l(value);
        IF pg_catalog.cardinality(v_locks) OPERATOR(pg_catalog.>) 0 THEN
            v_reason := pg_catalog.format('extension %s conflicts with %s', p_name, pg_catalog.array_to_string(v_locks, ', '));
        END IF;
    END IF;
    INSERT INTO kingres.extension_registry AS r (name, version, schema_name, state, locks, lock_reason, installed_by)
    VALUES (p_name, v_ext.extversion, v_ext.nspname, v_state, v_locks, v_reason, session_user)
    ON CONFLICT (name) DO UPDATE
       SET version = EXCLUDED.version, schema_name = EXCLUDED.schema_name, state = EXCLUDED.state,
           locks = EXCLUDED.locks, lock_reason = EXCLUDED.lock_reason;
END;
$$;
REVOKE ALL ON FUNCTION kingres.internal_ext_sync(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION kingres.internal_ext_sync(text) TO PUBLIC;

-- What depends on an extension on this node: a column, index, default, view, function, trigger, constraint or type that uses a member of the extension
-- and is not itself a member.  {"n": count, "objects": [at most 50 names]}.
CREATE FUNCTION kingres.internal_ext_dependents(p_name text)
    RETURNS jsonb
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT pg_catalog.jsonb_build_object('n', pg_catalog.count(*),
                                     'objects', COALESCE((pg_catalog.array_agg(y.n ORDER BY y.n))[1:50], '{}'::pg_catalog.text[]))
  FROM (SELECT DISTINCT pg_catalog.pg_describe_object(d.classid, d.objid, d.objsubid) AS n
          FROM pg_catalog.pg_depend d JOIN pg_catalog.pg_extension e ON e.extname OPERATOR(pg_catalog.=) p_name
         WHERE d.deptype OPERATOR(pg_catalog.=) 'n'
           AND d.classid OPERATOR(pg_catalog.=) ANY (ARRAY['pg_catalog.pg_class'::pg_catalog.regclass, 'pg_catalog.pg_attrdef'::pg_catalog.regclass,
                'pg_catalog.pg_proc'::pg_catalog.regclass, 'pg_catalog.pg_trigger'::pg_catalog.regclass, 'pg_catalog.pg_type'::pg_catalog.regclass,
                'pg_catalog.pg_constraint'::pg_catalog.regclass, 'pg_catalog.pg_rewrite'::pg_catalog.regclass])
           AND EXISTS (SELECT 1 FROM pg_catalog.pg_depend m
                        WHERE m.refclassid OPERATOR(pg_catalog.=) 'pg_catalog.pg_extension'::pg_catalog.regclass AND m.refobjid OPERATOR(pg_catalog.=) e.oid
                          AND m.deptype OPERATOR(pg_catalog.=) 'e' AND m.classid OPERATOR(pg_catalog.=) d.refclassid AND m.objid OPERATOR(pg_catalog.=) d.refobjid)
           AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend x
                            WHERE x.classid OPERATOR(pg_catalog.=) d.classid AND x.objid OPERATOR(pg_catalog.=) d.objid
                              AND x.refclassid OPERATOR(pg_catalog.=) 'pg_catalog.pg_extension'::pg_catalog.regclass
                              AND x.refobjid OPERATOR(pg_catalog.=) e.oid AND x.deptype OPERATOR(pg_catalog.=) 'e')
           -- the rule of a view, the trigger, the default and the constraint of a table that is a member belong to that member
           AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend x
                            WHERE x.classid OPERATOR(pg_catalog.=) 'pg_catalog.pg_class'::pg_catalog.regclass
                              AND x.objid OPERATOR(pg_catalog.=) CASE d.classid
                                    WHEN 'pg_catalog.pg_rewrite'::pg_catalog.regclass THEN (SELECT w.ev_class FROM pg_catalog.pg_rewrite w WHERE w.oid OPERATOR(pg_catalog.=) d.objid)
                                    WHEN 'pg_catalog.pg_trigger'::pg_catalog.regclass THEN (SELECT w.tgrelid FROM pg_catalog.pg_trigger w WHERE w.oid OPERATOR(pg_catalog.=) d.objid)
                                    WHEN 'pg_catalog.pg_attrdef'::pg_catalog.regclass THEN (SELECT w.adrelid FROM pg_catalog.pg_attrdef w WHERE w.oid OPERATOR(pg_catalog.=) d.objid)
                                    WHEN 'pg_catalog.pg_constraint'::pg_catalog.regclass THEN (SELECT w.conrelid FROM pg_catalog.pg_constraint w WHERE w.oid OPERATOR(pg_catalog.=) d.objid)
                                  END
                              AND x.refclassid OPERATOR(pg_catalog.=) 'pg_catalog.pg_extension'::pg_catalog.regclass
                              AND x.refobjid OPERATOR(pg_catalog.=) e.oid AND x.deptype OPERATOR(pg_catalog.=) 'e')
           -- the check constraint of a domain that is a member belongs to that domain (earthdistance has one: on_surface)
           AND NOT (d.classid OPERATOR(pg_catalog.=) 'pg_catalog.pg_constraint'::pg_catalog.regclass
                    AND EXISTS (SELECT 1 FROM pg_catalog.pg_constraint c JOIN pg_catalog.pg_depend x ON x.classid OPERATOR(pg_catalog.=) 'pg_catalog.pg_type'::pg_catalog.regclass
                                                                                                      AND x.objid OPERATOR(pg_catalog.=) c.contypid
                                 WHERE c.oid OPERATOR(pg_catalog.=) d.objid AND c.contypid OPERATOR(pg_catalog.<>) 0
                                   AND x.refclassid OPERATOR(pg_catalog.=) 'pg_catalog.pg_extension'::pg_catalog.regclass
                                   AND x.refobjid OPERATOR(pg_catalog.=) e.oid AND x.deptype OPERATOR(pg_catalog.=) 'e'))) y;
$$;

-- ---------------------------------------------------------------------------
-- The features of a database (design, "Feature sets and mutual locks")
-- ---------------------------------------------------------------------------

CREATE FUNCTION kingres.internal_feature_names()
    RETURNS text[]
    LANGUAGE sql IMMUTABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT ARRAY['sharding', 'moves', 'timepart', 'columnar', 'ledger', 'sketch', 'pushdown']::pg_catalog.text[];
$$;

-- Is the relation kingres.<p_rel> a member of the extension p_ext, in the schema kingres?  The answer is its oid or NULL: a relation of that name that
-- something else made is not trusted.
CREATE FUNCTION kingres.internal_member_relation(p_rel text, p_ext text)
    RETURNS pg_catalog.oid
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT c.oid
  FROM pg_catalog.pg_class c
  JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) c.relnamespace AND n.nspname OPERATOR(pg_catalog.=) 'kingres'
  JOIN pg_catalog.pg_depend d ON d.classid OPERATOR(pg_catalog.=) 'pg_catalog.pg_class'::pg_catalog.regclass AND d.objid OPERATOR(pg_catalog.=) c.oid
                             AND d.deptype OPERATOR(pg_catalog.=) 'e'
  JOIN pg_catalog.pg_extension e ON e.oid OPERATOR(pg_catalog.=) d.refobjid AND d.refclassid OPERATOR(pg_catalog.=) 'pg_catalog.pg_extension'::pg_catalog.regclass
                                AND e.extname OPERATOR(pg_catalog.=) p_ext
 WHERE c.relname OPERATOR(pg_catalog.=) p_rel;
$$;

-- How much a database uses a feature, read from the catalogues each time: the count and at most 20 names.
CREATE FUNCTION kingres.internal_feature_use(p_feature text, OUT in_use_count int8, OUT in_use_objects text[])
    LANGUAGE plpgsql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
BEGIN
    in_use_count := 0;
    in_use_objects := '{}';
    IF p_feature OPERATOR(pg_catalog.=) 'sharding' THEN
        SELECT pg_catalog.count(*), COALESCE((pg_catalog.array_agg(x.n ORDER BY x.n))[1:20], '{}') INTO in_use_count, in_use_objects
          FROM (SELECT (SELECT cn.nspname OPERATOR(pg_catalog.||) '.' OPERATOR(pg_catalog.||) c.relname
                          FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace cn ON cn.oid OPERATOR(pg_catalog.=) c.relnamespace
                         WHERE c.oid OPERATOR(pg_catalog.=) t.relid::pg_catalog.oid) AS n
                  FROM kingres.dist_table t
                UNION ALL
                SELECT 'schema ' OPERATOR(pg_catalog.||) s.nsp::pg_catalog.text FROM kingres.dist_schema s) x;
    ELSIF p_feature OPERATOR(pg_catalog.=) 'moves' THEN
        SELECT pg_catalog.count(*), COALESCE((pg_catalog.array_agg(x.n ORDER BY x.n))[1:20], '{}') INTO in_use_count, in_use_objects
          FROM (SELECT 'colocation ' OPERATOR(pg_catalog.||) m.colocation_id OPERATOR(pg_catalog.||) ' bucket ' OPERATOR(pg_catalog.||) m.bucket AS n
                  FROM kingres.bucket_move m
                 WHERE m.phase OPERATOR(pg_catalog.=) ANY (ARRAY['preparing', 'copying', 'catching_up', 'switching', 'cleaning'])) x;
    ELSIF p_feature OPERATOR(pg_catalog.=) 'timepart' THEN
        IF kingres.internal_member_relation('timepart_policy', 'kingres_timepart') IS NOT NULL THEN
            EXECUTE 'SELECT pg_catalog.count(*), COALESCE((pg_catalog.array_agg(x.n ORDER BY x.n))[1:20], ''{}'') FROM '
                    '(SELECT p.schema_name OPERATOR(pg_catalog.||) ''.'' OPERATOR(pg_catalog.||) p.table_name AS n FROM kingres.timepart_policy p) x'
               INTO in_use_count, in_use_objects;
        END IF;
    ELSIF p_feature OPERATOR(pg_catalog.=) 'columnar' THEN
        SELECT pg_catalog.count(*), COALESCE((pg_catalog.array_agg(x.n ORDER BY x.n))[1:20], '{}') INTO in_use_count, in_use_objects
          FROM (SELECT cn.nspname OPERATOR(pg_catalog.||) '.' OPERATOR(pg_catalog.||) c.relname AS n
                  FROM pg_catalog.pg_class c
                  JOIN pg_catalog.pg_namespace cn ON cn.oid OPERATOR(pg_catalog.=) c.relnamespace
                  JOIN pg_catalog.pg_am a ON a.oid OPERATOR(pg_catalog.=) c.relam
                 WHERE a.amname OPERATOR(pg_catalog.=) 'columnar' AND c.relkind OPERATOR(pg_catalog.=) ANY (ARRAY['r', 'm', 'p'])) x;
    ELSIF p_feature OPERATOR(pg_catalog.=) 'ledger' THEN
        IF kingres.internal_member_relation('ledger_table', 'kingres_ledger') IS NOT NULL THEN
            EXECUTE 'SELECT pg_catalog.count(*), COALESCE((pg_catalog.array_agg(x.n ORDER BY x.n))[1:20], ''{}'') FROM '
                    '(SELECT (SELECT cn.nspname OPERATOR(pg_catalog.||) ''.'' OPERATOR(pg_catalog.||) c.relname FROM pg_catalog.pg_class c '
                    'JOIN pg_catalog.pg_namespace cn ON cn.oid OPERATOR(pg_catalog.=) c.relnamespace WHERE c.oid OPERATOR(pg_catalog.=) l.relid::pg_catalog.oid) AS n '
                    'FROM kingres.ledger_table l) x'
               INTO in_use_count, in_use_objects;
        END IF;
    ELSIF p_feature OPERATOR(pg_catalog.=) 'sketch' THEN
        IF EXISTS (SELECT 1 FROM pg_catalog.pg_extension e WHERE e.extname OPERATOR(pg_catalog.=) 'kingres_sketch')
           AND (COALESCE(pg_catalog.current_setting('kingres_shard.count_distinct_mode', true), 'exact') OPERATOR(pg_catalog.=) 'approximate'
                OR EXISTS (SELECT 1
                             FROM pg_catalog.pg_db_role_setting s, pg_catalog.pg_database d, LATERAL pg_catalog.unnest(s.setconfig) c
                            WHERE d.datname OPERATOR(pg_catalog.=) pg_catalog.current_database()
                              AND s.setdatabase OPERATOR(pg_catalog.=) ANY (ARRAY[0::pg_catalog.oid, d.oid])
                              AND c OPERATOR(pg_catalog.=) 'kingres_shard.count_distinct_mode=approximate')) THEN
            in_use_count := 1;
            in_use_objects := ARRAY['kingres_shard.count_distinct_mode = approximate'];
        END IF;
    ELSIF p_feature OPERATOR(pg_catalog.=) 'pushdown' THEN
        IF EXISTS (SELECT 1 FROM pg_catalog.pg_extension e WHERE e.extname OPERATOR(pg_catalog.=) 'kingres_sketch')
           AND COALESCE(pg_catalog.current_setting('kingres_shard.shippable_extensions', true), 'all') OPERATOR(pg_catalog.<>) 'none' THEN
            in_use_count := 1;
            in_use_objects := ARRAY['kingres_sketch'];
        END IF;
    ELSE
        RAISE EXCEPTION 'unknown feature "%"', p_feature USING ERRCODE = 'invalid_parameter_value',
            HINT = 'The features are sharding, moves, timepart, columnar, ledger, sketch and pushdown.';
    END IF;
END;
$$;

-- The extension that locks a feature in this database, or NULL.
CREATE FUNCTION kingres.feature_locked(p_feature text)
    RETURNS text
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT r.name::pg_catalog.text
  FROM kingres.extension_registry r
 WHERE r.state OPERATOR(pg_catalog.=) 'managed' AND p_feature OPERATOR(pg_catalog.=) ANY (r.locks)
 ORDER BY r.name
 LIMIT 1;
$$;

CREATE FUNCTION kingres.feature_in_use(p_feature text)
    RETURNS bool
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT u.in_use_count OPERATOR(pg_catalog.>) 0 FROM kingres.internal_feature_use(p_feature) u;
$$;

-- One row per feature: free, in_use, or locked by an extension.
CREATE VIEW kingres.feature_set AS
SELECT f.feature,
       CASE WHEN kingres.feature_locked(f.feature) IS NOT NULL THEN 'locked'
            WHEN u.in_use_count OPERATOR(pg_catalog.>) 0 THEN 'in_use'
            ELSE 'free' END AS state,
       u.in_use_count,
       u.in_use_objects,
       kingres.feature_locked(f.feature) AS locked_by,
       (SELECT r.lock_reason FROM kingres.extension_registry r WHERE r.name::pg_catalog.text OPERATOR(pg_catalog.=) kingres.feature_locked(f.feature)) AS lock_reason
  FROM pg_catalog.unnest(kingres.internal_feature_names()) AS f(feature)
  CROSS JOIN LATERAL kingres.internal_feature_use(f.feature) AS u;

GRANT SELECT ON kingres.feature_set TO PUBLIC;

COMMENT ON VIEW kingres.feature_set IS
    'The features of this database (sharding, moves, timepart, columnar, ledger, sketch, pushdown): free, in use, or locked by an extension';

-- The guard at the entry point of a KingresDB action that uses a feature: the share side of the lock that a switch-on takes exclusively, so that an
-- action that runs while an extension is being switched on waits for it and then sees the lock; KE007 when an extension locks the feature.
CREATE FUNCTION kingres.internal_feature_guard(p_feature text)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_by     pg_catalog.text;
    v_reason pg_catalog.text;
BEGIN
    PERFORM kingres.internal_feature_lock(false, true);
    v_by := kingres.feature_locked(p_feature);
    IF v_by IS NOT NULL THEN
        SELECT r.lock_reason INTO v_reason FROM kingres.extension_registry r WHERE r.name::pg_catalog.text OPERATOR(pg_catalog.=) v_by;
        RAISE EXCEPTION 'feature % is locked in this database by extension %', p_feature, v_by
            USING ERRCODE = 'KE007', DETAIL = v_reason,
                  HINT = pg_catalog.format('Switch %s off first (kingres.switch_extension_off(%L)).', v_by, v_by);
    END IF;
END;
$$;

-- The guard is reached through the entry points (kingres_guarded_entry, which needs no privilege on it) and not by a role: a role that called it would hold the
-- shared feature lock for as long as its transaction lasts.
REVOKE ALL ON FUNCTION kingres.internal_feature_guard(text) FROM PUBLIC;

-- ---------------------------------------------------------------------------
-- The event triggers: the other nodes follow, the record is written, the features lock.  The check that has to run before any code of the
-- extension is in the ProcessUtility hook (ext_manage.c).
-- ---------------------------------------------------------------------------

-- ddl_command_end of CREATE EXTENSION and ALTER EXTENSION: for each extension that the command made or changed, and each extension that a
-- CASCADE made for it on the way (the command lists the first only), in the transaction of the statement and the one that others require
-- first: the version check, the needs-free check (KE006) for a new extension, the other nodes (kingres.internal_ext_apply), then the record.
-- A refusal rolls the statement back.
CREATE FUNCTION kingres.extension_ddl_end()
    RETURNS event_trigger
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_todo   pg_catalog.text[];
    v_cur    pg_catalog.text;
    r        pg_catalog.record;
    v_row    pg_catalog.record;
    v_entry  pg_catalog.jsonb;
    v_f      pg_catalog.text;
    v_use    pg_catalog.record;
    v_ref    pg_catalog.jsonb;
    v_who    pg_catalog.text;
    v_major  pg_catalog.int4 := pg_catalog.current_setting('server_version_num')::pg_catalog.int4 OPERATOR(pg_catalog./) 10000;
BEGIN
    IF kingres.internal_session_forwarded() THEN
        RETURN;
    END IF;
    WITH RECURSIVE s(oid) AS (
        SELECT c.objid
          FROM pg_catalog.pg_event_trigger_ddl_commands() c
         WHERE c.classid OPERATOR(pg_catalog.=) 'pg_catalog.pg_extension'::pg_catalog.regclass
           AND NOT c.in_extension     -- an ALTER EXTENSION ... ADD/DROP inside the script of an extension is not a change of the extension
      UNION
        SELECT d.refobjid
          FROM s
          JOIN pg_catalog.pg_depend d ON d.classid OPERATOR(pg_catalog.=) 'pg_catalog.pg_extension'::pg_catalog.regclass AND d.objid OPERATOR(pg_catalog.=) s.oid
                                     AND d.refclassid OPERATOR(pg_catalog.=) 'pg_catalog.pg_extension'::pg_catalog.regclass
          JOIN pg_catalog.pg_extension q ON q.oid OPERATOR(pg_catalog.=) d.refobjid
         WHERE NOT EXISTS (SELECT 1 FROM kingres.extension_registry x WHERE x.name OPERATOR(pg_catalog.=) q.extname)
    )
    SELECT pg_catalog.array_agg(e.extname::pg_catalog.text ORDER BY e.extname) INTO v_todo
      FROM s JOIN pg_catalog.pg_extension e ON e.oid OPERATOR(pg_catalog.=) s.oid;
    WHILE v_todo IS NOT NULL AND pg_catalog.cardinality(v_todo) OPERATOR(pg_catalog.>) 0 LOOP
        -- the next one is an extension that requires none of those that are left
        SELECT n.name INTO v_cur
          FROM pg_catalog.unnest(v_todo) AS n(name)
         WHERE NOT EXISTS (SELECT 1
                             FROM pg_catalog.pg_depend d
                             JOIN pg_catalog.pg_extension a ON a.oid OPERATOR(pg_catalog.=) d.objid
                             JOIN pg_catalog.pg_extension b ON b.oid OPERATOR(pg_catalog.=) d.refobjid
                            WHERE d.classid OPERATOR(pg_catalog.=) 'pg_catalog.pg_extension'::pg_catalog.regclass
                              AND d.refclassid OPERATOR(pg_catalog.=) 'pg_catalog.pg_extension'::pg_catalog.regclass
                              AND a.extname OPERATOR(pg_catalog.=) n.name AND b.extname OPERATOR(pg_catalog.=) ANY (v_todo))
         ORDER BY n.name
         LIMIT 1;
        IF v_cur IS NULL THEN
            v_cur := v_todo[1];
        END IF;
        v_todo := pg_catalog.array_remove(v_todo, v_cur);
        SELECT e.extname::pg_catalog.text AS extname, e.extversion INTO r FROM pg_catalog.pg_extension e WHERE e.extname OPERATOR(pg_catalog.=) v_cur;
        IF kingres.internal_ext_is_own(r.extname) THEN
            CONTINUE;
        END IF;
        -- the schema that the extension really has (the one the control file fixes, the one of a CASCADE, the one of an update): the check of the statement saw only the one that it names
        SELECT kingres.internal_schema_open_holder(e.extnamespace) INTO v_who FROM pg_catalog.pg_extension e WHERE e.extname OPERATOR(pg_catalog.=) r.extname;
        IF v_who IS NOT NULL THEN
            RAISE EXCEPTION 'extension "%" cannot be made in schema "%": % (a role that is not a superuser can create objects in it)', r.extname,
                (SELECT n.nspname FROM pg_catalog.pg_extension e JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) e.extnamespace WHERE e.extname OPERATOR(pg_catalog.=) r.extname), v_who
                USING ERRCODE = 'KE005', HINT = 'Give the schema to a superuser and REVOKE CREATE ON SCHEMA from PUBLIC and from the roles that are not superusers.';
        END IF;
        v_entry := kingres.internal_registry_entry(r.extname);
        SELECT x.version, x.state INTO v_row FROM kingres.extension_registry x WHERE x.name OPERATOR(pg_catalog.=) r.extname;
        IF v_entry IS NULL THEN
            -- an extension that a CASCADE made for the listed one (the hook only sees the one that the statement names), or one that was there before the registry
            IF v_row.version IS NULL THEN
                v_ref := kingres.internal_registry_refusing(r.extname);
                IF v_ref IS NOT NULL THEN
                    RAISE EXCEPTION 'extension "%" is not supported: %', r.extname, v_ref OPERATOR(pg_catalog.->>) 'reason'
                        USING ERRCODE = 'KE002', DETAIL = pg_catalog.format('It overlaps %s of KingresDB.', v_ref OPERATOR(pg_catalog.->>) 'overlaps');
                END IF;
                IF NOT COALESCE(pg_catalog.current_setting('kingres_shard.allow_unlisted_extensions', true), 'off')::pg_catalog.bool THEN
                    RAISE EXCEPTION 'extension "%" is not in the list of supported extensions', r.extname
                        USING ERRCODE = 'KE001', DETAIL = 'It was made by CASCADE, as a requirement of another extension.', HINT = 'See SELECT * FROM kingres.supported_extensions.';
                END IF;
            END IF;
            PERFORM kingres.internal_ext_sync(r.extname);       -- allowed by kingres_shard.allow_unlisted_extensions, or there before the registry: this node only
            CONTINUE;
        END IF;
        IF (v_entry OPERATOR(pg_catalog.->>) 'status') OPERATOR(pg_catalog.=) 'refused' THEN
            RAISE EXCEPTION 'extension "%" is not supported: %', r.extname, v_entry OPERATOR(pg_catalog.->>) 'reason'
                USING ERRCODE = 'KE002', DETAIL = pg_catalog.format('It overlaps %s of KingresDB.', v_entry OPERATOR(pg_catalog.->>) 'overlaps');
        END IF;
        IF NOT EXISTS (SELECT 1
                         FROM pg_catalog.jsonb_array_elements(v_entry OPERATOR(pg_catalog.->) 'versions') m(item)
                        WHERE (m.item OPERATOR(pg_catalog.->>) 'major')::pg_catalog.int4 OPERATOR(pg_catalog.=) v_major
                          AND (m.item OPERATOR(pg_catalog.->) 'versions') OPERATOR(pg_catalog.?) r.extversion) THEN
            RAISE EXCEPTION 'version "%" of extension "%" is not in the registry for PostgreSQL %', r.extversion, r.extname, v_major
                USING ERRCODE = 'KE001', HINT = 'Create it with VERSION and a version that SELECT * FROM kingres.supported_extensions lists.';
        END IF;
        IF v_row.version IS NULL THEN
            -- an extension that locks features or needs some free is for a superuser, also when a CASCADE made it for another one (the hook sees the one that the statement names)
            IF COALESCE(pg_catalog.jsonb_array_length(v_entry OPERATOR(pg_catalog.->) 'locks'), 0) OPERATOR(pg_catalog.>) 0
               OR COALESCE(pg_catalog.jsonb_array_length(v_entry OPERATOR(pg_catalog.->) 'needsFree'), 0) OPERATOR(pg_catalog.>) 0 THEN
                PERFORM kingres.internal_require_superuser_for(pg_catalog.format('making extension %s, which locks or needs free features of the database,', r.extname));
            END IF;
            -- a new extension: the lock of the features is taken exclusively, and the features it needs free are free
            PERFORM kingres.internal_feature_lock(true, COALESCE(pg_catalog.jsonb_array_length(v_entry OPERATOR(pg_catalog.->) 'needsFree') OPERATOR(pg_catalog.>) 0, false));
            FOR v_f IN SELECT f.value FROM pg_catalog.jsonb_array_elements_text(v_entry OPERATOR(pg_catalog.->) 'needsFree') f(value) LOOP
                SELECT u.in_use_count, u.in_use_objects INTO v_use FROM kingres.internal_feature_use(v_f) u;
                IF v_use.in_use_count OPERATOR(pg_catalog.>) 0 THEN
                    RAISE EXCEPTION 'extension % cannot be switched on: this database uses feature % (% in use)', r.extname, v_f, v_use.in_use_count
                        USING ERRCODE = 'KE006',
                              DETAIL = pg_catalog.array_to_string(v_use.in_use_objects, ', '),
                              HINT = CASE v_f
                                  WHEN 'sharding' THEN 'Undistribute the tables and schemas first (kingres.undistribute_table, kingres.undistribute_schema).'
                                  WHEN 'moves' THEN 'Wait for the moves to end, or cancel them.'
                                  WHEN 'timepart' THEN 'Turn the time partition policies off first.'
                                  WHEN 'columnar' THEN 'Convert the columnar tables back to heap tables first.'
                                  WHEN 'ledger' THEN 'The ledger tables of this database have to go first.'
                                  ELSE 'Turn the feature off first.' END;
                END IF;
            END LOOP;
            PERFORM kingres.internal_ext_apply('create', r.extname);
        ELSIF v_row.version OPERATOR(pg_catalog.<>) r.extversion AND v_row.state OPERATOR(pg_catalog.=) 'managed' THEN
            PERFORM kingres.internal_ext_apply('update', r.extname);
        END IF;
        PERFORM kingres.internal_ext_sync(r.extname);
    END LOOP;
END;
$$;

-- sql_drop of DROP EXTENSION: a managed extension is dropped on the other nodes in the same transaction, and its row goes.  An extension that DROP SCHEMA ... CASCADE
-- or DROP OWNED drops with the rest is refused (KE008): those statements bypass the rule of DROP EXTENSION that nothing may depend on it.
CREATE FUNCTION kingres.extension_drop()
    RETURNS event_trigger
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    r     pg_catalog.record;
    v_st  pg_catalog.text;
BEGIN
    IF kingres.internal_session_forwarded() THEN
        RETURN;
    END IF;
    FOR r IN SELECT o.object_name, o.original FROM pg_catalog.pg_event_trigger_dropped_objects() o
              WHERE o.object_type OPERATOR(pg_catalog.=) 'extension' ORDER BY o.object_name
    LOOP
        IF kingres.internal_ext_is_own(r.object_name) THEN
            CONTINUE;
        END IF;
        SELECT x.state INTO v_st FROM kingres.extension_registry x WHERE x.name OPERATOR(pg_catalog.=) r.object_name;
        -- a refused extension that was there before the registry is dropped on every node too: it is what an operator wants to get rid of
        IF v_st OPERATOR(pg_catalog.=) 'managed' OR (v_st IS NOT NULL AND kingres.internal_registry_refusing(r.object_name) IS NOT NULL) THEN
            IF TG_TAG OPERATOR(pg_catalog.<>) 'DROP EXTENSION' THEN
                -- DROP SCHEMA ... CASCADE and DROP OWNED take the extension and everything that depends on it on this node, past the rule that nothing may depend on it
                RAISE EXCEPTION 'extension "%" is managed by KingresDB and cannot be dropped by %', r.object_name, TG_TAG
                    USING ERRCODE = 'KE008',
                          HINT = 'Drop it with DROP EXTENSION (no CASCADE) or kingres.switch_extension_off() first, then the schema or the objects of the role.';
            END IF;
            IF NOT r.original THEN
                -- DROP EXTENSION a CASCADE where a is not a listed extension, and a managed extension requires a: it goes with its dependents, past the KE008 rule
                RAISE EXCEPTION 'extension "%" is managed by KingresDB and cannot be dropped as a dependency of another extension', r.object_name
                    USING ERRCODE = 'KE008', HINT = 'Drop it with DROP EXTENSION (no CASCADE) or kingres.switch_extension_off() first.';
            END IF;
            PERFORM kingres.internal_feature_lock(true, false);
            PERFORM kingres.internal_ext_apply('drop', r.object_name);
        END IF;
        PERFORM kingres.internal_ext_sync(r.object_name);
    END LOOP;
END;
$$;

CREATE EVENT TRIGGER kingres_extension_ddl_end
    ON ddl_command_end
    WHEN TAG IN ('CREATE EXTENSION', 'ALTER EXTENSION')
    EXECUTE FUNCTION kingres.extension_ddl_end();

CREATE EVENT TRIGGER kingres_extension_drop
    ON sql_drop
    WHEN TAG IN ('DROP EXTENSION', 'DROP SCHEMA', 'DROP OWNED')
    EXECUTE FUNCTION kingres.extension_drop();

-- ---------------------------------------------------------------------------
-- The three functions of the control plane (and of anyone who prefers a function to the statement)
-- ---------------------------------------------------------------------------

-- The version that the registry makes the default for this major.
CREATE FUNCTION kingres.internal_registry_default_version(p_entry jsonb)
    RETURNS text
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT m.item OPERATOR(pg_catalog.->>) 'default'
  FROM pg_catalog.jsonb_array_elements(p_entry OPERATOR(pg_catalog.->) 'versions') m(item)
 WHERE (m.item OPERATOR(pg_catalog.->>) 'major')::pg_catalog.int4 OPERATOR(pg_catalog.=)
       (pg_catalog.current_setting('server_version_num')::pg_catalog.int4 OPERATOR(pg_catalog./) 10000);
$$;

-- Is the version one that the registry lists for this major?
CREATE FUNCTION kingres.internal_registry_version_listed(p_entry jsonb, p_version text)
    RETURNS bool
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT EXISTS (SELECT 1
                 FROM pg_catalog.jsonb_array_elements(p_entry OPERATOR(pg_catalog.->) 'versions') m(item)
                WHERE (m.item OPERATOR(pg_catalog.->>) 'major')::pg_catalog.int4 OPERATOR(pg_catalog.=)
                      (pg_catalog.current_setting('server_version_num')::pg_catalog.int4 OPERATOR(pg_catalog./) 10000)
                  AND (m.item OPERATOR(pg_catalog.->) 'versions') OPERATOR(pg_catalog.?) p_version);
$$;

-- The registry check of the three functions: the entry, or KE001 / KE002.  p_removal: switching a refused extension off is allowed (it is what an operator does with
-- one that was installed before the registry existed), the entry that refuses it is returned.
CREATE FUNCTION kingres.internal_ext_entry_or_refuse(p_name text, p_removal bool DEFAULT false)
    RETURNS jsonb
    LANGUAGE plpgsql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_entry pg_catalog.jsonb := kingres.internal_registry_entry(p_name);
    v_ref   pg_catalog.jsonb := kingres.internal_registry_refusing(p_name);
BEGIN
    IF kingres.internal_ext_is_own(p_name) THEN
        RAISE EXCEPTION 'extension "%" is a part of KingresDB and is not managed here', p_name USING ERRCODE = 'KE002';
    END IF;
    IF v_ref IS NOT NULL THEN
        IF p_removal THEN
            RETURN v_ref;
        END IF;
        RAISE EXCEPTION 'extension "%" is not supported: %', p_name, v_ref OPERATOR(pg_catalog.->>) 'reason'
            USING ERRCODE = 'KE002', DETAIL = pg_catalog.format('It overlaps %s of KingresDB.', v_ref OPERATOR(pg_catalog.->>) 'overlaps');
    END IF;
    IF v_entry IS NULL THEN
        RAISE EXCEPTION 'extension "%" is not in the list of supported extensions', p_name
            USING ERRCODE = 'KE001', HINT = 'See SELECT * FROM kingres.supported_extensions.';
    END IF;
    RETURN v_entry;
END;
$$;

-- Repeating what a node has already done (the nodes that still lack the extension follow) is not a statement of the caller, so no event trigger vouches for it:
-- only a superuser may ask (review M2).
CREATE FUNCTION kingres.internal_require_superuser_for(p_what text)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
BEGIN
    IF NOT (SELECT r.rolsuper FROM pg_catalog.pg_roles r WHERE r.rolname OPERATOR(pg_catalog.=) current_user) THEN
        RAISE EXCEPTION 'permission denied: % is for superusers', p_what
            USING ERRCODE = 'insufficient_privilege',
                  HINT = 'A role that may create the extension makes it with CREATE EXTENSION or kingres.switch_extension_on(); every node follows in that statement.';
    END IF;
END;
$$;

-- Switches an extension on in this database, on every node, in one transaction.  version and schema may be NULL (the registry's default for this major,
-- and the schema of the control file).  An extension that is already there at that version is made the same on every node (a repeat does no harm).
CREATE FUNCTION kingres.switch_extension_on(name text, version text DEFAULT NULL, schema text DEFAULT NULL)
    RETURNS jsonb
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_name    pg_catalog.text := name;
    v_version pg_catalog.text := version;
    v_schema  pg_catalog.text := schema;
    v_entry   pg_catalog.jsonb;
    v_have    pg_catalog.text;
    v_sql     pg_catalog.text;
    v_nodes   pg_catalog.int4 := 0;
BEGIN
    v_entry := kingres.internal_ext_entry_or_refuse(v_name);
    v_version := COALESCE(NULLIF(v_version, ''), kingres.internal_registry_default_version(v_entry));
    IF v_version IS NULL OR NOT kingres.internal_registry_version_listed(v_entry, v_version) THEN
        RAISE EXCEPTION 'version "%" of extension "%" is not in the registry for this PostgreSQL major', COALESCE(v_version, '(none)'), v_name
            USING ERRCODE = 'KE001', HINT = 'See SELECT * FROM kingres.supported_extensions.';
    END IF;
    SELECT e.extversion INTO v_have FROM pg_catalog.pg_extension e WHERE e.extname OPERATOR(pg_catalog.=) v_name;
    IF v_have IS NULL THEN
        v_sql := pg_catalog.format('CREATE EXTENSION %I VERSION %L', v_name, v_version);
        IF NULLIF(v_schema, '') IS NOT NULL THEN
            v_sql := v_sql OPERATOR(pg_catalog.||) pg_catalog.format(' SCHEMA %I', v_schema);
        ELSE
            -- the schema of an extension that names none is the first of the search path, and the path of this function starts with pg_catalog:
            -- the objects go to public, or to the schema that the control file of the extension fixes
            PERFORM pg_catalog.set_config('search_path', 'public, pg_temp', true);
        END IF;
        EXECUTE v_sql;
    ELSIF v_have OPERATOR(pg_catalog.=) v_version THEN
        PERFORM kingres.internal_require_superuser_for('making the other nodes follow an extension that exists here');
        PERFORM kingres.internal_feature_lock(true, false);
        v_nodes := kingres.internal_ext_apply('create', v_name);
        PERFORM kingres.internal_ext_sync(v_name);
    ELSE
        RAISE EXCEPTION 'extension "%" is installed at version %, not %', v_name, v_have, v_version
            USING ERRCODE = 'KE003', HINT = 'Use kingres.update_extension() to change the version.';
    END IF;
    RETURN (SELECT pg_catalog.jsonb_build_object('name', r.name, 'version', r.version, 'schema', r.schema_name, 'state', r.state,
                                                 'nodesChanged', v_nodes)
              FROM kingres.extension_registry r WHERE r.name OPERATOR(pg_catalog.=) v_name);
END;
$$;

-- Updates an extension on every node, in one transaction.
CREATE FUNCTION kingres.update_extension(name text, version text)
    RETURNS jsonb
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_name    pg_catalog.text := name;
    v_version pg_catalog.text := version;
    v_have    pg_catalog.text;
    v_entry   pg_catalog.jsonb;
BEGIN
    v_entry := kingres.internal_ext_entry_or_refuse(v_name);
    IF NOT kingres.internal_registry_version_listed(v_entry, v_version) THEN
        RAISE EXCEPTION 'version "%" of extension "%" is not in the registry for this PostgreSQL major', v_version, v_name
            USING ERRCODE = 'KE001', HINT = 'See SELECT * FROM kingres.supported_extensions.';
    END IF;
    SELECT e.extversion INTO v_have FROM pg_catalog.pg_extension e WHERE e.extname OPERATOR(pg_catalog.=) v_name;
    IF v_have IS NULL THEN
        RAISE EXCEPTION 'extension "%" is not installed', v_name USING ERRCODE = 'undefined_object';
    END IF;
    IF v_have OPERATOR(pg_catalog.<>) v_version THEN
        EXECUTE pg_catalog.format('ALTER EXTENSION %I UPDATE TO %L', v_name, v_version);
    END IF;
    RETURN (SELECT pg_catalog.jsonb_build_object('name', r.name, 'version', r.version, 'schema', r.schema_name, 'state', r.state)
              FROM kingres.extension_registry r WHERE r.name OPERATOR(pg_catalog.=) v_name);
END;
$$;

-- Switches an extension off on every node, in one transaction; never with CASCADE: KE008 when anything depends on it here (the other nodes are asked
-- before anything is dropped).
CREATE FUNCTION kingres.switch_extension_off(name text)
    RETURNS jsonb
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_name pg_catalog.text := name;
    v_dep  pg_catalog.jsonb;
BEGIN
    PERFORM kingres.internal_ext_entry_or_refuse(v_name, true);
    IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_extension e WHERE e.extname OPERATOR(pg_catalog.=) v_name) THEN
        PERFORM kingres.internal_require_superuser_for('making the other nodes drop an extension that is gone here');
        PERFORM kingres.internal_feature_lock(true, false);
        PERFORM kingres.internal_ext_apply('drop', v_name);        -- idempotent: the nodes that still have it follow
        PERFORM kingres.internal_ext_sync(v_name);
        RETURN pg_catalog.jsonb_build_object('name', v_name, 'removed', false);
    END IF;
    v_dep := kingres.internal_ext_dependents(v_name);
    IF (v_dep OPERATOR(pg_catalog.->>) 'n')::pg_catalog.int4 OPERATOR(pg_catalog.>) 0 THEN
        RAISE EXCEPTION 'extension % is used by % objects', v_name, v_dep OPERATOR(pg_catalog.->>) 'n'
            USING ERRCODE = 'KE008',
                  DETAIL = (SELECT pg_catalog.string_agg(o.value, ', ') FROM pg_catalog.jsonb_array_elements_text(v_dep OPERATOR(pg_catalog.->) 'objects') o(value)),
                  HINT = 'There is no CASCADE: drop or change what depends on it first.';
    END IF;
    EXECUTE pg_catalog.format('DROP EXTENSION %I', v_name);
    RETURN pg_catalog.jsonb_build_object('name', v_name, 'removed', true);
END;
$$;

COMMENT ON FUNCTION kingres.switch_extension_on(text, text, text) IS
    'Switch a listed extension on in this database on every node in one transaction (KE001 to KE004, KE006); version and schema may be NULL';
COMMENT ON FUNCTION kingres.update_extension(text, text) IS
    'Update a managed extension on every node in one transaction (KE001, KE003)';
COMMENT ON FUNCTION kingres.switch_extension_off(text) IS
    'Drop an extension on every node in one transaction, never with CASCADE (KE008 when something depends on it)';

-- ---------------------------------------------------------------------------
-- Entry points of the features that an extension can lock (KE007): the existing function is kept under another name and the old name guards it
-- ---------------------------------------------------------------------------

-- Copy the privileges of a function to its wrapper, so that a role that could run the function can run the wrapper and nobody else can.
CREATE FUNCTION kingres.internal_copy_function_acl(p_from regprocedure, p_to regprocedure)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    a pg_catalog.record;
BEGIN
    IF NOT pg_catalog.has_function_privilege('public', p_from::pg_catalog.oid, 'EXECUTE') THEN
        EXECUTE pg_catalog.format('REVOKE ALL ON FUNCTION %s FROM PUBLIC', p_to::pg_catalog.text);
    END IF;
    FOR a IN SELECT x.grantee FROM pg_catalog.pg_proc p, LATERAL pg_catalog.aclexplode(p.proacl) x
              WHERE p.oid OPERATOR(pg_catalog.=) p_from::pg_catalog.oid AND x.privilege_type OPERATOR(pg_catalog.=) 'EXECUTE' AND x.grantee OPERATOR(pg_catalog.<>) 0
                AND x.grantee OPERATOR(pg_catalog.<>) p.proowner
    LOOP
        EXECUTE pg_catalog.format('GRANT EXECUTE ON FUNCTION %s TO %I', p_to::pg_catalog.text,
                                  (SELECT r.rolname FROM pg_catalog.pg_roles r WHERE r.oid OPERATOR(pg_catalog.=) a.grantee));
    END LOOP;
END;
$$;

-- Close a function to every role but its owner: no grantee of the old function keeps a way to call the body that the guard protects.  The entry point
-- (kingres_guarded_entry) calls it without a privilege check, so the roles that may call the entry point still get through it.
CREATE FUNCTION kingres.internal_close_function(p_fn regprocedure)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    a pg_catalog.record;
BEGIN
    EXECUTE pg_catalog.format('REVOKE ALL ON FUNCTION %s FROM PUBLIC', p_fn::pg_catalog.text);
    FOR a IN SELECT DISTINCT x.grantee FROM pg_catalog.pg_proc p, LATERAL pg_catalog.aclexplode(p.proacl) x
              WHERE p.oid OPERATOR(pg_catalog.=) p_fn::pg_catalog.oid AND x.grantee OPERATOR(pg_catalog.<>) 0 AND x.grantee OPERATOR(pg_catalog.<>) p.proowner
    LOOP
        EXECUTE pg_catalog.format('REVOKE ALL ON FUNCTION %s FROM %I', p_fn::pg_catalog.text,
                                  (SELECT r.rolname FROM pg_catalog.pg_roles r WHERE r.oid OPERATOR(pg_catalog.=) a.grantee));
    END LOOP;
END;
$$;

ALTER FUNCTION kingres.create_distributed_table(regclass, name, regclass, int) RENAME TO internal_create_distributed_table_body;
CREATE FUNCTION kingres.create_distributed_table(relation regclass, dist_column name, colocate_with regclass DEFAULT NULL, bucket_count int DEFAULT NULL)
    RETURNS void
    AS 'MODULE_PATHNAME', 'kingres_guarded_entry'
    LANGUAGE C
    SET search_path = pg_catalog, kingres, pg_temp;
COMMENT ON FUNCTION kingres.create_distributed_table(regclass, name, regclass, int) IS
    'Turn an empty table into a hash-partitioned distributed table (map group primary only)';
SELECT kingres.internal_copy_function_acl('kingres.internal_create_distributed_table_body(regclass, name, regclass, int)'::regprocedure,
                                          'kingres.create_distributed_table(regclass, name, regclass, int)'::regprocedure);

ALTER FUNCTION kingres.create_reference_table(regclass) RENAME TO internal_create_reference_table_body;
CREATE FUNCTION kingres.create_reference_table(relation regclass)
    RETURNS void
    AS 'MODULE_PATHNAME', 'kingres_guarded_entry'
    LANGUAGE C STRICT
    SET search_path = pg_catalog, kingres, pg_temp;
COMMENT ON FUNCTION kingres.create_reference_table(regclass) IS
    'Make a table a reference table: a full copy on every node (map group primary only)';
SELECT kingres.internal_copy_function_acl('kingres.internal_create_reference_table_body(regclass)'::regprocedure,
                                          'kingres.create_reference_table(regclass)'::regprocedure);

ALTER FUNCTION kingres.create_distributed_table_concurrently(regclass, name, regclass, int) RENAME TO internal_create_distributed_table_concurrently_body;
CREATE FUNCTION kingres.create_distributed_table_concurrently(relation regclass, dist_column name, colocate_with regclass DEFAULT NULL, bucket_count int DEFAULT NULL)
    RETURNS bigint
    AS 'MODULE_PATHNAME', 'kingres_guarded_entry'
    LANGUAGE C
    SET search_path = pg_catalog, kingres, pg_temp;
COMMENT ON FUNCTION kingres.create_distributed_table_concurrently(regclass, name, regclass, int) IS
    'Make a table that holds rows a distributed table without blocking its writers; returns the id of the operation';
SELECT kingres.internal_copy_function_acl('kingres.internal_create_distributed_table_concurrently_body(regclass, name, regclass, int)'::regprocedure,
                                          'kingres.create_distributed_table_concurrently(regclass, name, regclass, int)'::regprocedure);

ALTER FUNCTION kingres.create_reference_table_concurrently(regclass) RENAME TO internal_create_reference_table_concurrently_body;
CREATE FUNCTION kingres.create_reference_table_concurrently(relation regclass)
    RETURNS bigint
    AS 'MODULE_PATHNAME', 'kingres_guarded_entry'
    LANGUAGE C
    SET search_path = pg_catalog, kingres, pg_temp;
COMMENT ON FUNCTION kingres.create_reference_table_concurrently(regclass) IS
    'Make a table that holds rows a reference table without blocking its writers; returns the id of the operation';
SELECT kingres.internal_copy_function_acl('kingres.internal_create_reference_table_concurrently_body(regclass)'::regprocedure,
                                          'kingres.create_reference_table_concurrently(regclass)'::regprocedure);

ALTER FUNCTION kingres.distribute_schema(regnamespace, int) RENAME TO internal_distribute_schema_body;
CREATE FUNCTION kingres.distribute_schema(nsp regnamespace, group_id int DEFAULT NULL)
    RETURNS int
    AS 'MODULE_PATHNAME', 'kingres_guarded_entry'
    LANGUAGE C
    SET search_path = pg_catalog, kingres, pg_temp;
COMMENT ON FUNCTION kingres.distribute_schema(regnamespace, int) IS
    'Make a schema a distributed schema: its tables live on one shard group (map group primary only)';
SELECT kingres.internal_copy_function_acl('kingres.internal_distribute_schema_body(regnamespace, int)'::regprocedure,
                                          'kingres.distribute_schema(regnamespace, int)'::regprocedure);

ALTER FUNCTION kingres.move_bucket(int, int, int) RENAME TO internal_move_bucket_body;
CREATE FUNCTION kingres.move_bucket(colocation_id int, bucket int, target_group int)
    RETURNS bigint
    AS 'MODULE_PATHNAME', 'kingres_guarded_entry'
    LANGUAGE C
    SET search_path = pg_catalog, kingres, pg_temp;
COMMENT ON FUNCTION kingres.move_bucket(int, int, int) IS
    'Move one bucket of a colocation group to another shard group with logical replication; returns the id of its row in kingres.bucket_move (map group primary, superuser)';
SELECT kingres.internal_copy_function_acl('kingres.internal_move_bucket_body(int, int, int)'::regprocedure,
                                          'kingres.move_bucket(int, int, int)'::regprocedure);

ALTER FUNCTION kingres.split_bucket(int, int, int, text) RENAME TO internal_split_bucket_body;
CREATE FUNCTION kingres.split_bucket(colocation_id int, bucket int, parts int DEFAULT 2, verify text DEFAULT 'count')
    RETURNS bigint
    AS 'MODULE_PATHNAME', 'kingres_guarded_entry'
    LANGUAGE C
    SET search_path = pg_catalog, kingres, pg_temp;
COMMENT ON FUNCTION kingres.split_bucket(int, int, int, text) IS
    'Split one bucket into parts (2, 4, 8 or 16) buckets of a larger modulus, in place and online; map group primary, superuser; returns the id of the record in kingres.bucket_split';
SELECT kingres.internal_copy_function_acl('kingres.internal_split_bucket_body(int, int, int, text)'::regprocedure,
                                          'kingres.split_bucket(int, int, int, text)'::regprocedure);

SELECT kingres.internal_close_function('kingres.internal_create_distributed_table_body(regclass, name, regclass, int)'::regprocedure);
SELECT kingres.internal_close_function('kingres.internal_create_reference_table_body(regclass)'::regprocedure);
SELECT kingres.internal_close_function('kingres.internal_create_distributed_table_concurrently_body(regclass, name, regclass, int)'::regprocedure);
SELECT kingres.internal_close_function('kingres.internal_create_reference_table_concurrently_body(regclass)'::regprocedure);
SELECT kingres.internal_close_function('kingres.internal_distribute_schema_body(regnamespace, int)'::regprocedure);
SELECT kingres.internal_close_function('kingres.internal_move_bucket_body(int, int, int)'::regprocedure);
SELECT kingres.internal_close_function('kingres.internal_split_bucket_body(int, int, int, text)'::regprocedure);
REVOKE ALL ON FUNCTION kingres.internal_copy_function_acl(regprocedure, regprocedure) FROM PUBLIC;
REVOKE ALL ON FUNCTION kingres.internal_close_function(regprocedure) FROM PUBLIC;

-- ---------------------------------------------------------------------------
-- check_cluster: what is different between the nodes in extensions
-- ---------------------------------------------------------------------------

CREATE FUNCTION kingres.internal_check_extensions(p_skip int[] DEFAULT '{}')
    RETURNS TABLE (check_name text, node_id int, object text, detail text)
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    n     pg_catalog.record;
    x     pg_catalog.record;
    v_ver pg_catalog.text;
    v_rev pg_catalog.text;
    v_loc pg_catalog.int4;
BEGIN
    PERFORM kingres.internal_require_superuser();
    SELECT l.node_id INTO v_loc FROM kingres.local_node l;
    FOR x IN SELECT r.name, r.version, r.schema_name, r.state FROM kingres.extension_registry r ORDER BY r.name LOOP
        IF x.state OPERATOR(pg_catalog.=) 'unmanaged' THEN
            check_name := 'extension_unmanaged'; node_id := v_loc; object := x.name::pg_catalog.text;
            detail := pg_catalog.format('extension %s %s is not listed in the registry, or was made on one node only; it is not copied, upgraded or shipped', x.name, x.version);
            RETURN NEXT;
        ELSIF x.state OPERATOR(pg_catalog.<>) 'managed' THEN
            check_name := 'extension_partial'; node_id := v_loc; object := x.name::pg_catalog.text;
            detail := pg_catalog.format('extension %s is %s: an operation left a node behind', x.name, x.state);
            RETURN NEXT;
        END IF;
    END LOOP;
    FOR n IN SELECT nd.node_id AS id FROM kingres.node nd WHERE nd.is_active AND nd.role OPERATOR(pg_catalog.=) 'primary' AND nd.node_id OPERATOR(pg_catalog.<>) COALESCE(v_loc, 0) AND NOT (nd.node_id OPERATOR(pg_catalog.=) ANY (p_skip)) ORDER BY nd.node_id LOOP
        BEGIN
            v_rev := kingres.internal_exec_scalar(n.id, 'SELECT kingres.extension_registry_version()');
            IF v_rev IS DISTINCT FROM kingres.extension_registry_version() THEN
                check_name := 'registry_differs'; node_id := n.id; object := 'kingres.extension_registry_version';
                detail := pg_catalog.format('node %s has registry %s and this node %s: the nodes run another build of kingres_shard', n.id, v_rev, kingres.extension_registry_version());
                RETURN NEXT;
            END IF;
            -- what the node itself has recorded as unmanaged or partial
            FOR x IN SELECT pg_catalog.split_part(i.item, ' ', 1) AS name, pg_catalog.split_part(i.item, ' ', 2) AS version, pg_catalog.split_part(i.item, ' ', 3) AS state
                       FROM pg_catalog.unnest(pg_catalog.string_to_array(kingres.internal_exec_scalar(n.id,
                            'SELECT COALESCE(pg_catalog.string_agg(r.name OPERATOR(pg_catalog.||) '' '' OPERATOR(pg_catalog.||) r.version OPERATOR(pg_catalog.||) '' '' OPERATOR(pg_catalog.||) r.state, '','' ORDER BY r.name), '''') '
                            'FROM kingres.extension_registry r WHERE r.state OPERATOR(pg_catalog.<>) ''managed'''), ',')) AS i(item)
                      WHERE i.item OPERATOR(pg_catalog.<>) ''
            LOOP
                IF x.state OPERATOR(pg_catalog.=) 'unmanaged' THEN
                    check_name := 'extension_unmanaged'; node_id := n.id; object := x.name::pg_catalog.text;
                    detail := pg_catalog.format('extension %s %s on node %s is not listed in the registry, or was made on that node only; it is not copied, upgraded or shipped', x.name, x.version, n.id);
                ELSE
                    check_name := 'extension_partial'; node_id := n.id; object := x.name::pg_catalog.text;
                    detail := pg_catalog.format('extension %s is %s on node %s: an operation left a node behind', x.name, x.state, n.id);
                END IF;
                RETURN NEXT;
            END LOOP;
            FOR x IN SELECT r.name, r.version, r.schema_name FROM kingres.extension_registry r WHERE r.state OPERATOR(pg_catalog.=) 'managed' AND COALESCE(kingres.internal_registry_entry(r.name::pg_catalog.text) OPERATOR(pg_catalog.->>) 'placement', 'everywhere') OPERATOR(pg_catalog.<>) 'mapGroup' ORDER BY r.name LOOP
                v_ver := kingres.internal_exec_scalar(n.id,
                    pg_catalog.format('SELECT e.extversion OPERATOR(pg_catalog.||) '' '' OPERATOR(pg_catalog.||) n.nspname FROM pg_catalog.pg_extension e JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) e.extnamespace WHERE e.extname OPERATOR(pg_catalog.=) %L', x.name::pg_catalog.text));
                IF v_ver IS NULL THEN
                    check_name := 'extension_missing'; node_id := n.id; object := x.name::pg_catalog.text;
                    detail := pg_catalog.format('extension %s %s is on this node and not on node %s', x.name, x.version, n.id);
                    RETURN NEXT;
                ELSIF v_ver OPERATOR(pg_catalog.<>) (x.version OPERATOR(pg_catalog.||) ' ' OPERATOR(pg_catalog.||) x.schema_name) THEN
                    check_name := 'extension_version_differs'; node_id := n.id; object := x.name::pg_catalog.text;
                    detail := pg_catalog.format('extension %s is %s %s here and %s on node %s', x.name, x.version, x.schema_name, v_ver, n.id);
                    RETURN NEXT;
                END IF;
            END LOOP;
        EXCEPTION WHEN OTHERS THEN
            -- a node that the base check found not answering is not asked at all (p_skip); one that answered it and fails here is reported, not dropped
            check_name := 'extension_check_failed'; node_id := n.id; object := NULL;
            detail := pg_catalog.format('the extensions of node %s could not be compared: %s', n.id, SQLERRM);
            RETURN NEXT;
        END;
    END LOOP;
END;
$$;
REVOKE ALL ON FUNCTION kingres.internal_check_extensions(int[]) FROM PUBLIC;

ALTER FUNCTION kingres.check_cluster(interval) RENAME TO internal_check_cluster_09;
CREATE FUNCTION kingres.check_cluster(p_prepared_older_than interval DEFAULT interval '5 minutes')
    RETURNS TABLE (check_name text, node_id int, object text, detail text)
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    b      pg_catalog.record;
    v_skip pg_catalog.int4[] := '{}';
BEGIN
    FOR b IN SELECT x.check_name, x.node_id, x.object, x.detail FROM kingres.internal_check_cluster_09(p_prepared_older_than) x LOOP
        check_name := b.check_name; node_id := b.node_id; object := b.object; detail := b.detail;
        RETURN NEXT;
        IF b.check_name OPERATOR(pg_catalog.=) ANY (ARRAY['node_unreachable', 'extension_version_differs']) AND b.node_id IS NOT NULL THEN
            v_skip := pg_catalog.array_append(v_skip, b.node_id);
        END IF;
    END LOOP;
    -- a node that the base check found not answering is not asked again (the time of check_cluster is bounded per node, t/207)
    RETURN QUERY SELECT e.check_name, e.node_id, e.object, e.detail FROM kingres.internal_check_extensions(v_skip) e;
    RETURN QUERY SELECT e.check_name, e.node_id, e.object, e.detail FROM kingres.internal_check_preload(v_skip) e;
END;
$$;
COMMENT ON FUNCTION kingres.check_cluster(interval) IS
    'The differences between the nodes and the damage a failure can leave: one row for each finding, none for a healthy cluster; superusers only';
SELECT kingres.internal_copy_function_acl('kingres.internal_check_cluster_09(interval)'::regprocedure, 'kingres.check_cluster(interval)'::regprocedure);
REVOKE ALL ON FUNCTION kingres.internal_check_cluster_09(interval) FROM PUBLIC;

-- ---------------------------------------------------------------------------
-- The table-level rules of the compatibility classes (design, "Compatibility classes", increment 3)
-- ---------------------------------------------------------------------------

-- The extension that owns a type, and the type of it that decides: the type itself, its base type (a domain), its element type (an array), or its subtype
-- (a range or a multirange).  NULL for a built-in type and for a type that a user made.
CREATE FUNCTION kingres.internal_owning_extension_type(p_type oid, OUT extname name, OUT typname name)
    LANGUAGE plpgsql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_type pg_catalog.oid := p_type;
    t      pg_catalog.pg_type%ROWTYPE;
    i      pg_catalog.int4;
BEGIN
    FOR i IN 1..6 LOOP
        SELECT e.extname INTO extname
          FROM pg_catalog.pg_depend d
          JOIN pg_catalog.pg_extension e ON e.oid OPERATOR(pg_catalog.=) d.refobjid
         WHERE d.classid OPERATOR(pg_catalog.=) 'pg_catalog.pg_type'::pg_catalog.regclass AND d.objid OPERATOR(pg_catalog.=) v_type
           AND d.refclassid OPERATOR(pg_catalog.=) 'pg_catalog.pg_extension'::pg_catalog.regclass AND d.deptype OPERATOR(pg_catalog.=) 'e'
         LIMIT 1;
        SELECT * INTO t FROM pg_catalog.pg_type x WHERE x.oid OPERATOR(pg_catalog.=) v_type;
        IF NOT FOUND THEN
            extname := NULL;
            RETURN;
        END IF;
        IF extname IS NOT NULL THEN
            typname := t.typname;
            RETURN;
        END IF;
        IF t.typtype OPERATOR(pg_catalog.=) 'd' THEN
            v_type := t.typbasetype;
        ELSIF t.typcategory OPERATOR(pg_catalog.=) 'A' AND t.typelem OPERATOR(pg_catalog.<>) 0 THEN
            v_type := t.typelem;
        ELSIF t.typtype OPERATOR(pg_catalog.=) ANY (ARRAY['r', 'm']) THEN
            SELECT r.rngsubtype INTO v_type FROM pg_catalog.pg_range r
             WHERE r.rngtypid OPERATOR(pg_catalog.=) v_type OR r.rngmultitypid OPERATOR(pg_catalog.=) v_type LIMIT 1;
        ELSE
            RETURN;
        END IF;
    END LOOP;
END;
$$;

-- The extension that a function or an access method belongs to, or NULL.
CREATE FUNCTION kingres.internal_member_extension(p_class regclass, p_oid oid)
    RETURNS name
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT e.extname
  FROM pg_catalog.pg_depend d JOIN pg_catalog.pg_extension e ON e.oid OPERATOR(pg_catalog.=) d.refobjid
 WHERE d.classid OPERATOR(pg_catalog.=) p_class::pg_catalog.oid AND d.objid OPERATOR(pg_catalog.=) p_oid
   AND d.refclassid OPERATOR(pg_catalog.=) 'pg_catalog.pg_extension'::pg_catalog.regclass AND d.deptype OPERATOR(pg_catalog.=) 'e'
 LIMIT 1;
$$;

-- The rows of table_change_report() that come from the extensions the table uses, for the kinds distribute and distribute_reference (KE005 when raised):
--   table_access_method          the table (or a partition) uses an access method other than heap and columnar;
--   distribution_column_type     the distribution column has the type of an extension that is not marked as a distribution key in the registry;
--   extension_placement          a column type, a default or an index access method of an extension that is installed on one node only (map-group, per-node);
--   access_method                an index uses the access method of an extension that the registry does not list for tables;
--   unique_through_access_method a unique index or an exclusion constraint through the access method of an extension (only btree and hash enforce uniqueness
--                                across the buckets of a distributed table);
--   partman_parent               the table is the parent of a pg_partman set.
CREATE FUNCTION kingres.internal_extension_rule_blockers(p_kind text, p_relid regclass, p_options jsonb)
    RETURNS TABLE (severity text, code text, object text, detail text)
    LANGUAGE plpgsql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_dist  pg_catalog.name := p_options OPERATOR(pg_catalog.->>) 'column';
    v_pfx   pg_catalog.text;
    v_rel   pg_catalog.oid;
    v_name  pg_catalog.text;
    v_am    pg_catalog.name;
    a       pg_catalog.record;
    ix      pg_catalog.record;
    v_ext   pg_catalog.name;
    v_type  pg_catalog.name;
    v_entry pg_catalog.jsonb;
    v_pm    pg_catalog.name;
    v_found pg_catalog.bool;
BEGIN
    IF p_kind OPERATOR(pg_catalog.<>) ALL (ARRAY['distribute', 'distribute_reference']) THEN
        RETURN;
    END IF;
    IF EXISTS (SELECT 1 FROM kingres.dist_table d WHERE d.relid OPERATOR(pg_catalog.=) p_relid) THEN
        RETURN;
    END IF;
    v_pfx := CASE p_kind WHEN 'distribute' THEN pg_catalog.format('cannot distribute table "%s": ', p_relid::pg_catalog.regclass::pg_catalog.text)
                         ELSE pg_catalog.format('cannot make table "%s" a reference table: ', p_relid::pg_catalog.regclass::pg_catalog.text) END;
    FOR v_rel IN SELECT p_relid::pg_catalog.oid UNION SELECT t.relid::pg_catalog.oid FROM pg_catalog.pg_partition_tree(p_relid) t ORDER BY 1 LOOP
        SELECT n.nspname OPERATOR(pg_catalog.||) '.' OPERATOR(pg_catalog.||) c.relname, am.amname INTO v_name, v_am
          FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) c.relnamespace
          LEFT JOIN pg_catalog.pg_am am ON am.oid OPERATOR(pg_catalog.=) c.relam
         WHERE c.oid OPERATOR(pg_catalog.=) v_rel;
        IF v_am IS NOT NULL AND v_am OPERATOR(pg_catalog.<>) ALL (ARRAY['heap', 'columnar']) THEN
            RETURN QUERY SELECT 'blocker'::pg_catalog.text, 'table_access_method'::pg_catalog.text, v_name,
                                v_pfx OPERATOR(pg_catalog.||) pg_catalog.format('the table access method "%s" of "%s" is not supported on distributed and reference tables (heap and columnar are)', v_am, v_name);
        END IF;

        -- the types of the columns
        FOR a IN SELECT att.attname, att.atttypid FROM pg_catalog.pg_attribute att
                  WHERE att.attrelid OPERATOR(pg_catalog.=) v_rel AND att.attnum OPERATOR(pg_catalog.>) 0 AND NOT att.attisdropped ORDER BY att.attnum LOOP
            SELECT x.extname, x.typname INTO v_ext, v_type FROM kingres.internal_owning_extension_type(a.atttypid) x;
            IF v_ext IS NULL OR kingres.internal_ext_is_own(v_ext::pg_catalog.text) THEN
                CONTINUE;
            END IF;
            v_entry := kingres.internal_registry_entry(v_ext::pg_catalog.text);
            IF v_entry IS NOT NULL AND (v_entry OPERATOR(pg_catalog.->>) 'status') OPERATOR(pg_catalog.<>) 'refused'
               AND (v_entry OPERATOR(pg_catalog.->>) 'placement') OPERATOR(pg_catalog.<>) 'everywhere' THEN
                RETURN QUERY SELECT 'blocker'::pg_catalog.text, 'extension_placement'::pg_catalog.text, v_name,
                                    v_pfx OPERATOR(pg_catalog.||) pg_catalog.format('column "%s" has the type "%s" of extension "%s", which is installed on one node only (placement %s): a distributed or reference table needs a type that every node has',
                                                                                    a.attname, v_type, v_ext, v_entry OPERATOR(pg_catalog.->>) 'placement');
            ELSIF p_kind OPERATOR(pg_catalog.=) 'distribute' AND v_rel OPERATOR(pg_catalog.=) p_relid::pg_catalog.oid AND a.attname OPERATOR(pg_catalog.=) v_dist
                  AND (v_entry IS NULL OR (v_entry OPERATOR(pg_catalog.->>) 'status') OPERATOR(pg_catalog.=) 'refused'
                       OR NOT ((v_entry OPERATOR(pg_catalog.->) 'distributionKeys') OPERATOR(pg_catalog.?) v_type::pg_catalog.text)) THEN
                RETURN QUERY SELECT 'blocker'::pg_catalog.text, 'distribution_column_type'::pg_catalog.text, v_name,
                                    v_pfx OPERATOR(pg_catalog.||) pg_catalog.format('the distribution column "%s" has the type "%s" of extension "%s", which the registry does not mark as a distribution key',
                                                                                    a.attname, v_type, v_ext);
            END IF;
        END LOOP;

        -- the defaults that call a function of an extension that is installed on one node only
        FOR a IN SELECT DISTINCT att.attname, kingres.internal_member_extension('pg_catalog.pg_proc'::pg_catalog.regclass, d.refobjid) AS extname
                   FROM pg_catalog.pg_attrdef ad
                   JOIN pg_catalog.pg_attribute att ON att.attrelid OPERATOR(pg_catalog.=) ad.adrelid AND att.attnum OPERATOR(pg_catalog.=) ad.adnum
                   JOIN pg_catalog.pg_depend d ON d.classid OPERATOR(pg_catalog.=) 'pg_catalog.pg_attrdef'::pg_catalog.regclass AND d.objid OPERATOR(pg_catalog.=) ad.oid
                                             AND d.refclassid OPERATOR(pg_catalog.=) 'pg_catalog.pg_proc'::pg_catalog.regclass
                  WHERE ad.adrelid OPERATOR(pg_catalog.=) v_rel LOOP
            IF a.extname IS NULL OR kingres.internal_ext_is_own(a.extname::pg_catalog.text) THEN
                CONTINUE;
            END IF;
            v_entry := kingres.internal_registry_entry(a.extname::pg_catalog.text);
            IF v_entry IS NOT NULL AND (v_entry OPERATOR(pg_catalog.->>) 'status') OPERATOR(pg_catalog.<>) 'refused'
               AND (v_entry OPERATOR(pg_catalog.->>) 'placement') OPERATOR(pg_catalog.<>) 'everywhere' THEN
                RETURN QUERY SELECT 'blocker'::pg_catalog.text, 'extension_placement'::pg_catalog.text, v_name,
                                    v_pfx OPERATOR(pg_catalog.||) pg_catalog.format('the default of column "%s" calls a function of extension "%s", which is installed on one node only (placement %s)',
                                                                                    a.attname, a.extname, v_entry OPERATOR(pg_catalog.->>) 'placement');
            END IF;
        END LOOP;

        -- the indexes: the access method of an extension must be listed for tables, and only btree and hash enforce uniqueness
        FOR ix IN SELECT ic.relname AS idx, am.amname, i.indisunique, k.contype,
                         kingres.internal_member_extension('pg_catalog.pg_am'::pg_catalog.regclass, am.oid) AS extname
                    FROM pg_catalog.pg_index i
                    JOIN pg_catalog.pg_class ic ON ic.oid OPERATOR(pg_catalog.=) i.indexrelid
                    JOIN pg_catalog.pg_am am ON am.oid OPERATOR(pg_catalog.=) ic.relam
                    LEFT JOIN pg_catalog.pg_constraint k ON k.conindid OPERATOR(pg_catalog.=) i.indexrelid AND k.conrelid OPERATOR(pg_catalog.=) i.indrelid
                                                       AND k.contype OPERATOR(pg_catalog.=) ANY (ARRAY['p', 'u', 'x']::pg_catalog."char"[])
                   WHERE i.indrelid OPERATOR(pg_catalog.=) v_rel ORDER BY ic.relname LOOP
            IF ix.extname IS NULL OR kingres.internal_ext_is_own(ix.extname::pg_catalog.text) THEN
                CONTINUE;
            END IF;
            v_entry := kingres.internal_registry_entry(ix.extname::pg_catalog.text);
            IF v_entry IS NULL OR (v_entry OPERATOR(pg_catalog.->>) 'status') OPERATOR(pg_catalog.=) 'refused'
               OR ((v_entry OPERATOR(pg_catalog.->>) 'placement') OPERATOR(pg_catalog.=) 'everywhere'
                   AND NOT ((v_entry OPERATOR(pg_catalog.->) 'accessMethods') OPERATOR(pg_catalog.?) ix.amname::pg_catalog.text)) THEN
                RETURN QUERY SELECT 'blocker'::pg_catalog.text, 'access_method'::pg_catalog.text, ix.idx::pg_catalog.text,
                                    v_pfx OPERATOR(pg_catalog.||) pg_catalog.format('the index "%s" uses the access method "%s" of extension "%s", which the registry does not list for distributed and reference tables', ix.idx, ix.amname, ix.extname);
            ELSIF (v_entry OPERATOR(pg_catalog.->>) 'placement') OPERATOR(pg_catalog.<>) 'everywhere' THEN
                RETURN QUERY SELECT 'blocker'::pg_catalog.text, 'extension_placement'::pg_catalog.text, ix.idx::pg_catalog.text,
                                    v_pfx OPERATOR(pg_catalog.||) pg_catalog.format('the index "%s" uses the access method "%s" of extension "%s", which is installed on one node only (placement %s)',
                                                                                    ix.idx, ix.amname, ix.extname, v_entry OPERATOR(pg_catalog.->>) 'placement');
            END IF;
            IF ix.indisunique OR ix.contype OPERATOR(pg_catalog.=) 'x' THEN
                RETURN QUERY SELECT 'blocker'::pg_catalog.text, 'unique_through_access_method'::pg_catalog.text, ix.idx::pg_catalog.text,
                                    v_pfx OPERATOR(pg_catalog.||) pg_catalog.format('%s "%s" goes through the access method "%s" of extension "%s": only btree and hash enforce uniqueness across the buckets of a table',
                                                                                    CASE WHEN ix.contype OPERATOR(pg_catalog.=) 'x' THEN 'the exclusion constraint' ELSE 'the unique index' END, ix.idx, ix.amname, ix.extname);
            END IF;
        END LOOP;
    END LOOP;

    -- the parent of a pg_partman set: it creates and drops the partitions by its own functions (the no-overlap rule keeps the extension out, a set that was made before is met here)
    -- the schema of the extension; without the extension only a table that a superuser made in the schema partman counts (a table of that name that another role made is
    -- no registry of a pg_partman set)
    SELECT n.nspname INTO v_pm FROM pg_catalog.pg_extension e JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) e.extnamespace WHERE e.extname OPERATOR(pg_catalog.=) 'pg_partman';
    IF v_pm IS NULL AND EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) c.relnamespace
                                  JOIN pg_catalog.pg_roles r ON r.oid OPERATOR(pg_catalog.=) c.relowner
                                 WHERE n.nspname OPERATOR(pg_catalog.=) 'partman' AND c.relname OPERATOR(pg_catalog.=) 'part_config' AND c.relkind OPERATOR(pg_catalog.=) 'r' AND r.rolsuper) THEN
        v_pm := 'partman';
    END IF;
    IF v_pm IS NOT NULL THEN
        BEGIN
          IF pg_catalog.to_regclass(pg_catalog.format('%I.part_config', v_pm)) IS NOT NULL THEN
            EXECUTE pg_catalog.format('SELECT EXISTS (SELECT 1 FROM %I.part_config c WHERE c.parent_table OPERATOR(pg_catalog.=) $1)', v_pm)
               INTO v_found
              USING (SELECT n.nspname OPERATOR(pg_catalog.||) '.' OPERATOR(pg_catalog.||) c.relname
                       FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) c.relnamespace
                      WHERE c.oid OPERATOR(pg_catalog.=) p_relid::pg_catalog.oid);
          END IF;
        EXCEPTION WHEN OTHERS THEN
            -- the answer is not known (no SELECT on the table, another shape): the table is refused rather than let through
            RETURN QUERY SELECT 'blocker'::pg_catalog.text, 'partman_parent'::pg_catalog.text, p_relid::pg_catalog.regclass::pg_catalog.text,
                                v_pfx OPERATOR(pg_catalog.||) pg_catalog.format('it cannot be told whether the table is the parent of a pg_partman set (%s); SELECT on %I.part_config is needed', SQLERRM, v_pm);
            v_found := false;
        END;
        IF v_found THEN
            RETURN QUERY SELECT 'blocker'::pg_catalog.text, 'partman_parent'::pg_catalog.text, p_relid::pg_catalog.regclass::pg_catalog.text,
                                v_pfx OPERATOR(pg_catalog.||) 'the table is the parent of a pg_partman set, which creates and drops its partitions by its own functions; KingresDB keeps time partitions with kingres_timepart';
        END IF;
    END IF;
END;
$$;
REVOKE ALL ON FUNCTION kingres.internal_extension_rule_blockers(text, regclass, jsonb) FROM PUBLIC;

-- The report of a table (0.9) with the rows of the extension rules added for a distribution.
ALTER FUNCTION kingres.table_change_report(text, regclass, jsonb) RENAME TO internal_table_change_report_09;
CREATE FUNCTION kingres.table_change_report(kind text, relation regclass,
                                            options jsonb DEFAULT '{}'::jsonb)
    RETURNS TABLE (severity text, code text, object text, detail text)
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
BEGIN
    RETURN QUERY SELECT b.severity, b.code, b.object, b.detail FROM kingres.internal_table_change_report_09(kind, relation, options) b;
    RETURN QUERY SELECT r.severity, r.code, r.object, r.detail FROM kingres.internal_extension_rule_blockers(kind, relation, options) r;
END;
$$;
COMMENT ON FUNCTION kingres.table_change_report(text, regclass, jsonb) IS
    'What a change of a table would meet: blockers, warnings and notes, without changing anything (the storage of the table and the extensions it uses included)';
SELECT kingres.internal_copy_function_acl('kingres.internal_table_change_report_09(text, regclass, jsonb)'::regprocedure, 'kingres.table_change_report(text, regclass, jsonb)'::regprocedure);
REVOKE ALL ON FUNCTION kingres.internal_table_change_report_09(text, regclass, jsonb) FROM PUBLIC;

-- The checks of create_distributed_table() and create_reference_table(): a blocker of the extension rules is KE005, before anything else is asked of the nodes.
ALTER FUNCTION kingres.internal_raise_blockers(text, regclass, jsonb) RENAME TO internal_raise_blockers_09;
CREATE FUNCTION kingres.internal_raise_blockers(p_kind text, p_relid regclass, p_options jsonb)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_rows  pg_catalog.text[];
    v_codes pg_catalog.text[];
    v_n     pg_catalog.int4;
BEGIN
    SELECT pg_catalog.array_agg(t.detail ORDER BY t.o), pg_catalog.array_agg(t.code ORDER BY t.o) INTO v_rows, v_codes
      FROM (SELECT r.detail, r.code, pg_catalog.row_number() OVER () AS o
              FROM kingres.internal_extension_rule_blockers(p_kind, p_relid, p_options) r WHERE r.severity OPERATOR(pg_catalog.=) 'blocker') t;
    v_n := COALESCE(pg_catalog.cardinality(v_rows), 0);
    IF v_n OPERATOR(pg_catalog.=) 1 THEN
        RAISE EXCEPTION '%', v_rows[1]
            USING ERRCODE = 'KE005', HINT = 'kingres.table_change_report() lists what prevents the change, with the warnings and notes.';
    ELSIF v_n OPERATOR(pg_catalog.>) 1 THEN
        RAISE EXCEPTION '% problems with the extensions of table "%" prevent the change', v_n, p_relid
            USING ERRCODE = 'KE005',
                  DETAIL = (SELECT pg_catalog.string_agg(pg_catalog.format('%s: %s', v_codes[i], v_rows[i]), E'\n' ORDER BY i) FROM pg_catalog.generate_subscripts(v_rows, 1) AS i),
                  HINT = 'kingres.table_change_report() lists them with the warnings and notes.';
    END IF;
    PERFORM kingres.internal_raise_blockers_09(p_kind, p_relid, p_options);
END;
$$;
SELECT kingres.internal_copy_function_acl('kingres.internal_raise_blockers_09(text, regclass, jsonb)'::regprocedure, 'kingres.internal_raise_blockers(text, regclass, jsonb)'::regprocedure);
REVOKE ALL ON FUNCTION kingres.internal_raise_blockers_09(text, regclass, jsonb) FROM PUBLIC;

-- ---------------------------------------------------------------------------
-- The package check of a standby at its registration, and the preload findings of check_cluster
-- ---------------------------------------------------------------------------

-- The SHA-256 of the file of a library (a name as pg_proc.probin has it, "$libdir/name" or "name") in the library directory of this server, or NULL when the file is not there.
CREATE FUNCTION kingres.internal_file_digest(p_library text)
    RETURNS text
    AS 'MODULE_PATHNAME', 'kingres_internal_file_digest'
    LANGUAGE C STABLE STRICT
    SET search_path = pg_catalog, kingres, pg_temp;
REVOKE ALL ON FUNCTION kingres.internal_file_digest(text) FROM PUBLIC;

-- What this server has of the libraries of an extension: "library=digest;..." for every library that a function of the extension names (a library that is not there says "missing").
-- Two servers of one build give the same text; a standby that lacks a library, or has another build, does not.
CREATE FUNCTION kingres.internal_ext_package(p_name text)
    RETURNS text
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT COALESCE(pg_catalog.string_agg(l.lib OPERATOR(pg_catalog.||) '=' OPERATOR(pg_catalog.||) COALESCE(kingres.internal_file_digest(l.lib), 'missing'), ';' ORDER BY l.lib), '')
  FROM (SELECT DISTINCT p.probin AS lib
          FROM pg_catalog.pg_proc p
          JOIN pg_catalog.pg_depend d ON d.classid OPERATOR(pg_catalog.=) 'pg_catalog.pg_proc'::pg_catalog.regclass AND d.objid OPERATOR(pg_catalog.=) p.oid AND d.deptype OPERATOR(pg_catalog.=) 'e'
          JOIN pg_catalog.pg_extension e ON e.oid OPERATOR(pg_catalog.=) d.refobjid AND e.extname OPERATOR(pg_catalog.=) p_name
         WHERE p.probin IS NOT NULL) l;
$$;
REVOKE ALL ON FUNCTION kingres.internal_ext_package(text) FROM PUBLIC;

-- The managed extensions that a standby of a group must have the files of: every one that is not placed on the map group only.
CREATE FUNCTION kingres.internal_package_targets()
    RETURNS TABLE (name text, version text)
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT r.name::pg_catalog.text, r.version
  FROM kingres.extension_registry r
 WHERE r.state OPERATOR(pg_catalog.=) 'managed'
   AND COALESCE(kingres.internal_registry_entry(r.name::pg_catalog.text) OPERATOR(pg_catalog.->>) 'placement', 'everywhere') OPERATOR(pg_catalog.<>) 'mapGroup'
 ORDER BY r.installed_at, r.name;
$$;
REVOKE ALL ON FUNCTION kingres.internal_package_targets() FROM PUBLIC;

-- The libraries that the managed extensions need preloaded (needsPreload), as the registry spells them (the C side compares names without "$libdir/" and the suffix).
CREATE FUNCTION kingres.internal_package_libraries()
    RETURNS SETOF text
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT DISTINCT lib.value
  FROM kingres.extension_registry r
  CROSS JOIN LATERAL kingres.internal_registry_entry(r.name::pg_catalog.text) AS e(entry)
  CROSS JOIN LATERAL pg_catalog.jsonb_array_elements_text(e.entry OPERATOR(pg_catalog.->) 'preload') AS lib(value)
 WHERE r.state OPERATOR(pg_catalog.=) 'managed' AND (e.entry OPERATOR(pg_catalog.->>) 'needsPreload') OPERATOR(pg_catalog.=) 'true';
$$;
REVOKE ALL ON FUNCTION kingres.internal_package_libraries() FROM PUBLIC;

-- Who can plant objects in a schema that an extension runs its script in: the owner (unless a superuser, the caller or pg_database_owner), PUBLIC or a role
-- (the same set) that holds CREATE.  NULL when nobody can.  The event trigger of CREATE EXTENSION and ALTER EXTENSION asks it about the schema the extension
-- has, the C check of the statement asked about the schema that the statement names.
-- Callable by PUBLIC on purpose: the event trigger of CREATE EXTENSION runs as the installer, who may be a role that is not a superuser; it reads catalogues only.
CREATE FUNCTION kingres.internal_schema_open_holder(p_schema oid)
    RETURNS text
    LANGUAGE plpgsql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_owner pg_catalog.oid;
    v_me    pg_catalog.oid := (SELECT r.oid FROM pg_catalog.pg_roles r WHERE r.rolname OPERATOR(pg_catalog.=) current_user);
    v_who   pg_catalog.text;
BEGIN
    SELECT n.nspowner INTO v_owner FROM pg_catalog.pg_namespace n WHERE n.oid OPERATOR(pg_catalog.=) p_schema;
    IF NOT FOUND THEN
        RETURN NULL;
    END IF;
    SELECT r.rolname INTO v_who
      FROM pg_catalog.pg_roles r
     WHERE r.oid OPERATOR(pg_catalog.=) v_owner AND NOT r.rolsuper AND r.oid OPERATOR(pg_catalog.<>) v_me AND r.rolname OPERATOR(pg_catalog.<>) 'pg_database_owner';
    IF v_who IS NOT NULL THEN
        RETURN v_who OPERATOR(pg_catalog.||) ' owns it';
    END IF;
    SELECT CASE WHEN a.grantee OPERATOR(pg_catalog.=) 0 THEN 'PUBLIC' ELSE g.rolname::pg_catalog.text END INTO v_who
      FROM pg_catalog.pg_namespace n,
           LATERAL pg_catalog.aclexplode(COALESCE(n.nspacl, pg_catalog.acldefault('n', n.nspowner))) a
      LEFT JOIN pg_catalog.pg_roles g ON g.oid OPERATOR(pg_catalog.=) a.grantee
     WHERE n.oid OPERATOR(pg_catalog.=) p_schema AND a.privilege_type OPERATOR(pg_catalog.=) 'CREATE'
       AND (a.grantee OPERATOR(pg_catalog.=) 0
            OR (NOT g.rolsuper AND g.oid OPERATOR(pg_catalog.<>) v_me AND g.rolname OPERATOR(pg_catalog.<>) 'pg_database_owner'))
     ORDER BY a.grantee
     LIMIT 1;
    RETURN v_who;
END;
$$;

-- The list of libraries of a shared_preload_libraries value, in order, without spaces and quotes.
CREATE FUNCTION kingres.internal_preload_list(p_value text)
    RETURNS text[]
    LANGUAGE sql IMMUTABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT COALESCE(pg_catalog.array_agg(x.lib ORDER BY x.ord), '{}'::pg_catalog.text[])
  FROM (SELECT pg_catalog.btrim(pg_catalog.btrim(i.item), '"') AS lib, i.ord
          FROM pg_catalog.unnest(pg_catalog.string_to_array(COALESCE(p_value, ''), ',')) WITH ORDINALITY AS i(item, ord)) x
 WHERE x.lib OPERATOR(pg_catalog.<>) '';
$$;

-- check_cluster: the libraries that a managed extension needs and a server has not loaded (extension_library_not_loaded), and servers whose preload lists differ
-- (preload_differs; hook_order_differs when it is the same set in another order, because the library loaded last is called first).  Standbys are asked too: a promoted
-- standby that lacks the library runs without the hook or the worker.
CREATE FUNCTION kingres.internal_check_preload(p_skip int[] DEFAULT '{}')
    RETURNS TABLE (check_name text, node_id int, object text, detail text)
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    n       pg_catalog.record;
    x       pg_catalog.record;
    v_loc   pg_catalog.int4;
    v_mine  pg_catalog.text[];
    v_list  pg_catalog.text[];
    v_pkg   pg_catalog.text;
BEGIN
    PERFORM kingres.internal_require_superuser();
    SELECT l.node_id INTO v_loc FROM kingres.local_node l;
    v_mine := kingres.internal_preload_list(pg_catalog.current_setting('shared_preload_libraries'));
    FOR x IN SELECT r.name, lib.value AS lib
               FROM kingres.extension_registry r
               CROSS JOIN LATERAL kingres.internal_registry_entry(r.name::pg_catalog.text) AS e(entry)
               CROSS JOIN LATERAL pg_catalog.jsonb_array_elements_text(e.entry OPERATOR(pg_catalog.->) 'preload') AS lib(value)
              WHERE r.state OPERATOR(pg_catalog.=) 'managed' AND (e.entry OPERATOR(pg_catalog.->>) 'needsPreload') OPERATOR(pg_catalog.=) 'true'
              ORDER BY r.name, lib.value LOOP
        IF NOT (x.lib OPERATOR(pg_catalog.=) ANY (v_mine)) THEN
            check_name := 'extension_library_not_loaded'; node_id := v_loc; object := x.name::pg_catalog.text;
            detail := pg_catalog.format('extension %s needs the library %s in shared_preload_libraries, and this node has not loaded it', x.name, x.lib);
            RETURN NEXT;
        END IF;
    END LOOP;
    FOR n IN SELECT nd.node_id AS id, nd.role FROM kingres.node nd
              WHERE nd.is_active AND nd.node_id OPERATOR(pg_catalog.<>) COALESCE(v_loc, 0) AND NOT (nd.node_id OPERATOR(pg_catalog.=) ANY (p_skip)) ORDER BY nd.node_id LOOP
        BEGIN
            v_list := kingres.internal_preload_list(kingres.internal_exec_scalar(n.id, 'SELECT pg_catalog.current_setting(''shared_preload_libraries'')'));
            FOR x IN SELECT r.name, lib.value AS lib
                       FROM kingres.extension_registry r
                       CROSS JOIN LATERAL kingres.internal_registry_entry(r.name::pg_catalog.text) AS e(entry)
                       CROSS JOIN LATERAL pg_catalog.jsonb_array_elements_text(e.entry OPERATOR(pg_catalog.->) 'preload') AS lib(value)
                      WHERE r.state OPERATOR(pg_catalog.=) 'managed' AND (e.entry OPERATOR(pg_catalog.->>) 'needsPreload') OPERATOR(pg_catalog.=) 'true'
                      ORDER BY r.name, lib.value LOOP
                IF NOT (x.lib OPERATOR(pg_catalog.=) ANY (v_list)) THEN
                    check_name := 'extension_library_not_loaded'; node_id := n.id; object := x.name::pg_catalog.text;
                    detail := pg_catalog.format('extension %s needs the library %s in shared_preload_libraries, and node %s (%s) has not loaded it', x.name, x.lib, n.id, n.role);
                    RETURN NEXT;
                END IF;
            END LOOP;
            -- the files of the libraries of every managed extension must be the same as here (a standby that could not be asked at its registration is met here)
            BEGIN
            FOR x IN SELECT t.name, kingres.internal_ext_package(t.name) AS mine FROM kingres.internal_package_targets() t ORDER BY t.name LOOP
                v_pkg := kingres.internal_exec_scalar(n.id, pg_catalog.format('SELECT kingres.internal_ext_package(%L)', x.name));
                IF v_pkg IS DISTINCT FROM x.mine OR x.mine OPERATOR(pg_catalog.~~) '%=missing%' THEN
                    check_name := 'extension_package_differs'; node_id := n.id; object := x.name::pg_catalog.text;
                    detail := pg_catalog.format('the libraries of extension %s on node %s (%s) are not those of this node (%s here, %s there)', x.name, n.id, n.role,
                                                CASE WHEN x.mine = '' THEN '(no library)' ELSE x.mine END, COALESCE(NULLIF(v_pkg, ''), '(no library or no answer)'));
                    RETURN NEXT;
                END IF;
            END LOOP;
            EXCEPTION WHEN OTHERS THEN
                NULL;       -- the files could not be compared: the other findings of the node still count
            END;
            IF (SELECT pg_catalog.array_agg(i ORDER BY i) FROM pg_catalog.unnest(v_list) AS i) IS DISTINCT FROM (SELECT pg_catalog.array_agg(i ORDER BY i) FROM pg_catalog.unnest(v_mine) AS i) THEN
                check_name := 'preload_differs'; node_id := n.id; object := 'shared_preload_libraries';
                detail := pg_catalog.format('node %s (%s) loads %s and this node loads %s', n.id, n.role, pg_catalog.array_to_string(v_list, ','), pg_catalog.array_to_string(v_mine, ','));
                RETURN NEXT;
            ELSIF v_list IS DISTINCT FROM v_mine THEN
                check_name := 'hook_order_differs'; node_id := n.id; object := 'shared_preload_libraries';
                detail := pg_catalog.format('node %s (%s) loads %s and this node loads %s: the same libraries in another order, so their hooks are called in another order', n.id, n.role, pg_catalog.array_to_string(v_list, ','), pg_catalog.array_to_string(v_mine, ','));
                RETURN NEXT;
            END IF;
        EXCEPTION WHEN OTHERS THEN
            -- a node that cannot be asked is reported by the base check (node_unreachable, standby not streaming), not here
            NULL;
        END;
    END LOOP;
END;
$$;
REVOKE ALL ON FUNCTION kingres.internal_check_preload(int[]) FROM PUBLIC;

-- ---------------------------------------------------------------------------
-- The extensions that are there when the extension is updated: recorded, nothing is dropped and nothing is refused
-- ---------------------------------------------------------------------------

SELECT kingres.internal_ext_sync(e.extname::pg_catalog.text) FROM pg_catalog.pg_extension e ORDER BY e.extname;

