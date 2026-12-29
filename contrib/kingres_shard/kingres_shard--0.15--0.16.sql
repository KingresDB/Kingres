-- SPDX-License-Identifier: AGPL-3.0-only
-- Portions Copyright (c) 2026, RooyeKhat Media Co
--
-- kingres_shard--0.15--0.16.sql
--   Upgrade of the kingres_shard extension from version 0.15 to 0.16, the version of release 0.6.1.  The result is identical to installing
--   kingres_shard--0.16.sql (the "upgrade" regression test compares the two).  kingres_shard--0.16.sql is the 0.15 install script with this script
--   appended; regenerate it with mk-install-script.sh when this file changes.

\echo Use "ALTER EXTENSION kingres_shard UPDATE TO '0.16'" to load this file. \quit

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

-- internal_check_node_versions(): asks for 0.16, the version of this release, on every node.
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
        IF v IS DISTINCT FROM '0.16' THEN
            RAISE EXCEPTION 'node % (%:%) has kingres_shard %, a bucket move needs 0.16 on every node',
                n.node_id, n.host, n.port, COALESCE(NULLIF(v, ''), '(not installed)')
                USING ERRCODE = 'object_not_in_prerequisite_state',
                      HINT = 'Run ALTER EXTENSION kingres_shard UPDATE on that node, after the new library is loaded there.';
        END IF;
    END LOOP;
END;
$$;


-- ---------------------------------------------------------------------------
-- The bound of a user partition of a distributed table
-- ---------------------------------------------------------------------------
--
-- kingres.dist_partition.bound held the text that was given to create_partition() or attach_partition(), and kingres_timepart reads it as
-- ISO, MDY: a day written first was another day there, and a retention policy dropped a partition that holds rows inside it.  From 0.16 on
-- the column holds what a leaf of the partition has, written in one form.

-- What follows FOR VALUES (or DEFAULT) in the bound of a partition, whatever the settings of the session are.
CREATE FUNCTION kingres.internal_canonical_bound(p_rel regclass)
    RETURNS text
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, pg_temp
    SET datestyle = 'ISO, MDY'
    SET intervalstyle = 'postgres'
    SET timezone = 'UTC'
    SET extra_float_digits = 3
    SET bytea_output = 'hex'
    AS $$
SELECT pg_catalog.regexp_replace(pg_catalog.pg_get_expr(c.relpartbound, c.oid), '^FOR VALUES ', '')
  FROM pg_catalog.pg_class c WHERE c.oid OPERATOR(pg_catalog.=) p_rel::pg_catalog.oid AND c.relispartition;
$$;

-- The canonical bound of a new user partition, taken from one of its leaves: of this node when it holds a bucket, else of a node that does,
-- inside the remote branch of this transaction (which is where the leaf is, not yet committed).
CREATE FUNCTION kingres.internal_stored_bound(p_colocation int4, p_nsp name, p_name name)
    RETURNS text
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_self  pg_catalog.int4 := (SELECT l.node_id FROM kingres.local_node l);
    v_node  pg_catalog.int4;
    v_leaf  pg_catalog.text;
    v_bound pg_catalog.text;
BEGIN
    SELECT n.node_id, pg_catalog.format('%I.%I', p_nsp, p_name OPERATOR(pg_catalog.||) '_b' OPERATOR(pg_catalog.||) pg_catalog.lpad(m.bucket::pg_catalog.text, 4, '0'))
      INTO v_node, v_leaf
      FROM kingres.bucket_map m
      JOIN kingres.node n ON n.group_id OPERATOR(pg_catalog.=) m.group_id AND n.role OPERATOR(pg_catalog.=) 'primary' AND n.is_active
     WHERE m.colocation_id OPERATOR(pg_catalog.=) p_colocation
     ORDER BY n.node_id OPERATOR(pg_catalog.=) v_self DESC, m.bucket
     LIMIT 1;
    IF v_node OPERATOR(pg_catalog.=) v_self THEN
        v_bound := kingres.internal_canonical_bound(v_leaf::pg_catalog.regclass);
    ELSIF v_node IS NOT NULL THEN
        v_bound := kingres.internal_branch_scalar(v_node, pg_catalog.format('SELECT kingres.internal_canonical_bound(%L::pg_catalog.regclass)', v_leaf));
    END IF;
    IF v_bound IS NULL THEN
        RAISE EXCEPTION 'the bound of partition "%" cannot be read from a leaf of it', p_name USING ERRCODE = 'object_not_in_prerequisite_state';
    END IF;
    RETURN v_bound;
END;
$$;

-- The user partitions (all, or one) with the bound that the catalog has and the one that their leaves have on every node that owns a bucket.
-- agreed is set only when every leaf of every owner could be read and all are the same; problem says 'differ' or 'unreadable' else.
-- p_leaves is what the caller has read already: {node_id: {"[schema, leaf]": bound}}; NULL reads the nodes here.
CREATE FUNCTION kingres.internal_partition_bounds(p_parent regclass DEFAULT NULL, p_name name DEFAULT NULL, p_leaves jsonb DEFAULT NULL)
    RETURNS TABLE (parent regclass, partition_name name, stored text, agreed text, problem text, detail text)
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_all   pg_catalog.jsonb := COALESCE(p_leaves, '{}'::pg_catalog.jsonb);
    n       pg_catalog.record;
    p       pg_catalog.record;
    l       pg_catalog.record;
    v_names pg_catalog.text[];
    v_seen  pg_catalog.text[];
    v_said  pg_catalog.text[];
    v_bad   pg_catalog.text[];
    v_b     pg_catalog.text;
    v_count pg_catalog.int4;
    v_want  pg_catalog.int4;
BEGIN
    IF p_leaves IS NULL THEN
        FOR n IN SELECT nd.node_id AS id, nd.group_id AS grp FROM kingres.node nd WHERE nd.role OPERATOR(pg_catalog.=) 'primary' AND nd.is_active ORDER BY nd.node_id LOOP
            SELECT pg_catalog.array_agg(q.partition_name OPERATOR(pg_catalog.||) '_b' OPERATOR(pg_catalog.||) pg_catalog.lpad(m.bucket::pg_catalog.text, 4, '0'))
              INTO v_names
              FROM kingres.dist_partition q
              JOIN kingres.dist_table d ON d.relid OPERATOR(pg_catalog.=) q.parent
              JOIN kingres.bucket_map m ON m.colocation_id OPERATOR(pg_catalog.=) d.colocation_id AND m.group_id OPERATOR(pg_catalog.=) n.grp
             WHERE (p_parent IS NULL OR q.parent OPERATOR(pg_catalog.=) p_parent) AND (p_name IS NULL OR q.partition_name OPERATOR(pg_catalog.=) p_name);
            IF v_names IS NULL THEN
                CONTINUE;
            END IF;
            BEGIN
                -- this node is read by this session itself, not over a connection to itself
                DECLARE
                    v_one pg_catalog.text;
                BEGIN
                    IF n.id OPERATOR(pg_catalog.=) (SELECT ln.node_id FROM kingres.local_node ln) THEN
                        EXECUTE kingres.internal_leaf_bounds_sql(v_names) INTO v_one;
                    ELSE
                        v_one := kingres.internal_exec_scalar(n.id, kingres.internal_leaf_bounds_sql(v_names), 60000);
                    END IF;
                    v_all := v_all OPERATOR(pg_catalog.||) pg_catalog.jsonb_build_object(n.id::pg_catalog.text, v_one::pg_catalog.jsonb);
                END;
            EXCEPTION WHEN OTHERS THEN
                NULL;    -- the node is not in v_all: its leaves cannot be read
            END;
        END LOOP;
    END IF;
    FOR p IN SELECT q.parent AS rel, q.partition_name AS pname, q.bound AS bound, d.colocation_id AS colo, s.nspname AS nsp
               FROM kingres.dist_partition q
               JOIN kingres.dist_table d ON d.relid OPERATOR(pg_catalog.=) q.parent
               JOIN pg_catalog.pg_class c ON c.oid OPERATOR(pg_catalog.=) q.parent::pg_catalog.oid
               JOIN pg_catalog.pg_namespace s ON s.oid OPERATOR(pg_catalog.=) c.relnamespace
              WHERE (p_parent IS NULL OR q.parent OPERATOR(pg_catalog.=) p_parent) AND (p_name IS NULL OR q.partition_name OPERATOR(pg_catalog.=) p_name)
              ORDER BY q.parent::pg_catalog.text, q.partition_name LOOP
        v_seen := '{}'; v_said := '{}'; v_bad := '{}'; v_count := 0;
        SELECT pg_catalog.count(*)::pg_catalog.int4 INTO v_want FROM kingres.bucket_map m WHERE m.colocation_id OPERATOR(pg_catalog.=) p.colo;
        FOR l IN SELECT nd.node_id AS id, m.bucket AS b
                   FROM kingres.bucket_map m
                   JOIN kingres.node nd ON nd.group_id OPERATOR(pg_catalog.=) m.group_id AND nd.role OPERATOR(pg_catalog.=) 'primary' AND nd.is_active
                  WHERE m.colocation_id OPERATOR(pg_catalog.=) p.colo ORDER BY nd.node_id, m.bucket LOOP
            v_b := (v_all OPERATOR(pg_catalog.->) l.id::pg_catalog.text) OPERATOR(pg_catalog.->>) pg_catalog.jsonb_build_array(p.nsp,
                        p.pname OPERATOR(pg_catalog.||) '_b' OPERATOR(pg_catalog.||) pg_catalog.lpad(l.b::pg_catalog.text, 4, '0'))::pg_catalog.text;
            IF v_b IS NULL THEN
                v_bad := pg_catalog.array_append(v_bad, pg_catalog.format('node %s, bucket %s', l.id, l.b));
                CONTINUE;
            END IF;
            v_count := v_count OPERATOR(pg_catalog.+) 1;
            IF NOT (pg_catalog.format('node %s has %s', l.id, v_b) OPERATOR(pg_catalog.=) ANY (v_said)) THEN
                v_said := pg_catalog.array_append(v_said, pg_catalog.format('node %s has %s', l.id, v_b));
            END IF;
            IF NOT (v_b OPERATOR(pg_catalog.=) ANY (v_seen)) THEN
                v_seen := pg_catalog.array_append(v_seen, v_b);
            END IF;
        END LOOP;
        parent := p.rel; partition_name := p.pname; stored := p.bound; agreed := NULL; problem := NULL; detail := NULL;
        IF pg_catalog.cardinality(v_seen) OPERATOR(pg_catalog.>) 1 THEN
            problem := 'differ';
            detail := 'the leaves differ between nodes: ' OPERATOR(pg_catalog.||) pg_catalog.array_to_string(v_said, '; ');
        ELSIF v_count OPERATOR(pg_catalog.<>) v_want OR v_want OPERATOR(pg_catalog.=) 0 THEN
            problem := 'unreadable';
            detail := 'not every leaf can be read: ' OPERATOR(pg_catalog.||) pg_catalog.array_to_string(v_bad[1:8], '; ');
        ELSE
            agreed := v_seen[1];
        END IF;
        RETURN NEXT;
    END LOOP;
END;
$$;

-- The query that reads the bounds of the named leaves on a node.
CREATE FUNCTION kingres.internal_leaf_bounds_sql(p_names text[])
    RETURNS text
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, pg_temp
    AS $$
SELECT pg_catalog.format('SELECT COALESCE(pg_catalog.jsonb_object_agg(pg_catalog.jsonb_build_array(s.nspname, c.relname)::pg_catalog.text, kingres.internal_canonical_bound(c.oid::pg_catalog.regclass)), ''{}''::pg_catalog.jsonb)::pg_catalog.text '
                         'FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace s ON s.oid OPERATOR(pg_catalog.=) c.relnamespace '
                         'WHERE c.relkind OPERATOR(pg_catalog.=) ''r'' AND c.relispartition AND c.relname OPERATOR(pg_catalog.=) ANY (%L::pg_catalog.text[])', p_names);
$$;

-- Write into the catalog the bound that the leaves have, for every user partition on whose bound all nodes agree.  A partition whose leaves
-- differ or cannot be read is left as it is, with a warning: it is never guessed.
CREATE FUNCTION kingres.repair_partition_bounds()
    RETURNS TABLE (parent regclass, partition_name name, result text, detail text)
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    r         pg_catalog.record;
    v_changed pg_catalog.bool := false;
BEGIN
    PERFORM kingres.internal_require_superuser();
    PERFORM kingres.internal_require_map_group();
    PERFORM kingres.internal_require_version('0.16');
    PERFORM kingres.internal_require_read_committed('repair_partition_bounds()');
    SET LOCAL lock_timeout = '5s';
    LOCK TABLE kingres.map_version IN EXCLUSIVE MODE;
    FOR r IN SELECT * FROM kingres.internal_partition_bounds() LOOP
        parent := r.parent; partition_name := r.partition_name;
        IF r.problem IS NOT NULL THEN
            result := 'left'; detail := r.detail;
            RAISE WARNING 'kingres_shard: the bound of partition "%" of table "%" is left as it is: %', r.partition_name, r.parent, r.detail;
            RETURN NEXT;
        ELSIF r.agreed IS DISTINCT FROM r.stored THEN
            UPDATE kingres.dist_partition q SET bound = r.agreed
             WHERE q.parent OPERATOR(pg_catalog.=) r.parent AND q.partition_name OPERATOR(pg_catalog.=) r.partition_name;
            v_changed := true;
            result := 'repaired'; detail := pg_catalog.format('%s -> %s', r.stored, r.agreed);
            RETURN NEXT;
        END IF;
    END LOOP;
    IF v_changed THEN
        PERFORM kingres.sync_catalog();
    END IF;
END;
$$;
COMMENT ON FUNCTION kingres.repair_partition_bounds() IS
    'Write into the catalog the bounds that the leaves of the user partitions have, where every node agrees; run once every node is at 0.16';

-- Refuse unless the bound of the catalog is the one of every leaf.
CREATE FUNCTION kingres.internal_require_verified_bound(p_parent regclass, p_name name)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    r pg_catalog.record;
BEGIN
    SELECT * INTO r FROM kingres.internal_partition_bounds(p_parent, p_name);
    IF r.problem IS NOT NULL OR r.agreed IS DISTINCT FROM r.stored THEN
        RAISE EXCEPTION 'partition_bound_unverified: partition "%" of table "%" is not dropped or detached by a time partition policy, and its leaves are not converted: %', p_name, p_parent,
              COALESCE(r.detail, pg_catalog.format('the catalog has %s, the leaves have %s', r.stored, r.agreed))
              USING ERRCODE = 'object_not_in_prerequisite_state',
                    HINT = 'See kingres.check_cluster(), and run SELECT * FROM kingres.repair_partition_bounds() on the map group primary.';
    END IF;
END;
$$;

REVOKE ALL ON FUNCTION kingres.internal_canonical_bound(regclass), kingres.internal_stored_bound(int4, name, name),
    kingres.internal_partition_bounds(regclass, name, jsonb), kingres.internal_leaf_bounds_sql(text[]), kingres.repair_partition_bounds(),
    kingres.internal_require_verified_bound(regclass, name) FROM PUBLIC;

-- ---------------------------------------------------------------------------
-- create_partition() and attach_partition() store the bound of a leaf
-- ---------------------------------------------------------------------------

CREATE OR REPLACE FUNCTION kingres.create_partition(parent regclass, partition_name text, bound text, if_not_exists bool DEFAULT false)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    SET client_min_messages = warning
    AS $$
DECLARE
    c pg_catalog.record;
BEGIN
    SELECT * INTO c FROM kingres.internal_partition_context(parent);
    PERFORM kingres.internal_fault_point('partition_after_lock');
    IF partition_name IS NULL OR pg_catalog.octet_length(partition_name) OPERATOR(pg_catalog.>) 57 THEN
        RAISE EXCEPTION 'partition name "%" is too long or missing: leaf names append 6 characters (_bNNNN), at most 57 bytes', partition_name USING ERRCODE = 'invalid_name';
    END IF;
    IF EXISTS (SELECT 1 FROM kingres.dist_partition p WHERE p.parent OPERATOR(pg_catalog.=) create_partition.parent AND p.partition_name OPERATOR(pg_catalog.=) create_partition.partition_name) THEN
        IF if_not_exists THEN
            RETURN;
        END IF;
        RAISE EXCEPTION 'partition "%" of table "%" already exists', partition_name, parent USING ERRCODE = 'duplicate_table';
    END IF;
    IF pg_catalog.to_regclass(pg_catalog.format('%I.%I', c.nsp, partition_name)) IS NOT NULL THEN
        RAISE EXCEPTION 'relation "%" already exists', partition_name USING ERRCODE = 'duplicate_table';
    END IF;
    PERFORM kingres.internal_check_leaf_budget(parent);
    PERFORM kingres.internal_leaf_everywhere('create', c.colocation, c.nsp, c.rname, partition_name::pg_catalog.name, bound);
    PERFORM kingres.internal_fault_point('partition_after_leaves');
    INSERT INTO kingres.dist_partition (parent, partition_name, bound) VALUES (parent, partition_name, kingres.internal_stored_bound(c.colocation, c.nsp, partition_name::pg_catalog.name));
    PERFORM kingres.sync_catalog();
END;
$$;

CREATE OR REPLACE FUNCTION kingres.attach_partition(parent regclass, partition regclass, bound text)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    SET client_min_messages = warning
    AS $$
DECLARE
    c        pg_catalog.record;
    v_dt     kingres.dist_table%ROWTYPE;
    v_name   pg_catalog.name;
    v_nsp    pg_catalog.name;
    v_cnt    pg_catalog.int8;
    v_own    pg_catalog.text;
BEGIN
    SELECT * INTO c FROM kingres.internal_partition_context(parent);
    PERFORM kingres.internal_fault_point('partition_after_lock');
    SELECT * INTO v_dt FROM kingres.dist_table d WHERE d.relid OPERATOR(pg_catalog.=) partition;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'table "%" is not a distributed table of the group of "%"', partition, parent USING ERRCODE = 'wrong_object_type',
              HINT = 'Create the partition with create_partition() and insert the rows into the parent.';
    END IF;
    IF v_dt.method OPERATOR(pg_catalog.<>) 'hash' OR v_dt.colocation_id OPERATOR(pg_catalog.<>) c.colocation OR v_dt.dist_column OPERATOR(pg_catalog.<>) c.dist_column OR v_dt.partition_method IS NOT NULL THEN
        RAISE EXCEPTION 'table "%" must be a distributed table of the colocation group of "%", on the same distribution column, and not partitioned', partition, parent USING ERRCODE = 'wrong_object_type';
    END IF;
    SELECT n.nspname, cl.relname INTO v_nsp, v_name FROM pg_catalog.pg_class cl JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) cl.relnamespace
     WHERE cl.oid OPERATOR(pg_catalog.=) partition::pg_catalog.oid;
    IF v_nsp OPERATOR(pg_catalog.<>) c.nsp THEN
        RAISE EXCEPTION 'the partition must be in the schema of the table' USING ERRCODE = 'invalid_schema_name';
    END IF;
    -- A bucket move makes the leaves again from the definition of the table and of its partitions: an index, a constraint, a default, a
    -- storage parameter, an owner or privileges that the table has of its own would be lost at the first move (P9C-03)
    SELECT pg_catalog.string_agg(m.what, '; ' ORDER BY m.what) INTO v_own FROM kingres.internal_attach_differences(parent, partition) m(what);
    IF v_own IS NOT NULL THEN
        RAISE EXCEPTION 'table "%" has objects of its own that table "%" does not have: %', partition, parent, v_own
            USING ERRCODE = 'feature_not_supported',
                  DETAIL = 'A bucket move creates the leaves of a partition from the definition of the partitioned table, so they would be lost.',
                  HINT = 'Give the table the same indexes and constraints, owner and privileges as the partitioned table, or create the partition with create_partition() and copy the rows.';
    END IF;
    IF EXISTS (SELECT 1 FROM pg_catalog.pg_constraint k WHERE k.contype OPERATOR(pg_catalog.=) 'f'
                AND (k.conrelid OPERATOR(pg_catalog.=) partition::pg_catalog.oid OR k.confrelid OPERATOR(pg_catalog.=) partition::pg_catalog.oid) AND k.conparentid OPERATOR(pg_catalog.=) 0) THEN
        RAISE EXCEPTION 'table "%" has foreign keys: it cannot be attached in this version', partition USING ERRCODE = 'feature_not_supported';
    END IF;
    IF pg_catalog.octet_length(v_name) OPERATOR(pg_catalog.>) 57 THEN
        RAISE EXCEPTION 'partition name "%" is too long', v_name USING ERRCODE = 'invalid_name';
    END IF;
    PERFORM kingres.internal_check_leaf_budget(parent);
    PERFORM kingres.internal_leaf_everywhere('attach', c.colocation, c.nsp, c.rname, v_name, bound);
    PERFORM kingres.internal_leaf_everywhere('drop_parent', c.colocation, c.nsp, c.rname, v_name, NULL);
    PERFORM kingres.internal_fault_point('partition_after_leaves');
    DELETE FROM kingres.dist_table d WHERE d.relid OPERATOR(pg_catalog.=) partition;
    INSERT INTO kingres.dist_partition (parent, partition_name, bound) VALUES (parent, v_name, kingres.internal_stored_bound(c.colocation, c.nsp, v_name));
    PERFORM kingres.sync_catalog();
END;
$$;

-- ---------------------------------------------------------------------------
-- A time partition policy drops or detaches only a partition whose bound is verified
-- ---------------------------------------------------------------------------
--
-- Every version of kingres_timepart takes the bounds of a distributed table from the catalog, so the check is here, in the two functions
-- that a policy and drop_old_time_partitions() call, right before anything is changed.  A call by a person, not from a function of
-- kingres_timepart, is not checked: it names the partition.  The caller is found by its signature in PG_CONTEXT (timepart_...( or
-- drop_old_time_partitions(), which is not translated: the words around it are (lc_messages), so nothing else of the line is looked at.
-- A false match, such as a function of a user with such a name, only asks for the check: a verified partition is dropped all the same.

CREATE OR REPLACE FUNCTION kingres.drop_partition(parent regclass, partition_name text, missing_ok bool DEFAULT false)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    SET client_min_messages = warning
    AS $$
DECLARE
    c pg_catalog.record;
    v_context pg_catalog.text;
BEGIN
    SELECT * INTO c FROM kingres.internal_partition_context(parent);
    PERFORM kingres.internal_fault_point('partition_after_lock');
    GET DIAGNOSTICS v_context = PG_CONTEXT;
    IF v_context OPERATOR(pg_catalog.~) '(timepart_[a-z0-9_]*|drop_old_time_partitions)\(' AND EXISTS (SELECT 1 FROM kingres.dist_partition p
            WHERE p.parent OPERATOR(pg_catalog.=) drop_partition.parent AND p.partition_name OPERATOR(pg_catalog.=) drop_partition.partition_name) THEN
        PERFORM kingres.internal_require_verified_bound(parent, partition_name::pg_catalog.name);
    END IF;
    IF NOT EXISTS (SELECT 1 FROM kingres.dist_partition p WHERE p.parent OPERATOR(pg_catalog.=) drop_partition.parent AND p.partition_name OPERATOR(pg_catalog.=) drop_partition.partition_name) THEN
        IF missing_ok THEN
            RETURN;
        END IF;
        RAISE EXCEPTION 'partition "%" of table "%" does not exist', partition_name, parent USING ERRCODE = 'undefined_table';
    END IF;
    PERFORM kingres.internal_leaf_everywhere('drop', c.colocation, c.nsp, c.rname, partition_name::pg_catalog.name, NULL);
    PERFORM kingres.internal_fault_point('partition_after_leaves');
    DELETE FROM kingres.dist_partition p WHERE p.parent OPERATOR(pg_catalog.=) drop_partition.parent AND p.partition_name OPERATOR(pg_catalog.=) drop_partition.partition_name;
    PERFORM kingres.sync_catalog();
END;
$$;

CREATE OR REPLACE FUNCTION kingres.detach_partition(parent regclass, partition_name text)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    SET client_min_messages = warning
    AS $$
DECLARE
    c pg_catalog.record;
    v_context pg_catalog.text;
BEGIN
    SELECT * INTO c FROM kingres.internal_partition_context(parent);
    PERFORM kingres.internal_fault_point('partition_after_lock');
    GET DIAGNOSTICS v_context = PG_CONTEXT;
    IF v_context OPERATOR(pg_catalog.~) '(timepart_[a-z0-9_]*|drop_old_time_partitions)\(' AND EXISTS (SELECT 1 FROM kingres.dist_partition p
            WHERE p.parent OPERATOR(pg_catalog.=) detach_partition.parent AND p.partition_name OPERATOR(pg_catalog.=) detach_partition.partition_name) THEN
        PERFORM kingres.internal_require_verified_bound(parent, partition_name::pg_catalog.name);
    END IF;
    IF NOT EXISTS (SELECT 1 FROM kingres.dist_partition p WHERE p.parent OPERATOR(pg_catalog.=) detach_partition.parent AND p.partition_name OPERATOR(pg_catalog.=) detach_partition.partition_name) THEN
        RAISE EXCEPTION 'partition "%" of table "%" does not exist', partition_name, parent USING ERRCODE = 'undefined_table';
    END IF;
    IF pg_catalog.to_regclass(pg_catalog.format('%I.%I', c.nsp, partition_name)) IS NOT NULL THEN
        RAISE EXCEPTION 'relation "%" already exists', partition_name USING ERRCODE = 'duplicate_table';
    END IF;
    IF EXISTS (SELECT 1 FROM pg_catalog.pg_constraint k WHERE k.contype OPERATOR(pg_catalog.=) 'f'
                AND (k.conrelid OPERATOR(pg_catalog.=) parent::pg_catalog.oid OR k.confrelid OPERATOR(pg_catalog.=) parent::pg_catalog.oid) AND k.conparentid OPERATOR(pg_catalog.=) 0) THEN
        RAISE EXCEPTION 'table "%" has foreign keys: a partition cannot be detached in this version', parent USING ERRCODE = 'feature_not_supported';
    END IF;
    PERFORM kingres.internal_leaf_everywhere('make_parent', c.colocation, c.nsp, c.rname, partition_name::pg_catalog.name, c.dist_column::pg_catalog.text);
    PERFORM kingres.internal_leaf_everywhere('detach', c.colocation, c.nsp, c.rname, partition_name::pg_catalog.name, NULL);
    PERFORM kingres.internal_fault_point('partition_after_leaves');
    DELETE FROM kingres.dist_partition p WHERE p.parent OPERATOR(pg_catalog.=) detach_partition.parent AND p.partition_name OPERATOR(pg_catalog.=) detach_partition.partition_name;
    INSERT INTO kingres.dist_table (relid, method, dist_column, colocation_id)
    VALUES (pg_catalog.to_regclass(pg_catalog.format('%I.%I', c.nsp, partition_name)), 'hash', c.dist_column, c.colocation);
    PERFORM kingres.sync_catalog();
END;
$$;

-- ---------------------------------------------------------------------------
-- check_cluster(): the bounds of the catalog against the leaves (dist_partition_bound)
-- ---------------------------------------------------------------------------

CREATE OR REPLACE FUNCTION kingres.internal_check_partitions()
    RETURNS TABLE (check_name text, node_id int, object text, detail text)
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    n pg_catalog.record;
    r pg_catalog.jsonb;
    x pg_catalog.record;
    v_leaves pg_catalog.jsonb := '{}';
    v_names  pg_catalog.text[];
BEGIN
    IF pg_catalog.to_regclass('kingres.dist_partition') IS NULL OR NOT EXISTS (SELECT 1 FROM kingres.dist_partition) THEN
        RETURN;
    END IF;
    FOR n IN SELECT nd.node_id AS id, nd.group_id AS grp FROM kingres.node nd WHERE nd.role OPERATOR(pg_catalog.=) 'primary' AND nd.is_active ORDER BY nd.node_id LOOP
        BEGIN
            r := kingres.internal_node_exec(n.id,
                'SELECT COALESCE(pg_catalog.jsonb_agg(c.relname), ''[]''::pg_catalog.jsonb) FROM pg_catalog.pg_class c WHERE c.relkind OPERATOR(pg_catalog.=) ''r'' AND c.relispartition AND c.relname OPERATOR(pg_catalog.~) ''_b[0-9]{4}$''');
            r := (r OPERATOR(pg_catalog.->) 0) OPERATOR(pg_catalog.->>) 0;
        EXCEPTION WHEN OTHERS OR query_canceled THEN
            CONTINUE;
        END;
        SELECT pg_catalog.array_agg(q.partition_name OPERATOR(pg_catalog.||) '_b' OPERATOR(pg_catalog.||) pg_catalog.lpad(m.bucket::pg_catalog.text, 4, '0'))
          INTO v_names
          FROM kingres.dist_partition q
          JOIN kingres.dist_table d ON d.relid OPERATOR(pg_catalog.=) q.parent
          JOIN kingres.bucket_map m ON m.colocation_id OPERATOR(pg_catalog.=) d.colocation_id AND m.group_id OPERATOR(pg_catalog.=) n.grp;
        IF v_names IS NOT NULL THEN
            BEGIN
                -- this node is read by this session itself, not over a connection to itself
                DECLARE
                    v_one pg_catalog.text;
                BEGIN
                    IF n.id OPERATOR(pg_catalog.=) (SELECT ln.node_id FROM kingres.local_node ln) THEN
                        EXECUTE kingres.internal_leaf_bounds_sql(v_names) INTO v_one;
                    ELSE
                        v_one := kingres.internal_exec_scalar(n.id, kingres.internal_leaf_bounds_sql(v_names), 60000);
                    END IF;
                    v_leaves := v_leaves OPERATOR(pg_catalog.||) pg_catalog.jsonb_build_object(n.id::pg_catalog.text, v_one::pg_catalog.jsonb);
                END;
            EXCEPTION WHEN OTHERS OR query_canceled THEN
                NULL;    -- the base checks say what is wrong with the node
            END;
        END IF;
        FOR x IN SELECT p.parent::pg_catalog.text AS tbl, l.leaf AS leaf, l.bucket AS bucket
                   FROM kingres.dist_partition p
                   CROSS JOIN LATERAL kingres.partition_leaves(p.parent, p.partition_name) l
                  WHERE l.node_id OPERATOR(pg_catalog.=) n.id
                  ORDER BY p.parent::pg_catalog.text, p.partition_name, l.bucket
        LOOP
            -- the name of the leaf as it is in pg_class: parse_ident takes quotes, doubled quotes and dots in a name apart (P9C-11)
            IF NOT (r OPERATOR(pg_catalog.?) (pg_catalog.parse_ident(x.leaf))[pg_catalog.cardinality(pg_catalog.parse_ident(x.leaf))]) THEN
                check_name := 'dist_partition_mismatch'; node_id := n.id; object := x.leaf;
                detail := pg_catalog.format('the leaf of bucket %s of a partition of %s is missing on the node that owns the bucket', x.bucket, x.tbl);
                RETURN NEXT;
            END IF;
        END LOOP;
    END LOOP;
    RETURN QUERY
    SELECT 'dist_partition_bound'::pg_catalog.text, NULL::pg_catalog.int4,
           pg_catalog.format('%s %I', b.parent, b.partition_name),
           COALESCE(b.detail, pg_catalog.format('the catalog has %s, the leaves of every node have %s: run SELECT * FROM kingres.repair_partition_bounds()', b.stored, b.agreed))
      FROM kingres.internal_partition_bounds(NULL, NULL, v_leaves) b
     WHERE b.problem OPERATOR(pg_catalog.=) 'differ' OR (b.problem IS NULL AND b.agreed IS DISTINCT FROM b.stored);
END;
$$;


-- ---------------------------------------------------------------------------
-- A moved partition: the bound that is attached again is written in the canonical form
-- ---------------------------------------------------------------------------

CREATE OR REPLACE FUNCTION kingres.internal_leaf_op(p_op text, p_nsp name, p_parent name, p_name name, p_bound text, p_buckets int4[])
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    b      pg_catalog.int4;
    bp     pg_catalog.text;
    lf     pg_catalog.text;
    own    pg_catalog.text;
    pb     pg_catalog.text;
    clause pg_catalog.text;
    v_step pg_catalog.jsonb;
    v_rel  pg_catalog.text;
BEGIN
    clause := CASE WHEN pg_catalog.upper(pg_catalog.btrim(p_bound)) OPERATOR(pg_catalog.=) 'DEFAULT' THEN 'DEFAULT' ELSE 'FOR VALUES ' OPERATOR(pg_catalog.||) p_bound END;
    IF p_op OPERATOR(pg_catalog.=) 'make_parent' THEN
        v_step := kingres.internal_step_begin(pg_catalog.format('%I.%I', p_nsp, p_parent)::pg_catalog.regclass);
        PERFORM kingres.internal_step_exec(pg_catalog.format('%I.%I', p_nsp, p_parent)::pg_catalog.regclass,
            pg_catalog.format('CREATE TABLE %I.%I (LIKE %I.%I INCLUDING ALL) PARTITION BY HASH (%I)', v_step OPERATOR(pg_catalog.->>) 'ns', p_name, p_nsp, p_parent, p_bound));
        v_rel := pg_catalog.format('%I.%I', v_step OPERATOR(pg_catalog.->>) 'ns', p_name);
        SELECT pg_catalog.pg_get_userbyid(c.relowner) INTO own FROM pg_catalog.pg_class c
         WHERE c.oid OPERATOR(pg_catalog.=) pg_catalog.format('%I.%I', p_nsp, p_parent)::pg_catalog.regclass::pg_catalog.oid;
        EXECUTE pg_catalog.format('ALTER TABLE %s OWNER TO %I', v_rel, own);
        PERFORM kingres.internal_step_end(pg_catalog.format('%I.%I', p_nsp, p_parent)::pg_catalog.regclass, v_step,
                                          ARRAY[p_name::pg_catalog.text], ARRAY[v_rel::pg_catalog.regclass::pg_catalog.oid]);
        -- the privileges and the comment of the table go to the new table too (P9C-10)
        PERFORM kingres.internal_copy_acl_comment(pg_catalog.format('%I.%I', p_nsp, p_parent)::pg_catalog.regclass,
                                                  pg_catalog.format('%I.%I', p_nsp, p_name)::pg_catalog.regclass);
        RETURN;
    ELSIF p_op OPERATOR(pg_catalog.=) 'drop_parent' THEN
        EXECUTE pg_catalog.format('DROP TABLE %I.%I', p_nsp, p_name);
        RETURN;
    END IF;
    FOREACH b IN ARRAY p_buckets LOOP
        bp := pg_catalog.format('%I.%I', p_nsp, p_parent OPERATOR(pg_catalog.||) '_b' OPERATOR(pg_catalog.||) pg_catalog.lpad(b::pg_catalog.text, 4, '0'));
        lf := pg_catalog.format('%I.%I', p_nsp, p_name OPERATOR(pg_catalog.||) '_b' OPERATOR(pg_catalog.||) pg_catalog.lpad(b::pg_catalog.text, 4, '0'));
        IF p_op OPERATOR(pg_catalog.=) 'create' THEN
            v_step := kingres.internal_step_begin(bp::pg_catalog.regclass);
            v_rel := pg_catalog.format('%I.%I', v_step OPERATOR(pg_catalog.->>) 'ns', p_name OPERATOR(pg_catalog.||) '_b' OPERATOR(pg_catalog.||) pg_catalog.lpad(b::pg_catalog.text, 4, '0'));
            PERFORM kingres.internal_step_exec(bp::pg_catalog.regclass, pg_catalog.format('CREATE TABLE %s (LIKE %s INCLUDING ALL)', v_rel, bp));
            SELECT pg_catalog.pg_get_userbyid(c.relowner) INTO own FROM pg_catalog.pg_class c WHERE c.oid OPERATOR(pg_catalog.=) bp::pg_catalog.regclass::pg_catalog.oid;
            EXECUTE pg_catalog.format('ALTER TABLE %s OWNER TO %I', v_rel, own);
            PERFORM kingres.internal_step_end(bp::pg_catalog.regclass, v_step, ARRAY[(p_name OPERATOR(pg_catalog.||) '_b' OPERATOR(pg_catalog.||) pg_catalog.lpad(b::pg_catalog.text, 4, '0'))::pg_catalog.text],
                                              ARRAY[v_rel::pg_catalog.regclass::pg_catalog.oid]);
            PERFORM kingres.internal_step_exec(bp::pg_catalog.regclass, pg_catalog.format('ALTER TABLE %s ATTACH PARTITION %s %s', bp, lf, clause));
        ELSIF p_op OPERATOR(pg_catalog.=) 'drop' THEN
            EXECUTE pg_catalog.format('DROP TABLE IF EXISTS %s', lf);
        ELSIF p_op OPERATOR(pg_catalog.=) 'detach' THEN
            pb := kingres.internal_canonical_bound(bp::pg_catalog.regclass);
            pb := CASE WHEN pb OPERATOR(pg_catalog.=) 'DEFAULT' THEN pb ELSE 'FOR VALUES ' OPERATOR(pg_catalog.||) pb END;
            PERFORM kingres.internal_step_exec(bp::pg_catalog.regclass, pg_catalog.format('ALTER TABLE %s DETACH PARTITION %s', bp, lf));
            PERFORM kingres.internal_step_exec(pg_catalog.format('%I.%I', p_nsp, p_name)::pg_catalog.regclass, pg_catalog.format('ALTER TABLE %I.%I ATTACH PARTITION %s %s', p_nsp, p_name, lf, pb));
        ELSIF p_op OPERATOR(pg_catalog.=) 'attach' THEN
            PERFORM kingres.internal_step_exec(pg_catalog.format('%I.%I', p_nsp, p_name)::pg_catalog.regclass, pg_catalog.format('ALTER TABLE %I.%I DETACH PARTITION %s', p_nsp, p_name, lf));
            PERFORM kingres.internal_step_exec(bp::pg_catalog.regclass, pg_catalog.format('ALTER TABLE %s ATTACH PARTITION %s %s', bp, lf, clause));
        ELSE
            RAISE EXCEPTION 'unknown partition operation "%"', p_op;
        END IF;
    END LOOP;
END;
$$;

-- ---------------------------------------------------------------------------
-- A deferrable primary key is no replica identity: a move is refused before the publication makes UPDATE and DELETE fail
-- ---------------------------------------------------------------------------

CREATE OR REPLACE FUNCTION kingres.internal_move_inspect(p_role text, p_bucket int, p_bucket_count int, p_tables jsonb)
    RETURNS jsonb
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    t         pg_catalog.record;
    v_ntab    pg_catalog.int4 := pg_catalog.jsonb_array_length(p_tables);
    v_sync    pg_catalog.int4 := LEAST(pg_catalog.current_setting('max_sync_workers_per_subscription')::pg_catalog.int4, v_ntab + 1);
    v_free    pg_catalog.int4;
    v_node    pg_catalog.int4;
    v_out     pg_catalog.jsonb := '[]'::pg_catalog.jsonb;
    v_part    pg_catalog.text;
    v_oid     pg_catalog.oid;
    v_ident   pg_catalog.text;
    v_pk      pg_catalog.bool;
    v_col     pg_catalog.text;
    v_origins pg_catalog.text;
    v_columnar pg_catalog.text;
    v_amname pg_catalog.text;
    v_colver pg_catalog.text;
    v_bam    pg_catalog.text;
BEGIN
    PERFORM kingres.internal_require_superuser();
    SELECT l.node_id INTO v_node FROM kingres.local_node l;

    IF pg_catalog.current_setting('wal_level') OPERATOR(pg_catalog.<>) 'logical' THEN
        RAISE EXCEPTION 'wal_level is "%" on node %, a bucket move needs wal_level = logical', pg_catalog.current_setting('wal_level'), v_node
            USING ERRCODE = 'object_not_in_prerequisite_state',
                  HINT = 'Set wal_level = logical on every node and restart them.';
    END IF;
    IF pg_catalog.current_setting('max_logical_replication_workers')::pg_catalog.int4 < 1 + v_sync THEN
        RAISE EXCEPTION 'max_logical_replication_workers is %, node % needs at least %',
            pg_catalog.current_setting('max_logical_replication_workers'), v_node, 1 + v_sync
            USING ERRCODE = 'object_not_in_prerequisite_state',
                  HINT = 'Raise max_logical_replication_workers (and max_worker_processes) and restart the node.';
    END IF;

    IF p_role OPERATOR(pg_catalog.=) 'source' THEN
        SELECT pg_catalog.current_setting('max_replication_slots')::pg_catalog.int4 - pg_catalog.count(*)
          INTO v_free FROM pg_catalog.pg_replication_slots;
        IF v_free < 1 + v_sync THEN
            RAISE EXCEPTION 'node % has % free replication slots (max_replication_slots = %), a move needs %',
                v_node, v_free, pg_catalog.current_setting('max_replication_slots'), 1 + v_sync
                USING ERRCODE = 'object_not_in_prerequisite_state',
                      HINT = 'Raise max_replication_slots and restart the node, or finish the moves that hold slots.';
        END IF;
        SELECT pg_catalog.current_setting('max_wal_senders')::pg_catalog.int4 - pg_catalog.count(*)
          INTO v_free FROM pg_catalog.pg_stat_replication;
        IF v_free < 1 + v_sync THEN
            RAISE EXCEPTION 'node % has % free WAL senders (max_wal_senders = %), a move needs %',
                v_node, v_free, pg_catalog.current_setting('max_wal_senders'), 1 + v_sync
                USING ERRCODE = 'object_not_in_prerequisite_state',
                      HINT = 'Raise max_wal_senders and restart the node.';
        END IF;
    ELSE
        v_origins := pg_catalog.current_setting('max_active_replication_origins', true);
        IF v_origins IS NOT NULL THEN
            SELECT v_origins::pg_catalog.int4 - pg_catalog.count(*) INTO v_free FROM pg_catalog.pg_replication_origin;
            IF v_free < 1 + v_sync THEN
                RAISE EXCEPTION 'node % has % free replication origins (max_active_replication_origins = %), a move needs %',
                    v_node, v_free, v_origins, 1 + v_sync
                    USING ERRCODE = 'object_not_in_prerequisite_state',
                          HINT = 'Raise max_active_replication_origins and restart the node.';
            END IF;
        END IF;
    END IF;

    FOR t IN SELECT x.schema_name, x.table_name
               FROM pg_catalog.jsonb_to_recordset(p_tables) AS x(schema_name text, table_name text)
    LOOP
        v_part := kingres.internal_bucket_part_name(t.table_name, p_bucket);
        v_oid := pg_catalog.to_regclass(pg_catalog.format('%I.%I', t.schema_name, v_part));
        IF p_role OPERATOR(pg_catalog.=) 'source' THEN
            IF v_oid IS NULL OR NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c
                                             WHERE c.oid OPERATOR(pg_catalog.=) v_oid AND c.relispartition) THEN
                RAISE EXCEPTION 'bucket partition "%.%" is not attached on node %', t.schema_name, v_part, v_node
                    USING ERRCODE = 'object_not_in_prerequisite_state';
            END IF;
            SELECT c.relreplident::pg_catalog.text INTO v_ident FROM pg_catalog.pg_class c WHERE c.oid OPERATOR(pg_catalog.=) v_oid;
            SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_index i
                            WHERE i.indrelid OPERATOR(pg_catalog.=) v_oid AND i.indisprimary AND i.indimmediate AND i.indisvalid) INTO v_pk;
            IF v_ident OPERATOR(pg_catalog.=) 'd' AND NOT v_pk AND EXISTS (SELECT 1 FROM pg_catalog.pg_index i
                            WHERE i.indrelid OPERATOR(pg_catalog.=) v_oid AND i.indisprimary AND NOT i.indimmediate) THEN
                RAISE EXCEPTION 'table "%.%" has a deferrable primary key, which logical replication cannot use as the replica identity', t.schema_name, t.table_name
                    USING ERRCODE = 'object_not_in_prerequisite_state',
                          DETAIL = 'UPDATE and DELETE on the bucket would fail while it is moved.',
                          HINT = 'Make the primary key NOT DEFERRABLE, or set REPLICA IDENTITY FULL on the bucket partitions (the console and API action setReplicaIdentityFull).';
            END IF;
            IF v_ident OPERATOR(pg_catalog.=) 'n' OR (v_ident OPERATOR(pg_catalog.=) 'd' AND NOT v_pk) THEN
                RAISE EXCEPTION 'table "%.%" has no replica identity', t.schema_name, t.table_name
                    USING ERRCODE = 'object_not_in_prerequisite_state',
                          DETAIL = 'Logical replication needs a primary key or REPLICA IDENTITY FULL to replicate updates and deletes of the bucket.',
                          HINT = pg_catalog.format('Add a primary key, or set REPLICA IDENTITY FULL on the bucket partitions of %I.%I on the node that has them (ALTER TABLE is not propagated for it: superuser, kingres_shard.enable_routing = off).', t.schema_name, t.table_name);
            END IF;
            -- S3: a relation that is not heap moves when its changes can be decoded: the copy is made with its access method (the
            -- answer carries it), the initial copy is the stripe-wise COPY and the changes are the decoded inserts of kingres_columnar 0.2.
            -- every relation of the tree is looked at, not the first: one that is neither heap nor columnar stops the move
            SELECT pg_catalog.format('%I.%I', ln.nspname, lc.relname), a.amname INTO v_columnar, v_amname
              FROM pg_catalog.pg_partition_tree(v_oid) pt
              JOIN pg_catalog.pg_class lc ON lc.oid OPERATOR(pg_catalog.=) pt.relid
              JOIN pg_catalog.pg_namespace ln ON ln.oid OPERATOR(pg_catalog.=) lc.relnamespace
              JOIN pg_catalog.pg_am a ON a.oid OPERATOR(pg_catalog.=) lc.relam
             WHERE lc.relkind OPERATOR(pg_catalog.=) 'r' AND a.amname OPERATOR(pg_catalog.<>) 'heap' AND a.amname OPERATOR(pg_catalog.<>) 'columnar'
             ORDER BY lc.relname LIMIT 1;
            IF v_columnar IS NOT NULL THEN
                RAISE EXCEPTION 'bucket move refused: relation "%" uses the access method "%", which a bucket move does not carry', v_columnar, v_amname
                    USING ERRCODE = '0A000';
            END IF;
            SELECT pg_catalog.format('%I.%I', ln.nspname, lc.relname) INTO v_columnar
              FROM pg_catalog.pg_partition_tree(v_oid) pt
              JOIN pg_catalog.pg_class lc ON lc.oid OPERATOR(pg_catalog.=) pt.relid
              JOIN pg_catalog.pg_namespace ln ON ln.oid OPERATOR(pg_catalog.=) lc.relnamespace
              JOIN pg_catalog.pg_am a ON a.oid OPERATOR(pg_catalog.=) lc.relam
             WHERE lc.relkind OPERATOR(pg_catalog.=) 'r' AND a.amname OPERATOR(pg_catalog.=) 'columnar'
             ORDER BY lc.relname LIMIT 1;
            IF v_columnar IS NOT NULL THEN
                SELECT e.extversion INTO v_colver FROM pg_catalog.pg_extension e WHERE e.extname OPERATOR(pg_catalog.=) 'kingres_columnar';
                IF v_colver IS NULL OR pg_catalog.string_to_array(v_colver, '.')::pg_catalog.int4[] OPERATOR(pg_catalog.<) ARRAY[0, 2] THEN
                    RAISE EXCEPTION 'bucket move refused: relation "%" has columnar storage, and the installed kingres_columnar cannot decode its changes', v_columnar
                        USING ERRCODE = '0A000',
                              HINT = 'Move buckets of this table after kingres_columnar is upgraded to a version that supports logical decoding (0.2), or convert the table to row storage';
                END IF;
            END IF;
            SELECT a.amname INTO v_bam FROM pg_catalog.pg_class c JOIN pg_catalog.pg_am a ON a.oid OPERATOR(pg_catalog.=) c.relam
             WHERE c.oid OPERATOR(pg_catalog.=) v_oid AND c.relkind OPERATOR(pg_catalog.=) 'r' AND a.amname OPERATOR(pg_catalog.<>) 'heap';
            IF v_ident OPERATOR(pg_catalog.=) 'i' THEN
                RAISE EXCEPTION 'table "%.%" uses REPLICA IDENTITY USING INDEX, which a bucket move does not support yet', t.schema_name, t.table_name
                    USING ERRCODE = 'feature_not_supported',
                          HINT = 'Use a primary key or REPLICA IDENTITY FULL.';
            END IF;
            SELECT a.attname INTO v_col FROM pg_catalog.pg_attribute a
             WHERE a.attrelid OPERATOR(pg_catalog.=) v_oid AND a.attnum OPERATOR(pg_catalog.>) 0 AND NOT a.attisdropped
               AND a.attidentity OPERATOR(pg_catalog.<>) '' LIMIT 1;
            IF FOUND THEN
                RAISE EXCEPTION 'column "%" of table "%.%" is an identity column, which a bucket move does not support yet', v_col, t.schema_name, t.table_name
                    USING ERRCODE = 'feature_not_supported';
            END IF;
            v_out := v_out OPERATOR(pg_catalog.||) (pg_catalog.jsonb_build_object(
                'schema_name', t.schema_name, 'table_name', t.table_name, 'replident', v_ident)
                OPERATOR(pg_catalog.||) kingres.internal_move_tree(v_oid)
                OPERATOR(pg_catalog.||) CASE WHEN v_bam IS NULL THEN '{}'::pg_catalog.jsonb ELSE pg_catalog.jsonb_build_object('am', v_bam, 'opts', kingres.internal_columnar_args(v_oid::pg_catalog.regclass)) END);
        ELSE
            IF v_oid IS NOT NULL THEN
                RAISE EXCEPTION 'relation "%.%" already exists on node %', t.schema_name, v_part, v_node
                    USING ERRCODE = 'duplicate_table',
                          HINT = 'It may be left over from an earlier move; see kingres.check_cluster().';
            END IF;
            IF pg_catalog.to_regclass(pg_catalog.format('%I.%I', t.schema_name, t.table_name)) IS NULL THEN
                RAISE EXCEPTION 'table "%.%" does not exist on node %', t.schema_name, t.table_name, v_node
                    USING ERRCODE = 'undefined_table';
            END IF;
            v_out := v_out OPERATOR(pg_catalog.||) pg_catalog.jsonb_build_object(
                'schema_name', t.schema_name, 'table_name', t.table_name);
        END IF;
    END LOOP;
    RETURN v_out;
END;
$$;

CREATE OR REPLACE FUNCTION kingres.internal_schema_precheck(p_colocation int)
    RETURNS text
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT COALESCE(kingres.internal_schema_pinned(p_colocation), (SELECT CASE
         WHEN c.relpersistence OPERATOR(pg_catalog.<>) 'p' THEN pg_catalog.format('table %s is not logged: it is not replicated', c.oid::pg_catalog.regclass)
         WHEN c.relreplident OPERATOR(pg_catalog.=) 'n' OR (c.relreplident OPERATOR(pg_catalog.=) 'd'
              AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_index i WHERE i.indrelid OPERATOR(pg_catalog.=) c.oid AND i.indisprimary AND i.indimmediate AND i.indisvalid))
              THEN pg_catalog.format(CASE WHEN EXISTS (SELECT 1 FROM pg_catalog.pg_index i WHERE i.indrelid OPERATOR(pg_catalog.=) c.oid AND i.indisprimary AND NOT i.indimmediate)
                   THEN 'table %s has a deferrable primary key, which logical replication cannot use as the replica identity: make the key NOT DEFERRABLE or set REPLICA IDENTITY FULL'
                   ELSE 'table %s has no primary key and no full replica identity' END, c.oid::pg_catalog.regclass)
       END
  FROM kingres.dist_table d
  JOIN pg_catalog.pg_class c ON c.oid OPERATOR(pg_catalog.=) d.relid::pg_catalog.oid
 WHERE d.colocation_id OPERATOR(pg_catalog.=) p_colocation AND d.method OPERATOR(pg_catalog.=) 'schema' AND c.relkind OPERATOR(pg_catalog.=) 'r'
   AND (c.relpersistence OPERATOR(pg_catalog.<>) 'p' OR c.relreplident OPERATOR(pg_catalog.=) 'n'
        OR (c.relreplident OPERATOR(pg_catalog.=) 'd'
            AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_index i WHERE i.indrelid OPERATOR(pg_catalog.=) c.oid AND i.indisprimary AND i.indimmediate AND i.indisvalid)))
 ORDER BY c.oid
 LIMIT 1));
$$;

-- ---------------------------------------------------------------------------
-- Leaves are converted only of a partition whose bound is verified
-- ---------------------------------------------------------------------------
--
-- A columnar policy chooses the partitions by the bound in the catalog, and a columnar partition refuses UPDATE and DELETE.  The claim of a
-- conversion is taken over a session of its own, which does not show who asks: the check is made for every conversion.

CREATE OR REPLACE FUNCTION kingres.begin_leaf_conversion(parent regclass, partition_name text, target text DEFAULT 'columnar', holder_pid int DEFAULT NULL)
    RETURNS bigint
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_dt kingres.dist_table%ROWTYPE;
    v_id pg_catalog.int8;
    v_op pg_catalog.int8;
BEGIN
    PERFORM kingres.internal_require_superuser();
    PERFORM kingres.internal_require_map_group();
    PERFORM kingres.internal_require_version((SELECT e.extversion FROM pg_catalog.pg_extension e WHERE e.extname OPERATOR(pg_catalog.=) 'kingres_shard'));
    PERFORM pg_catalog.set_config('lock_timeout', '5s', true);
    LOCK TABLE kingres.map_version IN EXCLUSIVE MODE;
    SELECT * INTO v_dt FROM kingres.dist_table d WHERE d.relid OPERATOR(pg_catalog.=) begin_leaf_conversion.parent;
    IF NOT FOUND OR v_dt.partition_method IS NULL THEN
        RAISE EXCEPTION 'table "%" is not a user-partitioned distributed table', parent USING ERRCODE = 'wrong_object_type';
    END IF;
    IF NOT EXISTS (SELECT 1 FROM kingres.dist_partition p WHERE p.parent OPERATOR(pg_catalog.=) begin_leaf_conversion.parent AND p.partition_name OPERATOR(pg_catalog.=) begin_leaf_conversion.partition_name) THEN
        RAISE EXCEPTION 'partition "%" of table "%" does not exist', partition_name, parent USING ERRCODE = 'undefined_table';
    END IF;
    PERFORM kingres.internal_require_verified_bound(parent, partition_name::pg_catalog.name);
    IF target IS NULL OR target NOT IN ('columnar', 'heap') THEN
        RAISE EXCEPTION 'the storage of a leaf is columnar or heap, not "%"', target USING ERRCODE = 'invalid_parameter_value';
    END IF;
    -- a claim of a conversion that stopped without releasing it
    FOR v_op IN SELECT l.op_id FROM kingres.table_operation_lock l JOIN kingres.table_operation o ON o.op_id OPERATOR(pg_catalog.=) l.op_id
                 WHERE l.colocation_id OPERATOR(pg_catalog.=) v_dt.colocation_id AND o.kind OPERATOR(pg_catalog.=) 'convert_leaf'
                   AND (o.updated_at OPERATOR(pg_catalog.<) (pg_catalog.clock_timestamp() OPERATOR(pg_catalog.-) interval '6 hours')
                        OR COALESCE(kingres.internal_leaf_holder_gone(o.op_id), false))
    LOOP
        PERFORM kingres.end_leaf_conversion(v_op, 'the claim was not renewed for six hours, or its session is gone');
    END LOOP;
    IF EXISTS (SELECT 1 FROM kingres.table_operation_lock l WHERE l.colocation_id OPERATOR(pg_catalog.=) v_dt.colocation_id)
       OR EXISTS (SELECT 1 FROM kingres.bucket_move m WHERE m.colocation_id OPERATOR(pg_catalog.=) v_dt.colocation_id AND m.phase IN ('preparing', 'copying', 'catching_up', 'switching'))
       OR EXISTS (SELECT 1 FROM kingres.bucket_map b WHERE b.colocation_id OPERATOR(pg_catalog.=) v_dt.colocation_id AND b.state OPERATOR(pg_catalog.<>) 'active') THEN
        RAISE EXCEPTION 'colocation group % is busy: a table operation or a bucket move uses it', v_dt.colocation_id USING ERRCODE = 'object_in_use',
              HINT = 'See kingres.table_operations and kingres.bucket_move: a bucket move is cancelled with kingres.cancel_bucket_move(), a table operation with kingres.cancel_table_operation(), and a claim of a conversion that nobody runs any more with kingres.end_leaf_conversion().';
    END IF;
    INSERT INTO kingres.table_operation (kind, mode, phase, spec, detail, colocation_id, started_at, updated_at)
    VALUES ('convert_leaf', 'online', 'done',
            pg_catalog.jsonb_build_object('relid', parent::pg_catalog.oid, 'table', parent::pg_catalog.text, 'partition', partition_name, 'target', target,
                                          'holder_pid', holder_pid,
                                          'holder_start', (SELECT a.backend_start FROM pg_catalog.pg_stat_activity a WHERE a.pid OPERATOR(pg_catalog.=) begin_leaf_conversion.holder_pid)),
            pg_catalog.format('the leaves of partition %s are converted to %s', partition_name, target),
            v_dt.colocation_id, pg_catalog.clock_timestamp(), pg_catalog.clock_timestamp())
    RETURNING op_id INTO v_id;
    INSERT INTO kingres.table_operation_lock (colocation_id, op_id) VALUES (v_dt.colocation_id, v_id);
    RETURN v_id;
END;
$$;

-- ---------------------------------------------------------------------------
-- Definitions that are compared between nodes, or run on another node, are written in one form
-- ---------------------------------------------------------------------------
--
-- None of these runs a text that a user wrote.

ALTER FUNCTION kingres.internal_table_ddl(regclass, name, bool, name) SET datestyle = 'ISO, MDY';
ALTER FUNCTION kingres.internal_table_ddl(regclass, name, bool, name) SET intervalstyle = 'postgres';
ALTER FUNCTION kingres.internal_move_tree(oid) SET datestyle = 'ISO, MDY';
ALTER FUNCTION kingres.internal_move_tree(oid) SET intervalstyle = 'postgres';
ALTER FUNCTION kingres.internal_view_capture(regclass[]) SET datestyle = 'ISO, MDY';
ALTER FUNCTION kingres.internal_view_capture(regclass[]) SET intervalstyle = 'postgres';
ALTER FUNCTION kingres.internal_table_structure(regclass) SET datestyle = 'ISO, MDY';
ALTER FUNCTION kingres.internal_table_structure(regclass) SET intervalstyle = 'postgres';
ALTER FUNCTION kingres.internal_schema_structure(regnamespace) SET datestyle = 'ISO, MDY';
ALTER FUNCTION kingres.internal_schema_structure(regnamespace) SET intervalstyle = 'postgres';
ALTER FUNCTION kingres.internal_table_definition(regclass) SET datestyle = 'ISO, MDY';
ALTER FUNCTION kingres.internal_table_definition(regclass) SET intervalstyle = 'postgres';
ALTER FUNCTION kingres.internal_index_def_on(oid, name, text) SET datestyle = 'ISO, MDY';
ALTER FUNCTION kingres.internal_index_def_on(oid, name, text) SET intervalstyle = 'postgres';
ALTER FUNCTION kingres.internal_partition_layout(regclass) SET datestyle = 'ISO, MDY';
ALTER FUNCTION kingres.internal_partition_layout(regclass) SET intervalstyle = 'postgres';
ALTER FUNCTION kingres.internal_table_change_report_base(text, regclass, jsonb) SET datestyle = 'ISO, MDY';
ALTER FUNCTION kingres.internal_table_change_report_base(text, regclass, jsonb) SET intervalstyle = 'postgres';
-- The bounds that this one reads are stored in the catalog and compared with those of the leaves (internal_canonical_bound): one form.
-- It runs on this node alone.
ALTER FUNCTION kingres.internal_partition_layout(regclass) SET timezone = 'UTC';
ALTER FUNCTION kingres.internal_partition_layout(regclass) SET extra_float_digits = 3;
ALTER FUNCTION kingres.internal_partition_layout(regclass) SET bytea_output = 'hex';
