// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import com.fasterxml.jackson.databind.node.ArrayNode;
import com.fasterxml.jackson.databind.node.ObjectNode;
import java.sql.Connection;
import java.sql.PreparedStatement;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.util.ArrayList;
import java.util.List;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/**
 * The catalog and the writers of the cutover for SQL Server, Oracle and Db2 (the MySQL and MariaDB reads are in {@link CutoverReads}). Read-only
 * catalog and monitor queries; what a query cannot read (a missing privilege, a view the edition lacks) is left out of the answer and said in
 * {@code detail}, never guessed (design section 6, X17 and X18).
 */
final class CutoverCatalog {
    private CutoverCatalog() {}

    private static List<String[]> rows(Connection c, String sql, String... params) throws SQLException {
        List<String[]> out = new ArrayList<>();
        try (PreparedStatement ps = c.prepareStatement(sql)) {
            for (int i = 0; i < params.length; i++) {
                ps.setString(i + 1, params[i]);
            }
            try (ResultSet rs = ps.executeQuery()) {
                int n = rs.getMetaData().getColumnCount();
                while (rs.next()) {
                    String[] r = new String[n];
                    for (int i = 0; i < n; i++) {
                        r[i] = rs.getString(i + 1);
                    }
                    out.add(r);
                }
            }
        }
        return out;
    }

    /** Words for the actions of a foreign key as the cluster side wants them: CASCADE, SET NULL, SET DEFAULT, RESTRICT, NO ACTION. */
    private static String action(String s) {
        if (s == null) {
            return "NO ACTION";
        }
        String t = s.trim().replace('_', ' ').toUpperCase(java.util.Locale.ROOT);
        switch (t) {
            case "A":
                return "NO ACTION";
            case "C":
                return "CASCADE";
            case "N":
                return "SET NULL";
            case "R":
                return "RESTRICT";
            default:
                return t;
        }
    }

    private static void fk(ArrayNode fks, String name, String table, List<String> cols, String refTable, List<String> refCols, String onDelete, String onUpdate, boolean enforced) {
        ObjectNode f = fks.addObject();
        f.put("name", name);
        f.put("table", table);
        ArrayNode a = f.putArray("columns");
        cols.forEach(a::add);
        f.put("refTable", refTable);
        ArrayNode b = f.putArray("refColumns");
        refCols.forEach(b::add);
        f.put("onDelete", action(onDelete));
        f.put("onUpdate", action(onUpdate));
        f.put("enforced", enforced);
    }

    private static void seq(ArrayNode seqs, String name, String table, String column, String kind, String last, String next, long increment, boolean cycle, String type) {
        ObjectNode q = seqs.addObject();
        q.put("name", name);
        q.put("table", table);
        q.put("column", column);
        q.put("kind", kind);
        if (last == null) {
            q.putNull("lastValue");
        } else {
            q.put("lastValue", last);
        }
        if (next == null) {
            q.putNull("nextValue");
        } else {
            q.put("nextValue", next);
        }
        q.put("increment", increment);
        q.put("cycle", cycle);
        q.put("columnType", type == null ? "" : type);
    }

    /** A column default as the catalog gives it: untrusted text, which the control plane reads and writes again. */
    static void def(ArrayNode defs, String table, String column, String expression, boolean literal) {
        ObjectNode d = defs.addObject();
        d.put("table", table);
        d.put("column", column);
        d.put("expression", expression);
        d.put("literal", literal);
    }

    /** A name as a source catalog writes it: [bracketed], "quoted", `backquoted` or bare (any letter). */
    private static final String IDENT = "(?:\\[(?:[^\\]]|\\]\\])+\\]|\"(?:[^\"]|\"\")+\"|`(?:[^`]|``)+`|[\\p{L}\\p{N}_$#@]+)";
    private static final Pattern BARE_NEXT = Pattern.compile("(?i)^[\\s(]*(?:NEXT\\s+VALUE\\s+FOR\\s+" + IDENT + "(?:\\s*\\.\\s*" + IDENT + "){0,2}|" + IDENT + "(?:\\s*\\.\\s*" + IDENT
        + ")?\\s*\\.\\s*\"?NEXTVAL\"?|nextval\\s*\\(\\s*" + IDENT + "(?:\\s*\\.\\s*" + IDENT + ")?\\s*\\))[\\s)]*$");

    /** The name inside its quotes; a bare name of Oracle and Db2 is folded to upper case. */
    static String unquoted(String name, boolean fold) {
        char q = name.isEmpty() ? ' ' : name.charAt(0);
        if (q == '[') {
            return name.substring(1, name.length() - 1).replace("]]", "]");
        }
        if (q == '"' || q == '`') {
            return name.substring(1, name.length() - 1).replace("" + q + q, "" + q);
        }
        return fold ? name.toUpperCase(java.util.Locale.ROOT) : name;
    }
    private static final Pattern ANY_NEXT = Pattern.compile("(?i)NEXT\\s+VALUE\\s+FOR|\\.\\s*\"?NEXTVAL\\b|\\bnextval\\s*\\(");

    /** Whether a default draws from a sequence inside a larger expression: neither the sequence nor the default is carried, the column is listed. */
    static boolean sequenceInsideExpression(String definition) {
        return ANY_NEXT.matcher(definition).find() && !BARE_NEXT.matcher(definition).matches();
    }

    private static final Pattern MS_QUOTED = Pattern.compile("^N?'([^']*)'$");
    private static final Pattern MS_UNAMBIGUOUS = Pattern.compile("^(\\d{4})(\\d{2})(\\d{2})$|^(\\d{4}-\\d{2}-\\d{2})T(\\d{2}:\\d{2}):(\\d{2})(\\.0{1,3})?$");

    /**
     * A text default of a datetime or smalldatetime column. Its reading depends on the language and DATEFORMAT of the session that inserts, except for yyyymmdd and the
     * ISO form with T: those are written as yyyy-mm-dd[ hh:mm:ss] and every other text gives null. A definition that is not a text is returned as it is.
     */
    static String msDatetimeDefault(String definition, boolean small) {
        String e = definition.trim();
        while (e.length() > 1 && e.startsWith("(") && e.endsWith(")")) {
            e = e.substring(1, e.length() - 1).trim();
        }
        Matcher q = MS_QUOTED.matcher(e);
        if (!q.matches()) {
            return e.contains("'") ? null : definition;
        }
        Matcher m = MS_UNAMBIGUOUS.matcher(q.group(1));
        if (!m.matches()) {
            return null;
        }
        if (m.group(1) != null) {
            return "('" + m.group(1) + "-" + m.group(2) + "-" + m.group(3) + "')";
        }
        if (small && !"00".equals(m.group(6))) {
            return null; // smalldatetime rounds to the minute
        }
        return "('" + m.group(4) + " " + m.group(5) + ":" + m.group(6) + "')";
    }

    /** The defaults and the computed columns of a SQL Server table (a default that only draws from a sequence is read as a sequence). */
    private static void sqlserverDefaults(Connection c, String t, String s, String n, String obj, ArrayNode defs, ArrayNode nc) {
        try {
            for (String[] r : rows(c, "SELECT col.name, dc.definition, TYPE_NAME(col.system_type_id) FROM sys.default_constraints dc JOIN sys.columns col ON col.object_id = dc.parent_object_id AND col.column_id = dc.parent_column_id "
                + "WHERE dc.parent_object_id = " + obj + " ORDER BY col.column_id", s, n)) {
                if (r[1] == null) { // without VIEW DEFINITION the definition is NULL
                    nc.add(t + ": default of column " + r[0] + " not read (the connector user needs VIEW DEFINITION)");
                } else if (ANY_NEXT.matcher(r[1]).find()) {
                    if (sequenceInsideExpression(r[1])) {
                        nc.add(t + ": default of column " + r[0] + ": it draws from a sequence inside a larger expression");
                    }
                } else if ("datetime".equals(r[2]) || "smalldatetime".equals(r[2])) {
                    String d = msDatetimeDefault(r[1], "smalldatetime".equals(r[2]));
                    if (d == null) {
                        nc.add(t + ": default of column " + r[0] + ": how the source reads its text depends on the session's language and DATEFORMAT");
                    } else {
                        def(defs, t, r[0], d, false);
                    }
                } else {
                    def(defs, t, r[0], r[1], false);
                }
            }
            // a default object bound with sp_bindefault is not a constraint of the table
            for (String[] r : rows(c, "SELECT col.name FROM sys.columns col WHERE col.object_id = " + obj + " AND col.default_object_id <> 0 "
                + "AND NOT EXISTS (SELECT 1 FROM sys.default_constraints dc WHERE dc.object_id = col.default_object_id) ORDER BY col.column_id", s, n)) {
                nc.add(t + ": default of column " + r[0] + ": a default object bound with sp_bindefault is not read");
            }
            for (String[] r : rows(c, "SELECT name FROM sys.computed_columns WHERE object_id = " + obj + " ORDER BY column_id", s, n)) {
                nc.add(t + ": generated expression of column " + r[0] + " (the target column is an ordinary column)");
            }
        } catch (SQLException e) {
            nc.add(t + ": column defaults could not be read");
        }
    }

    /** The defaults and the virtual columns of an Oracle table. An identity column's default is its own sequence, which the sequences carry. */
    private static void oracleDefaults(Connection c, String t, String s, String n, List<String> identity, ArrayNode defs, ArrayNode nc) {
        try {
            for (String[] r : rows(c, "SELECT column_name, data_default, virtual_column FROM all_tab_cols WHERE owner = ? AND table_name = ? AND hidden_column = 'NO' ORDER BY column_id", s, n)) {
                if ("YES".equals(r[2])) {
                    nc.add(t + ": generated expression of column " + r[0] + " (the target column is an ordinary column)");
                } else if (r[1] != null && !identity.contains(r[0])) {
                    if (!ANY_NEXT.matcher(r[1]).find()) {
                        def(defs, t, r[0], r[1].trim(), false);
                    } else if (sequenceInsideExpression(r[1].trim())) {
                        nc.add(t + ": default of column " + r[0] + ": it draws from a sequence inside a larger expression");
                    } else if (!ORA_NEXT.matcher(r[1]).find()) {
                        def(defs, t, r[0], r[1].trim(), false); // a sequence named without its owner is not read as a sequence: the plan lists the default
                    }
                }
            }
        } catch (SQLException e) {
            nc.add(t + ": column defaults could not be read");
        }
        try {
            for (String[] r : rows(c, "SELECT column_name FROM all_tab_cols WHERE owner = ? AND table_name = ? AND default_on_null = 'YES' ORDER BY column_id", s, n)) {
                if (!identity.contains(r[0])) {
                    nc.add(t + ": ON NULL of the default of column " + r[0] + " (on the target an explicit NULL is not replaced by the default)");
                }
            }
        } catch (SQLException e) {
            nc.add(t + ": DEFAULT ON NULL of the columns could not be read");
        }
    }

    /** The defaults and the generated columns of a Db2 table. */
    private static void db2Defaults(Connection c, String t, String s, String n, ArrayNode defs, ArrayNode nc) {
        try {
            for (String[] r : rows(c, "SELECT COLNAME, \"DEFAULT\", GENERATED, IDENTITY FROM SYSCAT.COLUMNS WHERE TABSCHEMA = ? AND TABNAME = ? ORDER BY COLNO", s, n)) {
                if ("Y".equals(r[3])) {
                    continue;
                }
                if (r[2] != null && !r[2].trim().isEmpty()) {
                    nc.add(t + ": generated expression of column " + r[0] + " (the target column is an ordinary column)");
                } else if (r[1] != null) {
                    def(defs, t, r[0], r[1].trim(), false);
                }
            }
        } catch (SQLException e) {
            nc.add(t + ": column defaults could not be read");
        }
    }

    private static long num(String s, long dflt) {
        try {
            return s == null ? dflt : Long.parseLong(s.trim());
        } catch (NumberFormatException e) {
            return dflt;
        }
    }

    /** One catalog frame for the tables ("schema.name"). */
    static ObjectNode catalog(String kind, Connection c, long id, List<String> tables) throws SQLException {
        ObjectNode o = Frames.JSON.createObjectNode();
        o.put("t", "catalog");
        o.put("id", id);
        ArrayNode fks = o.putArray("foreignKeys");
        ArrayNode seqs = o.putArray("sequences");
        ObjectNode sizes = o.putObject("sizes");
        ArrayNode nc = o.putArray("notCarried");
        ArrayNode defs = o.putArray("defaults");
        ObjectNode detail = Frames.JSON.createObjectNode();
        for (String t : tables) {
            String[] sp = t.split("\\.");
            String s = sp[sp.length - 2];
            String n = sp[sp.length - 1];
            switch (kind) {
                case "sqlserver":
                    sqlserver(c, t, s, n, fks, seqs, sizes, nc, detail);
                    sqlserverDefaults(c, t, s, n, "OBJECT_ID(QUOTENAME(?) + N'.' + QUOTENAME(?))", defs, nc);
                    break;
                case "oracle":
                    oracle(c, t, s, n, fks, seqs, sizes, nc, detail);
                    oracleDefaults(c, t, s, n, oracleIdentity(c, s, n), defs, nc);
                    break;
                case "db2":
                    db2(c, t, s, n, fks, seqs, sizes, nc, detail);
                    db2Defaults(c, t, s, n, defs, nc);
                    break;
                default:
                    throw new IllegalArgumentException("kind");
            }
        }
        if (detail.size() > 0) {
            o.set("detail", detail);
        }
        return o;
    }

    // ------------------------------------------------------------------------------------------ SQL Server

    static final Pattern MS_NEXT = Pattern.compile("NEXT\\s+VALUE\\s+FOR\\s+(" + IDENT + ")\\s*\\.\\s*(" + IDENT + ")", Pattern.CASE_INSENSITIVE);

    private static void sqlserver(Connection c, String t, String s, String n, ArrayNode fks, ArrayNode seqs, ObjectNode sizes, ArrayNode nc, ObjectNode detail) throws SQLException {
        String obj = "OBJECT_ID(QUOTENAME(?) + N'.' + QUOTENAME(?))";
        String curName = null;
        List<String> cols = new ArrayList<>(), refCols = new ArrayList<>();
        String[] cur = null;
        for (String[] r : rows(c, "SELECT fk.name, fk.is_disabled, fk.is_not_trusted, fk.delete_referential_action_desc, fk.update_referential_action_desc, "
            + "SCHEMA_NAME(rt.schema_id) + N'.' + rt.name, pc.name, rc.name FROM sys.foreign_keys fk "
            + "JOIN sys.foreign_key_columns fkc ON fkc.constraint_object_id = fk.object_id "
            + "JOIN sys.columns pc ON pc.object_id = fkc.parent_object_id AND pc.column_id = fkc.parent_column_id "
            + "JOIN sys.tables rt ON rt.object_id = fk.referenced_object_id "
            + "JOIN sys.columns rc ON rc.object_id = fkc.referenced_object_id AND rc.column_id = fkc.referenced_column_id "
            + "WHERE fk.parent_object_id = " + obj + " ORDER BY fk.name, fkc.constraint_column_id", s, n)) {
            if (curName != null && !curName.equals(r[0])) {
                fk(fks, cur[0], t, cols, cur[5], refCols, cur[3], cur[4], "0".equals(cur[1]) && "0".equals(cur[2]));
                cols = new ArrayList<>();
                refCols = new ArrayList<>();
            }
            curName = r[0];
            cur = r;
            cols.add(r[6]);
            refCols.add(r[7]);
        }
        if (curName != null) {
            fk(fks, cur[0], t, cols, cur[5], refCols, cur[3], cur[4], "0".equals(cur[1]) && "0".equals(cur[2]));
        }
        List<String> identity = new ArrayList<>();
        for (String[] r : rows(c, "SELECT ic.name, CAST(ic.last_value AS varchar(40)), CAST(IDENT_CURRENT(QUOTENAME(?) + N'.' + QUOTENAME(?)) AS varchar(40)), CAST(ic.increment_value AS bigint), "
            + "ty.name + CASE WHEN ty.name IN (N'decimal', N'numeric') THEN N'(' + CAST(ic.precision AS varchar(5)) + N',' + CAST(ic.scale AS varchar(5)) + N')' ELSE N'' END "
            + "FROM sys.identity_columns ic JOIN sys.types ty ON ty.user_type_id = ic.user_type_id WHERE ic.object_id = " + obj, s, n, s, n)) {
            identity.add(r[0]);
            // IDENT_CURRENT is the seed for a table that never had a row: last_value is NULL then
            seq(seqs, t + "." + r[0], t, r[0], "identity", r[1] == null ? null : r[2], null, num(r[3], 1), false, r[4]);
        }
        try {
            for (String[] r : rows(c, "SELECT col.name, dc.definition, ty.name FROM sys.default_constraints dc JOIN sys.columns col ON col.object_id = dc.parent_object_id AND col.column_id = dc.parent_column_id "
                + "JOIN sys.types ty ON ty.user_type_id = col.user_type_id WHERE dc.parent_object_id = " + obj + "", s, n)) {
                if (r[1] == null) { // without VIEW DEFINITION the definition is NULL
                    detail.put("defaults:" + t, "the definition of a default is not visible to the connector user: grant VIEW DEFINITION to find the sequences that columns use");
                    continue;
                }
                Matcher m = MS_NEXT.matcher(r[1]);
                if (!r[1].toUpperCase(java.util.Locale.ROOT).contains("NEXT VALUE FOR") || sequenceInsideExpression(r[1])) {
                    continue; // a sequence inside a larger expression is not the column's: the default is listed as not carried
                }
                if (!m.find()) {
                    nc.add(t + ": default " + r[0] + " uses a sequence that was not read");
                    continue;
                }
                String sqSchema = unquoted(m.group(1), false), sqName = unquoted(m.group(2), false);
                List<String[]> q = rows(c, "SELECT CAST(current_value AS varchar(40)), CAST(increment AS bigint), is_cycling FROM sys.sequences WHERE object_id = OBJECT_ID(QUOTENAME(?) + N'.' + QUOTENAME(?))", sqSchema, sqName);
                if (q.isEmpty()) {
                    nc.add(t + ": default " + r[0] + " uses a sequence that was not read");
                    continue;
                }
                seq(seqs, sqSchema + "." + sqName, t, r[0], "sequence", q.get(0)[0], null, num(q.get(0)[1], 1), "1".equals(q.get(0)[2]) || "true".equalsIgnoreCase(q.get(0)[2]), r[2]);
            }
        } catch (SQLException e) {
            detail.put("sequences:" + t, e.getMessage());
        }
        try {
            List<String[]> z = rows(c, "SELECT CAST(COALESCE(SUM(used_page_count), 0) * 8192 AS bigint) FROM sys.dm_db_partition_stats WHERE object_id = " + obj, s, n);
            sizes.put(t, num(z.get(0)[0], 0));
        } catch (SQLException e) {
            sizes.put(t, 0);
            detail.put("sizes", e.getMessage());
        }
        for (String[] r : rows(c, "SELECT name FROM sys.indexes WHERE object_id = " + obj + " AND is_primary_key = 0 AND type > 0 ORDER BY name", s, n)) {
            nc.add(t + ": index " + r[0]);
        }
        for (String[] r : rows(c, "SELECT name FROM sys.check_constraints WHERE parent_object_id = " + obj + " ORDER BY name", s, n)) {
            nc.add(t + ": constraint " + r[0]);
        }
        for (String[] r : rows(c, "SELECT name FROM sys.triggers WHERE parent_id = " + obj + " ORDER BY name", s, n)) {
            nc.add(t + ": trigger " + r[0]);
        }
    }

    static ObjectNode sqlserverWriters(Connection c, long id) throws SQLException {
        ObjectNode o = Frames.JSON.createObjectNode();
        o.put("t", "writers");
        o.put("id", id);
        ArrayNode ss = o.putArray("sessions");
        try {
            for (String[] r : rows(c, "SELECT s.login_name, COALESCE(NULLIF(s.program_name, N''), s.host_name, N''), CAST(dt.database_transaction_log_record_count AS varchar(20)), CAST(s.session_id AS varchar(10)) "
                + "FROM sys.dm_tran_database_transactions dt JOIN sys.dm_tran_session_transactions st ON st.transaction_id = dt.transaction_id "
                + "JOIN sys.dm_exec_sessions s ON s.session_id = st.session_id "
                + "WHERE dt.database_id = DB_ID() AND dt.database_transaction_log_record_count > 0 AND st.session_id <> @@SPID AND s.is_user_process = 1")) {
                ss.add(r[0] + " (" + r[1] + ", session " + r[3] + ", " + r[2] + " log records)");
            }
        } catch (SQLException e) {
            o.put("detail", "not readable (needs VIEW SERVER STATE): " + e.getMessage());
        }
        return o;
    }

    // ------------------------------------------------------------------------------------------ Oracle

    static final Pattern ORA_NEXT = Pattern.compile("(" + IDENT + ")\\s*\\.\\s*(" + IDENT + ")\\s*\\.\\s*\"?NEXTVAL", Pattern.CASE_INSENSITIVE);
    static final Pattern DB2_NEXT = Pattern.compile("SET\\s+\\w+\\.(" + IDENT + ")\\s*=\\s*NEXT(?:\\s+VALUE|VAL)\\s+FOR\\s+(?:(" + IDENT + ")\\s*\\.\\s*)?(" + IDENT + ")", Pattern.CASE_INSENSITIVE);

    private static List<String> oracleIdentity(Connection c, String s, String n) throws SQLException {
        List<String> out = new ArrayList<>();
        for (String[] r : rows(c, "SELECT column_name FROM all_tab_identity_cols WHERE owner = ? AND table_name = ?", s, n)) {
            out.add(r[0]);
        }
        return out;
    }

    private static void oracle(Connection c, String t, String s, String n, ArrayNode fks, ArrayNode seqs, ObjectNode sizes, ArrayNode nc, ObjectNode detail) throws SQLException {
        String curName = null;
        String[] cur = null;
        List<String> cols = new ArrayList<>(), refCols = new ArrayList<>();
        for (String[] r : rows(c, "SELECT c.constraint_name, c.status, c.delete_rule, p.owner || '.' || p.table_name, cc.column_name, pc.column_name "
            + "FROM all_constraints c JOIN all_cons_columns cc ON cc.owner = c.owner AND cc.constraint_name = c.constraint_name "
            + "JOIN all_constraints p ON p.owner = c.r_owner AND p.constraint_name = c.r_constraint_name "
            + "JOIN all_cons_columns pc ON pc.owner = p.owner AND pc.constraint_name = p.constraint_name AND pc.position = cc.position "
            + "WHERE c.constraint_type = 'R' AND c.owner = ? AND c.table_name = ? ORDER BY c.constraint_name, cc.position", s, n)) {
            if (curName != null && !curName.equals(r[0])) {
                fk(fks, cur[0], t, cols, cur[3], refCols, cur[2], "NO ACTION", "ENABLED".equals(cur[1]));
                cols = new ArrayList<>();
                refCols = new ArrayList<>();
            }
            curName = r[0];
            cur = r;
            cols.add(r[4]);
            refCols.add(r[5]);
        }
        if (curName != null) {
            fk(fks, cur[0], t, cols, cur[3], refCols, cur[2], "NO ACTION", "ENABLED".equals(cur[1]));
        }
        List<String> identity = new ArrayList<>();
        for (String[] r : rows(c, "SELECT i.column_name, sq.sequence_name, TO_CHAR(sq.last_number), sq.increment_by, sq.cycle_flag, tc.data_type FROM all_tab_identity_cols i "
            + "LEFT JOIN all_sequences sq ON sq.sequence_owner = i.owner AND sq.sequence_name = i.sequence_name "
            + "JOIN all_tab_columns tc ON tc.owner = i.owner AND tc.table_name = i.table_name AND tc.column_name = i.column_name WHERE i.owner = ? AND i.table_name = ?", s, n)) {
            identity.add(r[0]);
            if (r[2] == null) { // the sequence behind the identity column is not visible: ALL_SEQUENCES lists only the sequences the user may use
                nc.add(t + ": identity " + r[0] + " not read (the connector user needs SELECT ANY SEQUENCE)");
                detail.put("sequences:" + t, "the identity sequence is not visible to the connector user: grant SELECT ANY SEQUENCE");
                continue;
            }
            // LAST_NUMBER is the first number after the cached range: at or above anything handed out
            seq(seqs, s + "." + r[1], t, r[0], "identity", null, r[2], num(r[3], 1), "Y".equals(r[4]), r[5]);
        }
        for (String[] r : rows(c, "SELECT column_name, data_default, data_type FROM all_tab_columns WHERE owner = ? AND table_name = ? AND data_default IS NOT NULL", s, n)) {
            if (identity.contains(r[0]) || r[1] == null) {
                continue;
            }
            Matcher m = ORA_NEXT.matcher(r[1]);
            if (!m.find() || sequenceInsideExpression(r[1].trim())) {
                continue;
            }
            String sqOwner = unquoted(m.group(1), true), sqName = unquoted(m.group(2), true);
            List<String[]> q = rows(c, "SELECT TO_CHAR(last_number), increment_by, cycle_flag FROM all_sequences WHERE sequence_owner = ? AND sequence_name = ?", sqOwner, sqName);
            if (q.isEmpty()) {
                nc.add(t + ": default " + r[0] + " uses a sequence that was not read (the connector user needs SELECT ANY SEQUENCE)");
                continue;
            }
            seq(seqs, sqOwner + "." + sqName, t, r[0], "sequence", null, q.get(0)[0], num(q.get(0)[1], 1), "Y".equals(q.get(0)[2]), r[2]);
        }
        long size = 0;
        try {
            size = num(rows(c, "SELECT NVL(SUM(bytes), 0) FROM dba_segments WHERE owner = ? AND segment_name = ? AND segment_type LIKE 'TABLE%'", s, n).get(0)[0], 0);
        } catch (SQLException e) {
            try { // without the privilege: the optimiser statistics (an estimate)
                List<String[]> z = rows(c, "SELECT NVL(num_rows * avg_row_len, 0) FROM all_tables WHERE owner = ? AND table_name = ?", s, n);
                size = z.isEmpty() ? 0 : num(z.get(0)[0], 0);
                detail.put("sizes", "estimated from the optimiser statistics (no access to DBA_SEGMENTS)");
            } catch (SQLException e2) {
                detail.put("sizes", e2.getMessage());
            }
        }
        sizes.put(t, size);
        for (String[] r : rows(c, "SELECT index_name FROM all_indexes WHERE table_owner = ? AND table_name = ? AND index_type <> 'LOB' AND index_name NOT IN "
            + "(SELECT index_name FROM all_constraints WHERE owner = ? AND table_name = ? AND constraint_type = 'P' AND index_name IS NOT NULL) ORDER BY index_name", s, n, s, n)) {
            nc.add(t + ": index " + r[0]);
        }
        try {
            for (String[] r : rows(c, "SELECT constraint_name FROM all_constraints WHERE owner = ? AND table_name = ? AND constraint_type = 'C' "
                + "AND NOT REGEXP_LIKE(search_condition_vc, '^\"[^\"]+\" IS NOT NULL$') ORDER BY constraint_name", s, n)) {
                nc.add(t + ": constraint " + r[0]);
            }
        } catch (SQLException e) { // before 12.2 there is no SEARCH_CONDITION_VC: only the named ones are listed
            for (String[] r : rows(c, "SELECT constraint_name FROM all_constraints WHERE owner = ? AND table_name = ? AND constraint_type = 'C' AND generated = 'USER NAME' ORDER BY constraint_name", s, n)) {
                nc.add(t + ": constraint " + r[0]);
            }
        }
        List<String[]> trg;
        try { // ALL_TRIGGERS shows a user only the triggers of tables it has object privileges on (SELECT ANY TABLE is not enough): DBA_TRIGGERS needs SELECT_CATALOG_ROLE
            trg = rows(c, "SELECT trigger_name FROM dba_triggers WHERE table_owner = ? AND table_name = ? ORDER BY trigger_name", s, n);
        } catch (SQLException e) {
            trg = rows(c, "SELECT trigger_name FROM all_triggers WHERE table_owner = ? AND table_name = ? ORDER BY trigger_name", s, n);
            detail.put("triggers", "listed from ALL_TRIGGERS: a trigger is missing from the list unless the connector user has SELECT_CATALOG_ROLE");
        }
        for (String[] r : trg) {
            nc.add(t + ": trigger " + r[0]);
        }
    }

    static ObjectNode oracleWriters(Connection c, long id) throws SQLException {
        ObjectNode o = Frames.JSON.createObjectNode();
        o.put("t", "writers");
        o.put("id", id);
        ArrayNode ss = o.putArray("sessions");
        try {
            for (String[] r : rows(c, "SELECT NVL(s.username, '?'), NVL(NVL(s.program, s.machine), ''), TO_CHAR(t.used_urec), TO_CHAR(s.sid) FROM v$transaction t JOIN v$session s ON s.taddr = t.addr "
                + "WHERE t.used_urec > 0 AND s.sid <> TO_NUMBER(SYS_CONTEXT('USERENV', 'SID'))")) {
                ss.add(r[0] + " (" + r[1] + ", session " + r[3] + ", " + r[2] + " undo records)");
            }
        } catch (SQLException e) {
            o.put("detail", "not readable (needs SELECT on V$TRANSACTION and V$SESSION): " + e.getMessage());
        }
        return o;
    }

    // ------------------------------------------------------------------------------------------ Db2

    private static List<String> names(String s) {
        List<String> out = new ArrayList<>();
        if (s != null) {
            for (String p : s.trim().split("\\s+")) {
                if (!p.isEmpty()) {
                    out.add(p);
                }
            }
        }
        return out;
    }

    private static void db2(Connection c, String t, String s, String n, ArrayNode fks, ArrayNode seqs, ObjectNode sizes, ArrayNode nc, ObjectNode detail) throws SQLException {
        for (String[] r : rows(c, "SELECT r.CONSTNAME, TRIM(r.REFTABSCHEMA) || '.' || r.REFTABNAME, r.DELETERULE, r.UPDATERULE, COALESCE(k.ENFORCED, 'Y'), r.FK_COLNAMES, r.PK_COLNAMES FROM SYSCAT.REFERENCES r "
            + "LEFT JOIN SYSCAT.TABCONST k ON k.CONSTNAME = r.CONSTNAME AND k.TABSCHEMA = r.TABSCHEMA AND k.TABNAME = r.TABNAME WHERE r.TABSCHEMA = ? AND r.TABNAME = ? ORDER BY r.CONSTNAME", s, n)) {
            fk(fks, r[0], t, names(r[5]), r[1].replaceAll("\\s+", ""), names(r[6]), r[2], r[3], "Y".equals(r[4]));
        }
        for (String[] r : rows(c, "SELECT a.COLNAME, CAST(a.NEXTCACHEFIRSTVALUE AS VARCHAR(40)), a.INCREMENT, a.CYCLE, c.TYPENAME FROM SYSCAT.COLIDENTATTRIBUTES a "
            + "JOIN SYSCAT.COLUMNS c ON c.TABSCHEMA = a.TABSCHEMA AND c.TABNAME = a.TABNAME AND c.COLNAME = a.COLNAME WHERE a.TABSCHEMA = ? AND a.TABNAME = ?", s, n)) {
            seq(seqs, t + "." + r[0], t, r[0], "identity", null, r[1], num(r[2], 1), "Y".equals(r[3]), r[4]);
        }
        // Db2 LUW has no sequence as a column default (the syntax is refused, 11.5.9): a sequence feeds a column through a BEFORE INSERT trigger
        // (SET N.COL = NEXT VALUE FOR schema.seq), so the triggers of the table are read for that form
        try {
            for (String[] r : rows(c, "SELECT TRIGNAME, SUBSTR(TEXT, 1, 32000) FROM SYSCAT.TRIGGERS WHERE TABSCHEMA = ? AND TABNAME = ? AND TRIGTIME = 'B' ORDER BY TRIGNAME", s, n)) {
                Matcher m = DB2_NEXT.matcher(r[1] == null ? "" : r[1]);
                while (m.find()) {
                    String col = unquoted(m.group(1), true);
                    String sch = m.group(2) == null ? s : unquoted(m.group(2), true);
                    String sq = unquoted(m.group(3), true);
                    List<String[]> q = rows(c, "SELECT CAST(NEXTCACHEFIRSTVALUE AS VARCHAR(40)), INCREMENT, CYCLE FROM SYSCAT.SEQUENCES WHERE SEQSCHEMA = ? AND SEQNAME = ? AND SEQTYPE = 'S'", sch, sq);
                    List<String[]> ty = rows(c, "SELECT TYPENAME FROM SYSCAT.COLUMNS WHERE TABSCHEMA = ? AND TABNAME = ? AND COLNAME = ?", s, n, col);
                    if (q.isEmpty()) {
                        nc.add(t + ": trigger " + r[0] + " uses sequence " + sch + "." + sq + " that was not read");
                        continue;
                    }
                    seq(seqs, sch + "." + sq, t, col, "sequence", null, q.get(0)[0], num(q.get(0)[1], 1), "Y".equals(q.get(0)[2]), ty.isEmpty() ? null : ty.get(0)[0]);
                }
            }
        } catch (SQLException e) {
            detail.put("sequences:" + t, e.getMessage());
        }
        try {
            List<String[]> z = rows(c, "SELECT CAST((COALESCE(DATA_OBJECT_P_SIZE, 0) + COALESCE(INDEX_OBJECT_P_SIZE, 0)) * 1024 AS BIGINT) FROM TABLE(SYSPROC.ADMIN_GET_TAB_INFO(?, ?)) AS x", s, n);
            sizes.put(t, z.isEmpty() ? 0 : num(z.get(0)[0], 0));
        } catch (SQLException e) {
            sizes.put(t, 0);
            detail.put("sizes", e.getMessage());
        }
        for (String[] r : rows(c, "SELECT INDNAME FROM SYSCAT.INDEXES WHERE TABSCHEMA = ? AND TABNAME = ? AND UNIQUERULE <> 'P' ORDER BY INDNAME", s, n)) {
            nc.add(t + ": index " + r[0]);
        }
        for (String[] r : rows(c, "SELECT CONSTNAME FROM SYSCAT.CHECKS WHERE TABSCHEMA = ? AND TABNAME = ? AND TYPE = 'C' ORDER BY CONSTNAME", s, n)) {
            nc.add(t + ": constraint " + r[0]);
        }
        for (String[] r : rows(c, "SELECT TRIGNAME FROM SYSCAT.TRIGGERS WHERE TABSCHEMA = ? AND TABNAME = ? ORDER BY TRIGNAME", s, n)) {
            nc.add(t + ": trigger " + r[0]);
        }
    }

    /** The units of work of other applications that have written to the log; the capture's own and the connector's own (CLIENT_APPLNAME kingres-cdc, see Props.CONNECTOR_APPLICATION) are not writers of the source. */
    static final String DB2_WRITERS_SQL = "SELECT x.SESSION_AUTH_ID, COALESCE(x.APPLICATION_NAME, ''), CAST(u.APPLICATION_HANDLE AS VARCHAR(20)), CAST(u.UOW_LOG_SPACE_USED AS VARCHAR(20)) "
        + "FROM TABLE(MON_GET_UNIT_OF_WORK(NULL, -1)) AS u JOIN TABLE(MON_GET_CONNECTION(NULL, -1)) AS x ON x.APPLICATION_HANDLE = u.APPLICATION_HANDLE "
        + "WHERE u.UOW_LOG_SPACE_USED > 0 AND u.APPLICATION_HANDLE <> MON_GET_APPLICATION_HANDLE() AND UPPER(COALESCE(x.APPLICATION_NAME, '')) NOT LIKE 'ASN%' "
        + "AND UPPER(COALESCE(x.CLIENT_APPLNAME, '')) <> '" + Props.CONNECTOR_APPLICATION.toUpperCase(java.util.Locale.ROOT) + "'";

    static ObjectNode db2Writers(Connection c, long id) throws SQLException {
        ObjectNode o = Frames.JSON.createObjectNode();
        o.put("t", "writers");
        o.put("id", id);
        ArrayNode ss = o.putArray("sessions");
        try {
            // the capture's own connections write the change data tables all the time, and the connector's own (named kingres-cdc, Props.CONNECTOR_APPLICATION) writes the heartbeat row of the heartbeat table (P25-19): they are not writers of the source's tables
            for (String[] r : rows(c, DB2_WRITERS_SQL)) {
                ss.add(r[0].trim() + " (" + r[1] + ", application " + r[2] + ", " + r[3] + " bytes of log)");
            }
        } catch (SQLException e) {
            o.put("detail", "not readable (needs EXECUTE on MON_GET_UNIT_OF_WORK and MON_GET_CONNECTION): " + e.getMessage());
        }
        return o;
    }
}
