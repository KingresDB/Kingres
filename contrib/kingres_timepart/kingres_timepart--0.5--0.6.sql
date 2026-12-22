-- SPDX-License-Identifier: AGPL-3.0-only
-- Portions Copyright (c) 2026, RooyeKhat Media Co
--
-- kingres_timepart--0.5--0.6.sql
--
-- Upgrade of kingres_timepart from 0.5 to 0.6.  Version 0.6 is new in release 0.6.0.
--
-- Release 0.6.0 (found by an outside QA report, 2026-12):
--   * A plain pg_dump of a whole database by an administrator of the cluster (the role root_admin, a member of the cluster role kingres_admin, not a
--     superuser, not a member of pg_read_all_data) stopped with "failed to get data for sequence timepart_run_data_run_id_seq".  The three base tables
--     of the extension and the sequence behind run_id are extension configuration (pg_extension_config_dump), so pg_dump reads them, and nothing but the
--     extension owner could.  Now SELECT on those four objects is granted to the cluster role kingres_admin, when that role exists in the cluster (the
--     control plane makes it before any database).  Nothing else changes: no other role gets a privilege, and the views, the functions and the write
--     privileges are as they were.  A cluster without a role of that name is left as it was (a role of that name that is made later does not get the
--     privilege; grant it by hand, README "Dump, restore, rename, drop").
-- The result is the catalog that kingres_timepart--0.6.sql makes (the regression test "upgrade" compares the two).

\echo Use "ALTER EXTENSION kingres_timepart UPDATE TO '0.6'" to load this file. \quit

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

-- Let the administrators of the cluster read the configuration that pg_dump reads.  The role is looked up by name and only when it exists, so a plain
-- PostgreSQL cluster (the regression tests, a development server) is left as it was.  SELECT only: the sequence is read by pg_dump (SELECT on the
-- sequence is enough), the tables are read by COPY.  The grant is made while the script runs, so it is part of the initial privileges of the extension
-- and a dump does not repeat it.
DO $kgadm$
DECLARE
    v_seq pg_catalog.text;
BEGIN
    IF EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname OPERATOR(pg_catalog.=) 'kingres_admin') THEN
        GRANT SELECT ON kingres.timepart_policy_data, kingres.timepart_run_data, kingres.timepart_run_action_data TO kingres_admin;
        v_seq := pg_catalog.pg_get_serial_sequence('kingres.timepart_run_data', 'run_id');
        EXECUTE pg_catalog.format('GRANT SELECT ON SEQUENCE %s TO kingres_admin', v_seq);
    END IF;
END
$kgadm$;
