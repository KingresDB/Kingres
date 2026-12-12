// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.node.ArrayNode;
import com.fasterxml.jackson.databind.node.ObjectNode;
import java.io.IOException;
import java.sql.Connection;
import java.sql.PreparedStatement;
import java.sql.ResultSet;
import java.sql.ResultSetMetaData;
import java.sql.SQLException;
import java.sql.Statement;
import java.time.LocalDate;
import java.time.LocalDateTime;
import java.time.OffsetDateTime;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.List;
import java.util.Locale;
import java.util.regex.Pattern;

/**
 * The read-only questions of the cutover (design sections 4 and 6): the source's catalog (foreign keys, auto-increment counters,
 * sizes, what the cutover does not make), the sessions that hold an open write transaction, and the rows of one table in the
 * canonical text for the verification. Answers {@code catalog}, {@code writers}, {@code count} and {@code rows} to an Observe
 * request (the shapes are in the notes of the cluster side and in design section 28). Built for MySQL and MariaDB; the other kinds
 * answer an {@code error} frame with the code {@code cutover_reads_not_built} (said, never invented).
 */
final class CutoverReads {
    private static final Pattern IDENT = Pattern.compile("[A-Za-z0-9_$]{1,64}");
    private static final int ROWS_PER_FRAME = 1000;
    private static final int BYTES_PER_FRAME = 256 * 1024;

    private final Frames fr;
    private final String kind;

    CutoverReads(Frames fr, String kind) {
        this.fr = fr;
        this.kind = kind;
    }

    static boolean built(String kind) {
        return "mysql".equals(kind) || "mariadb".equals(kind);
    }

    private static String ident(String s) {
        if (!IDENT.matcher(s).matches()) {
            throw new IllegalArgumentException("identifier shape: " + s);
        }
        return "`" + s + "`";
    }

    private static String[] split(String table) {
        String[] sp = table.split("\\.");
        if (sp.length != 2) {
            throw new IllegalArgumentException("table needs a schema: " + table);
        }
        return sp;
    }

    // ------------------------------------------------------------------------------------------ catalog

    ObjectNode catalog(Connection c, long id, List<String> tables) throws SQLException {
        ObjectNode o = Frames.JSON.createObjectNode();
        o.put("t", "catalog");
        o.put("id", id);
        ArrayNode fks = o.putArray("foreignKeys");
        ArrayNode seqs = o.putArray("sequences");
        ObjectNode sizes = o.putObject("sizes");
        ArrayNode notCarried = o.putArray("notCarried");
        try (Statement s = c.createStatement()) {
            s.execute("SET SESSION information_schema_stats_expiry = 0"); // MySQL 8 caches AUTO_INCREMENT and the sizes for a day
        } catch (SQLException e) {
            // MariaDB has no such variable: its statistics are live
        }
        long incr = 1;
        try (Statement s = c.createStatement(); ResultSet rs = s.executeQuery("SELECT @@auto_increment_increment")) {
            if (rs.next()) {
                incr = rs.getLong(1);
            }
        }
        for (String t : tables) {
            String[] sp = split(t);
            // the foreign keys whose child is this table: one row per column, in order
            try (PreparedStatement ps = c.prepareStatement(
                "SELECT k.CONSTRAINT_NAME, k.COLUMN_NAME, k.REFERENCED_TABLE_SCHEMA, k.REFERENCED_TABLE_NAME, k.REFERENCED_COLUMN_NAME, r.DELETE_RULE, r.UPDATE_RULE "
                    + "FROM information_schema.KEY_COLUMN_USAGE k JOIN information_schema.REFERENTIAL_CONSTRAINTS r "
                    + "ON r.CONSTRAINT_SCHEMA = k.CONSTRAINT_SCHEMA AND r.CONSTRAINT_NAME = k.CONSTRAINT_NAME AND r.TABLE_NAME = k.TABLE_NAME "
                    + "WHERE k.TABLE_SCHEMA = ? AND k.TABLE_NAME = ? AND k.REFERENCED_TABLE_NAME IS NOT NULL ORDER BY k.CONSTRAINT_NAME, k.ORDINAL_POSITION")) {
                ps.setString(1, sp[0]);
                ps.setString(2, sp[1]);
                ObjectNode cur = null;
                String curName = null;
                try (ResultSet rs = ps.executeQuery()) {
                    while (rs.next()) {
                        String name = rs.getString(1);
                        if (!name.equals(curName)) {
                            cur = fks.addObject();
                            curName = name;
                            cur.put("name", name);
                            cur.put("table", t);
                            cur.putArray("columns");
                            cur.put("refTable", rs.getString(3) + "." + rs.getString(4));
                            cur.putArray("refColumns");
                            cur.put("onDelete", rs.getString(6));
                            cur.put("onUpdate", rs.getString(7));
                            cur.put("enforced", true);
                        }
                        ((ArrayNode) cur.get("columns")).add(rs.getString(2));
                        ((ArrayNode) cur.get("refColumns")).add(rs.getString(5));
                    }
                }
            }
            // the counter of an auto-increment column and the size
            String autoColumn = null;
            String autoType = null;
            try (PreparedStatement ps = c.prepareStatement("SELECT COLUMN_NAME, COLUMN_TYPE FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? AND EXTRA LIKE '%auto_increment%'")) {
                ps.setString(1, sp[0]);
                ps.setString(2, sp[1]);
                try (ResultSet rs = ps.executeQuery()) {
                    if (rs.next()) {
                        autoColumn = rs.getString(1);
                        autoType = rs.getString(2);
                    }
                }
            }
            try (PreparedStatement ps = c.prepareStatement("SELECT AUTO_INCREMENT, COALESCE(DATA_LENGTH, 0) + COALESCE(INDEX_LENGTH, 0) FROM information_schema.TABLES WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?")) {
                ps.setString(1, sp[0]);
                ps.setString(2, sp[1]);
                try (ResultSet rs = ps.executeQuery()) {
                    if (rs.next()) {
                        sizes.put(t, rs.getLong(2));
                        String next = rs.getString(1);
                        if (autoColumn != null) {
                            ObjectNode q = seqs.addObject();
                            q.put("name", t + "." + autoColumn);
                            q.put("table", t);
                            q.put("column", autoColumn);
                            q.put("kind", "autoIncrement");
                            q.putNull("lastValue");
                            if (next == null) {
                                q.putNull("nextValue");
                            } else {
                                q.put("nextValue", next);
                            }
                            q.put("increment", incr);
                            q.put("cycle", false);
                            q.put("columnType", autoType == null ? "" : autoType);
                        }
                    }
                }
            }
            // what the cutover does not make: indexes other than the primary key, triggers
            try (PreparedStatement ps = c.prepareStatement("SELECT DISTINCT INDEX_NAME FROM information_schema.STATISTICS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? AND INDEX_NAME <> 'PRIMARY' ORDER BY 1")) {
                ps.setString(1, sp[0]);
                ps.setString(2, sp[1]);
                try (ResultSet rs = ps.executeQuery()) {
                    while (rs.next()) {
                        notCarried.add(t + ": index " + rs.getString(1));
                    }
                }
            }
            try (PreparedStatement ps = c.prepareStatement("SELECT TRIGGER_NAME FROM information_schema.TRIGGERS WHERE EVENT_OBJECT_SCHEMA = ? AND EVENT_OBJECT_TABLE = ? ORDER BY 1")) {
                ps.setString(1, sp[0]);
                ps.setString(2, sp[1]);
                try (ResultSet rs = ps.executeQuery()) {
                    while (rs.next()) {
                        notCarried.add(t + ": trigger " + rs.getString(1));
                    }
                }
            }
        }
        return o;
    }

    // ------------------------------------------------------------------------------------------ writers

    ObjectNode writers(Connection c, long id) throws SQLException {
        ObjectNode o = Frames.JSON.createObjectNode();
        o.put("t", "writers");
        o.put("id", id);
        ArrayNode sessions = o.putArray("sessions");
        // INNODB_TRX shows every transaction only to a user with the PROCESS privilege: without it the list is that of the user's own and the detail says so
        try (Statement s = c.createStatement(); ResultSet rs = s.executeQuery(
            "SELECT t.trx_mysql_thread_id, t.trx_rows_modified, COALESCE(p.USER, ''), COALESCE(p.HOST, '') FROM information_schema.INNODB_TRX t "
                + "LEFT JOIN information_schema.PROCESSLIST p ON p.ID = t.trx_mysql_thread_id WHERE t.trx_rows_modified > 0 AND t.trx_mysql_thread_id <> CONNECTION_ID()")) {
            while (rs.next()) {
                sessions.add(rs.getString(3) + "@" + rs.getString(4) + " (thread " + rs.getLong(1) + ", " + rs.getLong(2) + " rows changed)");
            }
        }
        boolean process = false;
        try (Statement s = c.createStatement(); ResultSet rs = s.executeQuery("SHOW GRANTS")) {
            while (rs.next()) {
                String g = rs.getString(1).toUpperCase(Locale.ROOT);
                if (g.contains("PROCESS") || g.contains("ALL PRIVILEGES")) {
                    process = true;
                }
            }
        }
        if (!process) {
            o.put("detail", "the user has no PROCESS privilege: the list shows only the user's own transactions");
        }
        return o;
    }

    // ------------------------------------------------------------------------------------------ verify

    /** Counts a table and, for keys and checksums, sends its rows in the canonical text of their family, in the order of the columns, from one consistent snapshot. */
    void verify(Connection c, long id, JsonNode v) throws SQLException, IOException {
        String table = v.path("table").asText();
        String level = v.path("level").asText();
        long maxMBps = v.path("maxMBps").asLong(0);
        String[] sp = split(table);
        String from = ident(sp[0]) + "." + ident(sp[1]);
        List<String> cols = new ArrayList<>();
        for (JsonNode n : v.path("columns")) {
            cols.add(n.asText());
        }
        if (!"counts".equals(level) && cols.isEmpty()) {
            throw new IllegalArgumentException("a level above counts needs columns");
        }
        c.setAutoCommit(false);
        try (Statement s = c.createStatement()) {
            s.execute("START TRANSACTION WITH CONSISTENT SNAPSHOT, READ ONLY");
            long rows;
            try (ResultSet rs = s.executeQuery("SELECT COUNT(*) FROM " + from)) {
                rs.next();
                rows = rs.getLong(1);
            }
            ObjectNode cnt = Frames.JSON.createObjectNode();
            cnt.put("t", "count");
            cnt.put("id", id);
            cnt.put("table", table);
            cnt.put("rows", rows);
            fr.write(cnt);
            if (!"counts".equals(level)) {
                StringBuilder sel = new StringBuilder("SELECT ");
                for (int i = 0; i < cols.size(); i++) {
                    sel.append(i == 0 ? "" : ", ").append(ident(cols.get(i)));
                }
                sel.append(" FROM ").append(from);
                try (Statement rsS = c.createStatement(ResultSet.TYPE_FORWARD_ONLY, ResultSet.CONCUR_READ_ONLY)) {
                    rsS.setFetchSize(Integer.MIN_VALUE); // streamed, not held in memory
                    try (ResultSet rs = rsS.executeQuery(sel.toString())) {
                        sendRows(rs, id, table, maxMBps);
                    }
                }
            }
            s.execute("COMMIT");
        }
    }

    private void sendRows(ResultSet rs, long id, String table, long maxMBps) throws SQLException, IOException {
        ResultSetMetaData md = rs.getMetaData();
        int n = md.getColumnCount();
        String[] types = new String[n];
        for (int i = 0; i < n; i++) {
            types[i] = md.getColumnTypeName(i + 1);
        }
        ObjectNode frame = null;
        ArrayNode batch = null;
        int bytes = 0;
        long started = System.nanoTime();
        long total = 0;
        while (rs.next()) {
            if (frame == null) {
                frame = Frames.JSON.createObjectNode();
                frame.put("t", "rows");
                frame.put("id", id);
                frame.put("table", table);
                batch = frame.putArray("rows");
                bytes = 0;
            }
            ArrayNode row = batch.addArray();
            for (int i = 0; i < n; i++) {
                String s;
                try {
                    s = canon(rs, i + 1, types[i]);
                } catch (Convert.Unrepresentable e) {
                    throw new SQLException("column " + md.getColumnName(i + 1) + " of " + table + ": " + e.getMessage());
                }
                if (s == null) {
                    row.addNull();
                } else {
                    row.add(s);
                    bytes += s.length() + 4;
                }
            }
            if (batch.size() >= ROWS_PER_FRAME || bytes >= BYTES_PER_FRAME) {
                frame.put("last", false);
                fr.write(frame);
                total += bytes;
                frame = null;
                if (maxMBps > 0) { // the throttle: the bytes sent so far may not run ahead of the allowed rate
                    long due = started + total * 1_000_000_000L / (maxMBps * 1_000_000L);
                    long wait = (due - System.nanoTime()) / 1_000_000L;
                    if (wait > 0) {
                        try {
                            Thread.sleep(wait);
                        } catch (InterruptedException e) {
                            Thread.currentThread().interrupt();
                            throw new IOException("interrupted");
                        }
                    }
                }
            }
        }
        if (frame == null) {
            frame = Frames.JSON.createObjectNode();
            frame.put("t", "rows");
            frame.put("id", id);
            frame.put("table", table);
            frame.putArray("rows");
        }
        frame.put("last", true);
        fr.write(frame);
    }

    /** The canonical text of a column of a MySQL or MariaDB table as the snapshot of the connector gives it (the same functions of {@link Convert}). */
    static String canon(ResultSet rs, int i, String typeName) throws SQLException {
        String t = typeName.toUpperCase(Locale.ROOT);
        String b = t.split(" ")[0];
        switch (b) {
            case "TINYINT":
            case "SMALLINT":
            case "MEDIUMINT":
            case "INT":
            case "INTEGER":
            case "YEAR": {
                long x = rs.getLong(i);
                return rs.wasNull() ? null : Long.toString(x);
            }
            case "BIGINT": {
                java.math.BigDecimal d = rs.getBigDecimal(i);
                return d == null ? null : d.toBigInteger().toString();
            }
            case "DECIMAL":
            case "NUMERIC": {
                java.math.BigDecimal d = rs.getBigDecimal(i);
                return d == null ? null : d.toPlainString();
            }
            case "FLOAT": {
                float f = rs.getFloat(i);
                return rs.wasNull() ? null : Convert.flt(f);
            }
            case "DOUBLE":
            case "REAL": {
                double d = rs.getDouble(i);
                return rs.wasNull() ? null : Convert.flt(d);
            }
            case "CHAR":
            case "VARCHAR":
            case "TINYTEXT":
            case "TEXT":
            case "MEDIUMTEXT":
            case "LONGTEXT":
            case "ENUM":
            case "SET":
            case "JSON": {
                String s = rs.getString(i);
                return s == null ? null : Convert.text(s);
            }
            case "BINARY":
            case "VARBINARY":
            case "TINYBLOB":
            case "BLOB":
            case "MEDIUMBLOB":
            case "LONGBLOB": {
                byte[] x = rs.getBytes(i);
                return x == null ? null : Convert.hex(x);
            }
            case "DATE": {
                LocalDate d = rs.getObject(i, LocalDate.class);
                return d == null ? null : d.toString();
            }
            case "DATETIME": {
                LocalDateTime d = rs.getObject(i, LocalDateTime.class);
                return d == null ? null : Convert.ts(d.toEpochSecond(ZoneOffset.UTC), d.getNano());
            }
            case "TIMESTAMP": {
                OffsetDateTime d = rs.getObject(i, OffsetDateTime.class);
                return d == null ? null : Convert.tstz(d.toString());
            }
            case "TIME": {
                String s = rs.getString(i);
                return s == null ? null : timeText(s);
            }
            default:
                throw new Convert.Unrepresentable("the verification of the type " + typeName + " is not built");
        }
    }

    /** MySQL TIME text ([-]HH:MM:SS[.ffffff], hours up to 838) as the nanoseconds the snapshot's TIME carries. */
    static String timeText(String s) {
        boolean neg = s.startsWith("-");
        String a = neg ? s.substring(1) : s;
        String[] hms = a.split(":");
        long h = Long.parseLong(hms[0]);
        long m = Long.parseLong(hms[1]);
        String sec = hms[2];
        long nanos = 0;
        int dot = sec.indexOf('.');
        if (dot >= 0) {
            String f = (sec.substring(dot + 1) + "000000000").substring(0, 9);
            nanos = Long.parseLong(f);
            sec = sec.substring(0, dot);
        }
        long total = ((h * 60 + m) * 60 + Long.parseLong(sec)) * 1_000_000_000L + nanos;
        return Convert.time(neg ? -total : total);
    }
}
