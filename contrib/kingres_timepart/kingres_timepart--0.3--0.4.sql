-- SPDX-License-Identifier: AGPL-3.0-only
-- Portions Copyright (c) 2026, RooyeKhat Media Co
--
-- kingres_timepart--0.3--0.4.sql
--
-- Upgrade of kingres_timepart from 0.3 to 0.4: the feature lock of phase 15 (design/extension-management-phase15.md, "Feature sets and
-- mutual locks").  When kingres.feature_locked('timepart') names an extension (kingres_shard 0.10, kingres.extension_registry), the entry points
-- that make or run a time partitioning policy refuse with KE007: timepart_set_policy, create_time_partitions, drop_old_time_partitions,
-- timepart_adopt and timepart_begin_run.  Reading, timepart_unset_policy and the functions of a run that has begun stay open.  Without
-- kingres_shard (or before its 0.10) nothing is locked.  The bodies are those of 0.3 with one call added.  The result is the catalog that
-- kingres_timepart--0.4.sql makes (the regression test "upgrade" compares the two).

\echo Use "ALTER EXTENSION kingres_timepart UPDATE TO '0.4'" to load this file. \quit

-- The schema of the extension must not be one that a role that is not a superuser holds or can create objects in: that role would own what the service role, a
-- superuser, reads and runs.  The check is the same in every script of the extension, the install scripts of the older versions and the upgrade scripts too (a
-- schema that was made, or given away, after the install is met by ALTER EXTENSION ... UPDATE).  A schema that does not exist yet is made by the script.
DO $kgchk$
DECLARE
    v_schema pg_catalog.text := '@extschema@';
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

-- The guard: KE007 when an extension locks the feature in this database.  The lock is read from the registry of kingres_shard without its shared
-- feature lock (an action that starts while an extension is being switched on may see the state before the switch).
CREATE FUNCTION kingres.timepart__feature_guard()
RETURNS void
LANGUAGE plpgsql
SET search_path = pg_catalog, kingres, pg_temp
AS $$
DECLARE
    v_by     text;
    v_reason text;
BEGIN
    IF pg_catalog.to_regprocedure('kingres.feature_locked(text)') IS NULL THEN
        RETURN;
    END IF;
    EXECUTE 'SELECT kingres.feature_locked($1)' INTO v_by USING 'timepart'::pg_catalog.text;
    IF v_by IS NOT NULL THEN
        EXECUTE 'SELECT r.lock_reason FROM kingres.extension_registry r WHERE r.name::pg_catalog.text OPERATOR(pg_catalog.=) $1' INTO v_reason USING v_by;
        RAISE EXCEPTION 'feature timepart is locked in this database by extension %', v_by
            USING ERRCODE = 'KE007', DETAIL = v_reason,
                  HINT = pg_catalog.format('Switch %s off first (kingres.switch_extension_off(%L)).', v_by, v_by);
    END IF;
END;
$$;
COMMENT ON FUNCTION kingres.timepart__feature_guard() IS
    'KE007 when an extension locks the feature timepart in this database (kingres_shard 0.10); nothing without kingres_shard';

CREATE OR REPLACE FUNCTION kingres.timepart_set_policy(
    rel regclass, partition_every interval,
    create_ahead interval DEFAULT '7 days',
    retention interval DEFAULT NULL,
    retention_action text DEFAULT 'drop',
    columnar_after interval DEFAULT NULL,
    columnar_sort text[] DEFAULT NULL,
    columnar_options jsonb DEFAULT NULL,
    timezone text DEFAULT 'UTC',
    run_every interval DEFAULT '1 hour',
    enabled boolean DEFAULT true)
RETURNS void
LANGUAGE plpgsql
SET search_path = pg_catalog, kingres, pg_temp
AS $$
DECLARE
    v_info   record;
BEGIN
    PERFORM kingres.timepart__feature_guard();
    SELECT * INTO v_info FROM kingres.timepart__key_info(rel::oid);
    PERFORM kingres.timepart__require_owner(
        current_user, v_info.r_owner_oid,
        format('%I.%I', v_info.r_schema, v_info.r_table));
    IF v_info.r_default IS NOT NULL THEN
        RAISE EXCEPTION 'table %.% has a default partition "%"',
            quote_ident(v_info.r_schema), quote_ident(v_info.r_table),
            v_info.r_default
            USING ERRCODE = '0A000',
                  HINT = 'ATTACH PARTITION scans the default partition under a strong lock, and DETACH ... CONCURRENTLY is refused; create partitions far enough ahead instead.';
    END IF;
    PERFORM kingres.timepart__validate_policy(
        v_info.r_keytype, partition_every, timezone, create_ahead, retention,
        retention_action, columnar_after, columnar_sort, columnar_options,
        run_every);
    -- a distributed table has a leaf for every bucket of every partition
    PERFORM kingres.timepart__dist_budget(rel::oid, partition_every, create_ahead,
                                          retention);

    -- A role writes through the view, and the trigger pins what it must not
    -- choose (the owner, the stamp, who made the policy).  A superuser, which
    -- the trigger trusts, writes the table itself, with the same values.
    IF EXISTS (SELECT 1 FROM pg_roles r
                WHERE r.rolname = current_user AND r.rolsuper) THEN
        -- the one write of a superuser that asks for a seal: this function is
        -- the documented interface
        PERFORM kingres.timepart__mark_seal(v_info.r_schema, v_info.r_table);
        INSERT INTO kingres.timepart_policy_data AS p (
            schema_name, table_name, parent_oid, partition_every, timezone,
            create_ahead, retention, retention_action, columnar_after,
            columnar_sort, columnar_options, run_every, enabled, table_owner,
            table_owner_oid, created_by, created_by_oid, stamp)
        VALUES (
            v_info.r_schema, v_info.r_table, rel::oid, partition_every, timezone,
            create_ahead, retention, retention_action, columnar_after,
            columnar_sort, columnar_options, run_every, enabled, v_info.r_owner,
            v_info.r_owner_oid, current_user,
            (SELECT r.oid FROM pg_roles r WHERE r.rolname = current_user),
            kingres.timepart__stamp())
        ON CONFLICT (schema_name, table_name) DO UPDATE SET
            parent_oid = EXCLUDED.parent_oid,
            partition_every = EXCLUDED.partition_every,
            timezone = EXCLUDED.timezone,
            create_ahead = EXCLUDED.create_ahead,
            retention = EXCLUDED.retention,
            retention_action = EXCLUDED.retention_action,
            columnar_after = EXCLUDED.columnar_after,
            columnar_sort = EXCLUDED.columnar_sort,
            columnar_options = EXCLUDED.columnar_options,
            run_every = EXCLUDED.run_every,
            enabled = EXCLUDED.enabled,
            table_owner = EXCLUDED.table_owner,
            table_owner_oid = EXCLUDED.table_owner_oid,
            stamp = EXCLUDED.stamp,
            updated_at = clock_timestamp();
    ELSE
        INSERT INTO kingres.timepart_policy AS p (
            schema_name, table_name, parent_oid, partition_every, timezone,
            create_ahead, retention, retention_action, columnar_after,
            columnar_sort, columnar_options, run_every, enabled)
        VALUES (
            v_info.r_schema, v_info.r_table, rel::oid, partition_every, timezone,
            create_ahead, retention, retention_action, columnar_after,
            columnar_sort, columnar_options, run_every, enabled)
        ON CONFLICT (schema_name, table_name) DO UPDATE SET
            parent_oid = EXCLUDED.parent_oid,
            partition_every = EXCLUDED.partition_every,
            timezone = EXCLUDED.timezone,
            create_ahead = EXCLUDED.create_ahead,
            retention = EXCLUDED.retention,
            retention_action = EXCLUDED.retention_action,
            columnar_after = EXCLUDED.columnar_after,
            columnar_sort = EXCLUDED.columnar_sort,
            columnar_options = EXCLUDED.columnar_options,
            run_every = EXCLUDED.run_every,
            enabled = EXCLUDED.enabled,
            updated_at = clock_timestamp();
    END IF;
END;
$$;

CREATE OR REPLACE FUNCTION kingres.create_time_partitions(
    rel regclass, partition_every interval, end_at timestamptz,
    start_from timestamptz DEFAULT now(), access_method name DEFAULT NULL,
    timezone text DEFAULT 'UTC')
RETURNS integer
LANGUAGE plpgsql
SET search_path = pg_catalog, kingres, pg_temp
AS $$
DECLARE
    v_info   record;
    v_parts  record;
    v_tz     text;
    v_first  bigint;
    v_last   bigint;
    v_n      integer := 0;
    v_am     name := access_method;
    r        record;
BEGIN
    PERFORM kingres.timepart__feature_guard();
    -- Reading the bounds of the partitions takes a lock on them, so the wait
    -- is bounded from the first statement on.
    PERFORM pg_catalog.set_config('lock_timeout', kingres.timepart__lock_timeout('create'), true);
    SELECT * INTO v_info FROM kingres.timepart__key_info(rel::oid);
    PERFORM kingres.timepart__require_owner(
        current_user, v_info.r_owner_oid,
        format('%I.%I', v_info.r_schema, v_info.r_table));
    IF v_info.r_default IS NOT NULL THEN
        RAISE EXCEPTION 'table %.% has a default partition "%"',
            quote_ident(v_info.r_schema), quote_ident(v_info.r_table),
            v_info.r_default
            USING ERRCODE = '0A000',
                  HINT = 'ATTACH PARTITION scans the default partition under a strong lock; create partitions far enough ahead instead.';
    END IF;
    PERFORM kingres.timepart__check_tz(timezone);
    SELECT * INTO v_parts FROM kingres.timepart_interval_parts(partition_every);
    IF v_info.r_keytype = 'date' AND v_parts.unit = 'hour' THEN
        RAISE EXCEPTION 'partition_every in hours needs a timestamp or timestamptz column, not date'
            USING ERRCODE = '22023';
    END IF;
    IF end_at IS NULL OR start_from IS NULL
       OR end_at IN ('infinity', '-infinity')
       OR start_from IN ('infinity', '-infinity') THEN
        RAISE EXCEPTION 'start_from and end_at must be finite times'
            USING ERRCODE = '22008';
    END IF;
    v_tz := CASE WHEN v_info.r_keytype = 'timestamptz' THEN timezone ELSE 'UTC' END;
    v_first := kingres.timepart_cell_of(
        partition_every, v_tz,
        kingres.timepart__eff(start_from, v_info.r_keytype, timezone));
    v_last := kingres.timepart_cell_of(
        partition_every, v_tz,
        kingres.timepart__eff(end_at, v_info.r_keytype, timezone));
    IF v_last < v_first THEN
        RAISE EXCEPTION 'end_at is before start_from' USING ERRCODE = '22023';
    END IF;
    IF v_am IS NULL THEN
        SELECT a.amname INTO v_am FROM pg_am a WHERE a.oid = v_info.r_am;
    END IF;
    IF (SELECT d.r_dist FROM kingres.timepart__dist(rel::oid) d) THEN
        -- a distributed table: one leaf per bucket on every node, heap
        IF access_method IS NOT NULL AND access_method <> 'heap' THEN
            RAISE EXCEPTION 'the partitions of a distributed table are created as heap'
                USING ERRCODE = '0A000',
                      HINT = 'Convert them with convert_distributed_partition.';
        END IF;
        FOR r IN SELECT * FROM kingres.timepart__create_rows(
                     rel::oid, partition_every, v_tz, v_first, v_last) c
        LOOP
            PERFORM kingres.create_partition(
                rel, r.part_name::text,
                format('FROM (%L) TO (%L)',
                       kingres.timepart__bound_literal(v_info.r_keytype, r.lo),
                       kingres.timepart__bound_literal(v_info.r_keytype, r.hi)),
                false);
            v_n := v_n + 1;
        END LOOP;
        RETURN v_n;
    END IF;
    FOR r IN SELECT * FROM kingres.timepart__create_rows(
                 rel::oid, partition_every, v_tz, v_first, v_last) c
    LOOP
        PERFORM kingres.timepart_create_one(
            rel::oid, r.part_schema, r.part_name,
            kingres.timepart__bound_literal(v_info.r_keytype, r.lo),
            kingres.timepart__bound_literal(v_info.r_keytype, r.hi), v_am);
        v_n := v_n + 1;
    END LOOP;
    RETURN v_n;
END;
$$;

CREATE OR REPLACE FUNCTION kingres.drop_old_time_partitions(
    rel regclass, older_than timestamptz, detach_only boolean DEFAULT false,
    timezone text DEFAULT 'UTC')
RETURNS integer
LANGUAGE plpgsql
SET search_path = pg_catalog, kingres, pg_temp
AS $$
DECLARE
    v_info   record;
    v_limit  timestamptz;
    v_n      integer := 0;
    r        record;
BEGIN
    PERFORM kingres.timepart__feature_guard();
    PERFORM pg_catalog.set_config('lock_timeout', kingres.timepart__lock_timeout('retire'), true);
    SELECT * INTO v_info FROM kingres.timepart__key_info(rel::oid);
    PERFORM kingres.timepart__require_owner(
        current_user, v_info.r_owner_oid,
        format('%I.%I', v_info.r_schema, v_info.r_table));
    PERFORM kingres.timepart__check_tz(timezone);
    IF older_than IS NULL OR older_than IN ('infinity', '-infinity') THEN
        RAISE EXCEPTION 'older_than must be a finite time' USING ERRCODE = '22008';
    END IF;
    v_limit := kingres.timepart__eff(older_than, v_info.r_keytype, timezone);
    FOR r IN SELECT * FROM kingres.timepart__children(rel::oid) c
              WHERE NOT c.is_default AND c.hi < 'infinity' AND c.hi <= v_limit
              ORDER BY c.hi
    LOOP
        IF r.part_oid IS NULL THEN
            -- a partition of a distributed table
            IF coalesce(detach_only, false) THEN
                PERFORM kingres.detach_partition(rel, r.part_name::text);
            ELSE
                PERFORM kingres.drop_partition(rel, r.part_name::text);
            END IF;
        ELSE
            PERFORM kingres.timepart_retire_one(rel::oid, r.part_oid,
                                                coalesce(detach_only, false));
        END IF;
        v_n := v_n + 1;
    END LOOP;
    RETURN v_n;
END;
$$;

CREATE OR REPLACE FUNCTION kingres.timepart_adopt(p_own_stamp boolean DEFAULT false)
RETURNS bigint
LANGUAGE plpgsql
SET search_path = pg_catalog, kingres, pg_temp
AS $$
BEGIN
    PERFORM kingres.timepart__feature_guard();
    PERFORM kingres.timepart__require_superuser();
    RETURN kingres.timepart__adopt(NULL, NULL, true, coalesce(p_own_stamp, false));
END;
$$;

CREATE OR REPLACE FUNCTION kingres.timepart_begin_run(
    rel regclass, as_of timestamptz DEFAULT now(),
    trigger text DEFAULT 'sql')
RETURNS bigint
LANGUAGE plpgsql
SET search_path = pg_catalog, kingres, pg_temp
AS $$
DECLARE
    v_self  oid;
    v_super boolean;
BEGIN
    PERFORM kingres.timepart__feature_guard();
    SELECT r.oid, r.rolsuper INTO v_self, v_super
      FROM pg_roles r WHERE r.rolname = current_user;
    RETURN kingres.timepart__begin_run(rel, as_of, trigger, v_self, v_super);
END;
$$;
