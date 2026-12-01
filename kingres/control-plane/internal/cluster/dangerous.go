// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

// DangerousRolesSQL says whether a role ($2, the current role when null) has an attribute or a membership that gives the operating system's file system or programs
// (CP-05): see the use in package ops (the workbench, the imports, the memberships the API grants) and in ReconcileAdminOption (no administration grant is made for such a
// role). $1 is DangerousPredefinedRoles.
const DangerousRolesSQL = `
WITH RECURSIVE me AS (SELECT oid, rolsuper, rolreplication, rolbypassrls FROM pg_catalog.pg_roles WHERE rolname = coalesce($2::text, current_user)),
m(roleid) AS (
    SELECT a.roleid FROM pg_catalog.pg_auth_members a WHERE a.member = (SELECT oid FROM me) AND (a.inherit_option OR a.set_option)
  UNION
    SELECT a.roleid FROM pg_catalog.pg_auth_members a JOIN m ON a.member = m.roleid WHERE a.inherit_option OR a.set_option)
SELECT (SELECT rolsuper OR rolreplication OR rolbypassrls FROM me)
    OR EXISTS (SELECT 1 FROM pg_catalog.pg_roles r WHERE r.oid IN (SELECT roleid FROM m) AND r.rolname = ANY($1))`

// DangerousPredefinedRoles are the predefined roles that no cluster API grants and whose members the workbench refuses.
var DangerousPredefinedRoles = []string{"pg_execute_server_program", "pg_read_server_files", "pg_write_server_files", "pg_read_server_logs"}
