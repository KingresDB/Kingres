-- SPDX-License-Identifier: AGPL-3.0-only
-- Portions Copyright (c) 2026, RooyeKhat Media Co
--
-- kingres_shard--0.14--0.15.sql
--   Upgrade of the kingres_shard extension from version 0.14 to 0.15, the version of release 0.6.0.  The result is identical to installing
--   kingres_shard--0.15.sql (the "upgrade" regression test compares the two).  kingres_shard--0.15.sql is the 0.14 install script with this script
--   appended; regenerate it with mk-install-script.sh when this file changes.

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


-- internal_check_node_versions(): asks for 0.15, the version of this release, on every node.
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
-- Copies of rows run as the owner of the table (owner_exec.c)
-- ---------------------------------------------------------------------------

-- params is NULL or a two-dimensional array whose rows are the parameters of the statement, each a text[].
CREATE FUNCTION kingres.internal_as_owner(rel pg_catalog.regclass, stmt pg_catalog.text, params pg_catalog.text[] DEFAULT NULL)
    RETURNS pg_catalog.text
    LANGUAGE c
    SET search_path = pg_catalog, pg_temp
    AS 'MODULE_PATHNAME', 'kingres_internal_as_owner';
REVOKE ALL ON FUNCTION kingres.internal_as_owner(pg_catalog.regclass, pg_catalog.text, pg_catalog.text[]) FROM PUBLIC;

-- What the subscription of a move was given on this node for the time of the move, so that it is taken back when the subscription goes.
CREATE TABLE kingres.move_grant (
    sub_name    pg_catalog.name    NOT NULL,
    relid       pg_catalog.regclass NOT NULL,
    privileges  pg_catalog.text,
    forced_rls  pg_catalog.bool    NOT NULL DEFAULT false,
    PRIMARY KEY (sub_name, relid)
);
REVOKE ALL ON kingres.move_grant FROM PUBLIC;

-- The apply worker of a move writes with the privileges of the owner of each table.  An owner of a guarded table (phase 25) has none by design, and a table
-- with FORCE ROW LEVEL SECURITY cannot be replicated into as its owner: give what is missing, in the transaction that makes the subscription.  The guard of a
-- mirrored table is a trigger and still refuses every other writer.
CREATE FUNCTION kingres.internal_move_grant(p_sub pg_catalog.name)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    r       pg_catalog.record;
    v_miss  pg_catalog.text;
BEGIN
    PERFORM kingres.internal_require_superuser();
    FOR r IN SELECT c.oid, n.nspname, c.relname, o.rolname AS owner, c.relrowsecurity AND c.relforcerowsecurity AS forced
               FROM pg_catalog.pg_subscription s
               JOIN pg_catalog.pg_subscription_rel sr ON sr.srsubid OPERATOR(pg_catalog.=) s.oid
               JOIN pg_catalog.pg_class c ON c.oid OPERATOR(pg_catalog.=) sr.srrelid
               JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) c.relnamespace
               JOIN pg_catalog.pg_roles o ON o.oid OPERATOR(pg_catalog.=) c.relowner
              WHERE s.subname OPERATOR(pg_catalog.=) p_sub
                AND s.subdbid OPERATOR(pg_catalog.=) (SELECT d.oid FROM pg_catalog.pg_database d WHERE d.datname OPERATOR(pg_catalog.=) pg_catalog.current_database())
    LOOP
        SELECT pg_catalog.string_agg(p, ', ') INTO v_miss
          FROM pg_catalog.unnest(ARRAY['SELECT', 'INSERT', 'UPDATE', 'DELETE', 'TRUNCATE']) p
         WHERE NOT pg_catalog.has_table_privilege(r.owner, r.oid, p);
        CONTINUE WHEN v_miss IS NULL AND NOT r.forced;
        INSERT INTO kingres.move_grant (sub_name, relid, privileges, forced_rls) VALUES (p_sub, r.oid, v_miss, r.forced);
        IF v_miss IS NOT NULL THEN
            EXECUTE pg_catalog.format('GRANT %s ON TABLE %I.%I TO %I', v_miss, r.nspname, r.relname, r.owner);
        END IF;
        IF r.forced THEN
            PERFORM kingres.internal_ddl(pg_catalog.format('ALTER TABLE %I.%I NO FORCE ROW LEVEL SECURITY', r.nspname, r.relname));
        END IF;
    END LOOP;
END;
$$;

CREATE FUNCTION kingres.internal_move_grant_undo(p_sub pg_catalog.name)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    r pg_catalog.record;
BEGIN
    PERFORM kingres.internal_require_superuser();
    FOR r IN DELETE FROM kingres.move_grant g WHERE g.sub_name OPERATOR(pg_catalog.=) p_sub RETURNING g.relid, g.privileges, g.forced_rls LOOP
        DECLARE
            t pg_catalog.record;
        BEGIN
            SELECT n.nspname, c.relname, o.rolname AS owner INTO t
              FROM pg_catalog.pg_class c
              JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) c.relnamespace
              JOIN pg_catalog.pg_roles o ON o.oid OPERATOR(pg_catalog.=) c.relowner
             WHERE c.oid OPERATOR(pg_catalog.=) r.relid::pg_catalog.oid;
            CONTINUE WHEN NOT FOUND;
            IF r.privileges IS NOT NULL THEN
                EXECUTE pg_catalog.format('REVOKE %s ON TABLE %I.%I FROM %I', r.privileges, t.nspname, t.relname, t.owner);
            END IF;
            IF r.forced_rls THEN
                PERFORM kingres.internal_ddl(pg_catalog.format('ALTER TABLE %I.%I FORCE ROW LEVEL SECURITY', t.nspname, t.relname));
            END IF;
        END;
    END LOOP;
END;
$$;
REVOKE ALL ON FUNCTION kingres.internal_move_grant(pg_catalog.name), kingres.internal_move_grant_undo(pg_catalog.name) FROM PUBLIC;

-- A table that is kept after it left service (the old copy of a move, a split or a rebuild) belongs to the bootstrap superuser, and nothing writes it any more.
-- What ANALYZE would still evaluate with it goes: the indexes with an expression or a predicate, and the statistics objects on expressions.
CREATE FUNCTION kingres.internal_strip_expressions(p_rel pg_catalog.regclass)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    r pg_catalog.record;
BEGIN
    PERFORM kingres.internal_require_superuser();
    FOR r IN
        WITH RECURSIVE t(oid, depth) AS (
            SELECT p_rel::pg_catalog.oid, 0
            UNION ALL
            SELECT i.inhrelid, t.depth OPERATOR(pg_catalog.+) 1 FROM t JOIN pg_catalog.pg_inherits i ON i.inhparent OPERATOR(pg_catalog.=) t.oid
        )
        SELECT i.indexrelid AS idx, t.oid AS rel, k.conname
          FROM t
          JOIN pg_catalog.pg_index i ON i.indrelid OPERATOR(pg_catalog.=) t.oid
          LEFT JOIN pg_catalog.pg_constraint k ON k.conindid OPERATOR(pg_catalog.=) i.indexrelid AND k.conrelid OPERATOR(pg_catalog.=) t.oid
                                             AND k.contype OPERATOR(pg_catalog.=) ANY (ARRAY['p', 'u', 'x']::pg_catalog."char"[])
         WHERE i.indexprs IS NOT NULL OR i.indpred IS NOT NULL
         ORDER BY t.depth, i.indexrelid
    LOOP
        -- the index of a partition went with the index of its parent
        CONTINUE WHEN NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c WHERE c.oid OPERATOR(pg_catalog.=) r.idx);
        IF r.conname IS NOT NULL THEN
            PERFORM kingres.internal_ddl(pg_catalog.format('ALTER TABLE %s DROP CONSTRAINT %I', r.rel::pg_catalog.regclass, r.conname));
        ELSE
            PERFORM kingres.internal_ddl(pg_catalog.format('DROP INDEX %s', r.idx::pg_catalog.regclass));
        END IF;
    END LOOP;
    FOR r IN
        WITH RECURSIVE t(oid) AS (
            SELECT p_rel::pg_catalog.oid
            UNION ALL
            SELECT i.inhrelid FROM t JOIN pg_catalog.pg_inherits i ON i.inhparent OPERATOR(pg_catalog.=) t.oid
        )
        SELECT n.nspname, x.stxname
          FROM t
          JOIN pg_catalog.pg_statistic_ext x ON x.stxrelid OPERATOR(pg_catalog.=) t.oid
          JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) x.stxnamespace
         WHERE x.stxexprs IS NOT NULL
    LOOP
        PERFORM kingres.internal_ddl(pg_catalog.format('DROP STATISTICS %I.%I', r.nspname, r.stxname));
    END LOOP;
END;
$$;
REVOKE ALL ON FUNCTION kingres.internal_strip_expressions(pg_catalog.regclass) FROM PUBLIC;

-- internal_create_move_subscription(): the apply worker and the table synchronization of a move write as the owner of each table (the default of a
-- subscription).  What the owner of a guarded table lacks for that is given for the time of the move (internal_move_grant()).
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
                              'binary = false, origin = ''any'', disable_on_error = false)',
                              p_name, kingres.internal_subscription_conninfo(p_host, p_port), p_name, p_name);
    PERFORM kingres.internal_move_grant(p_name::pg_catalog.name);
END;
$$;

CREATE OR REPLACE FUNCTION kingres.internal_drop_move_subscription(p_node int, p_name text)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
BEGIN
    BEGIN
        PERFORM kingres.internal_node_exec(p_node, pg_catalog.format('DROP SUBSCRIPTION IF EXISTS %I', p_name), 120000);
    EXCEPTION WHEN OTHERS THEN
        RAISE WARNING 'kingres_shard: DROP SUBSCRIPTION % failed (%); dropping it without its slot', p_name, SQLERRM;
        PERFORM kingres.internal_node_exec(p_node, pg_catalog.format(
            'ALTER SUBSCRIPTION %I DISABLE; ALTER SUBSCRIPTION %I SET (slot_name = NONE); DROP SUBSCRIPTION %I',
            p_name, p_name, p_name), 120000);
    END;
    PERFORM kingres.internal_node_exec(p_node, pg_catalog.format('SELECT kingres.internal_move_grant_undo(%L)', p_name), 120000);
END;
$$;

CREATE OR REPLACE FUNCTION kingres.internal_split_batch(p_split bigint, p_bucket int, p_modulus int, p_parts int, p_el pg_catalog.jsonb, p_last pg_catalog.jsonb, p_batch int)
    RETURNS pg_catalog.jsonb
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_new    pg_catalog.int4 := p_modulus OPERATOR(pg_catalog.*) p_parts;
    v_parent pg_catalog.text := pg_catalog.format('%I.%I', p_el OPERATOR(pg_catalog.->>) 'schema', p_el OPERATOR(pg_catalog.->>) 'table');
    v_part   pg_catalog.text := pg_catalog.format('%I.%I', p_el OPERATOR(pg_catalog.->>) 'schema', p_el OPERATOR(pg_catalog.->>) 'part');
    v_dist   pg_catalog.text := pg_catalog.quote_ident(p_el OPERATOR(pg_catalog.->>) 'dist');
    v_pkl    pg_catalog.text;
    v_pkr    pg_catalog.text;
    v_pkeq   pg_catalog.text;
    v_cond   pg_catalog.text;
    v_upper  pg_catalog.text;
    v_ctes   pg_catalog.text := '';
    v_ctes2  pg_catalog.text := '';
    v_sum    pg_catalog.text := '';
    v_sum2   pg_catalog.text := '';
    j        pg_catalog.int4;
    r        pg_catalog.int4;
    v_child  pg_catalog.text;
    v_res    pg_catalog.jsonb;
    v_res2   pg_catalog.jsonb;
    v_miss   pg_catalog.jsonb;
    v_held   pg_catalog.int8 := 0;
    v_ins    pg_catalog.int8;
BEGIN
    PERFORM kingres.internal_require_superuser();
    SELECT pg_catalog.string_agg(pg_catalog.quote_ident(c), ', '), pg_catalog.string_agg('r.' OPERATOR(pg_catalog.||) pg_catalog.quote_ident(c), ', '),
           pg_catalog.string_agg(pg_catalog.format('b.%I OPERATOR(pg_catalog.=) p.%I', c, c), ' AND ')
      INTO v_pkl, v_pkr, v_pkeq FROM pg_catalog.jsonb_array_elements_text(p_el OPERATOR(pg_catalog.->) 'pk') c;
    v_cond := CASE WHEN p_last IS NULL THEN 'true'
                   ELSE pg_catalog.format('(%s) OPERATOR(pg_catalog.>) (SELECT %s FROM pg_catalog.jsonb_populate_record(NULL::%s, %L::pg_catalog.jsonb) r)', v_pkl, v_pkr, v_part, p_last::pg_catalog.text) END;
    FOR j IN 0 .. p_parts OPERATOR(pg_catalog.-) 1 LOOP
        r := p_bucket OPERATOR(pg_catalog.+) (j OPERATOR(pg_catalog.*) p_modulus);
        v_child := pg_catalog.format('%I.%I', p_el OPERATOR(pg_catalog.->>) 'schema', pg_catalog.format('%s_s%s_%s', p_el OPERATOR(pg_catalog.->>) 'table', p_split, r));
        v_ctes := v_ctes OPERATOR(pg_catalog.||) pg_catalog.format(', i%s AS (INSERT INTO %s SELECT * FROM b WHERE pg_catalog.satisfies_hash_partition(%L::pg_catalog.regclass::pg_catalog.oid, %s, %s, %s) ON CONFLICT DO NOTHING RETURNING 1)',
                                                                  j, v_child, v_parent, v_new, r, v_dist);
        v_sum := v_sum OPERATOR(pg_catalog.||) pg_catalog.format(' OPERATOR(pg_catalog.+) (SELECT pg_catalog.count(*) FROM i%s)', j);
        v_ctes2 := v_ctes2 OPERATOR(pg_catalog.||) pg_catalog.format(', i%s AS (INSERT INTO %s SELECT * FROM m WHERE pg_catalog.satisfies_hash_partition(%L::pg_catalog.regclass::pg_catalog.oid, %s, %s, %s) ON CONFLICT DO NOTHING RETURNING 1)',
                                                                    j, v_child, v_parent, v_new, r, v_dist);
        v_sum2 := v_sum2 OPERATOR(pg_catalog.||) pg_catalog.format(' OPERATOR(pg_catalog.+) (SELECT pg_catalog.count(*) FROM i%s)', j);
    END LOOP;
    -- the range of the batch ends at its last key when it is full (the rows after it are for the next batch); the rows of the range that the batch did not take
    v_upper := pg_catalog.format('((SELECT pg_catalog.count(*) FROM b) OPERATOR(pg_catalog.<) %s OR (%s) OPERATOR(pg_catalog.<=) (SELECT %s FROM b ORDER BY %s DESC LIMIT 1))', p_batch, v_pkl, v_pkl, v_pkl);
    -- the statements run as the owner of the table: they write the children (owner_exec.c)
    v_res := kingres.internal_as_owner(v_part::pg_catalog.regclass,
        pg_catalog.format('WITH b AS (SELECT * FROM %s WHERE %s ORDER BY %s LIMIT %s FOR SHARE SKIP LOCKED)%s '
                          'SELECT pg_catalog.jsonb_build_object(''n'', (SELECT pg_catalog.count(*) FROM b), ''ins'', (0::pg_catalog.int8%s), '
                          '''lastk'', (SELECT pg_catalog.to_jsonb(x) FROM (SELECT %s FROM b ORDER BY %s DESC LIMIT 1) x), '
                          '''nmiss'', (SELECT pg_catalog.count(*) FROM %s p WHERE %s AND %s AND NOT EXISTS (SELECT 1 FROM b WHERE %s)), '
                          '''miss'', (SELECT COALESCE(pg_catalog.jsonb_agg(pg_catalog.to_jsonb(y)), ''[]''::pg_catalog.jsonb) FROM (SELECT %s FROM %s p WHERE %s AND %s AND NOT EXISTS (SELECT 1 FROM b WHERE %s) ORDER BY %s LIMIT 200) y))',
                          v_part, v_cond, v_pkl, p_batch, v_ctes, v_sum, v_pkl, v_pkl,
                          v_part, v_cond, v_upper, v_pkeq,
                          v_pkl, v_part, v_cond, v_upper, v_pkeq, v_pkl))::pg_catalog.jsonb;
    v_ins := (v_res OPERATOR(pg_catalog.->>) 'ins')::pg_catalog.int8;
    v_miss := v_res OPERATOR(pg_catalog.->) 'miss';
    v_held := (v_res OPERATOR(pg_catalog.->>) 'nmiss')::pg_catalog.int8 OPERATOR(pg_catalog.-) pg_catalog.jsonb_array_length(v_miss);       -- more than the list holds: all of them count as held
    IF pg_catalog.jsonb_array_length(v_miss) OPERATOR(pg_catalog.>) 0 THEN
        v_res2 := kingres.internal_as_owner(v_part::pg_catalog.regclass,
            pg_catalog.format('WITH k AS (SELECT * FROM pg_catalog.jsonb_populate_recordset(NULL::%s, %L::pg_catalog.jsonb)), '
                              'm AS (SELECT p.* FROM %s p WHERE (%s) IN (SELECT %s FROM k) FOR SHARE SKIP LOCKED)%s '
                              'SELECT pg_catalog.jsonb_build_object(''existing'', (SELECT pg_catalog.count(*) FROM %s p WHERE (%s) IN (SELECT %s FROM k)), ''got'', (SELECT pg_catalog.count(*) FROM m), ''ins'', (0::pg_catalog.int8%s))',
                              v_part, v_miss::pg_catalog.text, v_part, v_pkl, v_pkl, v_ctes2, v_part, v_pkl, v_pkl, v_sum2))::pg_catalog.jsonb;
        v_held := v_held OPERATOR(pg_catalog.+) ((v_res2 OPERATOR(pg_catalog.->>) 'existing')::pg_catalog.int8 OPERATOR(pg_catalog.-) (v_res2 OPERATOR(pg_catalog.->>) 'got')::pg_catalog.int8);
        v_ins := v_ins OPERATOR(pg_catalog.+) (v_res2 OPERATOR(pg_catalog.->>) 'ins')::pg_catalog.int8;
    END IF;
    RETURN pg_catalog.jsonb_build_object('n', (v_res OPERATOR(pg_catalog.->>) 'n')::pg_catalog.int8, 'inserted', v_ins, 'last', NULLIF(v_res OPERATOR(pg_catalog.->) 'lastk', 'null'::pg_catalog.jsonb), 'skipped', v_held);
END;
$$;

CREATE OR REPLACE FUNCTION kingres.internal_split_switch(p_split bigint, p_colocation int, p_bucket int, p_modulus int, p_parts int, p_inspect pg_catalog.jsonb, p_verify text)
    RETURNS pg_catalog.jsonb
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    SET extra_float_digits = 3
    AS $$
DECLARE
    el       pg_catalog.jsonb;
    j        pg_catalog.int4;
    r        pg_catalog.int4;
    v_new    pg_catalog.int4 := p_modulus OPERATOR(pg_catalog.*) p_parts;
    v_parent pg_catalog.text;
    v_part   pg_catalog.text;
    v_child  pg_catalog.text;
    v_dist   pg_catalog.text;
    v_pkm    pg_catalog.text;
    v_pkl    pg_catalog.text;
    v_set    pg_catalog.text;
    v_dl     pg_catalog.text;
    v_dr     pg_catalog.text;
    v_cols   pg_catalog.text;
    v_old    pg_catalog.int8;
    v_kids   pg_catalog.int8;
    v_n      pg_catalog.int8;
    v_target pg_catalog.text;
    v_rows   pg_catalog.int8 := 0;
BEGIN
    PERFORM kingres.internal_require_superuser();
    IF kingres.internal_split_state(p_colocation, p_bucket, v_new) OPERATOR(pg_catalog.=) 'switched' THEN
        RETURN pg_catalog.jsonb_build_object('rows', 0, 'already', true);
    END IF;
    IF p_verify IN ('count', 'full') THEN
        FOR el IN SELECT x FROM pg_catalog.jsonb_array_elements(p_inspect) x LOOP
            v_parent := pg_catalog.format('%I.%I', el OPERATOR(pg_catalog.->>) 'schema', el OPERATOR(pg_catalog.->>) 'table');
            v_part := pg_catalog.format('%I.%I', el OPERATOR(pg_catalog.->>) 'schema', el OPERATOR(pg_catalog.->>) 'part');
            v_dist := pg_catalog.quote_ident(el OPERATOR(pg_catalog.->>) 'dist');
            SELECT pg_catalog.string_agg(pg_catalog.format('c.%I OPERATOR(pg_catalog.=) p.%I', k, k), ' AND ') INTO v_pkm
              FROM pg_catalog.jsonb_array_elements_text(el OPERATOR(pg_catalog.->) 'pk') k;
            SELECT pg_catalog.string_agg(pg_catalog.quote_ident(k), ', ') INTO v_pkl FROM pg_catalog.jsonb_array_elements_text(el OPERATOR(pg_catalog.->) 'pk') k;
            SELECT pg_catalog.string_agg(pg_catalog.quote_ident(k), ', ') INTO v_cols FROM pg_catalog.jsonb_array_elements_text(el OPERATOR(pg_catalog.->) 'cols') k;
            -- 'full' makes the children equal in content: a row that exists with other values is brought to the partition's values (P10R-14)
            SELECT pg_catalog.string_agg(pg_catalog.format('%I = EXCLUDED.%I', k, k), ', ') INTO v_set
              FROM pg_catalog.jsonb_array_elements_text(el OPERATOR(pg_catalog.->) 'cols') k
             WHERE NOT (k OPERATOR(pg_catalog.=) ANY (ARRAY(SELECT pg_catalog.jsonb_array_elements_text(el OPERATOR(pg_catalog.->) 'pk'))));
            -- ... and only a row whose values differ is written (an equal row is left alone: no dead tuple, no work under the writers' lock, P10F-02); the values are compared
            -- as text in the byte order of the C collation: a json, xml or point column has no equality operator (P12R-01), and a nondeterministic collation must not call two strings equal
            SELECT pg_catalog.string_agg(pg_catalog.format('c.%I::pg_catalog.text COLLATE "C"', k), ', '), pg_catalog.string_agg(pg_catalog.format('EXCLUDED.%I::pg_catalog.text COLLATE "C"', k), ', ') INTO v_dl, v_dr
              FROM pg_catalog.jsonb_array_elements_text(el OPERATOR(pg_catalog.->) 'cols') k
             WHERE NOT (k OPERATOR(pg_catalog.=) ANY (ARRAY(SELECT pg_catalog.jsonb_array_elements_text(el OPERATOR(pg_catalog.->) 'pk'))));
            FOR v_n IN 1 .. 2 LOOP
                v_old := kingres.internal_as_owner(v_part::pg_catalog.regclass, pg_catalog.format('SELECT pg_catalog.count(*) FROM %s', v_part))::pg_catalog.int8;
                v_kids := 0;
                FOR j IN 0 .. p_parts OPERATOR(pg_catalog.-) 1 LOOP
                    r := p_bucket OPERATOR(pg_catalog.+) (j OPERATOR(pg_catalog.*) p_modulus);
                    v_child := pg_catalog.format('%I.%I', el OPERATOR(pg_catalog.->>) 'schema', pg_catalog.format('%s_s%s_%s', el OPERATOR(pg_catalog.->>) 'table', p_split, r));
                    v_target := kingres.internal_as_owner(v_child::pg_catalog.regclass, pg_catalog.format('SELECT pg_catalog.count(*) FROM %s', v_child));
                    v_kids := v_kids OPERATOR(pg_catalog.+) v_target::pg_catalog.int8;
                END LOOP;
                -- 'full' brings the children in line with the partition even when the counts agree (a child can miss a row, hold a stray one or hold other values)
                EXIT WHEN v_kids OPERATOR(pg_catalog.=) v_old AND (p_verify OPERATOR(pg_catalog.=) 'count' OR v_n OPERATOR(pg_catalog.=) 2);
                IF v_n OPERATOR(pg_catalog.=) 2 THEN
                    RAISE EXCEPTION 'the children of bucket % of table % hold % rows and the partition holds %', p_bucket, v_parent, v_kids, v_old
                        USING ERRCODE = 'data_exception';
                END IF;
                FOR j IN 0 .. p_parts OPERATOR(pg_catalog.-) 1 LOOP
                    r := p_bucket OPERATOR(pg_catalog.+) (j OPERATOR(pg_catalog.*) p_modulus);
                    v_child := pg_catalog.format('%I.%I', el OPERATOR(pg_catalog.->>) 'schema', pg_catalog.format('%s_s%s_%s', el OPERATOR(pg_catalog.->>) 'table', p_split, r));
                    PERFORM kingres.internal_as_owner(v_child::pg_catalog.regclass, pg_catalog.format('DELETE FROM %s c WHERE NOT EXISTS (SELECT 1 FROM %s p WHERE %s)', v_child, v_part, v_pkm));
                    PERFORM kingres.internal_as_owner(v_child::pg_catalog.regclass, pg_catalog.format('INSERT INTO %s AS c (%s) SELECT %s FROM %s p WHERE pg_catalog.satisfies_hash_partition(%L::pg_catalog.regclass::pg_catalog.oid, %s, %s, p.%s) ON CONFLICT (%s) %s',
                                              v_child, v_cols, v_cols, v_part, v_parent, v_new, r, v_dist, v_pkl,
                                              CASE WHEN v_set IS NULL OR p_verify OPERATOR(pg_catalog.<>) 'full' THEN 'DO NOTHING'
                                                   ELSE 'DO UPDATE SET ' OPERATOR(pg_catalog.||) v_set OPERATOR(pg_catalog.||) pg_catalog.format(' WHERE (%s) IS DISTINCT FROM (%s)', v_dl, v_dr) END));
                END LOOP;
            END LOOP;
            v_rows := v_rows OPERATOR(pg_catalog.+) v_old;
        END LOOP;
    END IF;
    PERFORM kingres.internal_fault_point('split_switch_after_verify');
    -- the triggers and their functions go (the old partition must never write into a child again), the old partitions leave, the children take their place
    FOR el IN SELECT x FROM pg_catalog.jsonb_array_elements(p_inspect) x LOOP
        v_part := pg_catalog.format('%I.%I', el OPERATOR(pg_catalog.->>) 'schema', el OPERATOR(pg_catalog.->>) 'part');
        PERFORM kingres.internal_ddl(pg_catalog.format('DROP TRIGGER ks_split_capture_row ON %s', v_part));
        PERFORM kingres.internal_ddl(pg_catalog.format('DROP TRIGGER ks_split_capture_truncate ON %s', v_part));
        EXECUTE pg_catalog.format('DROP FUNCTION kingres.%I()', pg_catalog.format('split_capture_%s_%s', p_split, el OPERATOR(pg_catalog.->>) 'ord'));
    END LOOP;
    FOR el IN SELECT x FROM pg_catalog.jsonb_array_elements(p_inspect) x ORDER BY (x OPERATOR(pg_catalog.->>) 'ord')::pg_catalog.int4 DESC LOOP
        PERFORM kingres.internal_detach_bucket(pg_catalog.format('%I.%I', el OPERATOR(pg_catalog.->>) 'schema', el OPERATOR(pg_catalog.->>) 'table')::pg_catalog.regclass, p_bucket,
                                               pg_catalog.format('orphan_s%s_%s', p_split, el OPERATOR(pg_catalog.->>) 'ord'));
    END LOOP;
    PERFORM kingres.internal_fault_point('split_switch_after_detach');
    FOR el IN SELECT x FROM pg_catalog.jsonb_array_elements(p_inspect) x ORDER BY (x OPERATOR(pg_catalog.->>) 'ord')::pg_catalog.int4 LOOP
        FOR j IN 0 .. p_parts OPERATOR(pg_catalog.-) 1 LOOP
            r := p_bucket OPERATOR(pg_catalog.+) (j OPERATOR(pg_catalog.*) p_modulus);
            v_child := pg_catalog.format('%I.%I', el OPERATOR(pg_catalog.->>) 'schema', pg_catalog.format('%s_s%s_%s', el OPERATOR(pg_catalog.->>) 'table', p_split, r));
            EXECUTE pg_catalog.format('ALTER TABLE %s RENAME TO %I', v_child, kingres.internal_bucket_part_name(el OPERATOR(pg_catalog.->>) 'table', r));
            PERFORM kingres.internal_attach_bucket(pg_catalog.format('%I.%I', el OPERATOR(pg_catalog.->>) 'schema', el OPERATOR(pg_catalog.->>) 'table')::pg_catalog.regclass, r, v_new);
        END LOOP;
    END LOOP;
    PERFORM kingres.internal_fault_point('split_switch_after_attach');
    RETURN pg_catalog.jsonb_build_object('rows', v_rows);
END;
$$;

CREATE OR REPLACE FUNCTION kingres.internal_replay_chunk(p_op bigint, p_batch int)
    RETURNS int
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_spec     pg_catalog.jsonb;
    v_log      pg_catalog.text;
    v_keys     pg_catalog.text[];
    v_types    pg_catalog.text[];
    v_col      pg_catalog.text;
    v_coloc    pg_catalog.int4;
    v_shadow   pg_catalog.text;
    v_nsp      pg_catalog.text;
    v_seqs     pg_catalog.int8[];
    v_n        pg_catalog.int4;
    v_self     pg_catalog.int4;
    v_ucols    pg_catalog.text;
    v_cond     pg_catalog.text;
    v_unnest   pg_catalog.text;
    v_aggs     pg_catalog.text;
    v_lcols    pg_catalog.text;
    v_kcols    pg_catalog.text;
    v_distidx  pg_catalog.int4;
    v_tmpl     pg_catalog.text;
    v_params   pg_catalog.text[];
    v_target   pg_catalog.int4;
    r          pg_catalog.record;
    i          pg_catalog.int4;
BEGIN
    SELECT o.spec INTO v_spec FROM kingres.table_operation o WHERE o.op_id OPERATOR(pg_catalog.=) p_op;
    v_target := (v_spec OPERATOR(pg_catalog.->>) 'target_node')::pg_catalog.int4;
    v_log := v_spec OPERATOR(pg_catalog.->>) 'log';
    EXECUTE pg_catalog.format('SELECT COALESCE(pg_catalog.array_agg(s.seq), ARRAY[]::pg_catalog.int8[]) FROM (SELECT l.seq FROM %s l ORDER BY l.seq LIMIT %s) s',
                              v_log, p_batch) INTO v_seqs;
    v_n := pg_catalog.cardinality(v_seqs);
    PERFORM kingres.internal_fault_point('rebuild_replay_chunk');
    IF v_n OPERATOR(pg_catalog.=) 0 THEN
        RETURN 0;
    END IF;
    SELECT pg_catalog.array_agg(x) INTO v_keys FROM pg_catalog.jsonb_array_elements_text(v_spec OPERATOR(pg_catalog.->) 'keys') x;
    SELECT pg_catalog.array_agg(x) INTO v_types FROM pg_catalog.jsonb_array_elements_text(v_spec OPERATOR(pg_catalog.->) 'key_types') x;
    v_col := v_spec OPERATOR(pg_catalog.->>) 'column';
    v_coloc := (v_spec OPERATOR(pg_catalog.->>) 'colocation_id')::pg_catalog.int4;
    v_nsp := v_spec OPERATOR(pg_catalog.->>) 'schema';
    v_shadow := pg_catalog.format('%I.%I', v_nsp, v_spec OPERATOR(pg_catalog.->>) 'shadow');
    SELECT l.node_id INTO v_self FROM kingres.local_node l;

    v_ucols := (SELECT pg_catalog.string_agg(pg_catalog.format('%I', v_keys[g]), ', ' ORDER BY g) FROM pg_catalog.generate_series(1, pg_catalog.cardinality(v_keys)) g);
    v_cond := (SELECT pg_catalog.string_agg(pg_catalog.format('d.%I OPERATOR(pg_catalog.=) u.%I', v_keys[g], v_keys[g]), ' AND ' ORDER BY g)
                 FROM pg_catalog.generate_series(1, pg_catalog.cardinality(v_keys)) g);
    -- the keys are parameters of the statement: their input functions run as the owner of the table
    v_unnest := (SELECT pg_catalog.string_agg(pg_catalog.format('$%s::%s[]', g, v_types[g]), ', ' ORDER BY g)
                   FROM pg_catalog.generate_series(1, pg_catalog.cardinality(v_keys)) g);
    v_aggs := (SELECT pg_catalog.string_agg(pg_catalog.format('pg_catalog.format(''%%s'', pg_catalog.array_agg(k.k%s))', g), ', ' ORDER BY g)
                 FROM pg_catalog.generate_series(1, pg_catalog.cardinality(v_keys)) g);
    v_lcols := (SELECT pg_catalog.string_agg(pg_catalog.format('k%s', g), ', ' ORDER BY g) FROM pg_catalog.generate_series(1, pg_catalog.cardinality(v_keys)) g);
    v_kcols := v_ucols;
    v_tmpl := pg_catalog.format('DELETE FROM %s d USING unnest(%s) AS u(%s) WHERE %s',
                                v_shadow, v_unnest, v_ucols, v_cond);

    -- 1. the keys are removed from the destination
    IF v_col IS NOT NULL THEN
        v_distidx := pg_catalog.array_position(v_keys, v_col);
        FOR r IN EXECUTE pg_catalog.format(
                    'SELECT m.group_id AS grp, ARRAY[%s] AS params '
                    'FROM (SELECT DISTINCT %s FROM %s WHERE seq OPERATOR(pg_catalog.=) ANY (%L::pg_catalog.int8[])) k '
                    'JOIN kingres.bucket_map m ON m.colocation_id OPERATOR(pg_catalog.=) %s '
                    'AND m.bucket OPERATOR(pg_catalog.=) kingres.bucket_for(%s, k.k%s) GROUP BY m.group_id',
                    v_aggs, v_lcols, v_log, v_seqs, v_coloc, v_coloc, v_distidx)
        LOOP
            IF (SELECT n.node_id FROM kingres.node n WHERE n.group_id OPERATOR(pg_catalog.=) r.grp AND n.role OPERATOR(pg_catalog.=) 'primary' AND n.is_active) OPERATOR(pg_catalog.=) v_self THEN
                PERFORM kingres.internal_as_owner(v_shadow::pg_catalog.regclass, v_tmpl, r.params);
            ELSE
                PERFORM kingres.internal_branch_exec(kingres.internal_group_node(r.grp), pg_catalog.format('SELECT kingres.internal_as_owner(%L::pg_catalog.regclass, %L, %L::pg_catalog.text[])', v_shadow, v_tmpl, r.params));
            END IF;
        END LOOP;
    ELSE
        EXECUTE pg_catalog.format(
                    'SELECT ARRAY[%s] FROM (SELECT DISTINCT %s FROM %s WHERE seq OPERATOR(pg_catalog.=) ANY (%L::pg_catalog.int8[])) k',
                    v_aggs, v_lcols, v_log, v_seqs) INTO v_params;
        FOR r IN SELECT n.node_id FROM kingres.node n WHERE n.role OPERATOR(pg_catalog.=) 'primary' AND n.is_active
                    AND (v_target IS NULL OR n.node_id OPERATOR(pg_catalog.=) v_target) ORDER BY n.node_id LOOP
            IF r.node_id OPERATOR(pg_catalog.=) v_self THEN
                PERFORM kingres.internal_as_owner(v_shadow::pg_catalog.regclass, v_tmpl, v_params);
            ELSE
                PERFORM kingres.internal_branch_exec(r.node_id, pg_catalog.format('SELECT kingres.internal_as_owner(%L::pg_catalog.regclass, %L, %L::pg_catalog.text[])', v_shadow, v_tmpl, v_params));
            END IF;
        END LOOP;
    END IF;

    -- 2. the rows that exist now are inserted
    PERFORM kingres.internal_copy_chunk((v_spec OPERATOR(pg_catalog.->>) 'relid')::pg_catalog.oid::pg_catalog.regclass,
                                        v_nsp::pg_catalog.name, (v_spec OPERATOR(pg_catalog.->>) 'shadow')::pg_catalog.name,
                                        v_spec OPERATOR(pg_catalog.->>) 'dest_kind', v_col::pg_catalog.name, v_coloc,
                                        v_target, NULL, NULL, NULL,
                                        pg_catalog.format('(%s) IN (SELECT %s FROM %s WHERE seq OPERATOR(pg_catalog.=) ANY (%L::pg_catalog.int8[]))',
                                                          v_kcols, v_lcols, v_log, v_seqs),
                                        false);

    -- 3. the entries are done
    EXECUTE pg_catalog.format('DELETE FROM %s WHERE seq OPERATOR(pg_catalog.=) ANY (%L::pg_catalog.int8[])', v_log, v_seqs);
    RETURN v_n;
END;
$$;

CREATE OR REPLACE FUNCTION kingres.undistribute_table(relation regclass, cascade_via_foreign_keys bool DEFAULT false, target_group int DEFAULT NULL)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    SET client_min_messages = warning
    AS $$
DECLARE
    v_views   pg_catalog.jsonb;
    v_ver     pg_catalog.text;
    v_self    pg_catalog.int4;
    v_tgroup  pg_catalog.int4 := COALESCE(target_group, 0);
    v_target  pg_catalog.int4;
    v_routing pg_catalog.text := COALESCE(pg_catalog.current_setting('kingres_shard.enable_routing', true), 'on');
    t         pg_catalog.record;
    nd        pg_catalog.record;
    s         pg_catalog.record;
    x         pg_catalog.text;
    v_ddl     pg_catalog.jsonb;
    v_hash    pg_catalog.text[] := ARRAY[]::pg_catalog.text[];
    v_ref     pg_catalog.text[] := ARRAY[]::pg_catalog.text[];
    v_groups  pg_catalog.int4[] := ARRAY[]::pg_catalog.int4[];
    v_cols    pg_catalog.text;
    v_old     pg_catalog.int8;
    v_new     pg_catalog.int8;
    v_qname   pg_catalog.text;
    v_shadow  pg_catalog.text;
    v_nsp     pg_catalog.text;
    g         pg_catalog.int4;
BEGIN
    PERFORM kingres.internal_require_superuser();
    PERFORM kingres.internal_require_map_group();
    SELECT e.extversion INTO v_ver FROM pg_catalog.pg_extension e WHERE e.extname OPERATOR(pg_catalog.=) 'kingres_shard';
    PERFORM kingres.internal_require_version(v_ver);
    SELECT l.node_id INTO v_self FROM kingres.local_node l;
    PERFORM kingres.internal_require_read_committed('kingres.undistribute_table()');
    LOCK TABLE kingres.map_version IN EXCLUSIVE MODE;
    PERFORM kingres.internal_raise_blockers('undistribute', relation,
        pg_catalog.jsonb_strip_nulls(pg_catalog.jsonb_build_object('cascade_via_foreign_keys', cascade_via_foreign_keys, 'target_group', target_group)));
    v_target := kingres.internal_group_node(v_tgroup);
    IF v_target IS NULL THEN
        RAISE EXCEPTION 'shard group % has no active primary', v_tgroup USING ERRCODE = 'invalid_parameter_value';
    END IF;

    -- the tables, and no group of them that a move or an operation uses
    FOR t IN SELECT c.relid, c.method, c.colocation_id FROM kingres.internal_fk_component(relation, cascade_via_foreign_keys) c LOOP
        IF t.method OPERATOR(pg_catalog.=) 'hash' THEN
            v_hash := v_hash || t.relid::pg_catalog.text;
            IF NOT (t.colocation_id OPERATOR(pg_catalog.=) ANY (v_groups)) THEN
                v_groups := v_groups || t.colocation_id;
            END IF;
        ELSE
            v_ref := v_ref || t.relid::pg_catalog.text;
        END IF;
    END LOOP;

    -- what the new tables need, from the old ones, before they are gone
    SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_object('t', h.x, 'scope', d.scope, 'ord', d.ord, 'stmt', d.stmt) ORDER BY h.i, d.ord)
      INTO v_ddl
      FROM pg_catalog.unnest(v_hash) WITH ORDINALITY h(x, i)
      CROSS JOIN LATERAL kingres.internal_table_ddl(h.x::pg_catalog.regclass, NULL, true) d;

    -- writers wait, on every node, in node order
    FOR nd IN SELECT n.node_id FROM kingres.node n WHERE n.role OPERATOR(pg_catalog.=) 'primary' AND n.is_active ORDER BY n.node_id LOOP
        FOREACH x IN ARRAY (v_hash || v_ref) LOOP
            PERFORM kingres.internal_run_on(nd.node_id, pg_catalog.format('LOCK TABLE %s IN EXCLUSIVE MODE', x));
        END LOOP;
    END LOOP;

    PERFORM kingres.internal_fault_point('undistribute_after_lock');

    -- the shadows of the distributed tables on the target node, and the rows into them through the distributed scan
    FOREACH x IN ARRAY v_hash LOOP
        FOR t IN SELECT e->>'stmt' AS stmt FROM pg_catalog.jsonb_array_elements(v_ddl) e
                  WHERE (e->>'t') OPERATOR(pg_catalog.=) x AND (e->>'scope') IN ('remote_pre', 'local_pre', 'both')
                  ORDER BY (e->>'ord')::pg_catalog.int4 LOOP
            PERFORM kingres.internal_run_on(v_target, t.stmt);
        END LOOP;
        SELECT n.nspname INTO v_nsp FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) c.relnamespace
         WHERE c.oid OPERATOR(pg_catalog.=) x::pg_catalog.regclass::pg_catalog.oid;
        v_shadow := pg_catalog.format('%I.%I', v_nsp, pg_catalog.format('kingres_shadow_%s', x::pg_catalog.regclass::pg_catalog.oid));
        SELECT pg_catalog.string_agg(pg_catalog.quote_ident(a.attname), ', ' ORDER BY a.attnum) INTO v_cols
          FROM pg_catalog.pg_attribute a
         WHERE a.attrelid OPERATOR(pg_catalog.=) x::pg_catalog.regclass::pg_catalog.oid AND a.attnum OPERATOR(pg_catalog.>) 0
           AND NOT a.attisdropped AND a.attgenerated OPERATOR(pg_catalog.=) '';
        EXECUTE pg_catalog.format('SELECT pg_catalog.count(*) FROM %s', x) INTO v_old;
        -- a session of another node runs a statement on its own partitions only, so the rows are read here (through the
        -- distributed scan) and sent to the target node, in its branch of this transaction
        v_new := kingres.internal_copy_routed(x::pg_catalog.regclass, v_nsp::pg_catalog.name,
                     pg_catalog.format('kingres_shadow_%s', x::pg_catalog.regclass::pg_catalog.oid)::pg_catalog.name, 'one_node', NULL, NULL, v_target);
        -- the rows that were read are the rows that were stored
        IF v_new IS DISTINCT FROM v_old THEN
            RAISE EXCEPTION 'the copy of table % is not complete: the table holds % rows, % were stored', x, v_old, v_new
                USING ERRCODE = 'data_exception';
        END IF;
    END LOOP;

    PERFORM kingres.internal_fault_point('undistribute_after_copy');
    v_views := kingres.internal_views_capture(v_hash || v_ref, true, pg_catalog.current_setting('kingres_shard.dependent_views', true), v_target);

    -- from here the statements of the extension are written by hand on every node
    PERFORM pg_catalog.set_config('kingres_shard.enable_routing', 'off', true);
    PERFORM kingres.internal_views_drop(v_views);
    FOR nd IN SELECT n.node_id FROM kingres.node n WHERE n.role OPERATOR(pg_catalog.=) 'primary' AND n.is_active ORDER BY n.node_id LOOP
        IF nd.node_id OPERATOR(pg_catalog.<>) v_self THEN
            PERFORM kingres.internal_branch_exec(nd.node_id, 'SET LOCAL kingres_shard.enable_routing = off');
        END IF;
        IF pg_catalog.cardinality(v_hash) OPERATOR(pg_catalog.>) 0 THEN
            PERFORM kingres.internal_run_on(nd.node_id, pg_catalog.format('DROP TABLE %s', pg_catalog.array_to_string(v_hash, ', ')));
        END IF;
        IF nd.node_id OPERATOR(pg_catalog.<>) v_target AND pg_catalog.cardinality(v_ref) OPERATOR(pg_catalog.>) 0 THEN
            PERFORM kingres.internal_run_on(nd.node_id, pg_catalog.format('DROP TABLE %s', pg_catalog.array_to_string(v_ref, ', ')));
        END IF;
    END LOOP;
    -- the catalog: the tables are not in it any more, a group without a table is gone (its id is not used again)
    DELETE FROM kingres.dist_table d WHERE d.relid::pg_catalog.oid::pg_catalog.regclass::pg_catalog.text OPERATOR(pg_catalog.=) ANY (v_ref);
    FOREACH g IN ARRAY v_groups LOOP
        IF NOT EXISTS (SELECT 1 FROM kingres.dist_table d WHERE d.colocation_id OPERATOR(pg_catalog.=) g)
           AND NOT EXISTS (SELECT 1 FROM kingres.bucket_move m WHERE m.colocation_id OPERATOR(pg_catalog.=) g) THEN
            DELETE FROM kingres.bucket_map m WHERE m.colocation_id OPERATOR(pg_catalog.=) g;
            DELETE FROM kingres.colocation c WHERE c.colocation_id OPERATOR(pg_catalog.=) g;
        END IF;
    END LOOP;

    PERFORM kingres.internal_fault_point('undistribute_after_drop');
    -- the shadows take the names, then the keys, then the sequence values, privileges and comments
    FOREACH x IN ARRAY ARRAY['swap', 'fk', 'post'] LOOP
        FOR t IN SELECT e->>'stmt' AS stmt FROM pg_catalog.jsonb_array_elements(v_ddl) e
                  WHERE CASE x WHEN 'post' THEN (e->>'scope') IN ('post', 'post_local') ELSE (e->>'scope') OPERATOR(pg_catalog.=) x END
                  ORDER BY (SELECT h.i FROM pg_catalog.unnest(v_hash) WITH ORDINALITY h(y, i) WHERE h.y OPERATOR(pg_catalog.=) (e->>'t')), (e->>'ord')::pg_catalog.int4 LOOP
            PERFORM kingres.internal_run_on(v_target, t.stmt);
        END LOOP;
    END LOOP;
    PERFORM kingres.internal_views_recreate(v_views);
    PERFORM pg_catalog.set_config('kingres_shard.enable_routing', v_routing, true);
    PERFORM kingres.sync_catalog();
    PERFORM kingres.internal_fault_point('undistribute_after_swap');
END;
$$;

CREATE OR REPLACE FUNCTION kingres.copy_table_cut(p_source pg_catalog.regclass, p_target pg_catalog.regclass, p_attempts pg_catalog.int4 DEFAULT 3)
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
                    pg_catalog.format('SELECT kingres.internal_as_owner(%L::pg_catalog.regclass, %L)', v_tgt,
                        pg_catalog.format('WITH i AS (INSERT INTO %s SELECT * FROM %s RETURNING 1) SELECT pg_catalog.count(*)::pg_catalog.text FROM i', v_tgt, v_src)),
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

CREATE OR REPLACE FUNCTION kingres.internal_retire_table(p_relid regclass, p_op bigint)
    RETURNS regclass
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_oid  pg_catalog.oid := p_relid::pg_catalog.oid;
    v_nsp  pg_catalog.text;
    v_name pg_catalog.text;
    v_new  pg_catalog.text := pg_catalog.format('kingres_old_%s', p_relid::pg_catalog.oid);
    r      pg_catalog.record;
    k      pg_catalog.int4 := 0;
BEGIN
    PERFORM kingres.internal_require_superuser();
    SELECT n.nspname, c.relname INTO v_nsp, v_name
      FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) c.relnamespace
     WHERE c.oid OPERATOR(pg_catalog.=) v_oid;
    FOR r IN SELECT t.tgname FROM pg_catalog.pg_trigger t
              WHERE t.tgrelid OPERATOR(pg_catalog.=) v_oid
                AND (t.tgname LIKE 'kingres\_capture\_%' OR t.tgname LIKE 'kingres\_notrunc\_%')
    LOOP
        EXECUTE pg_catalog.format('DROP TRIGGER %I ON %s', r.tgname, p_relid);
    END LOOP;
    EXECUTE pg_catalog.format('DROP TABLE IF EXISTS kingres.tlog_%s_1', p_op);
    FOR r IN SELECT c.conname FROM pg_catalog.pg_constraint c
              WHERE c.conrelid OPERATOR(pg_catalog.=) v_oid AND c.contype OPERATOR(pg_catalog.=) 'f' AND c.conparentid OPERATOR(pg_catalog.=) 0
    LOOP
        EXECUTE pg_catalog.format('ALTER TABLE %s DROP CONSTRAINT %I', p_relid, r.conname);
    END LOOP;
    FOR r IN SELECT ic.relname FROM pg_catalog.pg_index i JOIN pg_catalog.pg_class ic ON ic.oid OPERATOR(pg_catalog.=) i.indexrelid
              WHERE i.indrelid OPERATOR(pg_catalog.=) v_oid ORDER BY i.indexrelid
    LOOP
        k := k OPERATOR(pg_catalog.+) 1;
        EXECUTE pg_catalog.format('ALTER INDEX %I.%I RENAME TO %I', v_nsp, r.relname, pg_catalog.format('kingres_old_%s_i%s', v_oid, k));
    END LOOP;
    FOR r IN SELECT a.attnum, pg_catalog.pg_get_serial_sequence(pg_catalog.format('%I.%I', v_nsp, v_name), a.attname::pg_catalog.text) AS seq
               FROM pg_catalog.pg_attribute a
              WHERE a.attrelid OPERATOR(pg_catalog.=) v_oid AND a.attnum OPERATOR(pg_catalog.>) 0 AND NOT a.attisdropped AND a.attidentity OPERATOR(pg_catalog.<>) ''
    LOOP
        EXECUTE pg_catalog.format('ALTER SEQUENCE %s RENAME TO %I', r.seq, pg_catalog.format('kingres_old_%s_s%s', v_oid, r.attnum));
    END LOOP;
    EXECUTE pg_catalog.format('ALTER TABLE %I.%I RENAME TO %I', v_nsp, v_name, v_new);
    EXECUTE pg_catalog.format('ALTER TABLE %I.%I SET SCHEMA kingres', v_nsp, v_new);
    PERFORM kingres.internal_strip_expressions(pg_catalog.format('kingres.%I', v_new)::pg_catalog.regclass);
    EXECUTE pg_catalog.format('ALTER TABLE kingres.%I OWNER TO %I', v_new, (SELECT ro.rolname FROM pg_catalog.pg_roles ro WHERE ro.oid OPERATOR(pg_catalog.=) 10::pg_catalog.oid));
    EXECUTE pg_catalog.format('REVOKE ALL ON kingres.%I FROM PUBLIC', v_new);
    -- (a rename does not change privileges: whoever could read the table could read the copy)
    -- table privileges and column privileges (a role may hold only the second: REVOKE ALL on the table takes both)
    FOR r IN SELECT DISTINCT s.grantee
               FROM (SELECT x.grantee FROM pg_catalog.pg_class c, pg_catalog.aclexplode(c.relacl) x
                      WHERE c.oid OPERATOR(pg_catalog.=) p_relid::pg_catalog.oid AND x.grantee OPERATOR(pg_catalog.<>) c.relowner
                     UNION
                     SELECT x.grantee FROM pg_catalog.pg_attribute a, pg_catalog.pg_class c, pg_catalog.aclexplode(a.attacl) x
                      WHERE a.attrelid OPERATOR(pg_catalog.=) p_relid::pg_catalog.oid AND a.attacl IS NOT NULL
                        AND c.oid OPERATOR(pg_catalog.=) a.attrelid AND x.grantee OPERATOR(pg_catalog.<>) c.relowner) s
              WHERE s.grantee OPERATOR(pg_catalog.<>) 0
    LOOP
        EXECUTE pg_catalog.format('REVOKE ALL ON kingres.%I FROM %I', v_new, (SELECT ro.rolname FROM pg_catalog.pg_roles ro WHERE ro.oid OPERATOR(pg_catalog.=) r.grantee));
    END LOOP;
    RETURN pg_catalog.format('kingres.%I', v_new)::pg_catalog.regclass;
END;
$$;

-- issue 124: the bucket partitions (and leaves) of a hash-distributed table belong to the owner of the table, and so do those of the new
-- table of an online distribution or alteration that is running during the update (kingres_shadow_<oid>, known on the other nodes by its name
-- only).  Runs on every node, with its ALTER EXTENSION UPDATE.  One transaction keeps a lock on each relation it changes, so it counts them
-- first (the control plane makes the same count before an upgrade, clusterupgrade.OwnerRepairLocksSQL).
DO $kgown$
DECLARE
    r pg_catalog.record;
    v_locks pg_catalog.int8;
    v_sessions pg_catalog.int8;
    v_per pg_catalog.int8;
    v_stmts pg_catalog.text[];
    s pg_catalog.text;
BEGIN
    WITH RECURSIVE t(oid, owner) AS (
        (SELECT i.inhrelid, p.relowner
           FROM kingres.dist_table d
           JOIN pg_catalog.pg_class p ON p.oid OPERATOR(pg_catalog.=) d.relid::pg_catalog.oid
           JOIN pg_catalog.pg_inherits i ON i.inhparent OPERATOR(pg_catalog.=) p.oid
          WHERE d.method OPERATOR(pg_catalog.=) 'hash'
         UNION
         SELECT i.inhrelid, p.relowner
           FROM pg_catalog.pg_class p
           JOIN pg_catalog.pg_inherits i ON i.inhparent OPERATOR(pg_catalog.=) p.oid
           JOIN pg_catalog.pg_class c ON c.oid OPERATOR(pg_catalog.=) i.inhrelid
           JOIN pg_catalog.pg_roles o ON o.oid OPERATOR(pg_catalog.=) c.relowner
          WHERE p.relkind OPERATOR(pg_catalog.=) 'p' AND p.relname OPERATOR(pg_catalog.~) '^kingres_shadow_[0-9]+$'
            AND c.relname OPERATOR(pg_catalog.~) '_b[0-9]{4}$' AND o.rolsuper)
        UNION ALL
        SELECT i.inhrelid, t.owner
          FROM t JOIN pg_catalog.pg_inherits i ON i.inhparent OPERATOR(pg_catalog.=) t.oid)
    SELECT COALESCE(pg_catalog.sum(1 OPERATOR(pg_catalog.+)
                       (SELECT pg_catalog.count(*) FROM pg_catalog.pg_index x WHERE x.indrelid OPERATOR(pg_catalog.=) c.oid)
                       OPERATOR(pg_catalog.+) CASE WHEN c.reltoastrelid OPERATOR(pg_catalog.<>) 0 THEN 2 ELSE 0 END), 0),
           pg_catalog.array_agg(pg_catalog.format('ALTER TABLE %I.%I OWNER TO %I', n.nspname, c.relname, o.rolname))
      INTO v_locks, v_stmts
      FROM t
      JOIN pg_catalog.pg_class c ON c.oid OPERATOR(pg_catalog.=) t.oid
      JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) c.relnamespace
      JOIN pg_catalog.pg_roles o ON o.oid OPERATOR(pg_catalog.=) t.owner
     WHERE c.relowner OPERATOR(pg_catalog.<>) t.owner;

    -- half of the lock table is left for everybody else
    v_sessions := pg_catalog.current_setting('max_connections')::pg_catalog.int8
        OPERATOR(pg_catalog.+) pg_catalog.current_setting('max_prepared_transactions')::pg_catalog.int8;
    v_per := pg_catalog.current_setting('max_locks_per_transaction')::pg_catalog.int8;
    IF (v_locks OPERATOR(pg_catalog.*) 2) OPERATOR(pg_catalog.>) (v_per OPERATOR(pg_catalog.*) v_sessions) THEN
        RAISE EXCEPTION 'the update changes the owner of bucket partitions and needs % locks in one transaction: max_locks_per_transaction is %, it must be at least %',
                        v_locks, v_per, (v_locks OPERATOR(pg_catalog.*) 2 OPERATOR(pg_catalog.+) v_sessions OPERATOR(pg_catalog.-) 1) OPERATOR(pg_catalog./) v_sessions
            USING ERRCODE = 'program_limit_exceeded',
                  HINT = 'Raise max_locks_per_transaction on the standbys of this server first, then on this server, restart each, and run ALTER EXTENSION kingres_shard UPDATE again.';
    END IF;

    FOREACH s IN ARRAY COALESCE(v_stmts, ARRAY[]::pg_catalog.text[])
    LOOP
        EXECUTE s;
    END LOOP;
END
$kgown$;

-- A table of a role that is not a superuser is made and changed by the statements of its owner (internal_as_owner()), so that its expressions are
-- evaluated as the owner.  An owner without CREATE on the schema of the table makes new tables in a schema that lives for this step only; they are
-- moved to the schema of the table, which changes catalogs only.  A table of a superuser is made as before.
CREATE FUNCTION kingres.internal_step_begin(p_parent pg_catalog.regclass)
    RETURNS pg_catalog.jsonb
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    t        pg_catalog.record;
    v_ns     pg_catalog.name;
    v_usage  pg_catalog.bool := false;
    v_select pg_catalog.bool := false;
BEGIN
    PERFORM kingres.internal_require_superuser();
    SELECT n.nspname, c.relname, o.rolname AS owner, o.rolsuper INTO t
      FROM pg_catalog.pg_class c
      JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) c.relnamespace
      JOIN pg_catalog.pg_roles o ON o.oid OPERATOR(pg_catalog.=) c.relowner
     WHERE c.oid OPERATOR(pg_catalog.=) p_parent::pg_catalog.oid;
    v_ns := t.nspname;
    IF t.rolsuper THEN
        RETURN pg_catalog.jsonb_build_object('ns', v_ns);
    END IF;
    IF NOT pg_catalog.has_schema_privilege(t.owner, t.nspname, 'CREATE') THEN
        v_ns := pg_catalog.format('kingres_step_%s_%s', pg_catalog.pg_backend_pid(), pg_catalog.substr(pg_catalog.md5(pg_catalog.random()::pg_catalog.text), 1, 8))::pg_catalog.name;
        PERFORM kingres.internal_ddl(pg_catalog.format('CREATE SCHEMA %I', v_ns));
        PERFORM kingres.internal_ddl(pg_catalog.format('GRANT CREATE, USAGE ON SCHEMA %I TO %I', v_ns, t.owner));
    END IF;
    -- what a statement of the owner needs to name the table (CREATE TABLE ... LIKE); taken back by internal_step_end()
    IF NOT pg_catalog.has_schema_privilege(t.owner, t.nspname, 'USAGE') THEN
        PERFORM kingres.internal_ddl(pg_catalog.format('GRANT USAGE ON SCHEMA %I TO %I', t.nspname, t.owner));
        v_usage := true;
    END IF;
    IF NOT pg_catalog.has_table_privilege(t.owner, p_parent::pg_catalog.oid, 'SELECT') THEN
        PERFORM kingres.internal_ddl(pg_catalog.format('GRANT SELECT ON TABLE %I.%I TO %I', t.nspname, t.relname, t.owner));
        v_select := true;
    END IF;
    RETURN pg_catalog.jsonb_build_object('ns', v_ns, 'usage', v_usage, 'select', v_select);
END;
$$;

CREATE FUNCTION kingres.internal_step_exec(p_parent pg_catalog.regclass, p_stmt pg_catalog.text)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
BEGIN
    PERFORM kingres.internal_require_superuser();
    IF (SELECT o.rolsuper FROM pg_catalog.pg_class c JOIN pg_catalog.pg_roles o ON o.oid OPERATOR(pg_catalog.=) c.relowner
         WHERE c.oid OPERATOR(pg_catalog.=) p_parent::pg_catalog.oid) THEN
        EXECUTE p_stmt;
    ELSE
        PERFORM kingres.internal_as_owner(p_parent, p_stmt);
    END IF;
END;
$$;

CREATE FUNCTION kingres.internal_step_end(p_parent pg_catalog.regclass, p_step pg_catalog.jsonb, p_tables pg_catalog.text[], p_oids pg_catalog.oid[])
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    t       pg_catalog.record;
    s       pg_catalog.record;
    v_ns    pg_catalog.name := (p_step OPERATOR(pg_catalog.->>) 'ns')::pg_catalog.name;
    v_table pg_catalog.text;
    i       pg_catalog.int4;
BEGIN
    PERFORM kingres.internal_require_superuser();
    SELECT n.nspname, c.relname, o.rolname AS owner INTO t
      FROM pg_catalog.pg_class c
      JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) c.relnamespace
      JOIN pg_catalog.pg_roles o ON o.oid OPERATOR(pg_catalog.=) c.relowner
     WHERE c.oid OPERATOR(pg_catalog.=) p_parent::pg_catalog.oid;
    -- in either schema: what the statements left under each name is the table that was made
    FOR i IN 1 .. pg_catalog.array_length(p_tables, 1) LOOP
        v_table := p_tables[i];
        -- the code of the owner ran meanwhile: only the table that this step made is moved
        IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) c.relnamespace
                        JOIN pg_catalog.pg_roles o ON o.oid OPERATOR(pg_catalog.=) c.relowner
                        WHERE c.oid OPERATOR(pg_catalog.=) p_oids[i] AND c.relname OPERATOR(pg_catalog.=) v_table AND n.nspname OPERATOR(pg_catalog.=) v_ns
                          AND c.relkind OPERATOR(pg_catalog.=) ANY (ARRAY['r', 'p']::pg_catalog."char"[]) AND o.rolname OPERATOR(pg_catalog.=) t.owner) THEN
            RAISE EXCEPTION 'the table % that was made for % was replaced while it was made', v_table, p_parent
                USING ERRCODE = 'object_not_in_prerequisite_state';
        END IF;
        CONTINUE WHEN v_ns OPERATOR(pg_catalog.=) t.nspname;
        -- indexes, constraints and owned sequences go with their table; statistics objects do not
        FOR s IN SELECT x.stxname FROM pg_catalog.pg_statistic_ext x
                  WHERE x.stxrelid OPERATOR(pg_catalog.=) pg_catalog.format('%I.%I', v_ns, v_table)::pg_catalog.regclass LOOP
            PERFORM kingres.internal_ddl(pg_catalog.format('ALTER STATISTICS %I.%I SET SCHEMA %I', v_ns, s.stxname, t.nspname));
        END LOOP;
        PERFORM kingres.internal_ddl(pg_catalog.format('ALTER TABLE %I.%I SET SCHEMA %I', v_ns, v_table, t.nspname));
    END LOOP;
    IF v_ns OPERATOR(pg_catalog.<>) t.nspname THEN
        PERFORM kingres.internal_ddl(pg_catalog.format('DROP SCHEMA %I CASCADE', v_ns));
    END IF;
    IF (p_step OPERATOR(pg_catalog.->>) 'select')::pg_catalog.bool THEN
        PERFORM kingres.internal_ddl(pg_catalog.format('REVOKE SELECT ON TABLE %I.%I FROM %I', t.nspname, t.relname, t.owner));
    END IF;
    IF (p_step OPERATOR(pg_catalog.->>) 'usage')::pg_catalog.bool THEN
        PERFORM kingres.internal_ddl(pg_catalog.format('REVOKE USAGE ON SCHEMA %I FROM %I', t.nspname, t.owner));
    END IF;
END;
$$;
REVOKE ALL ON FUNCTION kingres.internal_step_begin(pg_catalog.regclass), kingres.internal_step_exec(pg_catalog.regclass, pg_catalog.text),
    kingres.internal_step_end(pg_catalog.regclass, pg_catalog.jsonb, pg_catalog.text[], pg_catalog.oid[]) FROM PUBLIC;

CREATE OR REPLACE FUNCTION kingres.internal_create_move_tables(p_move bigint, p_bucket int, p_bucket_count int, p_tables jsonb)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    t       pg_catalog.record;
    v_part  pg_catalog.text;
    v_col   pg_catalog.text;
    v_owner pg_catalog.text;
    v_parent pg_catalog.regclass;
    l       pg_catalog.record;
    v_step  pg_catalog.jsonb;
    v_ns    pg_catalog.text;
    v_made  pg_catalog.text[];
    v_oids  pg_catalog.oid[];
BEGIN
    PERFORM kingres.internal_require_superuser();
    FOR t IN SELECT x.schema_name, x.table_name, x.replident, x.partby, x.leaves, x.reloptions, x.am, x.opts
               FROM pg_catalog.jsonb_to_recordset(p_tables) AS x(schema_name text, table_name text, replident text, partby text, leaves jsonb, reloptions text[], am text, opts text)
    LOOP
        v_part := kingres.internal_bucket_part_name(t.table_name, p_bucket);
        v_parent := pg_catalog.format('%I.%I', t.schema_name, t.table_name)::pg_catalog.regclass;
        SELECT d.dist_column INTO v_col FROM kingres.dist_table d WHERE d.relid OPERATOR(pg_catalog.=) v_parent;
        SELECT r.rolname INTO v_owner FROM pg_catalog.pg_class c JOIN pg_catalog.pg_roles r ON r.oid OPERATOR(pg_catalog.=) c.relowner
         WHERE c.oid OPERATOR(pg_catalog.=) v_parent::pg_catalog.oid;
        IF pg_catalog.to_regclass(pg_catalog.format('%I.%I', t.schema_name, v_part)) IS NOT NULL THEN
            CONTINUE;	-- made by an earlier attempt of this move
        END IF;
        v_step := kingres.internal_step_begin(v_parent);
        v_ns := v_step OPERATOR(pg_catalog.->>) 'ns';
        v_made := ARRAY[v_part];
        v_oids := '{}';
        -- LIKE copies neither the storage parameters nor the access method: they are those of the bucket partition on the source
        PERFORM kingres.internal_step_exec(v_parent, pg_catalog.format('CREATE TABLE %I.%I (LIKE %I.%I INCLUDING ALL)%s%s %s',
                                  v_ns, v_part, t.schema_name, t.table_name,
                                  CASE WHEN t.partby IS NOT NULL THEN ' PARTITION BY ' OPERATOR(pg_catalog.||) t.partby ELSE '' END,
                                  CASE WHEN t.am IS NOT NULL THEN pg_catalog.format(' USING %I', t.am) ELSE '' END,
                                  kingres.internal_with_clause(t.reloptions)));
        v_oids := v_oids OPERATOR(pg_catalog.||) pg_catalog.to_regclass(pg_catalog.format('%I.%I', v_ns, v_part))::pg_catalog.oid;
        IF t.opts IS NOT NULL AND t.partby IS NULL THEN
            EXECUTE pg_catalog.format('SELECT kingres.columnar_set_options(%L::pg_catalog.regclass, %s)', pg_catalog.format('%I.%I', v_ns, v_part), t.opts);
        END IF;
        IF t.partby IS NOT NULL THEN
            -- a user-partitioned bucket partition: the copy is the same tree, a leaf per user partition with its bound and its access method
            FOR l IN SELECT y.name, y.bound, y.am, y.opts FROM pg_catalog.jsonb_to_recordset(t.leaves) AS y(name text, bound text, am text, opts text) ORDER BY y.name LOOP
                PERFORM kingres.internal_step_exec(v_parent, pg_catalog.format('CREATE TABLE %I.%I PARTITION OF %I.%I %s USING %I', v_ns, l.name, v_ns, v_part, l.bound, l.am));
                v_made := v_made OPERATOR(pg_catalog.||) l.name::pg_catalog.text;
                v_oids := v_oids OPERATOR(pg_catalog.||) pg_catalog.to_regclass(pg_catalog.format('%I.%I', v_ns, l.name))::pg_catalog.oid;
                IF l.am OPERATOR(pg_catalog.<>) 'heap' THEN
                    -- a leaf that is not heap names its rows for a later move the way the bucket partitions of the table do
                    PERFORM kingres.internal_step_exec(v_parent, pg_catalog.format('ALTER TABLE %I.%I REPLICA IDENTITY FULL', v_ns, l.name));
                END IF;
                IF l.opts IS NOT NULL THEN
                    EXECUTE pg_catalog.format('SELECT kingres.columnar_set_options(%L::pg_catalog.regclass, %s)', pg_catalog.format('%I.%I', v_ns, l.name), l.opts);
                END IF;
            END LOOP;
        END IF;
        PERFORM kingres.internal_step_exec(v_parent, pg_catalog.format('ALTER TABLE %I.%I ADD CONSTRAINT ks_bucket_check CHECK '
                                  '(pg_catalog.satisfies_hash_partition(%L::pg_catalog.regclass, %s, %s, %I))',
                                  v_ns, v_part, v_parent::pg_catalog.text, p_bucket_count, p_bucket, v_col));
        IF t.replident OPERATOR(pg_catalog.=) 'f' THEN
            PERFORM kingres.internal_step_exec(v_parent, pg_catalog.format('ALTER TABLE %I.%I REPLICA IDENTITY FULL', v_ns, v_part));
        END IF;
        EXECUTE pg_catalog.format('ALTER TABLE %I.%I OWNER TO %I', v_ns, v_part, v_owner);
        IF t.partby IS NOT NULL THEN
            FOR l IN SELECT y.name FROM pg_catalog.jsonb_to_recordset(t.leaves) AS y(name text) LOOP
                EXECUTE pg_catalog.format('ALTER TABLE %I.%I OWNER TO %I', v_ns, l.name, v_owner);
            END LOOP;
        END IF;
        PERFORM kingres.internal_step_end(v_parent, v_step, v_made, v_oids);
        EXECUTE pg_catalog.format('COMMENT ON TABLE %I.%I IS %L', t.schema_name, v_part,
                                  'kingres_shard bucket move ' OPERATOR(pg_catalog.||) p_move::pg_catalog.text);
    END LOOP;
END;
$$;

CREATE OR REPLACE FUNCTION kingres.internal_split_prepare(p_split bigint, p_bucket int, p_modulus int, p_parts int, p_inspect pg_catalog.jsonb, p_lock_ms int)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    el       pg_catalog.jsonb;
    j        pg_catalog.int4;
    r        pg_catalog.int4;
    v_new    pg_catalog.int4 := p_modulus OPERATOR(pg_catalog.*) p_parts;
    v_parent pg_catalog.text;
    v_part   pg_catalog.text;
    v_child  pg_catalog.text;
    v_with   pg_catalog.text;
    v_fn     pg_catalog.text;
    v_cols   pg_catalog.text;
    v_vals   pg_catalog.text;
    v_set    pg_catalog.text;
    v_pkl    pg_catalog.text;
    v_pkm    pg_catalog.text;
    v_dist   pg_catalog.text;
    v_del    pg_catalog.text;
    v_ins    pg_catalog.text;
    v_trunc  pg_catalog.text;
    v_body   pg_catalog.text;
    v_owner  pg_catalog.text;
    v_step   pg_catalog.jsonb;
    v_ns     pg_catalog.text;
    v_made   pg_catalog.text[];
    v_name   pg_catalog.text;
    v_oids   pg_catalog.oid[];
BEGIN
    PERFORM kingres.internal_require_superuser();
    PERFORM pg_catalog.set_config('lock_timeout', p_lock_ms::pg_catalog.text, true);
    FOR el IN SELECT x FROM pg_catalog.jsonb_array_elements(p_inspect) x LOOP
        v_parent := pg_catalog.format('%I.%I', el OPERATOR(pg_catalog.->>) 'schema', el OPERATOR(pg_catalog.->>) 'table');
        -- P10R-02: the children and the capture trigger belong to the owner of the table, as the bucket partitions do, and the trigger function runs with the
        -- owner's rights.  Whoever writes the table writes the old partition and so fires the trigger; the child must take the row whatever rights the writer has
        -- on it (none: the writer has them on the parent), and what the owner's constraints and defaults run as is the owner, never the superuser who splits.
        SELECT r.rolname INTO v_owner FROM pg_catalog.pg_class c JOIN pg_catalog.pg_roles r ON r.oid OPERATOR(pg_catalog.=) c.relowner
         WHERE c.oid OPERATOR(pg_catalog.=) v_parent::pg_catalog.regclass::pg_catalog.oid;
        IF NOT pg_catalog.has_schema_privilege(v_owner, (el OPERATOR(pg_catalog.->>) 'schema'), 'USAGE') THEN
            RAISE EXCEPTION 'the owner % of table % has no USAGE on its schema: the capture trigger of a split runs with the rights of the owner', v_owner, v_parent
                USING ERRCODE = 'insufficient_privilege';
        END IF;
        v_part := pg_catalog.format('%I.%I', el OPERATOR(pg_catalog.->>) 'schema', el OPERATOR(pg_catalog.->>) 'part');
        v_dist := pg_catalog.quote_ident(el OPERATOR(pg_catalog.->>) 'dist');
        v_with := CASE WHEN pg_catalog.jsonb_typeof(el OPERATOR(pg_catalog.->) 'reloptions') OPERATOR(pg_catalog.=) 'array'
                       THEN kingres.internal_with_clause(ARRAY(SELECT pg_catalog.jsonb_array_elements_text(el OPERATOR(pg_catalog.->) 'reloptions'))) ELSE '' END;
        SELECT pg_catalog.string_agg(pg_catalog.quote_ident(c), ', '), pg_catalog.string_agg('NEW.' OPERATOR(pg_catalog.||) pg_catalog.quote_ident(c), ', '),
               pg_catalog.string_agg(pg_catalog.format('%I = EXCLUDED.%I', c, c), ', ')
          INTO v_cols, v_vals, v_set FROM pg_catalog.jsonb_array_elements_text(el OPERATOR(pg_catalog.->) 'cols') c;
        SELECT pg_catalog.string_agg(pg_catalog.quote_ident(c), ', '), pg_catalog.string_agg(pg_catalog.format('%I OPERATOR(pg_catalog.=) OLD.%I', c, c), ' AND ')
          INTO v_pkl, v_pkm FROM pg_catalog.jsonb_array_elements_text(el OPERATOR(pg_catalog.->) 'pk') c;
        v_del := ''; v_ins := ''; v_trunc := '';
        v_step := kingres.internal_step_begin(v_parent::pg_catalog.regclass);
        v_ns := v_step OPERATOR(pg_catalog.->>) 'ns';
        v_made := '{}';
        v_oids := '{}';
        FOR j IN 0 .. p_parts OPERATOR(pg_catalog.-) 1 LOOP
            r := p_bucket OPERATOR(pg_catalog.+) (j OPERATOR(pg_catalog.*) p_modulus);
            v_child := pg_catalog.format('%I.%I', el OPERATOR(pg_catalog.->>) 'schema', pg_catalog.format('%s_s%s_%s', el OPERATOR(pg_catalog.->>) 'table', p_split, r));
            v_name := pg_catalog.format('%s_s%s_%s', el OPERATOR(pg_catalog.->>) 'table', p_split, r);
            v_made := v_made OPERATOR(pg_catalog.||) v_name;
            PERFORM kingres.internal_step_exec(v_parent::pg_catalog.regclass, pg_catalog.format('CREATE TABLE %I.%I (LIKE %s INCLUDING DEFAULTS INCLUDING CONSTRAINTS INCLUDING INDEXES INCLUDING STORAGE INCLUDING COMMENTS) %s', v_ns, v_name, v_parent, v_with));
            v_oids := v_oids OPERATOR(pg_catalog.||) pg_catalog.to_regclass(pg_catalog.format('%I.%I', v_ns, v_name))::pg_catalog.oid;
            PERFORM kingres.internal_step_exec(v_parent::pg_catalog.regclass, pg_catalog.format('ALTER TABLE %I.%I ADD CONSTRAINT ks_bucket_check CHECK (pg_catalog.satisfies_hash_partition(%L::pg_catalog.regclass::pg_catalog.oid, %s, %s, %s))',
                                      v_ns, v_name, v_parent, v_new, r, v_dist));
            EXECUTE pg_catalog.format('COMMENT ON TABLE %I.%I IS %L', v_ns, v_name, 'kingres_shard bucket split ' OPERATOR(pg_catalog.||) p_split::pg_catalog.text);
            EXECUTE pg_catalog.format('ALTER TABLE %I.%I OWNER TO %I', v_ns, v_name, v_owner);
            v_del := v_del OPERATOR(pg_catalog.||) pg_catalog.format(E'        IF pg_catalog.satisfies_hash_partition(%L::pg_catalog.regclass::pg_catalog.oid, %s, %s, OLD.%s) THEN DELETE FROM %s WHERE %s; END IF;\n',
                                                                    v_parent, v_new, r, v_dist, v_child, v_pkm);
            v_ins := v_ins OPERATOR(pg_catalog.||) pg_catalog.format(E'        IF pg_catalog.satisfies_hash_partition(%L::pg_catalog.regclass::pg_catalog.oid, %s, %s, NEW.%s) THEN INSERT INTO %s (%s) VALUES (%s) ON CONFLICT (%s) DO UPDATE SET %s; END IF;\n',
                                                                    v_parent, v_new, r, v_dist, v_child, v_cols, v_vals, v_pkl, v_set);
            v_trunc := v_trunc OPERATOR(pg_catalog.||) CASE WHEN v_trunc OPERATOR(pg_catalog.=) '' THEN '' ELSE ', ' END OPERATOR(pg_catalog.||) v_child;
        END LOOP;
        PERFORM kingres.internal_step_end(v_parent::pg_catalog.regclass, v_step, v_made, v_oids);
        v_fn := pg_catalog.format('split_capture_%s_%s', p_split, el OPERATOR(pg_catalog.->>) 'ord');
        v_body := pg_catalog.format(E'BEGIN\n    IF TG_OP OPERATOR(pg_catalog.=) ''TRUNCATE'' THEN\n        TRUNCATE %s;\n        RETURN NULL;\n    END IF;\n    IF TG_OP OPERATOR(pg_catalog.=) ANY (ARRAY[''UPDATE'', ''DELETE'']::pg_catalog.text[]) THEN\n%s    END IF;\n    IF TG_OP OPERATOR(pg_catalog.=) ANY (ARRAY[''INSERT'', ''UPDATE'']::pg_catalog.text[]) THEN\n%s    END IF;\n    RETURN NULL;\nEND', v_trunc, v_del, v_ins);
        EXECUTE pg_catalog.format('CREATE FUNCTION kingres.%I() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS %L', v_fn, v_body);
        EXECUTE pg_catalog.format('REVOKE ALL ON FUNCTION kingres.%I() FROM PUBLIC', v_fn);
        EXECUTE pg_catalog.format('ALTER FUNCTION kingres.%I() OWNER TO %I', v_fn, v_owner);
        PERFORM kingres.internal_ddl(pg_catalog.format('CREATE TRIGGER ks_split_capture_row AFTER INSERT OR UPDATE OR DELETE ON %s FOR EACH ROW EXECUTE FUNCTION kingres.%I()', v_part, v_fn));
        PERFORM kingres.internal_ddl(pg_catalog.format('ALTER TABLE %s ENABLE ALWAYS TRIGGER ks_split_capture_row', v_part));
        PERFORM kingres.internal_ddl(pg_catalog.format('CREATE TRIGGER ks_split_capture_truncate AFTER TRUNCATE ON %s FOR EACH STATEMENT EXECUTE FUNCTION kingres.%I()', v_part, v_fn));
        PERFORM kingres.internal_ddl(pg_catalog.format('ALTER TABLE %s ENABLE ALWAYS TRIGGER ks_split_capture_truncate', v_part));
    END LOOP;
END;
$$;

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
            SELECT pg_catalog.pg_get_expr(c.relpartbound, c.oid) INTO pb FROM pg_catalog.pg_class c WHERE c.oid OPERATOR(pg_catalog.=) bp::pg_catalog.regclass::pg_catalog.oid;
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

-- The definition of an index, to be made under p_name on p_target instead: the beginning of the definition is known exactly and only that part is
-- replaced; the columns, the expressions and the predicate are not read as text.  An index of a partitioned table is made with the partitions there are.
CREATE FUNCTION kingres.internal_index_def_on(p_index pg_catalog.oid, p_name pg_catalog.name, p_target pg_catalog.text)
    RETURNS pg_catalog.text
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    r        pg_catalog.record;
    v_def    pg_catalog.text := pg_catalog.pg_get_indexdef(p_index);
    v_begin  pg_catalog.text;
BEGIN
    SELECT ic.relname AS iname, tc.relname AS tname, tn.nspname, tc.relkind, i.indisunique INTO r
      FROM pg_catalog.pg_index i
      JOIN pg_catalog.pg_class ic ON ic.oid OPERATOR(pg_catalog.=) i.indexrelid
      JOIN pg_catalog.pg_class tc ON tc.oid OPERATOR(pg_catalog.=) i.indrelid
      JOIN pg_catalog.pg_namespace tn ON tn.oid OPERATOR(pg_catalog.=) tc.relnamespace
     WHERE i.indexrelid OPERATOR(pg_catalog.=) p_index;
    v_begin := pg_catalog.format('CREATE %sINDEX %I ON %s%I.%I USING ', CASE WHEN r.indisunique THEN 'UNIQUE ' ELSE '' END, r.iname,
                                 CASE WHEN r.relkind OPERATOR(pg_catalog.=) 'p' THEN 'ONLY ' ELSE '' END, r.nspname, r.tname);
    IF NOT pg_catalog.starts_with(v_def COLLATE "C", v_begin COLLATE "C") THEN
        RAISE EXCEPTION 'cannot rewrite the definition of index "%": %', r.iname, v_def
            USING ERRCODE = 'internal_error';
    END IF;
    RETURN pg_catalog.format('CREATE %sINDEX %I ON %s USING ', CASE WHEN r.indisunique THEN 'UNIQUE ' ELSE '' END, p_name, p_target)
        OPERATOR(pg_catalog.||) pg_catalog.substr(v_def, pg_catalog.length(v_begin) OPERATOR(pg_catalog.+) 1);
END;
$$;

DROP FUNCTION kingres.internal_table_ddl(regclass, name, bool);

CREATE FUNCTION kingres.internal_table_ddl(p_relid regclass, p_column name, p_shadow bool DEFAULT false,
                                       p_in pg_catalog.name DEFAULT NULL)
    RETURNS TABLE (ord pg_catalog.int4, scope pg_catalog.text, stmt pg_catalog.text)
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    c        pg_catalog.pg_class%ROWTYPE;
    nsp      pg_catalog.text;
    qname    pg_catalog.text;
    shname   pg_catalog.text;
    qtarget  pg_catalog.text;
    coldefs  pg_catalog.text;
    r        pg_catalog.record;
    q        pg_catalog.record;
    n        pg_catalog.int4 := 0;
    swaps    pg_catalog.text[] := ARRAY[]::pg_catalog.text[];
    posts    pg_catalog.text[] := ARRAY[]::pg_catalog.text[];
    locals   pg_catalog.text[] := ARRAY[]::pg_catalog.text[];
    p        pg_catalog.text;
    owner    pg_catalog.text;
    k        pg_catalog.int4 := 0;
    cname    pg_catalog.text;
    iname    pg_catalog.text;
    idef     pg_catalog.text;
    idseq    pg_catalog.text;
    state    pg_catalog.record;
BEGIN
    SELECT * INTO c FROM pg_class WHERE oid = p_relid;
    SELECT nspname INTO nsp FROM pg_namespace WHERE oid = c.relnamespace;
    qname := format('%I.%I', nsp, c.relname);
    shname := format('kingres_shadow_%s', p_relid::pg_catalog.oid);
    qtarget := CASE WHEN p_shadow THEN format('%I.%I', nsp, shname)
                    WHEN p_in IS NOT NULL THEN format('%I.%I', p_in, c.relname)
                    ELSE qname END;

    IF p_column IS NOT NULL AND octet_length(c.relname) + 6 > 63 THEN
        RAISE EXCEPTION 'table name "%" is too long', c.relname
            USING ERRCODE = 'invalid_name',
                  DETAIL = 'Bucket partition names append 6 characters (_bNNNN) to the table name.';
    END IF;

    n := n + 1; ord := n; scope := 'remote_pre';
    stmt := format('CREATE SCHEMA IF NOT EXISTS %I', nsp);
    RETURN NEXT;

    FOR r IN
        SELECT format('%I.%I', sn.nspname, s.relname) AS qseq,
               (SELECT ro.rolname FROM pg_roles ro WHERE ro.oid = s.relowner) AS seqowner,
               a.attname,
               format_type(sq.seqtypid, NULL) AS seqtype,
               sq.seqstart, sq.seqincrement, sq.seqmax, sq.seqmin, sq.seqcache, sq.seqcycle
          FROM pg_depend d
          JOIN pg_class s ON s.oid = d.objid AND s.relkind = 'S'
          JOIN pg_namespace sn ON sn.oid = s.relnamespace
          JOIN pg_sequence sq ON sq.seqrelid = s.oid
          JOIN pg_attribute a ON a.attrelid = d.refobjid AND a.attnum = d.refobjsubid
         WHERE d.classid = 'pg_catalog.pg_class'::pg_catalog.regclass
           AND d.refclassid = 'pg_catalog.pg_class'::pg_catalog.regclass
           AND d.refobjid = p_relid AND d.deptype = 'a'
         ORDER BY a.attnum
    LOOP
        n := n + 1; ord := n; scope := 'remote_pre';
        stmt := format('CREATE SEQUENCE IF NOT EXISTS %s AS %s INCREMENT BY %s MINVALUE %s MAXVALUE %s START WITH %s CACHE %s %s',
                       r.qseq, r.seqtype, r.seqincrement, r.seqmin, r.seqmax, r.seqstart, r.seqcache,
                       CASE WHEN r.seqcycle THEN 'CYCLE' ELSE 'NO CYCLE' END);
        RETURN NEXT;
        IF r.seqowner IS DISTINCT FROM current_user THEN
            -- a sequence must have the owner of the table it belongs to
            n := n + 1; ord := n; scope := 'remote_pre';
            stmt := format('ALTER SEQUENCE %s OWNER TO %I', r.qseq, r.seqowner);
            RETURN NEXT;
        END IF;
        n := n + 1; ord := n; scope := 'local_pre';
        stmt := format('ALTER SEQUENCE %s OWNED BY NONE', r.qseq);
        RETURN NEXT;
        swaps := swaps || format('ALTER SEQUENCE %s OWNED BY %s.%I', r.qseq, qname, r.attname);
        posts := posts || format('SELECT kingres.internal_advance_sequence(%L::pg_catalog.regclass, %L::pg_catalog.regclass, %L)',
                                 r.qseq, qname, r.attname);
    END LOOP;

    -- The identity columns' sequences belong to the table (an internal dependency),
    -- so the new table makes its own: with the options of the old one, and under the
    -- old name after the swap.
    SELECT string_agg(
             format('%I %s%s%s%s%s', a.attname, format_type(a.atttypid, a.atttypmod),
                    CASE WHEN a.attcollation <> t.typcollation
                         THEN ' COLLATE ' || format('%I.%I', cn.nspname, co.collname)
                         ELSE '' END,
                    CASE a.attidentity
                         WHEN 'a' THEN ' GENERATED ALWAYS AS IDENTITY'
                         WHEN 'd' THEN ' GENERATED BY DEFAULT AS IDENTITY'
                         ELSE '' END
                    || CASE WHEN a.attidentity <> '' THEN
                         (SELECT format(' (INCREMENT BY %s MINVALUE %s MAXVALUE %s START WITH %s CACHE %s %s)',
                                        sq.seqincrement, sq.seqmin, sq.seqmax, sq.seqstart, sq.seqcache,
                                        CASE WHEN sq.seqcycle THEN 'CYCLE' ELSE 'NO CYCLE' END)
                            FROM pg_sequence sq
                           WHERE sq.seqrelid = pg_get_serial_sequence(qname, a.attname::pg_catalog.text)::pg_catalog.regclass)
                         ELSE '' END,
                    CASE WHEN a.attgenerated = 's'
                         THEN format(' GENERATED ALWAYS AS (%s) STORED', pg_get_expr(ad.adbin, ad.adrelid))
                         WHEN a.attgenerated = 'v'
                         THEN format(' GENERATED ALWAYS AS (%s) VIRTUAL', pg_get_expr(ad.adbin, ad.adrelid))
                         WHEN ad.adbin IS NOT NULL AND a.attidentity = ''
                         THEN ' DEFAULT ' || pg_get_expr(ad.adbin, ad.adrelid)
                         ELSE '' END,
                    CASE WHEN a.attnotnull THEN coalesce(format(' CONSTRAINT %I NOT NULL', nn.conname), ' NOT NULL') ELSE '' END),
             ', ' ORDER BY a.attnum)
      INTO coldefs
      FROM pg_attribute a
      JOIN pg_type t ON t.oid = a.atttypid
      LEFT JOIN pg_attrdef ad ON ad.adrelid = a.attrelid AND ad.adnum = a.attnum
      LEFT JOIN pg_collation co ON co.oid = a.attcollation
      LEFT JOIN pg_namespace cn ON cn.oid = co.collnamespace
      LEFT JOIN pg_constraint nn ON nn.conrelid = a.attrelid AND nn.contype = 'n' AND nn.conkey[1] = a.attnum
     WHERE a.attrelid = p_relid AND a.attnum > 0 AND NOT a.attisdropped;

    n := n + 1; ord := n; scope := 'both';
    -- A NULL column means a reference table: a plain table, a full copy per node.
    IF p_column IS NULL THEN
        stmt := format('CREATE TABLE %s (%s)%s%s', qtarget, coldefs, kingres.internal_am_clause(p_relid), COALESCE(NULLIF(' ' || kingres.internal_with_clause(kingres.internal_reloptions_of(p_relid)), ' '), ''));
    ELSE
        stmt := format('CREATE TABLE %s (%s) PARTITION BY HASH (%I)%s', qtarget, coldefs, p_column, kingres.internal_am_clause(p_relid));
    END IF;
    RETURN NEXT;
    -- the options of a columnar table (compression, stripe and chunk size) are kept for a plain table; the bucket partitions of a distributed
    -- table get theirs from the script that makes them
    IF p_column IS NULL AND kingres.internal_columnar_args(p_relid) IS NOT NULL THEN
        n := n + 1; ord := n; scope := 'both';
        stmt := format('SELECT kingres.columnar_set_options(%L::pg_catalog.regclass, %s)', qtarget, kingres.internal_columnar_args(p_relid));
        RETURN NEXT;
    END IF;

    -- The identity columns of the new table: their sequences get the old names and
    -- the values the rows need.
    FOR r IN
        SELECT a.attname, a.attnum
          FROM pg_attribute a
         WHERE a.attrelid = p_relid AND a.attnum > 0 AND NOT a.attisdropped AND a.attidentity <> ''
         ORDER BY a.attnum
    LOOP
        idseq := pg_get_serial_sequence(qname, r.attname::pg_catalog.text);
        IF p_shadow THEN
            swaps := swaps || format('SELECT kingres.internal_rename_identity(%L::pg_catalog.regclass, %L, %L)',
                                     qtarget, r.attname, split_part(idseq, '.', 2));
        END IF;
        posts := posts || format('SELECT kingres.internal_advance_sequence(pg_catalog.pg_get_serial_sequence(%L, %L)::pg_catalog.regclass, %L::pg_catalog.regclass, %L)',
                                 qname, r.attname, qname, r.attname);
        EXECUTE format('SELECT last_value, is_called FROM %s', idseq) INTO state;
        locals := locals || format('SELECT kingres.internal_advance_sequence(pg_catalog.pg_get_serial_sequence(%L, %L)::pg_catalog.regclass, %L::pg_catalog.regclass, %L, %s, %L)',
                                   qname, r.attname, qname, r.attname, state.last_value, state.is_called);
    END LOOP;

    FOR r IN
        SELECT k2.conname, pg_get_constraintdef(k2.oid) AS def, k2.contype
          FROM pg_constraint k2
         WHERE k2.conrelid = p_relid AND k2.contype IN ('p', 'u', 'c')
         ORDER BY CASE k2.contype WHEN 'p' THEN 0 WHEN 'u' THEN 1 ELSE 2 END, k2.conname
    LOOP
        n := n + 1; ord := n; scope := 'both';
        IF p_shadow AND r.contype IN ('p', 'u') THEN
            k := k + 1;
            cname := format('kingres_shadow_%s_c%s', p_relid::pg_catalog.oid, k);
            stmt := format('ALTER TABLE %s ADD CONSTRAINT %I %s', qtarget, cname, r.def);
            swaps := swaps || format('ALTER TABLE %s RENAME CONSTRAINT %I TO %I', qtarget, cname, r.conname);
        ELSE
            stmt := format('ALTER TABLE %s ADD CONSTRAINT %I %s', qtarget, r.conname, r.def);
        END IF;
        RETURN NEXT;
    END LOOP;

    -- Foreign keys of the table itself (not the copies in its partitions): they are
    -- added after every table exists, on the new table once it has its name.
    FOR r IN
        SELECT k2.conname, pg_get_constraintdef(k2.oid) AS def
          FROM pg_constraint k2
         WHERE k2.conrelid = p_relid AND k2.contype = 'f' AND k2.conparentid = 0
         ORDER BY k2.conname
    LOOP
        n := n + 1; ord := n; scope := 'fk';
        stmt := format('ALTER TABLE %s ADD CONSTRAINT %I %s', qname, r.conname, r.def);
        RETURN NEXT;
    END LOOP;

    k := 0;
    FOR r IN
        SELECT i.indexrelid, ic.relname AS iname
          FROM pg_index i
          JOIN pg_class ic ON ic.oid = i.indexrelid
         WHERE i.indrelid = p_relid
           AND NOT EXISTS (SELECT 1 FROM pg_constraint k2
                            WHERE k2.conindid = i.indexrelid AND k2.conrelid = p_relid
                              AND k2.contype IN ('p', 'u', 'x'))
         ORDER BY i.indexrelid
    LOOP
        n := n + 1; ord := n; scope := 'both';
        IF p_shadow THEN
            k := k + 1;
            iname := format('kingres_shadow_%s_i%s', p_relid::pg_catalog.oid, k);
            stmt := kingres.internal_index_def_on(r.indexrelid, iname, qtarget);
            swaps := swaps || format('ALTER INDEX %I.%I RENAME TO %I', nsp, iname, r.iname);
        ELSE
            stmt := kingres.internal_index_def_on(r.indexrelid, r.iname, qtarget);
        END IF;
        RETURN NEXT;
    END LOOP;

    SELECT rolname INTO owner FROM pg_roles WHERE oid = c.relowner;
    IF owner IS DISTINCT FROM current_user AND p_in IS NULL THEN
        n := n + 1; ord := n; scope := 'both';
        stmt := format('ALTER TABLE %s OWNER TO %I', qtarget, owner);
        RETURN NEXT;
    END IF;

    -- After the copy: the names of the shadow's constraints, indexes and identity
    -- sequences become the old names, then the table takes its name, then the
    -- sequences that columns own move to it.
    IF p_shadow THEN
        FOR p IN SELECT s FROM unnest(swaps) s WHERE s LIKE 'ALTER TABLE % RENAME CONSTRAINT %'
                                                  OR s LIKE 'ALTER INDEX % RENAME TO %'
                                                  OR s LIKE 'SELECT kingres.internal_rename_identity%'
        LOOP
            n := n + 1; ord := n; scope := 'swap';
            stmt := p;
            RETURN NEXT;
        END LOOP;
        n := n + 1; ord := n; scope := 'swap';
        stmt := format('ALTER TABLE %s RENAME TO %I', qtarget, c.relname);
        RETURN NEXT;
    END IF;
    FOR p IN SELECT s FROM unnest(swaps) s WHERE s LIKE 'ALTER SEQUENCE % OWNED BY %'
    LOOP
        n := n + 1; ord := n;
        scope := CASE WHEN p_shadow THEN 'swap' WHEN p_in IS NOT NULL THEN 'shell_after' ELSE 'both' END;
        stmt := p;
        RETURN NEXT;
    END LOOP;

    -- Sequence values, then the privileges and comments of the old table.
    FOREACH p IN ARRAY posts LOOP
        n := n + 1; ord := n; scope := 'post';
        stmt := p;
        RETURN NEXT;
    END LOOP;
    FOREACH p IN ARRAY locals LOOP
        n := n + 1; ord := n; scope := 'post_local';
        stmt := p;
        RETURN NEXT;
    END LOOP;

    IF p_shadow OR p_column IS NULL THEN
        n := n + 1; ord := n; scope := 'post';
        stmt := format('SELECT kingres.internal_reset_acl(%L::pg_catalog.regclass, %L::pg_catalog.bool)', qname, c.relacl IS NULL);
        RETURN NEXT;
        -- table privileges: the owner's own entries first, so that the entries other
        -- grantors made find their grant option
        IF c.relacl IS NOT NULL THEN
            FOR q IN
                SELECT x.grantor, x.grantee, x.is_grantable,
                       string_agg(x.privilege_type, ', ' ORDER BY x.privilege_type) AS privs
                  FROM aclexplode(c.relacl) x
                 GROUP BY x.grantor, x.grantee, x.is_grantable
                 ORDER BY (x.grantor = c.relowner) DESC, x.grantor, x.grantee, x.is_grantable
            LOOP
                IF q.grantor <> c.relowner THEN
                    n := n + 1; ord := n; scope := 'post';
                    stmt := format('SET LOCAL ROLE %I', (SELECT rolname FROM pg_roles WHERE oid = q.grantor));
                    RETURN NEXT;
                END IF;
                n := n + 1; ord := n; scope := 'post';
                stmt := format('GRANT %s ON TABLE %s TO %s%s', q.privs, qname,
                               CASE WHEN q.grantee = 0 THEN 'PUBLIC'
                                    ELSE format('%I', (SELECT rolname FROM pg_roles WHERE oid = q.grantee)) END,
                               CASE WHEN q.is_grantable THEN ' WITH GRANT OPTION' ELSE '' END);
                RETURN NEXT;
                IF q.grantor <> c.relowner THEN
                    n := n + 1; ord := n; scope := 'post';
                    stmt := 'RESET ROLE';
                    RETURN NEXT;
                END IF;
            END LOOP;
        END IF;
        -- column privileges
        FOR r IN
            SELECT a.attname, a.attacl FROM pg_attribute a
             WHERE a.attrelid = p_relid AND a.attnum > 0 AND NOT a.attisdropped AND a.attacl IS NOT NULL
             ORDER BY a.attnum
        LOOP
            FOR q IN
                SELECT x.grantor, x.grantee, x.is_grantable,
                       string_agg(format('%s (%I)', x.privilege_type, r.attname), ', ' ORDER BY x.privilege_type) AS privs
                  FROM aclexplode(r.attacl) x
                 GROUP BY x.grantor, x.grantee, x.is_grantable
                 ORDER BY (x.grantor = c.relowner) DESC, x.grantor, x.grantee, x.is_grantable
            LOOP
                IF q.grantor <> c.relowner THEN
                    n := n + 1; ord := n; scope := 'post';
                    stmt := format('SET LOCAL ROLE %I', (SELECT rolname FROM pg_roles WHERE oid = q.grantor));
                    RETURN NEXT;
                END IF;
                n := n + 1; ord := n; scope := 'post';
                stmt := format('GRANT %s ON TABLE %s TO %s%s', q.privs, qname,
                               CASE WHEN q.grantee = 0 THEN 'PUBLIC'
                                    ELSE format('%I', (SELECT rolname FROM pg_roles WHERE oid = q.grantee)) END,
                               CASE WHEN q.is_grantable THEN ' WITH GRANT OPTION' ELSE '' END);
                RETURN NEXT;
                IF q.grantor <> c.relowner THEN
                    n := n + 1; ord := n; scope := 'post';
                    stmt := 'RESET ROLE';
                    RETURN NEXT;
                END IF;
            END LOOP;
        END LOOP;
        -- comments: the table, its columns, its constraints and its indexes
        FOR r IN
            SELECT d.objsubid, d.description FROM pg_description d
             WHERE d.classoid = 'pg_catalog.pg_class'::pg_catalog.regclass AND d.objoid = p_relid
             ORDER BY d.objsubid
        LOOP
            n := n + 1; ord := n; scope := 'post';
            IF r.objsubid = 0 THEN
                stmt := format('COMMENT ON TABLE %s IS %L', qname, r.description);
            ELSE
                stmt := format('COMMENT ON COLUMN %s.%I IS %L', qname,
                               (SELECT a.attname FROM pg_attribute a WHERE a.attrelid = p_relid AND a.attnum = r.objsubid),
                               r.description);
            END IF;
            RETURN NEXT;
        END LOOP;
        FOR r IN
            SELECT k2.conname, d.description FROM pg_constraint k2
              JOIN pg_description d ON d.classoid = 'pg_catalog.pg_constraint'::pg_catalog.regclass AND d.objoid = k2.oid
             WHERE k2.conrelid = p_relid AND k2.contype IN ('p', 'u', 'c', 'f') AND k2.conparentid = 0
             ORDER BY k2.conname
        LOOP
            n := n + 1; ord := n; scope := 'post';
            stmt := format('COMMENT ON CONSTRAINT %I ON %s IS %L', r.conname, qname, r.description);
            RETURN NEXT;
        END LOOP;
        FOR r IN
            SELECT ic.relname, d.description FROM pg_index i
              JOIN pg_class ic ON ic.oid = i.indexrelid
              JOIN pg_description d ON d.classoid = 'pg_catalog.pg_class'::pg_catalog.regclass AND d.objoid = i.indexrelid
             WHERE i.indrelid = p_relid
             ORDER BY ic.relname
        LOOP
            n := n + 1; ord := n; scope := 'post';
            stmt := format('COMMENT ON INDEX %I.%I IS %L', nsp, r.relname, r.description);
            RETURN NEXT;
        END LOOP;
        FOR r IN SELECT a.attname, a.attstattarget FROM pg_attribute a
                  WHERE a.attrelid = p_relid AND a.attnum > 0 AND NOT a.attisdropped AND a.attstattarget IS NOT NULL
                  ORDER BY a.attnum
        LOOP
            n := n + 1; ord := n; scope := 'post';
            stmt := format('ALTER TABLE %s ALTER COLUMN %I SET STATISTICS %s', qname, r.attname, r.attstattarget);
            RETURN NEXT;
        END LOOP;
    END IF;
END;
$$;

REVOKE ALL ON FUNCTION kingres.internal_table_ddl(regclass, name, bool, name),
    kingres.internal_index_def_on(pg_catalog.oid, pg_catalog.name, pg_catalog.text) FROM PUBLIC;

CREATE FUNCTION kingres.internal_as_role(p_role pg_catalog.name, stmt pg_catalog.text)
    RETURNS pg_catalog.text
    LANGUAGE c STRICT
    SET search_path = pg_catalog, pg_temp
    AS 'MODULE_PATHNAME', 'kingres_internal_as_role';
REVOKE ALL ON FUNCTION kingres.internal_as_role(pg_catalog.name, pg_catalog.text) FROM PUBLIC;

-- The script that makes a table without rows on a node that joins the cluster.  The table of a role that is not a superuser is made there by the
-- statements of its owner (kingres.internal_make_shell of that node).
CREATE FUNCTION kingres.internal_shell_script(p_relid pg_catalog.regclass, p_column pg_catalog.name)
    RETURNS pg_catalog.text
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    t        pg_catalog.record;
    v_in     pg_catalog.name;
    v_pre    pg_catalog.text;
    v_made   pg_catalog.text[];
    v_after  pg_catalog.text[];
BEGIN
    PERFORM kingres.internal_require_superuser();
    SELECT n.nspname, c.relname, o.rolname AS owner, o.rolsuper,
           pg_catalog.has_schema_privilege(o.oid, n.oid, 'CREATE') AS may_create INTO t
      FROM pg_catalog.pg_class c
      JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) c.relnamespace
      JOIN pg_catalog.pg_roles o ON o.oid OPERATOR(pg_catalog.=) c.relowner
     WHERE c.oid OPERATOR(pg_catalog.=) p_relid::pg_catalog.oid;
    IF t.rolsuper THEN
        RETURN (SELECT pg_catalog.string_agg(d.stmt OPERATOR(pg_catalog.||) E';\n', '' ORDER BY d.scope OPERATOR(pg_catalog.<>) 'remote_pre', d.ord)
                  FROM kingres.internal_table_ddl(p_relid, p_column) d WHERE d.scope IN ('remote_pre', 'both'));
    END IF;
    v_in := t.nspname;
    IF NOT t.may_create THEN
        v_in := pg_catalog.format('kingres_step_%s_%s', pg_catalog.pg_backend_pid(), pg_catalog.substr(pg_catalog.md5(pg_catalog.random()::pg_catalog.text), 1, 8))::pg_catalog.name;
    END IF;
    SELECT pg_catalog.string_agg(d.stmt OPERATOR(pg_catalog.||) E';\n', '' ORDER BY d.ord) FILTER (WHERE d.scope OPERATOR(pg_catalog.=) 'remote_pre'),
           pg_catalog.array_agg(d.stmt ORDER BY d.ord) FILTER (WHERE d.scope OPERATOR(pg_catalog.=) 'both'),
           pg_catalog.array_agg(d.stmt ORDER BY d.ord) FILTER (WHERE d.scope OPERATOR(pg_catalog.=) 'shell_after')
      INTO v_pre, v_made, v_after
      FROM kingres.internal_table_ddl(p_relid, p_column, false, v_in) d;
    RETURN v_pre OPERATOR(pg_catalog.||) pg_catalog.format(E'SELECT kingres.internal_make_shell(%L, %L, %L, %L, %L::pg_catalog.text[], %L::pg_catalog.text[]);\n',
                                                            t.owner, t.nspname, t.relname, v_in, v_made, COALESCE(v_after, '{}'));
END;
$$;

-- Make a table without rows as its owner, in this node: in its schema, or, when the owner may not create there, in a schema of its own that the
-- table is moved out of before the transaction ends.  p_stmts are the statements of the owner (the first one makes the table), p_after those that follow.
CREATE FUNCTION kingres.internal_make_shell(p_owner pg_catalog.name, p_nsp pg_catalog.name, p_table pg_catalog.name, p_in pg_catalog.name,
                                            p_stmts pg_catalog.text[], p_after pg_catalog.text[])
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_stmt   pg_catalog.text;
    v_usage  pg_catalog.bool := false;
    v_oid    pg_catalog.oid;
    i        pg_catalog.int4;
BEGIN
    PERFORM kingres.internal_require_superuser();
    IF p_in OPERATOR(pg_catalog.<>) p_nsp THEN
        PERFORM kingres.internal_ddl(pg_catalog.format('CREATE SCHEMA %I', p_in));
        PERFORM kingres.internal_ddl(pg_catalog.format('GRANT CREATE, USAGE ON SCHEMA %I TO %I', p_in, p_owner));
    END IF;
    IF NOT pg_catalog.has_schema_privilege(p_owner, p_nsp, 'USAGE') THEN
        PERFORM kingres.internal_ddl(pg_catalog.format('GRANT USAGE ON SCHEMA %I TO %I', p_nsp, p_owner));
        v_usage := true;
    END IF;
    FOR i IN 1 .. pg_catalog.array_length(p_stmts, 1) LOOP
        PERFORM kingres.internal_as_role(p_owner, p_stmts[i]);
        IF i OPERATOR(pg_catalog.=) 1 THEN
            v_oid := pg_catalog.to_regclass(pg_catalog.format('%I.%I', p_in, p_table))::pg_catalog.oid;
        END IF;
    END LOOP;
    -- what the owner's statements left is the table that the first one made
    IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_roles o ON o.oid OPERATOR(pg_catalog.=) c.relowner
                    WHERE c.oid OPERATOR(pg_catalog.=) v_oid AND c.relkind IN ('r', 'p') AND o.rolname OPERATOR(pg_catalog.=) p_owner
                      AND c.oid OPERATOR(pg_catalog.=) pg_catalog.to_regclass(pg_catalog.format('%I.%I', p_in, p_table))::pg_catalog.oid) THEN
        RAISE EXCEPTION 'the table "%" of schema % was replaced while it was made', p_table, p_in
            USING ERRCODE = 'object_not_in_prerequisite_state';
    END IF;
    IF p_in OPERATOR(pg_catalog.<>) p_nsp THEN
        PERFORM kingres.internal_ddl(pg_catalog.format('ALTER TABLE %I.%I SET SCHEMA %I', p_in, p_table, p_nsp));
        PERFORM kingres.internal_ddl(pg_catalog.format('DROP SCHEMA %I', p_in));
    END IF;
    IF v_usage THEN
        PERFORM kingres.internal_ddl(pg_catalog.format('REVOKE USAGE ON SCHEMA %I FROM %I', p_nsp, p_owner));
    END IF;
    FOREACH v_stmt IN ARRAY p_after LOOP
        EXECUTE v_stmt;
    END LOOP;
END;
$$;
REVOKE ALL ON FUNCTION kingres.internal_shell_script(pg_catalog.regclass, pg_catalog.name),
    kingres.internal_make_shell(pg_catalog.name, pg_catalog.name, pg_catalog.name, pg_catalog.name, pg_catalog.text[], pg_catalog.text[]) FROM PUBLIC;

-- internal_create_move_publication(): a user-partitioned bucket partition is published leaf by leaf (publish_via_partition_root = false), so that the
-- initial copy of the subscription reads every table with a plain "COPY <table> TO", which plans nothing: no function of an index or a constraint of
-- the table runs on the source for it.  tablesync (copy_table) does so for a table of kind 'r' (every leaf is one, whatever its access method) that
-- has no row filter and publishes no generated column; otherwise it reads the table with "COPY (SELECT ...)", which plans the statement.  Keep the
-- publication so: no WHERE on these tables (the only filter is that of the marker table of the extension), no publish_generated_columns and no column
-- list.  Generated columns are then not sent and the target computes them.  The leaves are those of the time of the move (DDL on the group is refused
-- while a move runs), so the subscription needs no refresh.
CREATE OR REPLACE FUNCTION kingres.internal_create_move_publication(p_move bigint, p_bucket int, p_tables jsonb)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_name  pg_catalog.text := pg_catalog.format('ks_move_%s', p_move);
    v_list  pg_catalog.text;
BEGIN
    PERFORM kingres.internal_require_superuser();
    SELECT pg_catalog.string_agg(pg_catalog.format('%I.%I', x.schema_name,
                                                   kingres.internal_bucket_part_name(x.table_name, p_bucket)), ', ')
      INTO v_list
      FROM pg_catalog.jsonb_to_recordset(p_tables) AS x(schema_name text, table_name text);
    IF EXISTS (SELECT 1 FROM pg_catalog.pg_publication p WHERE p.pubname OPERATOR(pg_catalog.=) v_name) THEN
        EXECUTE pg_catalog.format('DROP PUBLICATION %I', v_name);
    END IF;
    EXECUTE pg_catalog.format('CREATE PUBLICATION %I FOR TABLE %s, kingres.move_marker WHERE (move_id = %s) '
                              'WITH (publish = ''insert, update, delete, truncate'', publish_via_partition_root = false, publish_generated_columns = none)',
                              v_name, v_list, p_move);
END;
$$;

-- ---------------------------------------------------------------------------
-- A change of a table reads its definition under a lock of the table
-- ---------------------------------------------------------------------------
-- A statement that changes the table and has not committed yet holds a lock that SHARE UPDATE EXCLUSIVE conflicts with: the
-- lock is waited for before the definition is read, so the new table is made with what that statement did.  Reads and writes
-- of rows do not conflict with it.

-- The table and its partitions (a table that is not partitioned: the table).
CREATE FUNCTION kingres.internal_tree(p_relid pg_catalog.regclass)
    RETURNS TABLE (relid pg_catalog.oid)
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, pg_temp
    AS $$
SELECT p_relid::pg_catalog.oid
UNION
SELECT t.relid::pg_catalog.oid FROM pg_catalog.pg_partition_tree(p_relid) t;
$$;
REVOKE ALL ON FUNCTION kingres.internal_tree(pg_catalog.regclass) FROM PUBLIC;

CREATE FUNCTION kingres.internal_lock_definition(
p_relid pg_catalog.regclass, p_bounded pg_catalog.bool DEFAULT false)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_lt     pg_catalog.text := pg_catalog.current_setting('lock_timeout');
    v_rows   pg_catalog.text := $q$SELECT 1 FROM pg_catalog.pg_class c
         WHERE c.oid IN (SELECT x.relid FROM kingres.internal_tree($1) x
                         UNION ALL
                         SELECT i.indexrelid FROM kingres.internal_tree($1) x JOIN pg_catalog.pg_index i ON i.indrelid OPERATOR(pg_catalog.=) x.relid)
         ORDER BY c.oid FOR UPDATE$q$;
    v_cols   pg_catalog.text := $q$SELECT 1 FROM pg_catalog.pg_attribute a
         WHERE a.attrelid IN (SELECT x.relid FROM kingres.internal_tree($1) x) AND a.attnum OPERATOR(pg_catalog.>) 0
         ORDER BY a.attrelid, a.attnum FOR UPDATE$q$;
    v_nowait pg_catalog.text := CASE WHEN p_bounded THEN ' NOWAIT' ELSE '' END;
    v_end    pg_catalog.timestamptz;
BEGIN
    PERFORM kingres.internal_require_superuser();
    IF EXISTS (SELECT 1 FROM pg_catalog.pg_class c WHERE c.oid OPERATOR(pg_catalog.=) p_relid::pg_catalog.oid AND c.relkind IN ('r', 'p')) THEN
        PERFORM kingres.internal_lock_table(p_relid, 'SHARE UPDATE EXCLUSIVE');
        -- a wait for the table may have left its own lock_timeout behind
        PERFORM pg_catalog.set_config('lock_timeout', v_lt, true);
        -- GRANT and ALTER INDEX ... SET take no lock of the table: they update these catalog rows, so the rows are locked too.
        -- A statement that has not committed is waited for; a later one waits until this transaction ends.  A blocking call waits
        -- as its session says.  An online operation (p_bounded) holds the cluster lock, so it waits as for a lock of the table:
        -- it tries without waiting for a while, then queues once for at most kingres_shard.rebuild_lock_timeout.
        v_end := pg_catalog.clock_timestamp() OPERATOR(pg_catalog.+)
                 pg_catalog.make_interval(secs => (kingres.internal_setting('kingres_shard.rebuild_switch_timeout')::pg_catalog.int4 OPERATOR(pg_catalog./) 4) OPERATOR(pg_catalog./) 1000.0);
        LOOP
            BEGIN
                EXECUTE v_rows OPERATOR(pg_catalog.||) v_nowait USING p_relid;
                EXECUTE v_cols OPERATOR(pg_catalog.||) v_nowait USING p_relid;
                EXIT;
            EXCEPTION WHEN lock_not_available THEN
                IF NOT p_bounded THEN
                    RAISE;
                END IF;
                IF v_nowait OPERATOR(pg_catalog.=) '' THEN
                    RAISE EXCEPTION 'could not lock the definition of table %: a transaction that has not ended changes its privileges, its columns or an index of it', p_relid
                        USING ERRCODE = 'lock_not_available', HINT = 'End that transaction and start the operation again.';
                END IF;
            END;
            IF pg_catalog.clock_timestamp() OPERATOR(pg_catalog.>=) v_end THEN
                PERFORM pg_catalog.set_config('lock_timeout', pg_catalog.current_setting('kingres_shard.rebuild_lock_timeout'), true);
                v_nowait := '';
            ELSE
                PERFORM pg_catalog.pg_sleep(0.005 OPERATOR(pg_catalog.+) pg_catalog.random() OPERATOR(pg_catalog.*) 0.015);
            END IF;
        END LOOP;
        PERFORM pg_catalog.set_config('lock_timeout', v_lt, true);
    END IF;
END;
$$;

-- The definition of a table as one value: the switch compares it with the one the new table was made from.  The triggers of
-- the capture of an operation are left out.
CREATE FUNCTION kingres.internal_table_definition(p_relid pg_catalog.regclass)
    RETURNS text
    LANGUAGE sql VOLATILE
    SET search_path = pg_catalog, pg_temp
    AS $$
SELECT pg_catalog.md5(pg_catalog.concat_ws(E'\n',
    (SELECT pg_catalog.format('%s %s %s %s %s %s %s', c.relowner, c.relpersistence, c.relreplident, c.reloptions, c.relrowsecurity, c.relforcerowsecurity, c.relam)
       FROM pg_catalog.pg_class c WHERE c.oid = p_relid::pg_catalog.oid),
    (SELECT pg_catalog.string_agg(pg_catalog.format('%s %I %s %s %s %s %s %s', a.attnum, a.attname, pg_catalog.format_type(a.atttypid, a.atttypmod), a.attcollation,
                                                    a.attnotnull, a.attidentity, a.attgenerated, pg_catalog.pg_get_expr(d.adbin, d.adrelid)), E'\n' ORDER BY a.attnum)
       FROM pg_catalog.pg_attribute a LEFT JOIN pg_catalog.pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
      WHERE a.attrelid = p_relid::pg_catalog.oid AND a.attnum > 0 AND NOT a.attisdropped),
    (SELECT pg_catalog.string_agg(pg_catalog.format('%I %s', k.conname, pg_catalog.pg_get_constraintdef(k.oid)), E'\n' ORDER BY k.conname)
       FROM pg_catalog.pg_constraint k WHERE k.conrelid = p_relid::pg_catalog.oid AND k.contype <> 't'),
    (SELECT pg_catalog.string_agg(pg_catalog.pg_get_indexdef(i.indexrelid), E'\n' ORDER BY i.indexrelid)
       FROM pg_catalog.pg_index i WHERE i.indrelid = p_relid::pg_catalog.oid),
    (SELECT pg_catalog.string_agg(pg_catalog.pg_get_triggerdef(t.oid), E'\n' ORDER BY t.tgname)
       FROM pg_catalog.pg_trigger t WHERE t.tgrelid = p_relid::pg_catalog.oid AND NOT t.tgisinternal
        AND t.tgname NOT LIKE 'kingres\_capture\_%' AND t.tgname NOT LIKE 'kingres\_notrunc\_%'),
    (SELECT pg_catalog.string_agg(pg_catalog.pg_get_statisticsobjdef(s.oid), E'\n' ORDER BY s.oid)
       FROM pg_catalog.pg_statistic_ext s WHERE s.stxrelid = p_relid::pg_catalog.oid)));
$$;

-- The blocking forms: the lock comes before the checks and before the definition is read.
ALTER FUNCTION kingres.undistribute_table(regclass, bool, int) RENAME TO internal_undistribute_table_body;
CREATE FUNCTION kingres.undistribute_table(relation regclass, cascade_via_foreign_keys bool DEFAULT false, target_group int DEFAULT NULL)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    t pg_catalog.record;
BEGIN
    PERFORM kingres.internal_require_superuser();
    PERFORM kingres.internal_require_map_group();
    LOCK TABLE kingres.map_version IN EXCLUSIVE MODE;
    IF EXISTS (SELECT 1 FROM kingres.dist_table d WHERE d.relid OPERATOR(pg_catalog.=) relation) THEN
        FOR t IN SELECT c.relid FROM kingres.internal_fk_component(relation, cascade_via_foreign_keys) c LOOP
            PERFORM kingres.internal_lock_definition(t.relid);
        END LOOP;
    END IF;
    PERFORM kingres.internal_undistribute_table_body(relation, cascade_via_foreign_keys, target_group);
END;
$$;

ALTER FUNCTION kingres.alter_distributed_table(regclass, name, int, text, bool) RENAME TO internal_alter_distributed_table_body;
CREATE FUNCTION kingres.alter_distributed_table(relation regclass, distribution_column name DEFAULT NULL, bucket_count int DEFAULT NULL,
                                                colocate_with text DEFAULT NULL, cascade_to_colocated bool DEFAULT false)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    t pg_catalog.record;
BEGIN
    PERFORM kingres.internal_require_superuser();
    PERFORM kingres.internal_require_map_group();
    LOCK TABLE kingres.map_version IN EXCLUSIVE MODE;
    FOR t IN SELECT d.relid FROM kingres.dist_table d
              WHERE d.relid OPERATOR(pg_catalog.=) relation
                 OR cascade_to_colocated AND d.colocation_id OPERATOR(pg_catalog.=)
                    (SELECT x.colocation_id FROM kingres.dist_table x WHERE x.relid OPERATOR(pg_catalog.=) relation)
              ORDER BY d.relid::pg_catalog.oid LOOP
        PERFORM kingres.internal_lock_definition(t.relid);
    END LOOP;
    PERFORM kingres.internal_alter_distributed_table_body(relation, distribution_column, bucket_count, colocate_with, cascade_to_colocated);
END;
$$;

-- The online forms: the same for the start of an operation ...
ALTER FUNCTION kingres.internal_begin_table_operation(text, regclass, jsonb) RENAME TO internal_begin_table_operation_body;
CREATE FUNCTION kingres.internal_begin_table_operation(p_kind text, p_relid regclass, p_options jsonb)
    RETURNS bigint
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
BEGIN
    PERFORM kingres.internal_require_superuser();
    PERFORM kingres.internal_require_map_group();
    LOCK TABLE kingres.map_version IN EXCLUSIVE MODE;
    PERFORM kingres.internal_lock_definition(p_relid, true);
    RETURN kingres.internal_begin_table_operation_body(p_kind, p_relid, p_options);
END;
$$;

ALTER FUNCTION kingres.internal_begin_dist_operation(text, regclass, jsonb) RENAME TO internal_begin_dist_operation_body;
CREATE FUNCTION kingres.internal_begin_dist_operation(p_kind text, p_relid regclass, p_options jsonb)
    RETURNS bigint
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
BEGIN
    PERFORM kingres.internal_require_superuser();
    PERFORM kingres.internal_require_map_group();
    LOCK TABLE kingres.map_version IN EXCLUSIVE MODE;
    PERFORM kingres.internal_lock_definition(p_relid, true);
    RETURN kingres.internal_begin_dist_operation_body(p_kind, p_relid, p_options);
END;
$$;

-- ... and for the statements of the new table: a statement that was checked before the operation was recorded may still be
-- waiting for its lock, or hold it.  The functions of the table are checked again under the lock, and the definition that the
-- new table is made from is kept for the switch.
ALTER FUNCTION kingres.internal_shadow_script(regclass, name, int, int, text) RENAME TO internal_shadow_script_body;
CREATE FUNCTION kingres.internal_shadow_script(p_relid regclass, p_column name, p_colocation int, p_group int, p_partition_base text DEFAULT NULL)
    RETURNS text
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_op  pg_catalog.int8;
    r     pg_catalog.record;
BEGIN
    PERFORM kingres.internal_require_superuser();
    SELECT o.op_id INTO v_op FROM kingres.table_operation o
     WHERE (o.spec OPERATOR(pg_catalog.->>) 'relid')::pg_catalog.oid OPERATOR(pg_catalog.=) p_relid::pg_catalog.oid
       AND o.phase OPERATOR(pg_catalog.=) 'shadow' AND NOT (o.spec OPERATOR(pg_catalog.?) 'mirror');
    IF v_op IS NOT NULL THEN
        PERFORM kingres.internal_lock_definition(p_relid, true);
        SELECT u.func AS name, u.owner AS owner, u.via AS via INTO r FROM kingres.internal_untrusted_functions(p_relid) u ORDER BY 1 LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'function %, reached from %, belongs to the role "%", who is not a superuser; the copy would run it with the rights of the caller on every node', r.name, r.via, r.owner
                USING ERRCODE = 'feature_not_supported', HINT = 'Cancel the operation with kingres.cancel_table_operation().';
        END IF;
        UPDATE kingres.table_operation o SET spec = o.spec OPERATOR(pg_catalog.||) pg_catalog.jsonb_build_object('definition', kingres.internal_table_definition(p_relid))
         WHERE o.op_id OPERATOR(pg_catalog.=) v_op AND NOT (o.spec OPERATOR(pg_catalog.?) 'definition');
    END IF;
    RETURN kingres.internal_shadow_script_body(p_relid, p_column, p_colocation, p_group, p_partition_base);
END;
$$;

-- The switch of an online operation retires the old table under an exclusive lock: a difference of its definition from the
-- one the new table was made from stops it there.
ALTER FUNCTION kingres.internal_retire_table(regclass, bigint) RENAME TO internal_retire_table_body;
CREATE FUNCTION kingres.internal_retire_table(p_relid regclass, p_op bigint)
    RETURNS regclass
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_def pg_catalog.text;
BEGIN
    SELECT o.spec OPERATOR(pg_catalog.->>) 'definition' INTO v_def FROM kingres.table_operation o
     WHERE o.op_id OPERATOR(pg_catalog.=) p_op AND NOT (o.spec OPERATOR(pg_catalog.?) 'mirror');
    IF v_def IS NOT NULL AND v_def IS DISTINCT FROM kingres.internal_table_definition(p_relid) THEN
        RAISE EXCEPTION 'the definition of table "%" changed while it was being rebuilt: the new table would not have the change', p_relid
            USING ERRCODE = 'object_not_in_prerequisite_state',
                  HINT = 'Cancel the operation with kingres.cancel_table_operation() and start it again.';
    END IF;
    RETURN kingres.internal_retire_table_body(p_relid, p_op);
END;
$$;

SELECT kingres.internal_copy_function_acl('kingres.internal_undistribute_table_body(regclass, bool, int)'::regprocedure, 'kingres.undistribute_table(regclass, bool, int)'::regprocedure);
REVOKE ALL ON FUNCTION kingres.internal_undistribute_table_body(regclass, bool, int) FROM PUBLIC;
SELECT kingres.internal_copy_function_acl('kingres.internal_alter_distributed_table_body(regclass, name, int, text, bool)'::regprocedure, 'kingres.alter_distributed_table(regclass, name, int, text, bool)'::regprocedure);
REVOKE ALL ON FUNCTION kingres.internal_alter_distributed_table_body(regclass, name, int, text, bool) FROM PUBLIC;
SELECT kingres.internal_copy_function_acl('kingres.internal_begin_table_operation_body(text, regclass, jsonb)'::regprocedure, 'kingres.internal_begin_table_operation(text, regclass, jsonb)'::regprocedure);
REVOKE ALL ON FUNCTION kingres.internal_begin_table_operation_body(text, regclass, jsonb) FROM PUBLIC;
SELECT kingres.internal_copy_function_acl('kingres.internal_begin_dist_operation_body(text, regclass, jsonb)'::regprocedure, 'kingres.internal_begin_dist_operation(text, regclass, jsonb)'::regprocedure);
REVOKE ALL ON FUNCTION kingres.internal_begin_dist_operation_body(text, regclass, jsonb) FROM PUBLIC;
SELECT kingres.internal_copy_function_acl('kingres.internal_shadow_script_body(regclass, name, int, int, text)'::regprocedure, 'kingres.internal_shadow_script(regclass, name, int, int, text)'::regprocedure);
REVOKE ALL ON FUNCTION kingres.internal_shadow_script_body(regclass, name, int, int, text) FROM PUBLIC;
SELECT kingres.internal_copy_function_acl('kingres.internal_retire_table_body(regclass, bigint)'::regprocedure, 'kingres.internal_retire_table(regclass, bigint)'::regprocedure);
REVOKE ALL ON FUNCTION kingres.internal_retire_table_body(regclass, bigint) FROM PUBLIC;
REVOKE ALL ON FUNCTION kingres.internal_lock_definition(pg_catalog.regclass, pg_catalog.bool), kingres.internal_table_definition(pg_catalog.regclass) FROM PUBLIC;
COMMENT ON FUNCTION kingres.undistribute_table(regclass, bool, int) IS
    'Turn a distributed or reference table back into a plain table on one node; writers wait for the copy';
COMMENT ON FUNCTION kingres.alter_distributed_table(regclass, name, int, text, bool) IS
    'Change the distribution column, the bucket count or the colocation group of a distributed table (and, when asked, of the tables colocated with it); writers wait for the copy';

-- The functions of a table are also those that its own pg_class entry depends on (the expression of a partition key).
CREATE OR REPLACE FUNCTION kingres.internal_untrusted_functions(p_relid regclass)
    RETURNS TABLE (func text, owner name, via text)
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
WITH RECURSIVE c AS (
    SELECT 'pg_catalog.pg_proc'::pg_catalog.regclass::pg_catalog.oid AS proc,
           'pg_catalog.pg_operator'::pg_catalog.regclass::pg_catalog.oid AS oper,
           'pg_catalog.pg_type'::pg_catalog.regclass::pg_catalog.oid AS typ,
           'pg_catalog.pg_opclass'::pg_catalog.regclass::pg_catalog.oid AS opclass,
           'pg_catalog.pg_opfamily'::pg_catalog.regclass::pg_catalog.oid AS opfamily,
           'pg_catalog.pg_constraint'::pg_catalog.regclass::pg_catalog.oid AS con,
           'pg_catalog.pg_attrdef'::pg_catalog.regclass::pg_catalog.oid AS attrdef,
           'pg_catalog.pg_class'::pg_catalog.regclass::pg_catalog.oid AS cls,
           'pg_catalog.pg_amproc'::pg_catalog.regclass::pg_catalog.oid AS amproc,
           'pg_catalog.pg_amop'::pg_catalog.regclass::pg_catalog.oid AS amop,
           'pg_catalog.pg_cast'::pg_catalog.regclass::pg_catalog.oid AS cast
), seed(classid, objid, via) AS (
    SELECT d.refclassid, d.refobjid, 'the table itself' FROM c, pg_catalog.pg_depend d
     WHERE d.classid OPERATOR(pg_catalog.=) c.cls AND d.objid OPERATOR(pg_catalog.=) p_relid::pg_catalog.oid AND d.objsubid OPERATOR(pg_catalog.=) 0
       AND d.refclassid IN (c.proc, c.oper, c.typ, c.opclass, c.opfamily)
    UNION
    SELECT c.typ, a.atttypid, pg_catalog.format('column "%s"', a.attname)
      FROM c, pg_catalog.pg_attribute a
     WHERE a.attrelid OPERATOR(pg_catalog.=) p_relid::pg_catalog.oid AND a.attnum OPERATOR(pg_catalog.>) 0 AND NOT a.attisdropped
    UNION
    SELECT c.attrdef, ad.oid, 'a column default' FROM c, pg_catalog.pg_attrdef ad WHERE ad.adrelid OPERATOR(pg_catalog.=) p_relid::pg_catalog.oid
    UNION
    SELECT c.con, k.oid, pg_catalog.format('constraint "%s"', k.conname) FROM c, pg_catalog.pg_constraint k WHERE k.conrelid OPERATOR(pg_catalog.=) p_relid::pg_catalog.oid
    UNION
    SELECT c.cls, i.indexrelid, pg_catalog.format('index "%s"', i.indexrelid::pg_catalog.regclass) FROM c, pg_catalog.pg_index i WHERE i.indrelid OPERATOR(pg_catalog.=) p_relid::pg_catalog.oid
    UNION
    SELECT c.opclass, o, 'an index operator class' FROM c, pg_catalog.pg_index i, pg_catalog.unnest(i.indclass::pg_catalog.oid[]) o WHERE i.indrelid OPERATOR(pg_catalog.=) p_relid::pg_catalog.oid
    UNION
    SELECT c.opclass, oc.oid, pg_catalog.format('the operator class of column "%s"', a.attname)
      FROM c, pg_catalog.pg_attribute a JOIN pg_catalog.pg_opclass oc ON oc.opcintype OPERATOR(pg_catalog.=) a.atttypid AND oc.opcdefault
     WHERE a.attrelid OPERATOR(pg_catalog.=) p_relid::pg_catalog.oid AND a.attnum OPERATOR(pg_catalog.>) 0 AND NOT a.attisdropped
), walk(classid, objid, via) AS (
    SELECT s.classid, s.objid, s.via FROM seed s WHERE s.objid OPERATOR(pg_catalog.>=) 16384
    UNION
    SELECT e.classid, e.objid, w.via
      FROM walk w CROSS JOIN c CROSS JOIN LATERAL (
            SELECT d.refclassid AS classid, d.refobjid AS objid
              FROM pg_catalog.pg_depend d
             WHERE d.classid OPERATOR(pg_catalog.=) w.classid AND d.objid OPERATOR(pg_catalog.=) w.objid
               AND d.refclassid IN (c.proc, c.oper, c.typ, c.opclass, c.opfamily, c.con, c.attrdef, c.amproc, c.amop, c.cast)
            UNION ALL
            SELECT c.con, k.oid FROM pg_catalog.pg_constraint k WHERE w.classid OPERATOR(pg_catalog.=) c.typ AND k.contypid OPERATOR(pg_catalog.=) w.objid
            UNION ALL
            SELECT c.cls, t.typrelid FROM pg_catalog.pg_type t WHERE w.classid OPERATOR(pg_catalog.=) c.typ AND t.oid OPERATOR(pg_catalog.=) w.objid AND t.typrelid OPERATOR(pg_catalog.<>) 0
            UNION ALL
            SELECT c.opfamily, oc.opcfamily FROM pg_catalog.pg_opclass oc WHERE w.classid OPERATOR(pg_catalog.=) c.opclass AND oc.oid OPERATOR(pg_catalog.=) w.objid
            UNION ALL
            SELECT c.amproc, ap.oid FROM pg_catalog.pg_amproc ap WHERE w.classid OPERATOR(pg_catalog.=) c.opfamily AND ap.amprocfamily OPERATOR(pg_catalog.=) w.objid
            UNION ALL
            SELECT c.amop, ao.oid FROM pg_catalog.pg_amop ao WHERE w.classid OPERATOR(pg_catalog.=) c.opfamily AND ao.amopfamily OPERATOR(pg_catalog.=) w.objid
            UNION ALL
            SELECT c.proc, ca.castfunc FROM pg_catalog.pg_cast ca WHERE w.classid OPERATOR(pg_catalog.=) c.cast AND ca.oid OPERATOR(pg_catalog.=) w.objid AND ca.castfunc OPERATOR(pg_catalog.<>) 0
           ) e
     WHERE e.objid OPERATOR(pg_catalog.>=) 16384
)
SELECT DISTINCT pr.oid::pg_catalog.regprocedure::pg_catalog.text, ro.rolname, w.via
  FROM walk w JOIN pg_catalog.pg_proc pr ON pr.oid OPERATOR(pg_catalog.=) w.objid
  JOIN pg_catalog.pg_roles ro ON ro.oid OPERATOR(pg_catalog.=) pr.proowner
 WHERE w.classid OPERATOR(pg_catalog.=) 'pg_catalog.pg_proc'::pg_catalog.regclass::pg_catalog.oid
   AND pr.oid OPERATOR(pg_catalog.>=) 16384 AND NOT ro.rolsuper
 ORDER BY 1;
$$;

-- The publications that name a table of an undistribute or alter call (broad false), on any node, and those that publish
-- every table or its schema (broad true).  A publication of the extension (a move) is not one of them.
CREATE FUNCTION kingres.internal_publications_of(p_kind text, p_relid pg_catalog.regclass, p_options jsonb)
    RETURNS TABLE (node_id pg_catalog.int4, tbl pg_catalog.text, name pg_catalog.text, broad pg_catalog.bool)
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
#variable_conflict use_column
DECLARE
    v_dt    kingres.dist_table%ROWTYPE;
    v_names pg_catalog.text[];
    v_kept  pg_catalog.text[];
    v_keeper pg_catalog.int4;
    v_sql   pg_catalog.text;
    v_node_sql pg_catalog.text;
    v_res   pg_catalog.text;
    nd      pg_catalog.record;
BEGIN
    SELECT * INTO v_dt FROM kingres.dist_table d WHERE d.relid OPERATOR(pg_catalog.=) p_relid;
    IF NOT FOUND THEN
        RETURN;
    END IF;
    -- a change of the catalog alone makes no new table
    IF p_kind OPERATOR(pg_catalog.=) 'alter' AND v_dt.method OPERATOR(pg_catalog.=) 'hash'
       AND kingres.internal_alter_is_catalog_only(p_relid, (p_options OPERATOR(pg_catalog.->>) 'distribution_column')::pg_catalog.name,
               (p_options OPERATOR(pg_catalog.->>) 'bucket_count')::pg_catalog.int4, p_options OPERATOR(pg_catalog.->>) 'colocate_with') THEN
        RETURN;
    END IF;
    -- undistribute keeps a reference table as it is on the target node (no new table there), and drops it on every other node
    IF p_kind OPERATOR(pg_catalog.=) 'undistribute' THEN
        v_keeper := kingres.internal_group_node(COALESCE((p_options OPERATOR(pg_catalog.->>) 'target_group')::pg_catalog.int4, 0));
    END IF;
    SELECT pg_catalog.array_agg(pg_catalog.format('%I.%I', n.nspname, c.relname)),
           pg_catalog.array_agg(pg_catalog.format('%I.%I', n.nspname, c.relname)) FILTER (WHERE EXISTS
               (SELECT 1 FROM kingres.dist_table r WHERE r.relid::pg_catalog.oid OPERATOR(pg_catalog.=) c.oid AND r.method OPERATOR(pg_catalog.=) 'reference'))
      INTO v_names, v_kept
      FROM (SELECT p_relid::pg_catalog.oid AS relid
            UNION
            SELECT comp.relid::pg_catalog.oid FROM kingres.internal_fk_component(p_relid, true) comp
             WHERE p_kind OPERATOR(pg_catalog.=) 'undistribute' AND COALESCE((p_options OPERATOR(pg_catalog.->>) 'cascade_via_foreign_keys')::pg_catalog.bool, false)
               -- (the online form changes the named table only)
               AND (p_options OPERATOR(pg_catalog.->>) 'mode') IS DISTINCT FROM 'online'
            UNION
            SELECT d.relid::pg_catalog.oid FROM kingres.dist_table d
             WHERE p_kind OPERATOR(pg_catalog.=) 'alter' AND d.colocation_id OPERATOR(pg_catalog.=) v_dt.colocation_id AND d.method OPERATOR(pg_catalog.=) 'hash'
               AND COALESCE((p_options OPERATOR(pg_catalog.->>) 'cascade_to_colocated')::pg_catalog.bool, false)) m
      JOIN pg_catalog.pg_class c ON c.oid OPERATOR(pg_catalog.=) m.relid
      JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) c.relnamespace;
    v_sql := $q$
        WITH RECURSIVE t AS (SELECT q, pg_catalog.to_regclass(q) AS r FROM pg_catalog.unnest(%L::pg_catalog.text[]) q),
             tree AS (SELECT t.q, t.r::pg_catalog.oid AS relid FROM t WHERE t.r IS NOT NULL
                      UNION SELECT tree.q, i.inhrelid FROM tree JOIN pg_catalog.pg_inherits i ON i.inhparent OPERATOR(pg_catalog.=) tree.relid)
        SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_object('tbl', z.tbl, 'name', z.name, 'broad', z.broad))::pg_catalog.text
          FROM (SELECT tree.q AS tbl, p.pubname AS name, false AS broad
                  FROM tree JOIN pg_catalog.pg_publication_rel pr ON pr.prrelid OPERATOR(pg_catalog.=) tree.relid
                  JOIN pg_catalog.pg_publication p ON p.oid OPERATOR(pg_catalog.=) pr.prpubid
                 WHERE p.pubname !~ '^ks_'
                UNION
                SELECT t.q, p.pubname, true
                  FROM t JOIN pg_catalog.pg_class c ON c.oid OPERATOR(pg_catalog.=) t.r
                  JOIN pg_catalog.pg_publication p ON p.puballtables OR EXISTS (SELECT 1 FROM pg_catalog.pg_publication_namespace pn
                        WHERE pn.pnpubid OPERATOR(pg_catalog.=) p.oid AND pn.pnnspid OPERATOR(pg_catalog.=) c.relnamespace)) z $q$;
    -- the partitions are read from pg_inherits: pg_partition_tree() keeps a lock of the table, which the switch of an online
    -- operation would wait for
    FOR nd IN SELECT n.node_id FROM kingres.node n WHERE n.role OPERATOR(pg_catalog.=) 'primary' AND n.is_active ORDER BY n.node_id LOOP
        v_node_sql := pg_catalog.format(v_sql, CASE WHEN nd.node_id OPERATOR(pg_catalog.=) v_keeper
            THEN ARRAY(SELECT u.q FROM pg_catalog.unnest(v_names) u(q) WHERE u.q OPERATOR(pg_catalog.<>) ALL (COALESCE(v_kept, '{}'::pg_catalog.text[])))
            ELSE v_names END);
        IF nd.node_id OPERATOR(pg_catalog.=) (SELECT l.node_id FROM kingres.local_node l) THEN
            EXECUTE v_node_sql INTO v_res;
        ELSE
            v_res := kingres.internal_exec_scalar(nd.node_id, v_node_sql,
                (SELECT s.setting::pg_catalog.int4 OPERATOR(pg_catalog.*) 2000 FROM pg_catalog.pg_settings s WHERE s.name OPERATOR(pg_catalog.=) 'kingres_shard.node_timeout'));
        END IF;
        RETURN QUERY SELECT nd.node_id, x.tbl, x.name, x.broad
                       FROM pg_catalog.jsonb_to_recordset(NULLIF(v_res, '')::pg_catalog.jsonb) AS x(tbl pg_catalog.text, name pg_catalog.text, broad pg_catalog.bool)
                      ORDER BY 2, 3;
    END LOOP;
END;
$$;

-- What the new table does not get and the caller is told, in the report and as a warning of the operation.
CREATE FUNCTION kingres.internal_not_carried(p_kind text, p_relid pg_catalog.regclass, p_options jsonb)
    RETURNS TABLE (code pg_catalog.text, name pg_catalog.text, detail pg_catalog.text)
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
BEGIN
    IF p_kind OPERATOR(pg_catalog.=) 'distribute' THEN
        -- the partitions of a table that the user partitioned are not tables of their own afterwards
        RETURN QUERY
        SELECT 'not_carried'::pg_catalog.text, c.oid::pg_catalog.regclass::pg_catalog.text,
               pg_catalog.format('the privileges on partition "%s" are not carried: grant them on the table', c.oid::pg_catalog.regclass)
          FROM pg_catalog.pg_inherits i JOIN pg_catalog.pg_class p ON p.oid OPERATOR(pg_catalog.=) i.inhparent AND p.relkind OPERATOR(pg_catalog.=) 'p'
          JOIN pg_catalog.pg_class c ON c.oid OPERATOR(pg_catalog.=) i.inhrelid
         WHERE i.inhparent OPERATOR(pg_catalog.=) p_relid::pg_catalog.oid
           AND (EXISTS (SELECT 1 FROM pg_catalog.aclexplode(c.relacl) x WHERE x.grantee OPERATOR(pg_catalog.<>) c.relowner)
                OR EXISTS (SELECT 1 FROM pg_catalog.pg_attribute a, pg_catalog.aclexplode(a.attacl) x
                            WHERE a.attrelid OPERATOR(pg_catalog.=) c.oid AND a.attacl IS NOT NULL AND x.grantee OPERATOR(pg_catalog.<>) c.relowner))
         ORDER BY 2;
        RETURN QUERY
        SELECT 'not_carried'::pg_catalog.text, a.attrelid::pg_catalog.regclass::pg_catalog.text,
               pg_catalog.format('the statistics target of column "%s" of partition "%s" is not carried', a.attname, a.attrelid::pg_catalog.regclass)
          FROM pg_catalog.pg_inherits i JOIN pg_catalog.pg_attribute a ON a.attrelid OPERATOR(pg_catalog.=) i.inhrelid AND a.attnum OPERATOR(pg_catalog.>) 0 AND NOT a.attisdropped
          JOIN pg_catalog.pg_attribute pa ON pa.attrelid OPERATOR(pg_catalog.=) i.inhparent AND pa.attname OPERATOR(pg_catalog.=) a.attname
         WHERE i.inhparent OPERATOR(pg_catalog.=) p_relid::pg_catalog.oid AND a.attstattarget IS NOT NULL AND a.attstattarget IS DISTINCT FROM pa.attstattarget
         ORDER BY 2, 3;
    END IF;
    IF p_kind IN ('undistribute', 'alter') THEN
        RETURN QUERY SELECT DISTINCT 'publication_of_all'::pg_catalog.text, x.name,
                            pg_catalog.format('publication "%s" publishes every table or the schema: the new table is in it, but a running subscription can stop at a temporary table of the copy and then has to be dropped and created again, with a new copy of its tables', x.name)
                       FROM kingres.internal_publications_of(p_kind, p_relid, p_options) x WHERE x.broad ORDER BY 2;
    ELSE
        RETURN QUERY SELECT 'publication_of_all'::pg_catalog.text, p.pubname::pg_catalog.text,
                            pg_catalog.format('publication "%s" publishes every table or the schema: the new table is in it, but a running subscription can stop at a temporary table of the copy and then has to be dropped and created again, with a new copy of its tables', p.pubname)
                       FROM pg_catalog.pg_class c JOIN pg_catalog.pg_publication p ON p.puballtables OR EXISTS (SELECT 1 FROM pg_catalog.pg_publication_namespace pn
                             WHERE pn.pnpubid OPERATOR(pg_catalog.=) p.oid AND pn.pnnspid OPERATOR(pg_catalog.=) c.relnamespace)
                      WHERE c.oid OPERATOR(pg_catalog.=) p_relid::pg_catalog.oid ORDER BY 2;
    END IF;
END;
$$;
REVOKE ALL ON FUNCTION kingres.internal_publications_of(text, pg_catalog.regclass, jsonb), kingres.internal_not_carried(text, pg_catalog.regclass, jsonb) FROM PUBLIC;

-- A publication that was given a table of an online operation while it ran: after the swap, in its transaction, the old table
-- and its partitions have the names that the swap recorded (other tables of the schema of the extension are not looked at).
CREATE FUNCTION kingres.internal_require_old_unpublished(p_op pg_catalog.int8)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_sql pg_catalog.text := $q$WITH RECURSIVE tree AS (
            SELECT pg_catalog.to_regclass(%L)::pg_catalog.oid AS relid
            UNION SELECT i.inhrelid FROM tree JOIN pg_catalog.pg_inherits i ON i.inhparent OPERATOR(pg_catalog.=) tree.relid)
        SELECT pg_catalog.string_agg(DISTINCT p.pubname::pg_catalog.text, ', ')
          FROM tree JOIN pg_catalog.pg_publication_rel pr ON pr.prrelid OPERATOR(pg_catalog.=) tree.relid
          JOIN pg_catalog.pg_publication p ON p.oid OPERATOR(pg_catalog.=) pr.prpubid
         WHERE p.pubname !~ '^ks_'$q$;
    v_res pg_catalog.text;
    r     pg_catalog.record;
BEGIN
    -- an operation on a distributed table records the old table of every node; any other has it on this node only
    FOR r IN SELECT e.key::pg_catalog.int4 AS node_id, e.value AS name, o.spec OPERATOR(pg_catalog.->>) 'table' AS tbl
                 FROM kingres.table_operation o, pg_catalog.jsonb_each_text(o.spec OPERATOR(pg_catalog.->) 'old_copies') e
                WHERE o.op_id OPERATOR(pg_catalog.=) p_op
                UNION ALL
               SELECT l.node_id, pg_catalog.format('kingres.%I', i.old_name), o.spec OPERATOR(pg_catalog.->>) 'table'
                 FROM kingres.table_operation o JOIN kingres.table_operation_item i ON i.op_id OPERATOR(pg_catalog.=) o.op_id, kingres.local_node l
                WHERE o.op_id OPERATOR(pg_catalog.=) p_op AND NOT (o.spec OPERATOR(pg_catalog.?) 'old_copies') AND i.old_name IS NOT NULL
                ORDER BY 1 LOOP
        IF r.node_id OPERATOR(pg_catalog.=) (SELECT l.node_id FROM kingres.local_node l) THEN
            EXECUTE pg_catalog.format(v_sql, r.name) INTO v_res;
        ELSE
            v_res := kingres.internal_branch_scalar(r.node_id, pg_catalog.format(v_sql, r.name));
        END IF;
        IF NULLIF(v_res, '') IS NOT NULL THEN
            RAISE EXCEPTION 'publication % publishes the old table of "%" (or a partition of it) on node %: the new table would not be in it', v_res, r.tbl, r.node_id
                USING ERRCODE = 'object_not_in_prerequisite_state',
                      HINT = 'Take the table out of the publication on that node and start the operation again (an operation run step by step with kingres.table_operation_advance() can be advanced again, or cancelled).';
        END IF;
    END LOOP;
END;
$$;
REVOKE ALL ON FUNCTION kingres.internal_require_old_unpublished(pg_catalog.int8) FROM PUBLIC;

ALTER FUNCTION kingres.internal_switch_attempt(bigint) RENAME TO internal_switch_attempt_body;
CREATE FUNCTION kingres.internal_switch_attempt(p_op bigint)
    RETURNS text
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_old pg_catalog.text;
BEGIN
    PERFORM kingres.internal_require_superuser();
    v_old := kingres.internal_switch_attempt_body(p_op);
    PERFORM kingres.internal_require_old_unpublished(p_op);
    RETURN v_old;
END;
$$;
SELECT kingres.internal_copy_function_acl('kingres.internal_switch_attempt_body(bigint)'::regprocedure, 'kingres.internal_switch_attempt(bigint)'::regprocedure);
REVOKE ALL ON FUNCTION kingres.internal_switch_attempt_body(bigint) FROM PUBLIC;

ALTER FUNCTION kingres.internal_switch_attempt_dist(bigint) RENAME TO internal_switch_attempt_dist_body;
CREATE FUNCTION kingres.internal_switch_attempt_dist(p_op bigint)
    RETURNS text
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    v_old pg_catalog.text;
BEGIN
    PERFORM kingres.internal_require_superuser();
    v_old := kingres.internal_switch_attempt_dist_body(p_op);
    PERFORM kingres.internal_require_old_unpublished(p_op);
    RETURN v_old;
END;
$$;
SELECT kingres.internal_copy_function_acl('kingres.internal_switch_attempt_dist_body(bigint)'::regprocedure, 'kingres.internal_switch_attempt_dist(bigint)'::regprocedure);
REVOKE ALL ON FUNCTION kingres.internal_switch_attempt_dist_body(bigint) FROM PUBLIC;

-- A trigger on a partition of a table that the user partitioned is refused as one on the table is; extended statistics, which
-- are not carried to the new table (the report says so as not_carried), are named in a warning by the operation itself.
ALTER FUNCTION kingres.table_change_report(text, regclass, jsonb) RENAME TO internal_table_change_report_14;
CREATE FUNCTION kingres.table_change_report(kind text, relation regclass,
                                            options jsonb DEFAULT '{}'::jsonb)
    RETURNS TABLE (severity text, code text, object text, detail text)
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
BEGIN
    -- the rows of the report before: the statistics target of a column is carried now
    RETURN QUERY SELECT b.severity, b.code, b.object,
                        pg_catalog.replace(b.detail, 'the storage, compression or statistics target of', 'the storage or compression of')
                   FROM kingres.internal_table_change_report_14(kind, relation, options) b
                  WHERE b.detail NOT LIKE 'the storage, compression or statistics target of%'
                     OR EXISTS (SELECT 1 FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_type t ON t.oid OPERATOR(pg_catalog.=) a.atttypid
                                 WHERE a.attrelid OPERATOR(pg_catalog.=) relation::pg_catalog.oid AND a.attname OPERATOR(pg_catalog.=) b.object
                                   AND (a.attstorage OPERATOR(pg_catalog.<>) t.typstorage OR a.attcompression OPERATOR(pg_catalog.<>) ''));
    IF kind OPERATOR(pg_catalog.=) 'distribute' THEN
        RETURN QUERY SELECT 'blocker'::pg_catalog.text, 'trigger'::pg_catalog.text, pg_catalog.format('%s.%I', t.tgrelid::pg_catalog.regclass, t.tgname),
                            pg_catalog.format('cannot distribute table "%s": trigger "%s" of its partition "%s" is not supported yet', relation, t.tgname, t.tgrelid::pg_catalog.regclass)
                       FROM pg_catalog.pg_inherits i JOIN pg_catalog.pg_trigger t ON t.tgrelid OPERATOR(pg_catalog.=) i.inhrelid
                      WHERE i.inhparent OPERATOR(pg_catalog.=) relation::pg_catalog.oid AND NOT t.tgisinternal AND t.tgparentid OPERATOR(pg_catalog.=) 0
                      ORDER BY 3;
        RETURN QUERY SELECT 'blocker'::pg_catalog.text, 'partition_local_object'::pg_catalog.text, i.inhrelid::pg_catalog.regclass::pg_catalog.text,
                            pg_catalog.format('cannot distribute table "%s": column "%s" is NOT NULL on its partition "%s" only', relation, a.attname, i.inhrelid::pg_catalog.regclass)
                       FROM pg_catalog.pg_inherits i
                       JOIN pg_catalog.pg_class c ON c.oid OPERATOR(pg_catalog.=) i.inhparent AND c.relkind OPERATOR(pg_catalog.=) 'p'
                       JOIN pg_catalog.pg_attribute a ON a.attrelid OPERATOR(pg_catalog.=) i.inhrelid AND a.attnum OPERATOR(pg_catalog.>) 0 AND NOT a.attisdropped AND a.attnotnull
                       JOIN pg_catalog.pg_attribute pa ON pa.attrelid OPERATOR(pg_catalog.=) i.inhparent AND pa.attname OPERATOR(pg_catalog.=) a.attname AND NOT pa.attnotnull
                      WHERE i.inhparent OPERATOR(pg_catalog.=) relation::pg_catalog.oid
                      ORDER BY 3;
        RETURN QUERY SELECT 'blocker'::pg_catalog.text, 'dependent_object'::pg_catalog.text, p.pubname::pg_catalog.text,
                            pg_catalog.format('cannot distribute table "%s": publication "%s" publishes its partition "%s"', relation, p.pubname, i.inhrelid::pg_catalog.regclass)
                       FROM pg_catalog.pg_inherits i
                       JOIN pg_catalog.pg_class c ON c.oid OPERATOR(pg_catalog.=) i.inhparent AND c.relkind OPERATOR(pg_catalog.=) 'p'
                       JOIN pg_catalog.pg_publication_rel pr ON pr.prrelid OPERATOR(pg_catalog.=) i.inhrelid
                       JOIN pg_catalog.pg_publication p ON p.oid OPERATOR(pg_catalog.=) pr.prpubid
                      WHERE i.inhparent OPERATOR(pg_catalog.=) relation::pg_catalog.oid
                      ORDER BY 3;
    END IF;
    IF kind IN ('undistribute', 'alter') THEN
        RETURN QUERY SELECT 'blocker'::pg_catalog.text, 'dependent_object'::pg_catalog.text, x.name,
                            pg_catalog.format('cannot change table "%s": publication "%s" publishes %s on node %s, and the new table would not be in it: take the table out of the publication first', relation, x.name, x.tbl, x.node_id)
                       FROM kingres.internal_publications_of(kind, relation, options) x WHERE NOT x.broad;
    END IF;
    IF kind IN ('distribute', 'distribute_reference', 'undistribute', 'alter') THEN
        RETURN QUERY SELECT 'warning'::pg_catalog.text, x.code, x.name, x.detail FROM kingres.internal_not_carried(kind, relation, options) x;
    END IF;
END;
$$;
CREATE FUNCTION kingres.internal_dropped_statistics(p_relid pg_catalog.regclass)
    RETURNS TABLE (name pg_catalog.text, detail pg_catalog.text)
    LANGUAGE sql STABLE
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
SELECT pg_catalog.format('%I.%I', n.nspname, s.stxname),
       pg_catalog.format('extended statistics "%s.%s" on table "%s" are not carried to the new table: create them again afterwards', n.nspname, s.stxname, s.stxrelid::pg_catalog.regclass)
  FROM pg_catalog.pg_statistic_ext s JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) s.stxnamespace
 WHERE s.stxrelid OPERATOR(pg_catalog.=) p_relid::pg_catalog.oid
    OR s.stxrelid IN (SELECT i.inhrelid FROM pg_catalog.pg_inherits i JOIN pg_catalog.pg_class c ON c.oid OPERATOR(pg_catalog.=) i.inhparent
                       WHERE i.inhparent OPERATOR(pg_catalog.=) p_relid::pg_catalog.oid AND c.relkind OPERATOR(pg_catalog.=) 'p'
                         AND NOT EXISTS (SELECT 1 FROM kingres.dist_table d WHERE d.relid OPERATOR(pg_catalog.=) p_relid))
 ORDER BY 1;
$$;
SELECT kingres.internal_copy_function_acl('kingres.internal_table_change_report_14(text, regclass, jsonb)'::regprocedure, 'kingres.table_change_report(text, regclass, jsonb)'::regprocedure);
REVOKE ALL ON FUNCTION kingres.internal_table_change_report_14(text, regclass, jsonb) FROM PUBLIC;
COMMENT ON FUNCTION kingres.table_change_report(text, regclass, jsonb) IS
    'What a change of a table would meet: blockers, warnings and notes, without changing anything (the storage of the table and the extensions it uses included)';

ALTER FUNCTION kingres.internal_raise_blockers(text, regclass, jsonb) RENAME TO internal_raise_blockers_14;
CREATE FUNCTION kingres.internal_raise_blockers(p_kind text, p_relid regclass, p_options jsonb)
    RETURNS void
    LANGUAGE plpgsql
    SET search_path = pg_catalog, kingres, pg_temp
    AS $$
DECLARE
    r pg_catalog.record;
BEGIN
    PERFORM kingres.internal_raise_blockers_14(p_kind, p_relid, p_options);
    IF p_kind IN ('distribute', 'distribute_reference', 'undistribute', 'alter') THEN
        FOR r IN SELECT x.detail FROM kingres.internal_dropped_statistics(p_relid) x LOOP
            RAISE WARNING '%', r.detail;
        END LOOP;
        FOR r IN SELECT x.detail FROM kingres.internal_not_carried(p_kind, p_relid, p_options) x LOOP
            RAISE WARNING '%', r.detail;
        END LOOP;
    END IF;
END;
$$;
SELECT kingres.internal_copy_function_acl('kingres.internal_raise_blockers_14(text, regclass, jsonb)'::regprocedure, 'kingres.internal_raise_blockers(text, regclass, jsonb)'::regprocedure);
REVOKE ALL ON FUNCTION kingres.internal_raise_blockers_14(text, regclass, jsonb) FROM PUBLIC;
