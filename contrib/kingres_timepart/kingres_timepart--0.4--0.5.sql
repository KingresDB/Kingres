-- SPDX-License-Identifier: AGPL-3.0-only
-- Portions Copyright (c) 2026, RooyeKhat Media Co
--
-- kingres_timepart--0.4--0.5.sql
--
-- Upgrade of kingres_timepart from 0.4 to 0.5.  PLACEHOLDER VERSION: the number 0.5 and the file names are taken at the merge from
-- design/releases-0.3-0.4-integration.md (section 2.3); until then this is the next version after the released 0.4.
--
-- Release 0.4.0 (GitHub issues 58 and 55):
--   * A table that has a DEFAULT partition can have a policy and can be run (issue 58, ADR 0069).  The decision is made when a partition is created: the
--     create action takes the locks of ATTACH PARTITION in the order the attach takes them (timepart__default_gate), then refuses with
--     default_partition_has_rows when the default holds a row of the new range, and with default_partition_not_empty when the default holds rows and is
--     larger than kingres_timepart.default_scan_max_mb (default 0: only an empty default is attached to).  A blocked range stops the creation of itself and of
--     the ranges after it; retention and conversion go on; the run is partial.  timepart_default_check shows the state of the default for each range the
--     plan would create.  timepart_check reports default_partition_has_rows and default_partition_not_empty (no longer default_partition_present, which stays
--     for a distributed table: the refusal of a default partition there stays).
--   * What release 0.3.1 left of issue 55: timepart_check measures ahead_low from the end of the unbroken run of partitions that holds "now" and reports a
--     range inside [now, now + create_ahead] that no partition holds as gap_ahead; a run begun from SQL is failed before any action with
--     partition_grid_conflict when the grid of the policy would leave such a range (timepart_plan shows it as a row of kind gap, create_time_partitions
--     gives a WARNING).  timepart__covered_until, timepart__first_gap and timepart__grid_conflict are the rule in SQL (ops/partition_gap.go is the same rule).
-- The bodies are those of 0.4 with the changes named above.  The result is the catalog that kingres_timepart--0.5.sql makes (the regression test "upgrade"
-- compares the two).

\echo Use "ALTER EXTENSION kingres_timepart UPDATE TO '0.5'" to load this file. \quit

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

-- ---------------------------------------------------------------------------
-- The gaps of a grid (issue 55) in SQL: the same rule as the control plane's ops/partition_gap.go, which stays as the answer for a database whose extension
-- is older (a differential test keeps the two equal).  The bounds of the partitions are clamped to the years 0100 to 9999, as the control plane does, so that
-- an unbounded side (MINVALUE, MAXVALUE) is a bound like any other.
-- ---------------------------------------------------------------------------

-- The end of the unbroken run of partitions (the default partition left out) that holds p_at; null when no partition holds it.
CREATE FUNCTION kingres.timepart__covered_until(p_parent oid, p_at timestamptz)
RETURNS timestamptz
LANGUAGE plpgsql STABLE
SET search_path = pg_catalog, kingres, pg_temp
AS $$
DECLARE
    r       record;
    v_end   timestamptz;
    v_cov   boolean := false;
BEGIN
    FOR r IN SELECT greatest(c.lo, '0100-01-01 00:00:00+00'::timestamptz) AS lo,
                    least(c.hi, '9999-01-01 00:00:00+00'::timestamptz) AS hi
               FROM kingres.timepart__children(p_parent) c
              WHERE NOT c.is_default
              ORDER BY 1, 2
    LOOP
        IF v_cov THEN
            IF r.lo > v_end THEN
                EXIT;
            END IF;
            IF r.hi > v_end THEN
                v_end := r.hi;
            END IF;
        ELSIF r.lo <= p_at AND r.hi > p_at THEN
            v_cov := true;
            v_end := r.hi;
        END IF;
    END LOOP;
    RETURN CASE WHEN v_cov THEN v_end END;
END;
$$;

-- The first range between two ranges that no partition holds, that ends after p_after (a range that a write at or after that time can fall into) and that
-- starts before p_before (the horizon of the partitions that a run creates ahead).  The ranges that p_extra_lo / p_extra_hi list are counted as partitions
-- (the ranges a run is about to create).  A range before the first partition is not a hole.  No row when there is no hole.
CREATE FUNCTION kingres.timepart__first_gap(
    p_parent oid, p_after timestamptz, p_before timestamptz,
    p_extra_lo timestamptz[] DEFAULT '{}', p_extra_hi timestamptz[] DEFAULT '{}')
RETURNS TABLE (gap_from timestamptz, gap_to timestamptz)
LANGUAGE plpgsql STABLE
SET search_path = pg_catalog, kingres, pg_temp
AS $$
DECLARE
    r       record;
    v_top   timestamptz;
    v_first boolean := true;
BEGIN
    FOR r IN SELECT s.lo, s.hi
               FROM (SELECT greatest(c.lo, '0100-01-01 00:00:00+00'::timestamptz) AS lo,
                            least(c.hi, '9999-01-01 00:00:00+00'::timestamptz) AS hi
                       FROM kingres.timepart__children(p_parent) c
                      WHERE NOT c.is_default
                     UNION ALL
                     SELECT e.lo, e.hi
                       FROM unnest(p_extra_lo, p_extra_hi) AS e(lo, hi)) s
              ORDER BY s.lo, s.hi
    LOOP
        IF NOT v_first AND r.lo > v_top AND r.lo > p_after AND v_top < p_before THEN
            gap_from := v_top;
            gap_to := r.lo;
            RETURN NEXT;
            RETURN;
        END IF;
        IF v_first OR r.hi > v_top THEN
            v_top := r.hi;
        END IF;
        v_first := false;
    END LOOP;
END;
$$;

-- What the policy would leave uncovered: the first hole between the partitions the table has, together with the ones the plan would create at p_as_of, in
-- [now, now + create_ahead], with the text that names the range and the partitions whose bounds are off the grid.  No row when there is no hole.
CREATE FUNCTION kingres.timepart__grid_conflict(
    p_parent oid, p_every interval, p_tz text, p_ahead interval,
    p_retention interval, p_retention_action text, p_columnar_after interval,
    p_as_of timestamptz)
RETURNS TABLE (gap_from timestamptz, gap_to timestamptz, message text)
LANGUAGE plpgsql STABLE
SET search_path = pg_catalog, kingres, pg_temp
AS $$
DECLARE
    v_info    record;
    v_tz      text;
    v_eff     timestamptz;
    v_horizon timestamptz;
    v_los     timestamptz[];
    v_his     timestamptz[];
    v_g       record;
    v_names   text;
BEGIN
    SELECT * INTO v_info FROM kingres.timepart__key_info(p_parent);
    v_tz := CASE WHEN v_info.r_keytype = 'timestamptz' THEN p_tz ELSE 'UTC' END;
    v_eff := kingres.timepart__eff(p_as_of, v_info.r_keytype, p_tz);
    v_horizon := kingres.timepart__add(v_eff, p_ahead, v_tz, 1);
    SELECT coalesce(array_agg(pr.range_from ORDER BY pr.seq), '{}'),
           coalesce(array_agg(pr.range_to ORDER BY pr.seq), '{}')
      INTO v_los, v_his
      FROM kingres.timepart__plan_rows(p_parent, p_every, p_tz, p_ahead, p_retention,
                                       p_retention_action, p_columnar_after, p_as_of) pr
     WHERE pr.kind = 'create';
    SELECT g.* INTO v_g FROM kingres.timepart__first_gap(p_parent, v_eff, v_horizon, v_los, v_his) g;
    IF NOT FOUND THEN
        RETURN;
    END IF;
    SELECT string_agg(m.part_name::text, ', ' ORDER BY m.lo) INTO v_names
      FROM kingres.timepart__misaligned(p_parent, p_every, v_tz) m;
    gap_from := v_g.gap_from;
    gap_to := v_g.gap_to;
    message := format('the policy would leave table %I.%I with no partition for %s to %s, so an insert of a row in that range would fail (or, with a default partition, land in it).%s Use a time zone and an interval whose grid matches the existing bounds (for example UTC when they were made in UTC), or make the partition for the range by hand.',
                      v_info.r_schema, v_info.r_table,
                      to_char(v_g.gap_from AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'),
                      to_char(v_g.gap_to AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'),
                      CASE WHEN v_names IS NULL THEN ''
                           ELSE format(' The bounds of these partitions are not on the grid of the policy (time zone %s): %s.', p_tz, v_names) END);
    RETURN NEXT;
END;
$$;

-- ---------------------------------------------------------------------------
-- The default partition (issue 58): what a run may do with a table that has one.
-- ---------------------------------------------------------------------------

-- The caller of the SECURITY DEFINER functions below must be a superuser or a member of the role that owns the table (the role the policy is for): they read
-- and lock a table with the rights of the extension owner.  The login role is judged (session_user), as the owner of the table can do all of it itself.
CREATE FUNCTION kingres.timepart__require_parent_role(p_parent oid)
RETURNS void
LANGUAGE plpgsql STABLE
SET search_path = pg_catalog, kingres, pg_temp
AS $$
DECLARE
    v_owner oid;
BEGIN
    SELECT c.relowner INTO v_owner FROM pg_class c WHERE c.oid = p_parent;
    IF v_owner IS NULL THEN
        RAISE EXCEPTION 'relation with OID % does not exist', p_parent USING ERRCODE = '42P01';
    END IF;
    IF NOT pg_catalog.pg_has_role(session_user, v_owner, 'USAGE') THEN
        RAISE EXCEPTION 'permission denied: must be a superuser or a member of the owner of table "%"', p_parent::pg_catalog.regclass
            USING ERRCODE = '42501';
    END IF;
END;
$$;

-- The state of the default partition of a table for the range [p_from_lit, p_to_lit) (bound literals, see timepart__bound_literal), read with ACCESS SHARE:
--   none       the table has no default partition
--   empty      the default holds no row
--   clear      it holds rows, none in the range, and it is no larger than kingres_timepart.default_scan_max_mb
--   has_rows   it holds a row of the range (o_key is the smallest key found, null for a caller that cannot SELECT from the default)
--   not_empty  it holds rows and is larger than kingres_timepart.default_scan_max_mb (or is a foreign table, o_note = 'foreign'); with p_scan false the
--              range is not looked for in such a default
--   unknown    a distributed table (not looked at)
-- o_bytes is the size of the default (the leaves, table and TOAST).  The key column is read with the operators of its type: no code of the owner of the
-- default runs (a SELECT fires no trigger, evaluates no expression index and no default of a column).  SECURITY DEFINER: the superuser reads what the owner
-- of a table may not be allowed to read.
CREATE FUNCTION kingres.timepart__default_state(
    p_parent oid, p_from_lit text, p_to_lit text, p_scan boolean DEFAULT false,
    OUT o_state text, OUT o_default name, OUT o_bytes bigint, OUT o_key text, OUT o_note text)
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, kingres, pg_temp
SET DateStyle = 'ISO, MDY'
AS $$
DECLARE
    v_info    record;
    v_d       oid;
    v_dn      text;
    v_has     boolean;
    v_found   boolean;
    v_foreign boolean;
    v_max     bigint;
BEGIN
    PERFORM kingres.timepart__require_parent_role(p_parent);
    SELECT * INTO v_info FROM kingres.timepart__key_info(p_parent);
    IF v_info.r_default IS NULL THEN
        o_state := 'none';
        RETURN;
    END IF;
    o_default := v_info.r_default;
    IF (SELECT d.r_dist FROM kingres.timepart__dist(p_parent) d) THEN
        o_state := 'unknown';
        RETURN;
    END IF;
    SELECT i.inhrelid INTO v_d
      FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
     WHERE i.inhparent = p_parent AND pg_get_expr(c.relpartbound, c.oid) = 'DEFAULT';
    IF v_d IS NULL THEN
        -- detached since the key was read
        o_state := 'none';
        o_default := NULL;
        RETURN;
    END IF;
    v_dn := v_d::pg_catalog.regclass::text;
    -- the size of the leaves (a default that is itself partitioned has no storage of its own); a foreign leaf has no size here and is not read
    SELECT coalesce(sum(pg_table_size(t.relid)) FILTER (WHERE c.relkind = 'r'), 0)::bigint,
           coalesce(bool_or(c.relkind <> 'r'), false)
      INTO o_bytes, v_foreign
      FROM pg_partition_tree(v_d) t JOIN pg_class c ON c.oid = t.relid
     WHERE t.isleaf;
    IF v_foreign THEN
        o_state := 'not_empty';
        o_note := 'foreign';
        RETURN;
    END IF;
    EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s)', v_dn) INTO v_has;
    IF NOT v_has THEN
        o_state := 'empty';
        RETURN;
    END IF;
    v_max := kingres.timepart__setting_int('kingres_timepart.default_scan_max_mb', 0, 0, 1048576)::bigint * 1048576;
    IF o_bytes <= v_max THEN
        EXECUTE format('SELECT min(%I)::pg_catalog.text, pg_catalog.bool_or(true) FROM %s WHERE %I >= %L::%s AND %I < %L::%s',
                       v_info.r_keycol, v_dn, v_info.r_keycol, p_from_lit, v_info.r_keytype,
                       v_info.r_keycol, p_to_lit, v_info.r_keytype)
           INTO o_key, v_found;
        IF coalesce(v_found, false) THEN
            o_state := 'has_rows';
            IF NOT pg_catalog.has_table_privilege(session_user, v_d, 'SELECT') THEN
                o_key := NULL;
            END IF;
            RETURN;
        END IF;
    END IF;
    o_state := CASE WHEN o_bytes > v_max THEN 'not_empty' ELSE 'clear' END;
END;
$$;

-- A bound literal as it is read by a person: 2026-03-12 00:00:00 UTC (a timestamptz key), 2026-03-12 00:00:00 or 2026-03-12.
CREATE FUNCTION kingres.timepart__bound_display(p_lit text)
RETURNS text
LANGUAGE sql IMMUTABLE
SET search_path = pg_catalog, kingres, pg_temp
AS $$
    SELECT pg_catalog.regexp_replace(pg_catalog.replace(pg_catalog.replace(p_lit, 'T', ' '), 'Z', ' UTC'), '[.]000000', '')
$$;

-- The text that says why a range is refused: the message and the hint of the two refusals of the policy.
CREATE FUNCTION kingres.timepart__default_message(
    p_state text, p_table text, p_default name, p_part name,
    p_from_lit text, p_to_lit text, p_bytes bigint, p_key text, p_note text)
RETURNS text
LANGUAGE sql STABLE
SET search_path = pg_catalog, kingres, pg_temp
AS $$
    SELECT CASE p_state
        WHEN 'has_rows' THEN
            format('default_partition_has_rows: the default partition "%s" of %s holds a row of the range [%s, %s)%s%s',
                   p_default, p_table, kingres.timepart__bound_display(p_from_lit), kingres.timepart__bound_display(p_to_lit),
                   CASE WHEN p_key IS NULL THEN '' ELSE format(' (the smallest key found is %s)', p_key) END,
                   CASE WHEN p_part IS NULL THEN '' ELSE format('; the partition "%s" was not created', p_part) END)
        ELSE
            format('default_partition_not_empty: the default partition "%s" of %s %s and kingres_timepart.default_scan_max_mb is %s; the attach of %s would scan it under ACCESS EXCLUSIVE',
                   p_default, p_table,
                   CASE WHEN p_note = 'foreign' THEN 'is a foreign table, which cannot be read here'
                        ELSE format('holds rows (%s)', pg_size_pretty(p_bytes)) END,
                   kingres.timepart__setting_int('kingres_timepart.default_scan_max_mb', 0, 0, 1048576),
                   CASE WHEN p_part IS NULL THEN 'a new partition' ELSE format('"%s"', p_part) END)
    END
$$;

CREATE FUNCTION kingres.timepart__default_hint(p_state text)
RETURNS text
LANGUAGE sql IMMUTABLE
SET search_path = pg_catalog, kingres, pg_temp
AS $$
    SELECT CASE p_state
        WHEN 'has_rows' THEN
            'Move the rows to the partition they belong to: detach the default partition, create the partition, copy the rows into it, delete them from the default, attach the default again. Or create partitions earlier with a larger create_ahead so that no row reaches the default. See "Default partition" in the README of kingres_timepart.'
        ELSE
            'Empty the default partition, or allow the scan of a default of this size with kingres_timepart.default_scan_max_mb (the attach reads the whole default under ACCESS EXCLUSIVE). See "Default partition" in the README of kingres_timepart.'
    END
$$;

-- Take the parent in SHARE UPDATE EXCLUSIVE, which the attach takes too, and say whether the table has a default partition (not a distributed one) once the
-- lock is held.  The create action calls it before CREATE TABLE ... (LIKE parent): that statement reads the parent with ACCESS SHARE, and a lock taken later
-- would be an upgrade that can deadlock with a DETACH that is waiting.  A table without a default partition is not locked here.
CREATE FUNCTION kingres.timepart__default_lock(p_parent oid)
RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, kingres, pg_temp
AS $$
DECLARE
    v_info record;
BEGIN
    PERFORM kingres.timepart__require_parent_role(p_parent);
    SELECT * INTO v_info FROM kingres.timepart__key_info(p_parent);
    IF v_info.r_default IS NULL OR (SELECT d.r_dist FROM kingres.timepart__dist(p_parent) d) THEN
        RETURN false;
    END IF;
    EXECUTE format('LOCK TABLE ONLY %I.%I IN SHARE UPDATE EXCLUSIVE MODE', v_info.r_schema, v_info.r_table);
    SELECT * INTO v_info FROM kingres.timepart__key_info(p_parent);
    RETURN v_info.r_default IS NOT NULL;
END;
$$;

-- The gate of a create action, called between CREATE TABLE ... (LIKE ...) and ATTACH PARTITION in the same transaction: it takes the locks that the attach
-- takes, in the order the attach takes them (the parent in SHARE UPDATE EXCLUSIVE, then the default partition in ACCESS EXCLUSIVE; the caller has set the
-- lock_timeout), and refuses with SQLSTATE 55000 when the default holds a row of the range or is larger than the setting allows.  The locks are held to the end
-- of the transaction, so no row can be routed to the default between the check and the attach.  A table without a default partition (or a distributed one)
-- is not touched.  SECURITY DEFINER: see timepart__default_state.
CREATE FUNCTION kingres.timepart__default_gate(
    p_parent oid, p_from_lit text, p_to_lit text, p_part name DEFAULT NULL)
RETURNS void
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, kingres, pg_temp
SET DateStyle = 'ISO, MDY'
AS $$
DECLARE
    v_info record;
    v_d    oid;
    v_s    record;
BEGIN
    PERFORM kingres.timepart__require_parent_role(p_parent);
    -- the parent first (a default that a concurrent DETACH takes away is seen after the lock, not before), then the default
    IF NOT kingres.timepart__default_lock(p_parent) THEN
        RETURN;
    END IF;
    SELECT * INTO v_info FROM kingres.timepart__key_info(p_parent);
    SELECT i.inhrelid INTO v_d
      FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
     WHERE i.inhparent = p_parent AND pg_get_expr(c.relpartbound, c.oid) = 'DEFAULT';
    EXECUTE format('LOCK TABLE %s IN ACCESS EXCLUSIVE MODE', v_d::pg_catalog.regclass::text);
    SELECT * INTO v_s FROM kingres.timepart__default_state(p_parent, p_from_lit, p_to_lit, false);
    IF v_s.o_state IN ('has_rows', 'not_empty') THEN
        RAISE EXCEPTION '%', kingres.timepart__default_message(
                v_s.o_state, format('%I.%I', v_info.r_schema, v_info.r_table), v_s.o_default,
                p_part, p_from_lit, p_to_lit, v_s.o_bytes, v_s.o_key, v_s.o_note)
            USING ERRCODE = '55000', HINT = kingres.timepart__default_hint(v_s.o_state);
    END IF;
END;
$$;

-- For each partition that the plan would create at as_of, the state of the default partition for its range (see timepart__default_state): what a run would
-- meet at this moment.  A pure read.  The detail (the size, the smallest key) names a key of the default only for a caller that can SELECT from it.
CREATE FUNCTION kingres.timepart_default_check(rel regclass, as_of timestamptz DEFAULT now())
RETURNS TABLE (partition_name name, range_from timestamptz, range_to timestamptz,
               state text, detail text)
LANGUAGE plpgsql STABLE
SET search_path = pg_catalog, kingres, pg_temp
AS $$
DECLARE
    v_info   record;
    v_pol    kingres.timepart_policy%ROWTYPE;
    v_cr     record;
    v_s      record;
BEGIN
    PERFORM pg_catalog.set_config('lock_timeout', kingres.timepart__lock_timeout('create'), true);
    SELECT * INTO v_info FROM kingres.timepart__key_info(rel::oid);
    PERFORM kingres.timepart__require_owner(
        current_user, v_info.r_owner_oid,
        format('%I.%I', v_info.r_schema, v_info.r_table));
    SELECT p.* INTO v_pol FROM kingres.timepart_policy p
     WHERE p.schema_name = v_info.r_schema AND p.table_name = v_info.r_table;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'table %.% has no time partitioning policy',
            quote_ident(v_info.r_schema), quote_ident(v_info.r_table)
            USING ERRCODE = '42704';
    END IF;
    FOR v_cr IN SELECT pr.* FROM kingres.timepart__plan_rows(
                    rel::oid, v_pol.partition_every, v_pol.timezone, v_pol.create_ahead,
                    v_pol.retention, v_pol.retention_action, v_pol.columnar_after, as_of) pr
                 WHERE pr.kind = 'create'
                 ORDER BY pr.seq
    LOOP
        SELECT * INTO v_s FROM kingres.timepart__default_state(
            rel::oid, kingres.timepart__bound_literal(v_info.r_keytype, v_cr.range_from),
            kingres.timepart__bound_literal(v_info.r_keytype, v_cr.range_to), false);
        partition_name := v_cr.part_name;
        range_from := v_cr.range_from;
        range_to := v_cr.range_to;
        state := v_s.o_state;
        detail := CASE v_s.o_state
            WHEN 'none' THEN NULL
            WHEN 'empty' THEN format('the default partition %I is empty', v_s.o_default)
            WHEN 'unknown' THEN format('the default partition %I of a distributed table is not read', v_s.o_default)
            ELSE format('the default partition %I holds rows (%s)%s', v_s.o_default, pg_size_pretty(v_s.o_bytes),
                         CASE WHEN v_s.o_key IS NULL THEN ''
                              ELSE format('; the smallest key of the range is %s', v_s.o_key) END)
        END;
        RETURN NEXT;
    END LOOP;
END;
$$;

REVOKE ALL ON FUNCTION kingres.timepart_default_check(regclass, timestamptz) FROM PUBLIC;

COMMENT ON FUNCTION kingres.timepart__covered_until(oid, timestamptz) IS
    'The end of the unbroken run of partitions of the table (the default partition left out) that holds the instant; null when none does';
COMMENT ON FUNCTION kingres.timepart__first_gap(oid, timestamptz, timestamptz, timestamptz[], timestamptz[]) IS
    'The first range between partitions (and the given ranges) that no partition holds, after the first instant and before the second';
COMMENT ON FUNCTION kingres.timepart__grid_conflict(oid, interval, text, interval, interval, text, interval, timestamptz) IS
    'The first hole that a policy would leave in the partitions ahead, with the text that names it and the partitions off the grid';
COMMENT ON FUNCTION kingres.timepart__default_state(oid, text, text, boolean) IS
    'The state of the default partition of a table for a range: none, empty, clear, has_rows, not_empty or unknown';
COMMENT ON FUNCTION kingres.timepart__default_lock(oid) IS
    'Takes the parent in SHARE UPDATE EXCLUSIVE when it has a default partition, and says whether it has one once the lock is held';
COMMENT ON FUNCTION kingres.timepart__default_gate(oid, text, text, name) IS
    'Locks the parent and the default partition in the order of ATTACH PARTITION and refuses (55000) when the default holds a row of the range or is too large; called between the create and the attach of a new partition';
COMMENT ON FUNCTION kingres.timepart_default_check(regclass, timestamptz) IS
    'For each partition the plan would create: the state of the default partition for its range (none, empty, clear, has_rows, not_empty, unknown)';

-- Create and attach one partition as the caller.  A table that has a default partition: the gate (timepart__default_gate) runs between the two
-- statements, in the same transaction, so that the default is locked and read just before the attach scans it.
CREATE OR REPLACE FUNCTION kingres.timepart_create_one(p_parent oid, p_schema name,
                                            p_name name, p_from text,
                                            p_to text, p_am name DEFAULT NULL)
RETURNS void
LANGUAGE plpgsql
SET search_path = pg_catalog, kingres, pg_temp
AS $$
DECLARE
    v_stmts text[];
    v_gate  boolean;
    v_i     integer;
BEGIN
    v_stmts := kingres.timepart__create_stmts(p_parent, p_schema, p_name, p_from, p_to, p_am);
    -- the parent is locked before CREATE TABLE ... (LIKE parent) when it has a default partition
    v_gate := kingres.timepart__default_lock(p_parent);
    FOR v_i IN 1..cardinality(v_stmts) LOOP
        IF v_gate AND v_i = cardinality(v_stmts) THEN
            PERFORM kingres.timepart__default_gate(p_parent, p_from, p_to, p_name);
        END IF;
        EXECUTE v_stmts[v_i];
    END LOOP;
END;
$$;

CREATE OR REPLACE FUNCTION kingres.timepart__adopt(p_schema name, p_table name,
                                        p_policies boolean, p_own_stamp boolean)
RETURNS bigint
LANGUAGE plpgsql
SET search_path = pg_catalog, kingres, pg_temp
AS $$
DECLARE
    v_n     bigint := 0;
    v_k     bigint;
    v_r     kingres.timepart_policy_data%ROWTYPE;
    v_oid   oid;
    v_owner oid;
    v_role  oid;
    v_info  record;
BEGIN
    PERFORM kingres.timepart__require_superuser();
    FOR v_r IN SELECT p.* FROM kingres.timepart_policy_data p
              WHERE p_policies
                AND (p_schema IS NULL
                     OR (p.schema_name = p_schema AND p.table_name = p_table))
                AND NOT kingres.timepart__is_sealed(p.schema_name, p.table_name)
              ORDER BY p.schema_name, p.table_name
    LOOP
        IF v_r.stamp = kingres.timepart__stamp() AND NOT p_own_stamp THEN
            RAISE WARNING 'policy of %.% is not adopted: it carries the stamp of this installation but was not written by it',
                quote_ident(v_r.schema_name), quote_ident(v_r.table_name)
                USING HINT = 'Set the policy again with timepart_set_policy, or call timepart_adopt(true) if the row is known to come from this installation.';
            CONTINUE;
        END IF;
        SELECT c.oid, c.relowner INTO v_oid, v_owner
          FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
         WHERE n.nspname = v_r.schema_name AND c.relname = v_r.table_name
           AND c.relkind = 'p';
        IF v_oid IS NULL THEN
            CONTINUE;           -- no such table: timepart_check reports the orphan
        END IF;
        SELECT ro.oid INTO v_role FROM pg_roles ro WHERE ro.rolname = v_r.table_owner;
        IF v_role IS DISTINCT FROM v_owner THEN
            RAISE WARNING 'policy of %.% is not adopted: it names "%" as the owner of the table, which is owned by "%"',
                quote_ident(v_r.schema_name), quote_ident(v_r.table_name),
                v_r.table_owner, pg_get_userbyid(v_owner);
            CONTINUE;
        END IF;
        BEGIN
            SELECT * INTO v_info FROM kingres.timepart__key_info(v_oid);
            IF v_info.r_default IS NOT NULL AND (SELECT d.r_dist FROM kingres.timepart__dist(v_oid) d) THEN
                RAISE EXCEPTION 'the distributed table has a default partition "%"', v_info.r_default;
            END IF;
            PERFORM kingres.timepart__validate_policy(
                v_info.r_keytype, v_r.partition_every, v_r.timezone, v_r.create_ahead,
                v_r.retention, v_r.retention_action, v_r.columnar_after,
                v_r.columnar_sort, v_r.columnar_options, v_r.run_every);
        EXCEPTION WHEN OTHERS THEN
            RAISE WARNING 'policy of %.% is not adopted: %',
                quote_ident(v_r.schema_name), quote_ident(v_r.table_name), SQLERRM;
            CONTINUE;
        END;
        PERFORM kingres.timepart__mark_seal(v_r.schema_name, v_r.table_name);
        UPDATE kingres.timepart_policy_data p
           SET stamp = kingres.timepart__stamp(),
               table_owner_oid = v_owner,
               created_by_oid = (SELECT c.oid FROM pg_roles c WHERE c.rolname = p.created_by),
               parent_oid = v_oid
         WHERE p.schema_name = v_r.schema_name AND p.table_name = v_r.table_name;
        RAISE NOTICE 'policy of %.% adopted: partition_every %, retention %, retention_action %, owner "%"',
            quote_ident(v_r.schema_name), quote_ident(v_r.table_name),
            v_r.partition_every, coalesce(v_r.retention::text, 'none'),
            v_r.retention_action, v_r.table_owner;
        v_n := v_n + 1;
    END LOOP;
    UPDATE kingres.timepart_run_data r
       SET stamp = kingres.timepart__stamp(),
           table_owner_oid = o.oid,
           started_by_oid = (SELECT c.oid FROM pg_roles c WHERE c.rolname = r.started_by),
           table_oid = (SELECT t.oid FROM pg_class t JOIN pg_namespace n ON n.oid = t.relnamespace
                         WHERE n.nspname = r.schema_name AND t.relname = r.table_name
                           AND t.relkind = 'p' AND t.relowner = o.oid)
      FROM pg_roles o
     WHERE r.stamp <> kingres.timepart__stamp() AND o.rolname = r.table_owner
       AND (p_schema IS NULL
            OR (r.schema_name = p_schema AND r.table_name = p_table));
    GET DIAGNOSTICS v_k = ROW_COUNT;
    RETURN v_n + v_k;
END;
$$;

CREATE OR REPLACE FUNCTION kingres.timepart_plan(rel regclass,
                                      as_of timestamptz DEFAULT now())
RETURNS TABLE (seq integer, kind text, partition_name name,
               range_from timestamptz, range_to timestamptz, reason text)
LANGUAGE plpgsql STABLE
SET search_path = pg_catalog, kingres, pg_temp
AS $$
DECLARE
    v_info   record;
    v_pol    kingres.timepart_policy%ROWTYPE;
    v_r      record;
    v_g      record;
    v_last   integer := 0;
BEGIN
    -- Reading the bounds of the partitions takes locks: bound the wait, so that
    -- a long transaction on the table cannot hold a monitor up.
    PERFORM pg_catalog.set_config('lock_timeout', kingres.timepart__lock_timeout('create'), true);
    SELECT * INTO v_info FROM kingres.timepart__key_info(rel::oid);
    PERFORM kingres.timepart__require_owner(
        current_user, v_info.r_owner_oid,
        format('%I.%I', v_info.r_schema, v_info.r_table));
    SELECT p.* INTO v_pol FROM kingres.timepart_policy p
     WHERE p.schema_name = v_info.r_schema AND p.table_name = v_info.r_table;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'table %.% has no time partitioning policy',
            quote_ident(v_info.r_schema), quote_ident(v_info.r_table)
            USING ERRCODE = '42704';
    END IF;
    FOR v_r IN SELECT pr.seq, pr.kind, pr.part_name, pr.range_from, pr.range_to, pr.reason
                 FROM kingres.timepart__plan_rows(
                          rel::oid, v_pol.partition_every, v_pol.timezone,
                          v_pol.create_ahead, v_pol.retention, v_pol.retention_action,
                          v_pol.columnar_after, as_of) pr
                ORDER BY pr.seq
    LOOP
        seq := v_r.seq; kind := v_r.kind; partition_name := v_r.part_name;
        range_from := v_r.range_from; range_to := v_r.range_to; reason := v_r.reason;
        v_last := v_r.seq;
        RETURN NEXT;
    END LOOP;
    -- A range that the policy would leave without a partition: shown as a row that is not an action (a run refuses it, partition_grid_conflict).
    SELECT g.* INTO v_g
      FROM kingres.timepart__grid_conflict(
               rel::oid, v_pol.partition_every, v_pol.timezone, v_pol.create_ahead,
               v_pol.retention, v_pol.retention_action, v_pol.columnar_after, as_of) g;
    IF FOUND THEN
        seq := v_last + 1; kind := 'gap'; partition_name := NULL;
        range_from := v_g.gap_from; range_to := v_g.gap_to; reason := v_g.message;
        RETURN NEXT;
    END IF;
END;
$$;

CREATE OR REPLACE FUNCTION kingres.timepart__begin_run(
    rel regclass, as_of timestamptz, trigger text,
    p_caller_oid oid, p_caller_super boolean)
RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, kingres, pg_temp
AS $$
DECLARE
    v_info   record;
    v_schema name;
    v_table  name;
    v_pol    kingres.timepart_policy_data%ROWTYPE;
    r        record;
    v_run    bigint;
    v_error  text;
    v_owner_oid oid;
    v_gap    text;
BEGIN
    -- Reading the partitions of the table takes locks: bound the wait.
    PERFORM pg_catalog.set_config('lock_timeout', kingres.timepart__lock_timeout('create'), true);
    IF as_of IS NULL OR as_of IN ('infinity', '-infinity') THEN
        RAISE EXCEPTION 'as_of must be a finite time' USING ERRCODE = '22008';
    END IF;
    IF trigger IS NULL OR trigger NOT IN ('schedule', 'manual', 'sql') THEN
        RAISE EXCEPTION 'trigger must be schedule, manual or sql'
            USING ERRCODE = '22023';
    END IF;
    SELECT n.nspname, cl.relname, cl.relowner INTO v_schema, v_table, v_owner_oid
      FROM pg_class cl JOIN pg_namespace n ON n.oid = cl.relnamespace
     WHERE cl.oid = rel::oid;
    PERFORM kingres.timepart__require_driver(v_owner_oid, p_caller_oid, p_caller_super);
    -- The policy row of this table, if a backup carried it here, gets the
    -- OIDs of this cluster first, after the checks of the catalog.
    PERFORM kingres.timepart__adopt(v_schema, v_table, false, false);
    SELECT p.* INTO v_pol FROM kingres.timepart_policy_data p
     WHERE p.schema_name = v_schema AND p.table_name = v_table;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'table %.% has no time partitioning policy',
            quote_ident(v_schema), quote_ident(v_table)
            USING ERRCODE = '42704';
    END IF;

    PERFORM kingres.timepart__claim(v_schema, v_table, 'another run of table %.% is in progress');
    FOR r IN SELECT x.run_id, x.backend_pid
               FROM kingres.timepart_run_data x
              WHERE x.schema_name = v_schema AND x.table_name = v_table
                AND x.state = 'running'
                AND x.backend_pid IS DISTINCT FROM pg_backend_pid()
                AND EXISTS (SELECT 1 FROM pg_stat_activity a
                             WHERE a.pid = x.backend_pid
                               AND a.backend_start = x.backend_start)
    LOOP
        RAISE EXCEPTION 'another run of table %.% is in progress (backend %)',
            quote_ident(v_schema), quote_ident(v_table), r.backend_pid
            USING ERRCODE = '55P03';
    END LOOP;
    UPDATE kingres.timepart_run_data x
       SET state = 'failed', finished_at = now(), error = 'interrupted'
     WHERE x.schema_name = v_schema AND x.table_name = v_table
       AND x.state = 'running';

    -- The policy is bound to the table by name; refresh the OID hint.
    IF v_pol.parent_oid <> rel::oid THEN
        UPDATE kingres.timepart_policy_data p SET parent_oid = rel::oid
         WHERE p.schema_name = v_pol.schema_name AND p.table_name = v_pol.table_name;
    END IF;

    v_error := NULL;
    BEGIN
        IF NOT kingres.timepart__is_sealed(v_pol.schema_name, v_pol.table_name) THEN
            RAISE EXCEPTION 'policy_unverified: the policy of %.% was neither set nor adopted in this installation; nothing acts on it',
                quote_ident(v_schema), quote_ident(v_table)
                USING ERRCODE = '42501',
                      HINT = 'The owner of the table sets the policy again, or a superuser runs timepart_adopt() and reads its warnings.';
        END IF;
        SELECT * INTO v_info FROM kingres.timepart__key_info(rel::oid);
        -- the owner is the role of the policy, by OID: a role that was renamed
        -- is the same owner
        IF v_info.r_owner_oid IS DISTINCT FROM v_pol.table_owner_oid THEN
            RAISE EXCEPTION 'owner_changed: the owner of %.% is now "%", the policy was set for "%"',
                quote_ident(v_info.r_schema), quote_ident(v_info.r_table),
                v_info.r_owner,
                kingres.timepart__role_name(v_pol.stamp, v_pol.table_owner_oid,
                                            v_pol.table_owner)
                USING ERRCODE = '42501';
        END IF;
        -- A policy whose grid would leave a range ahead without a partition is refused before any action (the partitions off the grid are named).
        SELECT g.message INTO v_gap
          FROM kingres.timepart__grid_conflict(
                   rel::oid, v_pol.partition_every, v_pol.timezone, v_pol.create_ahead,
                   v_pol.retention, v_pol.retention_action, v_pol.columnar_after, as_of) g;
        IF v_gap IS NOT NULL THEN
            RAISE EXCEPTION 'partition_grid_conflict: %', v_gap USING ERRCODE = '55000';
        END IF;
    EXCEPTION WHEN OTHERS THEN
        v_error := SQLSTATE || ': ' || SQLERRM;
    END;

    -- The run belongs to this table and to the owner it has now, whoever the
    -- policy was set for (a run that fails on owner_changed is the new
    -- owner's to read).
    INSERT INTO kingres.timepart_run_data (schema_name, table_name, as_of, trigger,
                                      state, started_by, started_by_oid,
                                      finished_at, error,
                                      backend_pid, backend_start,
                                      table_oid, table_owner_oid, table_owner)
    VALUES (v_pol.schema_name, v_pol.table_name, as_of, trigger,
            CASE WHEN v_error IS NULL THEN 'running' ELSE 'failed' END,
            session_user,
            (SELECT sr.oid FROM pg_roles sr WHERE sr.rolname = session_user),
            CASE WHEN v_error IS NULL THEN NULL ELSE now() END, v_error,
            pg_backend_pid(),
            (SELECT a.backend_start FROM pg_stat_activity a
              WHERE a.pid = pg_backend_pid()),
            rel::oid, v_owner_oid, pg_get_userbyid(v_owner_oid))
    RETURNING run_id INTO v_run;
    RETURN v_run;
END;
$$;

CREATE OR REPLACE FUNCTION kingres.timepart__step_begin(
    p_run bigint, p_phase text,
    p_caller_oid oid, p_caller_super boolean, p_caller_plain boolean,
    OUT o_more boolean, OUT o_mode text, OUT o_kind text,
    OUT o_owner_oid oid, OUT o_parent oid, OUT o_keytype text, OUT o_am name,
    OUT o_part_schema name, OUT o_part_name name, OUT o_part_oid oid,
    OUT o_from timestamptz, OUT o_to timestamptz, OUT o_bytes bigint,
    OUT o_retries integer, OUT o_sleep_min integer, OUT o_sleep_max integer)
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, kingres, pg_temp
SET DateStyle = 'ISO, MDY'
AS $$
DECLARE
    v_run     kingres.timepart_run_data%ROWTYPE;
    v_pol     kingres.timepart_policy_data%ROWTYPE;
    v_info    record;
    v_row     record;
    v_kinds   text[];
    v_seq     integer;
    v_ncols   integer;
    v_have    boolean;
    v_owner_super boolean;
    v_blk     record;
    v_ds      record;
    v_msg     text;
BEGIN
    o_more := false; o_mode := 'none';
    IF p_phase IS NULL OR p_phase NOT IN ('create', 'convert', 'retire') THEN
        RAISE EXCEPTION 'phase must be create, convert or retire'
            USING ERRCODE = '22023';
    END IF;
    -- A key share lock only: the claim of the table orders the steps of its runs,
    -- and a rename or a drop of the table has its event trigger change the rows
    -- of the run, which a stronger lock of this step would hold up (a deadlock
    -- with the DDL that waits for the table that this step is about to read).
    SELECT r.* INTO v_run FROM kingres.timepart_run_data r
     WHERE r.run_id = p_run FOR KEY SHARE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'run % does not exist', p_run USING ERRCODE = '42704';
    END IF;
    -- the owner recorded in the run is meant by its OID when the run was made
    -- here; a run from a backup is a superuser's to drive
    PERFORM kingres.timepart__require_driver(
        CASE WHEN v_run.stamp = kingres.timepart__stamp()
             THEN v_run.table_owner_oid ELSE 0::pg_catalog.oid END,
        p_caller_oid, p_caller_super);
    IF v_run.state <> 'running' THEN
        RETURN;
    END IF;
    -- One step per table at a time, whatever session runs it: a scheduler may
    -- use another connection for each step.  Steps re-plan from the catalog, so
    -- steps of two runs that follow each other are safe; they must not overlap.
    PERFORM kingres.timepart__claim(v_run.schema_name, v_run.table_name,
                                    'another step of a run of table %.% is in progress');
    o_retries := kingres.timepart__setting_int(
                     'kingres_timepart.lock_retries', 5, 1, 20);
    o_sleep_min := kingres.timepart__setting_int(
                     'kingres_timepart.retry_sleep_min_ms', 200, 0, 60000);
    o_sleep_max := kingres.timepart__setting_int(
                     'kingres_timepart.retry_sleep_max_ms', 2000, 0, 60000);
    IF o_sleep_max < o_sleep_min THEN
        o_sleep_max := o_sleep_min;
    END IF;

    BEGIN
        -- Reading the bounds of the partitions takes a lock on them: the wait is
        -- bounded from the first statement on.
        PERFORM pg_catalog.set_config('lock_timeout', kingres.timepart__lock_timeout(
            CASE WHEN p_phase = 'retire' THEN 'retire' ELSE 'create' END), true);
        o_parent := kingres.timepart__oid(v_run.schema_name, v_run.table_name)::oid;
        IF o_parent IS NULL THEN
            RAISE EXCEPTION 'table %.% does not exist',
                quote_ident(v_run.schema_name), quote_ident(v_run.table_name)
                USING ERRCODE = '42P01';
        END IF;
        SELECT p.* INTO v_pol FROM kingres.timepart_policy_data p
         WHERE p.schema_name = v_run.schema_name
           AND p.table_name = v_run.table_name;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'table %.% has no time partitioning policy',
                quote_ident(v_run.schema_name), quote_ident(v_run.table_name)
                USING ERRCODE = '42704';
        END IF;
        -- the policy is acted on only if it was set or adopted here, and is as
        -- it was then (see the seal)
        IF NOT kingres.timepart__is_sealed(v_pol.schema_name, v_pol.table_name) THEN
            RAISE EXCEPTION 'policy_unverified: the policy of %.% was neither set nor adopted in this installation; nothing acts on it',
                quote_ident(v_run.schema_name), quote_ident(v_run.table_name)
                USING ERRCODE = '42501';
        END IF;
        SELECT * INTO v_info FROM kingres.timepart__key_info(o_parent);
        IF v_info.r_owner_oid IS DISTINCT FROM v_pol.table_owner_oid THEN
            RAISE EXCEPTION 'owner_changed: the owner of %.% is now "%", the policy was set for "%"',
                quote_ident(v_run.schema_name), quote_ident(v_run.table_name),
                v_info.r_owner,
                kingres.timepart__role_name(v_pol.stamp, v_pol.table_owner_oid,
                                            v_pol.table_owner)
                USING ERRCODE = '42501';
        END IF;
        IF v_pol.parent_oid <> o_parent THEN
            UPDATE kingres.timepart_policy_data p SET parent_oid = o_parent
             WHERE p.schema_name = v_pol.schema_name
               AND p.table_name = v_pol.table_name;
        END IF;
        o_owner_oid := v_info.r_owner_oid;
        o_keytype := v_info.r_keytype;
        SELECT a.amname INTO o_am FROM pg_am a WHERE a.oid = v_info.r_am;

        SELECT coalesce(max(a.seq), 0) + 1 INTO v_seq
          FROM kingres.timepart_run_action_data a WHERE a.run_id = p_run;

        -- The conversion needs kingres_columnar: without it the step says so
        -- once per run and goes on (the run is not failed).
        IF p_phase = 'convert'
           AND NOT EXISTS (SELECT 1 FROM pg_extension e
                            WHERE e.extname = 'kingres_columnar') THEN
            SELECT count(*) INTO v_ncols
              FROM kingres.timepart__plan_rows(
                       o_parent, v_pol.partition_every, v_pol.timezone,
                       v_pol.create_ahead, v_pol.retention,
                       v_pol.retention_action, v_pol.columnar_after,
                       v_run.as_of) pr
             WHERE pr.kind = 'convert';
            SELECT EXISTS (SELECT 1 FROM kingres.timepart_run_action_data a
                            WHERE a.run_id = p_run AND a.kind = 'convert')
              INTO v_have;
            IF v_ncols = 0 OR v_have THEN
                RETURN;
            END IF;
            INSERT INTO kingres.timepart_run_action_data (
                run_id, seq, kind, partition_schema, partition_name, state,
                detail, finished_at)
            VALUES (p_run, v_seq, 'convert', v_run.schema_name,
                    v_run.table_name, 'skipped',
                    format('conversion needs kingres_columnar, which is not installed; %s partition(s) older than columnar_after were not converted', v_ncols),
                    now());
            o_more := true; o_mode := 'recorded';
            RETURN;
        END IF;

        v_kinds := CASE p_phase WHEN 'create' THEN ARRAY['misaligned', 'create']
                                WHEN 'convert' THEN ARRAY['convert']
                                ELSE ARRAY['drop', 'detach'] END;
        SELECT pr.* INTO v_row
          FROM kingres.timepart__plan_rows(
                   o_parent, v_pol.partition_every, v_pol.timezone,
                   v_pol.create_ahead, v_pol.retention, v_pol.retention_action,
                   v_pol.columnar_after, v_run.as_of) pr
         WHERE pr.kind = ANY (v_kinds)
           AND NOT EXISTS (SELECT 1 FROM kingres.timepart_run_action_data a
                            WHERE a.run_id = p_run AND a.kind = pr.kind
                              AND a.partition_schema = pr.part_schema
                              AND a.partition_name = pr.part_name)
         ORDER BY pr.seq LIMIT 1;
        IF NOT FOUND THEN
            RETURN;
        END IF;

        IF v_row.kind = 'misaligned' THEN
            INSERT INTO kingres.timepart_run_action_data (
                run_id, seq, kind, partition_schema, partition_name,
                range_from, range_to, state, detail, finished_at)
            VALUES (p_run, v_seq, 'misaligned', v_row.part_schema,
                    v_row.part_name, v_row.range_from, v_row.range_to,
                    'skipped', v_row.reason || '; left alone', now());
            o_more := true; o_mode := 'recorded';
            RETURN;
        END IF;

        -- A table that has a default partition: a range that the default blocks (it holds a row of the range, or rows and more than
        -- kingres_timepart.default_scan_max_mb) is not created, and neither is any range after it in this run (a partition after it would leave a hole);
        -- retention and conversion go on.  This reads the default with ACCESS SHARE only; the gate of the create action locks and reads it again.
        IF v_row.kind = 'create' AND v_info.r_default IS NOT NULL
           AND NOT (SELECT d.r_dist FROM kingres.timepart__dist(o_parent) d) THEN
            SELECT a.partition_name, a.range_from, a.range_to INTO v_blk
              FROM kingres.timepart_run_action_data a
             WHERE a.run_id = p_run AND a.kind = 'create' AND a.state = 'failed'
               AND a.detail ~ '^(55000: )?default_partition_(has_rows|not_empty):'
             ORDER BY a.seq LIMIT 1;
            IF FOUND THEN
                INSERT INTO kingres.timepart_run_action_data (
                    run_id, seq, kind, partition_schema, partition_name,
                    range_from, range_to, state, detail, finished_at)
                VALUES (p_run, v_seq, 'create', v_row.part_schema, v_row.part_name,
                        v_row.range_from, v_row.range_to, 'skipped',
                        format('not created: the range of %s, before it, is blocked by the default partition "%s"',
                               v_blk.partition_name, v_info.r_default), now());
                o_more := true; o_mode := 'recorded';
                RETURN;
            END IF;
            v_msg := NULL;
            BEGIN
                SELECT * INTO v_ds FROM kingres.timepart__default_state(
                    o_parent, kingres.timepart__bound_literal(o_keytype, v_row.range_from),
                    kingres.timepart__bound_literal(o_keytype, v_row.range_to), false);
                IF v_ds.o_state IN ('has_rows', 'not_empty') THEN
                    v_msg := kingres.timepart__default_message(
                        v_ds.o_state, format('%I.%I', v_info.r_schema, v_info.r_table), v_ds.o_default,
                        v_row.part_name, kingres.timepart__bound_literal(o_keytype, v_row.range_from),
                        kingres.timepart__bound_literal(o_keytype, v_row.range_to),
                        v_ds.o_bytes, v_ds.o_key, v_ds.o_note)
                        || E'\nHINT: ' || kingres.timepart__default_hint(v_ds.o_state);
                END IF;
            EXCEPTION WHEN lock_not_available THEN
                v_msg := 'lock_timeout: the default partition could not be read before the lock timeout: ' || SQLERRM;
            END;
            IF v_msg IS NOT NULL THEN
                INSERT INTO kingres.timepart_run_action_data (
                    run_id, seq, kind, partition_schema, partition_name,
                    range_from, range_to, state, detail, finished_at)
                VALUES (p_run, v_seq, 'create', v_row.part_schema, v_row.part_name,
                        v_row.range_from, v_row.range_to, 'failed', v_msg, now());
                o_more := true; o_mode := 'recorded';
                RETURN;
            END IF;
        END IF;

        -- Who runs the owner's code, and where (see timepart__exec_as).
        SELECT r.rolsuper INTO v_owner_super FROM pg_roles r WHERE r.oid = o_owner_oid;
        IF p_caller_plain AND p_caller_oid = o_owner_oid THEN
            o_mode := 'direct';
        ELSIF p_caller_super AND (coalesce(v_owner_super, false)
                                  OR kingres.timepart__trust_owners()) THEN
            o_mode := 'frame';
        ELSE
            RAISE EXCEPTION 'owner_code_not_trusted: the code of the owner of %.% would run in the session of "%"',
                quote_ident(v_run.schema_name), quote_ident(v_run.table_name),
                pg_get_userbyid(p_caller_oid)
                USING ERRCODE = '42501',
                      HINT = 'Drive the maintenance of this table as its owner, or set kingres_timepart.trust_table_owners = on in the session of a superuser if the owners of the tables are trusted as the superuser is.';
        END IF;

        o_kind := v_row.kind;
        o_part_schema := v_row.part_schema;
        o_part_name := v_row.part_name;
        o_part_oid := v_row.part_oid;
        o_from := v_row.range_from;
        o_to := v_row.range_to;
        o_bytes := CASE WHEN v_row.part_oid IS NULL THEN NULL
                        ELSE pg_total_relation_size(v_row.part_oid) END;
        o_more := true;
        RETURN;
    EXCEPTION WHEN OTHERS THEN
        -- The run itself failed (not one action): record it.
        UPDATE kingres.timepart_run_data r
           SET state = 'failed', finished_at = now(),
               error = SQLSTATE || ': ' || SQLERRM
         WHERE r.run_id = p_run;
        o_more := false; o_mode := 'none';
        RETURN;
    END;
END;
$$;

CREATE OR REPLACE FUNCTION kingres.timepart_run_action(p_run bigint, p_phase text)
RETURNS boolean
LANGUAGE plpgsql
SET search_path = pg_catalog, kingres, pg_temp
SET DateStyle = 'ISO, MDY'
AS $$
DECLARE
    v_s       record;
    v_self    oid;
    v_super   boolean;
    v_stmts   text[];
    v_state   text;
    v_detail  text;
    v_attempt integer;
    v_tries   integer;
    v_info    record;
    v_sort    text[];
    v_opts    jsonb;
    v_dist    boolean;
    v_bound   text;
    v_gate    boolean;
    v_i       integer;
    v_hint    text;
    v_from    text;
    v_to      text;
BEGIN
    SELECT r.oid, r.rolsuper INTO v_self, v_super
      FROM pg_roles r WHERE r.rolname = current_user;
    SELECT * INTO v_s FROM kingres.timepart__step_begin(
        p_run, p_phase, v_self, v_super, session_user = current_user);
    IF NOT v_s.o_more THEN
        RETURN false;
    END IF;
    IF v_s.o_mode = 'recorded' THEN
        RETURN true;
    END IF;

    v_state := 'failed';
    -- A distributed table is changed with the partition functions of
    -- kingres_shard, on every node: the caller must be a superuser.
    v_dist := (SELECT d.r_dist FROM kingres.timepart__dist(v_s.o_parent) d);
    IF v_dist AND NOT v_super THEN
        PERFORM kingres.timepart__step_end(
            p_run, v_s.o_kind, v_s.o_part_schema, v_s.o_part_name, v_s.o_from,
            v_s.o_to, 'failed',
            'permission denied: the partitions of a distributed table are changed by a superuser',
            v_s.o_bytes, v_self, v_super);
        RETURN true;
    END IF;
    -- A conversion copies a whole partition: it is tried once in a run (a
    -- lock that is not granted in time is tried again by the next run, not
    -- by a second copy).
    v_tries := CASE WHEN v_s.o_kind = 'convert' THEN 1 ELSE v_s.o_retries END;
    FOR v_attempt IN 1..v_tries LOOP
        v_gate := false;
        BEGIN
            -- The statements and the lock timeout are prepared here; only the
            -- DDL runs as the table's owner.
            IF v_dist THEN
                -- the operations of kingres_shard (map group primary): each is one
                -- two-phase transaction on every node, refused with object_in_use
                -- while a bucket move or a table operation claims the group
                PERFORM pg_catalog.set_config('lock_timeout', kingres.timepart__lock_timeout('create'), true);
                IF v_s.o_kind = 'create' THEN
                    v_bound := format('FROM (%L) TO (%L)',
                        kingres.timepart__bound_literal(v_s.o_keytype, v_s.o_from),
                        kingres.timepart__bound_literal(v_s.o_keytype, v_s.o_to));
                    PERFORM kingres.create_partition(v_s.o_parent::regclass,
                                                     v_s.o_part_name::text, v_bound, true);
                ELSIF v_s.o_kind = 'convert' THEN
                    SELECT * INTO v_info FROM kingres.timepart__key_info(v_s.o_parent);
                    SELECT p.columnar_sort, p.columnar_options INTO v_sort, v_opts
                      FROM kingres.timepart_policy p
                     WHERE p.schema_name = v_info.r_schema
                       AND p.table_name = v_info.r_table;
                    v_detail := kingres.timepart__dist_convert(
                        v_s.o_parent, v_s.o_part_name, 'columnar'::name, v_sort, v_opts);
                ELSIF v_s.o_kind = 'detach' THEN
                    PERFORM kingres.detach_partition(v_s.o_parent::regclass, v_s.o_part_name::text);
                ELSE
                    PERFORM kingres.drop_partition(v_s.o_parent::regclass, v_s.o_part_name::text, true);
                END IF;
                v_state := 'done';
                v_detail := CASE WHEN v_s.o_kind = 'convert' THEN 'converted to columnar: ' || v_detail END;
                EXIT;
            END IF;
            IF v_s.o_kind = 'create' THEN
                PERFORM pg_catalog.set_config('lock_timeout', kingres.timepart__lock_timeout('create'), true);
                v_stmts := kingres.timepart__create_stmts(
                    v_s.o_parent, v_s.o_part_schema, v_s.o_part_name,
                    kingres.timepart__bound_literal(v_s.o_keytype, v_s.o_from),
                    kingres.timepart__bound_literal(v_s.o_keytype, v_s.o_to),
                    v_s.o_am);
                -- a table with a default partition: the gate runs between the create and the attach
                v_gate := kingres.timepart__default_lock(v_s.o_parent);
                v_from := kingres.timepart__bound_literal(v_s.o_keytype, v_s.o_from);
                v_to := kingres.timepart__bound_literal(v_s.o_keytype, v_s.o_to);
            ELSIF v_s.o_kind = 'convert' THEN
                -- The sort and the options are the policy's; the checks, the
                -- statements and the lock waits of the conversion are
                -- timepart__convert_stmts's.
                PERFORM pg_catalog.set_config('lock_timeout', kingres.timepart__lock_timeout('create'), true);
                SELECT * INTO v_info FROM kingres.timepart__key_info(v_s.o_parent);
                SELECT p.columnar_sort, p.columnar_options INTO v_sort, v_opts
                  FROM kingres.timepart_policy p
                 WHERE p.schema_name = v_info.r_schema
                   AND p.table_name = v_info.r_table;
                v_stmts := kingres.timepart__convert_stmts(
                    v_s.o_parent, v_s.o_part_oid, 'columnar'::name, v_sort, v_opts);
            ELSE
                PERFORM pg_catalog.set_config('lock_timeout', kingres.timepart__lock_timeout('retire'), true);
                v_stmts := kingres.timepart__retire_stmts(
                    v_s.o_parent, v_s.o_part_oid, v_s.o_kind = 'detach');
            END IF;
            IF v_gate THEN
                FOR v_i IN 1..cardinality(v_stmts) LOOP
                    IF v_i = cardinality(v_stmts) THEN
                        PERFORM kingres.timepart__default_gate(v_s.o_parent, v_from, v_to, v_s.o_part_name);
                    END IF;
                    IF v_s.o_mode = 'direct' THEN
                        PERFORM kingres.timepart__exec_direct(ARRAY[v_stmts[v_i]]);
                    ELSE
                        PERFORM kingres.timepart__exec_as(v_s.o_owner_oid, ARRAY[v_stmts[v_i]]);
                    END IF;
                END LOOP;
            ELSIF v_s.o_mode = 'direct' THEN
                PERFORM kingres.timepart__exec_direct(v_stmts);
            ELSE
                PERFORM kingres.timepart__exec_as(v_s.o_owner_oid, v_stmts);
            END IF;
            v_state := 'done';
            v_detail := CASE WHEN v_s.o_kind = 'convert' THEN 'converted to columnar' END;
            EXIT;
        EXCEPTION
            WHEN object_in_use THEN
                IF NOT v_dist THEN
                    v_state := 'failed';
                    v_detail := SQLSTATE || ': ' || SQLERRM;
                    EXIT;
                END IF;
                -- a colocation group that a bucket move, a table operation or a
                -- conversion uses: retry_later.  The action is tried again with
                -- a growing wait, and a run that still finds it busy is partial
                -- and comes back within five minutes.
                v_state := 'failed';
                v_detail := 'lock_timeout: retry_later: ' || SQLERRM
                            || format(' (attempt %s of %s)', v_attempt, v_tries);
            WHEN lock_not_available THEN
                v_state := 'failed';
                IF v_s.o_kind = 'convert' AND (SQLERRM LIKE 'swap_lock_timeout:%'
                                               OR SQLERRM LIKE 'schema_changed:%') THEN
                    v_detail := SQLERRM;
                ELSE
                    v_detail := 'lock_timeout: ' || SQLERRM
                                || format(' (attempt %s of %s)', v_attempt, v_tries);
                END IF;
            WHEN query_canceled THEN
                -- The statement_timeout of the driver's statement, or a
                -- cancel by an operator: only the first is an action's
                -- failure.
                IF NOT kingres.timepart__timed_out() THEN
                    RAISE;
                END IF;
                v_state := 'failed';
                v_detail := 'statement_timeout: ' || SQLERRM;
                EXIT;
            WHEN OTHERS THEN
                IF v_s.o_kind = 'create' AND SQLSTATE = '55000'
                   AND SQLERRM ~ '^default_partition_(has_rows|not_empty):' THEN
                    -- the default partition blocks this range (the gate); not tried again in this run
                    GET STACKED DIAGNOSTICS v_hint = PG_EXCEPTION_HINT;
                    v_state := 'failed';
                    v_detail := SQLERRM || coalesce(E'\nHINT: ' || v_hint, '');
                    EXIT;
                END IF;
                IF v_s.o_kind = 'convert' AND SQLERRM LIKE 'conversion_refused:%' THEN
                    -- Not a failure of the run: the partition cannot be
                    -- converted as it is (timepart_check reports it).
                    v_state := 'skipped';
                    v_detail := SQLERRM;
                ELSE
                    v_state := 'failed';
                    v_detail := SQLSTATE || ': ' || SQLERRM;
                END IF;
                EXIT;
        END;
        IF v_attempt < v_tries THEN
            -- a distributed table waits longer at each attempt (the group is
            -- busy for as long as a move or a conversion takes)
            PERFORM pg_sleep(least(60000, (v_s.o_sleep_min + random() * (v_s.o_sleep_max - v_s.o_sleep_min))
                                          * CASE WHEN v_dist THEN power(2, v_attempt - 1) ELSE 1 END) / 1000.0);
        END IF;
    END LOOP;

    PERFORM kingres.timepart__step_end(
        p_run, v_s.o_kind, v_s.o_part_schema, v_s.o_part_name, v_s.o_from,
        v_s.o_to, v_state, v_detail, v_s.o_bytes, v_self, v_super);
    RETURN true;
END;
$$;

CREATE OR REPLACE FUNCTION kingres.timepart_check(
    min_ahead interval DEFAULT NULL, as_of timestamptz DEFAULT now())
RETURNS TABLE (schema_name name, table_name name, problem text, detail text)
LANGUAGE plpgsql STABLE
SET search_path = pg_catalog, kingres, pg_temp
AS $$
DECLARE
    v_super  boolean;
    v_pol    kingres.timepart_policy%ROWTYPE;
    v_oid    oid;
    v_info   record;
    v_ok     boolean;
    v_tz     text;
    v_last   timestamptz;
    v_need   timestamptz;
    v_run    kingres.timepart_run%ROWTYPE;
    v_mis    text;
    v_cr     record;
    v_ds     record;
    v_gap    text;
BEGIN
    -- Reading the bounds of the partitions takes locks: bound the wait, so that
    -- a long transaction on the table cannot hold a monitor up.
    PERFORM pg_catalog.set_config('lock_timeout', kingres.timepart__lock_timeout('create'), true);
    SELECT coalesce(bool_or(r.rolsuper), false) INTO v_super
      FROM pg_roles r WHERE r.rolname = current_user;
    FOR v_pol IN SELECT p.* FROM kingres.timepart_policy p
                  ORDER BY p.schema_name, p.table_name
    LOOP
        BEGIN
            v_oid := kingres.timepart__oid(v_pol.schema_name, v_pol.table_name)::oid;
            v_ok := false;
            IF v_oid IS NOT NULL THEN
                BEGIN
                    SELECT * INTO v_info FROM kingres.timepart__key_info(v_oid);
                    v_ok := true;
                EXCEPTION WHEN lock_not_available THEN
                    RAISE;
                WHEN OTHERS THEN
                    v_ok := false;
                END;
            END IF;
            IF NOT v_ok THEN
                IF v_super THEN
                    schema_name := v_pol.schema_name; table_name := v_pol.table_name;
                    problem := 'policy_orphan';
                    detail := 'the table does not exist or is no longer a suitable partitioned table';
                    RETURN NEXT;
                END IF;
                CONTINUE;
            END IF;
            IF NOT pg_has_role(current_user, v_info.r_owner_oid, 'USAGE') THEN
                CONTINUE;
            END IF;

            IF NOT kingres.timepart__is_sealed(v_pol.schema_name, v_pol.table_name) THEN
                schema_name := v_pol.schema_name; table_name := v_pol.table_name;
                problem := 'policy_unverified';
                detail := 'the policy was neither set nor adopted in this installation; nothing acts on it';
                RETURN NEXT;
                CONTINUE;
            END IF;

            IF v_info.r_default IS NOT NULL THEN
                IF (SELECT d.r_dist FROM kingres.timepart__dist(v_oid) d) THEN
                    -- the refusal of a default partition stays for a distributed table
                    schema_name := v_pol.schema_name; table_name := v_pol.table_name;
                    problem := 'default_partition_present';
                    detail := format('default partition %I', v_info.r_default);
                    RETURN NEXT;
                ELSE
                    -- the first range inside the horizon that the default blocks, read as the gate reads it (a default larger than
                    -- kingres_timepart.default_scan_max_mb is not searched for rows of the range)
                    BEGIN
                    FOR v_cr IN SELECT pr.* FROM kingres.timepart__plan_rows(
                                    v_oid, v_pol.partition_every, v_pol.timezone, v_pol.create_ahead,
                                    v_pol.retention, v_pol.retention_action, v_pol.columnar_after, as_of) pr
                                 WHERE pr.kind = 'create' ORDER BY pr.seq
                    LOOP
                        SELECT * INTO v_ds FROM kingres.timepart__default_state(
                            v_oid, kingres.timepart__bound_literal(v_info.r_keytype, v_cr.range_from),
                            kingres.timepart__bound_literal(v_info.r_keytype, v_cr.range_to), false);
                        IF v_ds.o_state IN ('has_rows', 'not_empty') THEN
                            schema_name := v_pol.schema_name; table_name := v_pol.table_name;
                            problem := 'default_partition_' || v_ds.o_state;
                            detail := kingres.timepart__default_message(
                                v_ds.o_state, format('%I.%I', v_info.r_schema, v_info.r_table), v_ds.o_default,
                                v_cr.part_name, kingres.timepart__bound_literal(v_info.r_keytype, v_cr.range_from),
                                kingres.timepart__bound_literal(v_info.r_keytype, v_cr.range_to),
                                v_ds.o_bytes, v_ds.o_key, v_ds.o_note);
                            RETURN NEXT;
                            EXIT;
                        END IF;
                    END LOOP;
                    EXCEPTION WHEN program_limit_exceeded THEN
                        NULL;    -- too many cells: the last run reports it
                    END;
                END IF;
            END IF;

            v_tz := CASE WHEN v_info.r_keytype = 'timestamptz'
                         THEN v_pol.timezone ELSE 'UTC' END;
            -- measured from the end of the unbroken run of partitions that holds "now": a hole stops the count
            v_last := kingres.timepart__covered_until(
                v_oid, kingres.timepart__eff(as_of, v_info.r_keytype, v_pol.timezone));
            v_need := kingres.timepart__add(
                kingres.timepart__eff(as_of, v_info.r_keytype, v_pol.timezone),
                coalesce(min_ahead, v_pol.create_ahead / 2), v_tz, 1);
            IF v_last IS NULL OR v_last < v_need THEN
                schema_name := v_pol.schema_name; table_name := v_pol.table_name;
                problem := 'ahead_low';
                detail := CASE WHEN v_last IS NULL THEN
                                    CASE WHEN EXISTS (SELECT 1 FROM kingres.timepart__children(v_oid) c WHERE NOT c.is_default)
                                         THEN 'no partition holds the time of the check'
                                         ELSE 'the table has no partitions' END
                               ELSE format('the partitions without a hole end at %s, before %s',
                                           v_last, v_need) END;
                RETURN NEXT;
            END IF;

            -- a range inside [now, now + create_ahead] that no partition holds (a partition off the grid of the policy)
            v_gap := NULL;
            BEGIN
            SELECT g.message INTO v_gap
              FROM kingres.timepart__grid_conflict(
                       v_oid, v_pol.partition_every, v_pol.timezone, v_pol.create_ahead,
                       v_pol.retention, v_pol.retention_action, v_pol.columnar_after, as_of) g;
            EXCEPTION WHEN program_limit_exceeded THEN
                v_gap := NULL;    -- too many cells: the last run reports it
            END;
            IF v_gap IS NOT NULL THEN
                schema_name := v_pol.schema_name; table_name := v_pol.table_name;
                problem := 'gap_ahead';
                detail := v_gap;
                RETURN NEXT;
            END IF;

            SELECT string_agg(format('%I', m.part_name), ', ' ORDER BY m.lo)
              INTO v_mis
              FROM kingres.timepart__misaligned(v_oid, v_pol.partition_every, v_tz) m;
            IF v_mis IS NOT NULL THEN
                schema_name := v_pol.schema_name; table_name := v_pol.table_name;
                problem := 'misaligned';
                detail := 'partitions with bounds off the grid: ' || v_mis;
                RETURN NEXT;
            END IF;

            SELECT r.* INTO v_run FROM kingres.timepart_run r
             WHERE r.table_oid = v_oid
               AND r.state <> 'running'
             ORDER BY r.run_id DESC LIMIT 1;
            IF FOUND AND v_run.state IN ('failed', 'partial') THEN
                schema_name := v_pol.schema_name; table_name := v_pol.table_name;
                problem := 'last_run_failed';
                detail := format('the last run (as of %s) ended %s%s', v_run.as_of,
                                 v_run.state, coalesce(': ' || v_run.error, ''));
                RETURN NEXT;
                -- Actions of that run that could not retire a partition: a view or
                -- a foreign key that needs it, a role that does not own it.
                SELECT string_agg(format('%I (%s)', a.partition_name, left(a.detail, 60)),
                                  '; ' ORDER BY a.seq)
                  INTO v_mis
                  FROM kingres.timepart_run_action a
                 WHERE a.run_id = v_run.run_id AND a.state = 'failed'
                   AND a.kind IN ('drop', 'detach');
                IF v_mis IS NOT NULL THEN
                    schema_name := v_pol.schema_name; table_name := v_pol.table_name;
                    problem := 'retire_blocked';
                    detail := 'partitions that could not be retired: ' || v_mis;
                    RETURN NEXT;
                END IF;
            END IF;
            -- Partitions that the last run could not convert: refused (a
            -- foreign key, an index, a trigger ...), failed (a lock that was
            -- not granted in time, a writer that kept the parent busy), or
            -- not tried because kingres_columnar is not installed.
            IF v_run.run_id IS NOT NULL THEN
                SELECT string_agg(format('%I (%s)', a.partition_name, left(a.detail, 80)),
                                  '; ' ORDER BY a.seq)
                  INTO v_mis
                  FROM kingres.timepart_run_action a
                 WHERE a.run_id = v_run.run_id AND a.kind = 'convert'
                   AND a.state IN ('failed', 'skipped');
                IF v_mis IS NOT NULL THEN
                    schema_name := v_pol.schema_name; table_name := v_pol.table_name;
                    problem := 'convert_blocked';
                    detail := 'partitions that could not be converted: ' || v_mis;
                    RETURN NEXT;
                END IF;
            END IF;
        EXCEPTION WHEN lock_not_available THEN
            schema_name := v_pol.schema_name; table_name := v_pol.table_name;
            problem := 'lock_timeout';
            detail := 'the partitions could not be read before the lock timeout';
            RETURN NEXT;
        WHEN OTHERS THEN
            schema_name := v_pol.schema_name; table_name := v_pol.table_name;
            problem := 'check_failed';
            detail := left(SQLSTATE || ': ' || SQLERRM, 200);
            RETURN NEXT;
        END;
    END LOOP;
END;
$$;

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
    -- A default partition is accepted: whether a range can be created is decided when it is created (timepart__default_gate).  A distributed table
    -- with a default partition is still refused.
    IF v_info.r_default IS NOT NULL AND (SELECT d.r_dist FROM kingres.timepart__dist(rel::oid) d) THEN
        RAISE EXCEPTION 'table %.% is a distributed table with a default partition "%"',
            quote_ident(v_info.r_schema), quote_ident(v_info.r_table),
            v_info.r_default
            USING ERRCODE = '0A000',
                  HINT = 'A distributed table with a default partition cannot have a policy; detach or drop the default partition, and create partitions far enough ahead instead.';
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
    v_los    timestamptz[];
    v_his    timestamptz[];
    v_g      record;
BEGIN
    PERFORM kingres.timepart__feature_guard();
    -- Reading the bounds of the partitions takes a lock on them, so the wait
    -- is bounded from the first statement on.
    PERFORM pg_catalog.set_config('lock_timeout', kingres.timepart__lock_timeout('create'), true);
    SELECT * INTO v_info FROM kingres.timepart__key_info(rel::oid);
    PERFORM kingres.timepart__require_owner(
        current_user, v_info.r_owner_oid,
        format('%I.%I', v_info.r_schema, v_info.r_table));
    -- A default partition is accepted: each partition is created behind the gate (timepart__default_gate).  A distributed table with a default
    -- partition is still refused.
    IF v_info.r_default IS NOT NULL AND (SELECT d.r_dist FROM kingres.timepart__dist(rel::oid) d) THEN
        RAISE EXCEPTION 'table %.% is a distributed table with a default partition "%"',
            quote_ident(v_info.r_schema), quote_ident(v_info.r_table),
            v_info.r_default
            USING ERRCODE = '0A000',
                  HINT = 'A distributed table with a default partition cannot be given partitions here; detach or drop the default partition, and create partitions far enough ahead instead.';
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
    -- A hole that the partitions made here would leave (a partition off the grid overlaps a cell): a warning, the call goes on.
    SELECT coalesce(array_agg(c.lo ORDER BY c.lo), '{}'), coalesce(array_agg(c.hi ORDER BY c.lo), '{}')
      INTO v_los, v_his
      FROM kingres.timepart__create_rows(rel::oid, partition_every, v_tz, v_first, v_last) c;
    SELECT g.* INTO v_g
      FROM kingres.timepart__first_gap(
               rel::oid, kingres.timepart__eff(start_from, v_info.r_keytype, timezone),
               kingres.timepart__eff(end_at, v_info.r_keytype, timezone), v_los, v_his) g;
    IF FOUND THEN
        RAISE WARNING 'table %.% would have no partition for % to %: a partition that is not on the grid of this call overlaps a range',
            quote_ident(v_info.r_schema), quote_ident(v_info.r_table),
            to_char(v_g.gap_from AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'),
            to_char(v_g.gap_to AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')
            USING HINT = 'Use a time zone and an interval whose grid matches the existing bounds, or make the partition for the range by hand.';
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

-- ---------------------------------------------------------------------------
-- The setting of the default partition (documented in the README): kingres_timepart.default_scan_max_mb, integer 0 to 1048576, default 0.
-- It is a plain custom setting (per session, role, database or server) and is read with timepart__setting_int; there is nothing to create for it.
-- ---------------------------------------------------------------------------
