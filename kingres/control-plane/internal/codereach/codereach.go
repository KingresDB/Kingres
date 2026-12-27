// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package codereach is the walk over pg_depend that finds the code behind a catalog object: the functions, operators, operator classes and types that an expression,
// a column type or an index reaches. PostgreSQL records no dependency on an object that it pins (every builtin one).
package codereach

import "strings"

// CTE is the recursive part of a WITH RECURSIVE clause: "reach(classid, objid) AS (...)", which starts at the rows of a CTE named seed(classid, objid). skipRel, when
// it is not empty, is an SQL expression of the oid of a relation that the walk does not enter: the table that the walked object belongs to.
func CTE(skipRel string) string {
	skip := ""
	if skipRel != "" {
		skip = " AND NOT (d.refclassid = 'pg_catalog.pg_class'::pg_catalog.regclass AND d.refobjid = " + skipRel + ")"
	}
	return strings.Replace(cte, "/*skip*/", skip, 1)
}

const cte = `reach(classid, objid) AS (
    SELECT classid, objid FROM seed
  UNION
    SELECT x.classid, x.objid FROM reach r CROSS JOIN LATERAL (
        SELECT d.refclassid, d.refobjid FROM pg_catalog.pg_depend d
         WHERE d.classid = r.classid AND d.objid = r.objid AND d.deptype <> 'e' AND d.refclassid <> 'pg_catalog.pg_extension'::pg_catalog.regclass/*skip*/
        UNION ALL
        SELECT 'pg_catalog.pg_constraint'::pg_catalog.regclass::pg_catalog.oid, c.oid FROM pg_catalog.pg_constraint c
         WHERE r.classid = 'pg_catalog.pg_type'::pg_catalog.regclass::pg_catalog.oid AND c.contypid = r.objid
        -- A composite type has no dependency record on the class row that holds its attributes: the row is reached here, and its attributes then lead to their types.
        UNION ALL
        SELECT 'pg_catalog.pg_class'::pg_catalog.regclass::pg_catalog.oid, ty.typrelid FROM pg_catalog.pg_type ty
         WHERE r.classid = 'pg_catalog.pg_type'::pg_catalog.regclass::pg_catalog.oid AND ty.oid = r.objid AND ty.typtype = 'c' AND ty.typrelid <> 0
        -- An array reaches its element; a range reaches its subtype, its operator class and its canonical and difference functions; a multirange reaches its range.
        UNION ALL
        SELECT 'pg_catalog.pg_type'::pg_catalog.regclass::pg_catalog.oid, ty.typelem FROM pg_catalog.pg_type ty
         WHERE r.classid = 'pg_catalog.pg_type'::pg_catalog.regclass::pg_catalog.oid AND ty.oid = r.objid AND ty.typelem <> 0
        UNION ALL
        SELECT 'pg_catalog.pg_type'::pg_catalog.regclass::pg_catalog.oid, g.rngsubtype FROM pg_catalog.pg_range g
         WHERE r.classid = 'pg_catalog.pg_type'::pg_catalog.regclass::pg_catalog.oid AND g.rngtypid = r.objid
        UNION ALL
        SELECT 'pg_catalog.pg_type'::pg_catalog.regclass::pg_catalog.oid, g.rngtypid FROM pg_catalog.pg_range g
         WHERE r.classid = 'pg_catalog.pg_type'::pg_catalog.regclass::pg_catalog.oid AND g.rngmultitypid = r.objid
        UNION ALL
        SELECT 'pg_catalog.pg_opclass'::pg_catalog.regclass::pg_catalog.oid, g.rngsubopc FROM pg_catalog.pg_range g
         WHERE r.classid = 'pg_catalog.pg_type'::pg_catalog.regclass::pg_catalog.oid AND g.rngtypid = r.objid
        UNION ALL
        SELECT 'pg_catalog.pg_proc'::pg_catalog.regclass::pg_catalog.oid, f.fn FROM pg_catalog.pg_range g CROSS JOIN LATERAL (VALUES (g.rngcanonical::pg_catalog.oid), (g.rngsubdiff::pg_catalog.oid)) f(fn)
         WHERE r.classid = 'pg_catalog.pg_type'::pg_catalog.regclass::pg_catalog.oid AND g.rngtypid = r.objid AND f.fn <> 0) x(classid, objid))`
