// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

// Two questions are asked about a role that is dangerous (CP-05: a role that has the rights of a superuser or reaches the server's files or programs), and they
// follow different memberships.
//
// DangerousActorSQL asks it of a role that SITS in a session (the signed-in role of the query workbench, the importer of a database or a table): $2 is its name (the
// current role when null), $1 is DangerousPredefinedRoles. The role is dangerous when it has the SUPERUSER, REPLICATION or BYPASSRLS attribute, or when a role that
// it can become or whose rights it inherits has one of them or is one of the predefined roles in $1: the walk goes upward through any number of roles over the
// memberships that have the INHERIT or the SET option. A membership with neither (the bare ADMIN option that PostgreSQL 16 and later give the creator of a role, and
// the one that createRole gives kingres_admin) cannot be used by the session and does not count: counting it would lock every administrator out of the workbench and
// the imports as soon as one role below it was made REPLICATION.
const DangerousActorSQL = `
WITH RECURSIVE me AS (SELECT oid, rolsuper, rolreplication, rolbypassrls FROM pg_catalog.pg_roles WHERE rolname = coalesce($2::text, current_user)),
m(roleid) AS (
    SELECT a.roleid FROM pg_catalog.pg_auth_members a WHERE a.member = (SELECT oid FROM me) AND (a.inherit_option OR a.set_option)
  UNION
    SELECT a.roleid FROM pg_catalog.pg_auth_members a JOIN m ON a.member = m.roleid WHERE a.inherit_option OR a.set_option)
SELECT (SELECT rolsuper OR rolreplication OR rolbypassrls FROM me)
    OR EXISTS (SELECT 1 FROM pg_catalog.pg_roles r WHERE r.oid IN (SELECT roleid FROM m) AND (r.rolsuper OR r.rolreplication OR r.rolbypassrls OR r.rolname = ANY($1)))`

// DangerousTargetSQL asks it of a role that is HANDED OUT or administered ($2 is its name, $1 is DangerousPredefinedRoles): a membership that the API is asked to grant
// (refuseDangerousTarget), the give-back of the administration grant (ReconcileAdminOption). Whoever holds a membership with the ADMIN option can grant himself the
// role, so every edge counts here, bare ADMIN ones too (a cycle is no loop): the role is dangerous when it, or any role reachable upward from it, has the SUPERUSER,
// REPLICATION or BYPASSRLS attribute, or when it can use (INHERIT or SET) a predefined role of $1. The walk starts at the target, so the edges that kingres_admin has
// to the roles below it are not on it.
const DangerousTargetSQL = `
WITH RECURSIVE me AS (SELECT oid, rolsuper, rolreplication, rolbypassrls FROM pg_catalog.pg_roles WHERE rolname = $2::text),
m(roleid) AS (
    SELECT a.roleid FROM pg_catalog.pg_auth_members a WHERE a.member = (SELECT oid FROM me) AND (a.inherit_option OR a.set_option)
  UNION
    SELECT a.roleid FROM pg_catalog.pg_auth_members a JOIN m ON a.member = m.roleid WHERE a.inherit_option OR a.set_option),
up(roleid) AS (
    SELECT a.roleid FROM pg_catalog.pg_auth_members a WHERE a.member = (SELECT oid FROM me)
  UNION
    SELECT a.roleid FROM pg_catalog.pg_auth_members a JOIN up ON a.member = up.roleid)
SELECT (SELECT rolsuper OR rolreplication OR rolbypassrls FROM me)
    OR EXISTS (SELECT 1 FROM pg_catalog.pg_roles r WHERE r.oid IN (SELECT roleid FROM up) AND (r.rolsuper OR r.rolreplication OR r.rolbypassrls))
    OR EXISTS (SELECT 1 FROM pg_catalog.pg_roles r WHERE r.oid IN (SELECT roleid FROM m) AND r.rolname = ANY($1))`

// DangerousPredefinedRoles are the predefined roles that no cluster API grants and whose members the workbench refuses.
var DangerousPredefinedRoles = []string{"pg_execute_server_program", "pg_read_server_files", "pg_write_server_files", "pg_read_server_logs"}
