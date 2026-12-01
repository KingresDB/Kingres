// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

// DangerousRolesSQL says whether a role ($2, the current role when null) has an attribute or a membership that gives the operating system's file system or programs
// or the rights of a superuser (CP-05): the role itself has the SUPERUSER, REPLICATION or BYPASSRLS attribute; or a role that it is a member of has one of them,
// directly or through other roles, by any membership (a bare ADMIN option on a membership lets its holder grant himself the role, so no edge is left out and a
// cycle is no loop); or it is a member, with the INHERIT or the SET option and through any number of roles, of a predefined role in $1 (a bare ADMIN membership
// there does not count: it cannot use the role, and counting it locked out the administrator that created a role that was later given a predefined role in SQL).
// Used by package ops (the workbench, the imports, the memberships the API grants) and by ReconcileAdminOption (no administration grant for such a role).
// $1 is DangerousPredefinedRoles.
const DangerousRolesSQL = `
WITH RECURSIVE me AS (SELECT oid, rolsuper, rolreplication, rolbypassrls FROM pg_catalog.pg_roles WHERE rolname = coalesce($2::text, current_user)),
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
