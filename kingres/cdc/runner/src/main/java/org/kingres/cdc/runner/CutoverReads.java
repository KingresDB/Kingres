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
import java.util.ArrayList;
import java.util.List;
import java.util.Locale;

/**
 * The read-only questions of the cutover (design sections 4 and 6): the source's catalog (foreign keys, auto-increment counters,
 * sizes, what the cutover does not make), the sessions that hold an open write transaction, and the rows of one table in the
 * canonical text for the verification. Answers {@code catalog}, {@code writers}, {@code count} and {@code rows} to an Observe
 * request (the shapes are in the notes of the cluster side and in design section 28). Built for MySQL, MariaDB, SQL Server, Oracle and Db2; the SQL of the last three
 * are in {@link CutoverCatalog} (catalog, writers) and {@link CutoverCanon} (the canonical text of a value); this class holds the shared part and the reads of MySQL and MariaDB.
 */
final class CutoverReads {
    private static final int ROWS_PER_FRAME = 1000;
    /** A rows frame stays far below the frame bound (cdc.frameMaxBytes, default 8 MiB): a quarter of it, at most 1 MiB. */
    private static final int BYTES_PER_FRAME = Math.max(16 * 1024, Math.min(1 << 20, Integer.getInteger("kingres.cdc.frameMaxBytes", 8 << 20) / 4));
    /** The statement timeout of a verification read (a source that is too slow ends the read; the plan estimated the time). */
    private static final int STATEMENT_TIMEOUT_SECONDS = 4 * 3600;

    private final Frames fr;
    private final String kind;
    /** Whether the read transaction of the verification sees one snapshot for the count and the rows (set by begin). */
    private boolean oneSnapshot;

    CutoverReads(Frames fr, String kind) {
        this.fr = fr;
        this.kind = kind;
    }

    static boolean built(String kind) {
        return java.util.Set.of("mysql", "mariadb", "sqlserver", "oracle", "db2").contains(kind);
    }

    private boolean my() {
        return "mysql".equals(kind) || "mariadb".equals(kind);
    }

    /** An identifier quoted for the kind (a name from the cluster side: any character but a control character, the quote character doubled). */
    private String ident(String s) {
        if (s.isEmpty() || s.length() > 256 || s.chars().anyMatch(ch -> ch < 32)) {
            throw new IllegalArgumentException("identifier shape");
        }
        switch (kind) {
            case "mysql":
            case "mariadb":
                return "`" + s.replace("`", "``") + "`";
            case "sqlserver":
                return "[" + s.replace("]", "]]") + "]";
            default:
                return "\"" + s.replace("\"", "\"\"") + "\"";
        }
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
        if (!my()) {
            return CutoverCatalog.catalog(kind, c, id, tables);
        }
        ObjectNode o = Frames.JSON.createObjectNode();
        o.put("t", "catalog");
        o.put("id", id);
        ArrayNode fks = o.putArray("foreignKeys");
        ArrayNode seqs = o.putArray("sequences");
        ObjectNode sizes = o.putObject("sizes");
        ArrayNode notCarried = o.putArray("notCarried");
        ArrayNode defaults = o.putArray("defaults");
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
            // the foreign keys whose child is this table: one row per column, in order (MariaDB shows the rules and the constraints in information_schema
            // only to a user with a table privilege other than SELECT, so its foreign keys and checks are read from SHOW CREATE TABLE, which SELECT allows)
            if ("mariadb".equals(kind)) {
                mariaCreate(c, t, sp, fks, notCarried);
            }
            if (!"mariadb".equals(kind)) try (PreparedStatement ps = c.prepareStatement(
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
            if ("mariadb".equals(kind)) {
                mariaSequences(c, t, sp, seqs, notCarried);
            }
            myDefaults(c, t, sp, defaults, notCarried);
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
            if (!"mariadb".equals(kind)) try (PreparedStatement ps = c.prepareStatement("SELECT CONSTRAINT_NAME FROM information_schema.TABLE_CONSTRAINTS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? AND CONSTRAINT_TYPE = 'CHECK' ORDER BY 1")) {
                ps.setString(1, sp[0]);
                ps.setString(2, sp[1]);
                try (ResultSet rs = ps.executeQuery()) {
                    while (rs.next()) {
                        notCarried.add(t + ": constraint " + rs.getString(1));
                    }
                }
            } catch (SQLException e) {
                // an older MariaDB has no CHECK rows in this view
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

    private static final java.util.regex.Pattern CREATE_FK = java.util.regex.Pattern.compile(
        "^CONSTRAINT `([^`]+)` FOREIGN KEY \\(([^)]*)\\) REFERENCES (?:`([^`]+)`\\.)?`([^`]+)` \\(([^)]*)\\)(?: ON DELETE (CASCADE|SET NULL|SET DEFAULT|RESTRICT|NO ACTION))?(?: ON UPDATE (CASCADE|SET NULL|SET DEFAULT|RESTRICT|NO ACTION))?,?$");
    private static final java.util.regex.Pattern CREATE_CHECK = java.util.regex.Pattern.compile("^CONSTRAINT `([^`]+)` CHECK ");

    /** A column default of the form nextval(`schema`.`seq`) or nextval(`seq`) in MariaDB's information_schema. */
    private static final java.util.regex.Pattern MARIA_NEXTVAL = java.util.regex.Pattern.compile(
        "(?i)^nextval\\(\\s*(?:`((?:[^`]|``)+)`\\s*\\.\\s*)?`((?:[^`]|``)+)`\\s*\\)$");

    /** A column whose default takes the next value of a MariaDB SEQUENCE object: the sequence is read as a table (NEXT_NOT_CACHED_VALUE is the first number after the cached range, so it is at or above anything handed out). A sequence that cannot be read is said in notCarried. */
    private void mariaSequences(Connection c, String t, String[] sp, ArrayNode seqs, ArrayNode notCarried) throws SQLException {
        List<String[]> cols = new ArrayList<>();
        try (PreparedStatement ps = c.prepareStatement("SELECT COLUMN_NAME, COLUMN_DEFAULT, COLUMN_TYPE FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? AND COLUMN_DEFAULT LIKE '%nextval(%'")) {
            ps.setString(1, sp[0]);
            ps.setString(2, sp[1]);
            try (ResultSet rs = ps.executeQuery()) {
                while (rs.next()) {
                    cols.add(new String[] {rs.getString(1), rs.getString(2), rs.getString(3)});
                }
            }
        }
        for (String[] col : cols) {
            java.util.regex.Matcher m = MARIA_NEXTVAL.matcher(col[1].trim());
            if (!m.matches()) {
                notCarried.add(t + ": default " + col[0] + " uses a sequence that was not read");
                continue;
            }
            String sch = m.group(1) == null ? sp[0] : m.group(1).replace("``", "`");
            String name = m.group(2).replace("``", "`");
            try (Statement s = c.createStatement(); ResultSet rs = s.executeQuery("SELECT NEXT_NOT_CACHED_VALUE, INCREMENT, CYCLE_OPTION FROM " + ident(sch) + "." + ident(name))) {
                if (!rs.next()) {
                    notCarried.add(t + ": default " + col[0] + " uses a sequence that was not read");
                    continue;
                }
                ObjectNode q = seqs.addObject();
                q.put("name", sch + "." + name);
                q.put("table", t);
                q.put("column", col[0]);
                q.put("kind", "sequence");
                q.putNull("lastValue");
                q.put("nextValue", rs.getString(1));
                q.put("increment", rs.getLong(2));
                q.put("cycle", rs.getLong(3) != 0);
                q.put("columnType", col[2] == null ? "" : col[2]);
            } catch (SQLException e) {
                notCarried.add(t + ": default " + col[0] + " uses sequence " + sch + "." + name + " that was not read (" + e.getMessage() + ")");
            }
        }
    }

    /**
     * The column defaults of a MySQL or MariaDB table. MySQL gives a constant default as the value itself and an expression with DEFAULT_GENERATED in EXTRA; MariaDB
     * gives the expression text. A default that draws from a sequence is read as a sequence.
     */
    private void myDefaults(Connection c, String t, String[] sp, ArrayNode defaults, ArrayNode notCarried) throws SQLException {
        try (PreparedStatement ps = c.prepareStatement("SELECT COLUMN_NAME, COLUMN_DEFAULT, EXTRA FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? ORDER BY ORDINAL_POSITION")) {
            ps.setString(1, sp[0]);
            ps.setString(2, sp[1]);
            try (ResultSet rs = ps.executeQuery()) {
                while (rs.next()) {
                    String column = rs.getString(1);
                    String value = rs.getString(2);
                    String extra = rs.getString(3) == null ? "" : rs.getString(3).toUpperCase(java.util.Locale.ROOT);
                    if (extra.contains("VIRTUAL GENERATED") || extra.contains("STORED GENERATED")) {
                        notCarried.add(t + ": generated expression of column " + column + " (the target column is an ordinary column)");
                        continue;
                    }
                    if (extra.contains("ON UPDATE")) {
                        notCarried.add(t + ": ON UPDATE CURRENT_TIMESTAMP of column " + column);
                    }
                    if (value == null) {
                        continue;
                    }
                    if (value.toLowerCase(java.util.Locale.ROOT).contains("nextval(") && !("mysql".equals(kind) && !extra.contains("DEFAULT_GENERATED"))) {
                        if (CutoverCatalog.sequenceInsideExpression(value)) {
                            notCarried.add(t + ": default of column " + column + ": it draws from a sequence inside a larger expression");
                        }
                        continue;
                    }
                    CutoverCatalog.def(defaults, t, column, value, "mysql".equals(kind) && !extra.contains("DEFAULT_GENERATED"));
                }
            }
        }
    }

    private static void names(ObjectNode f, String key, String list) {
        ArrayNode a = f.putArray(key);
        for (String x : list.split("`\\s*,\\s*`")) {
            a.add(x.replace("`", "").trim());
        }
    }

    /** The foreign keys (child side) and the check constraints of a MariaDB table from its CREATE statement; a clause left out means RESTRICT (what MariaDB itself reports). */
    private void mariaCreate(Connection c, String t, String[] sp, ArrayNode fks, ArrayNode notCarried) throws SQLException {
        String ddl;
        try (Statement s = c.createStatement(); ResultSet rs = s.executeQuery("SHOW CREATE TABLE " + ident(sp[0]) + "." + ident(sp[1]))) {
            ddl = rs.next() ? rs.getString(2) : "";
        }
        for (String line : ddl.split("\\r?\\n")) {
            String l = line.trim();
            java.util.regex.Matcher m = CREATE_FK.matcher(l);
            if (m.matches()) {
                ObjectNode f = fks.addObject();
                f.put("name", m.group(1));
                f.put("table", t);
                names(f, "columns", m.group(2));
                f.put("refTable", (m.group(3) == null ? sp[0] : m.group(3)) + "." + m.group(4));
                names(f, "refColumns", m.group(5));
                f.put("onDelete", m.group(6) == null ? "RESTRICT" : m.group(6));
                f.put("onUpdate", m.group(7) == null ? "RESTRICT" : m.group(7));
                f.put("enforced", true);
            } else if (CREATE_CHECK.matcher(l).find()) {
                java.util.regex.Matcher n = CREATE_CHECK.matcher(l);
                n.find();
                notCarried.add(t + ": constraint " + n.group(1));
            }
        }
    }

    // ------------------------------------------------------------------------------------------ writers

    ObjectNode writers(Connection c, long id) throws SQLException {
        switch (kind) {
            case "sqlserver":
                return CutoverCatalog.sqlserverWriters(c, id);
            case "oracle":
                return CutoverCatalog.oracleWriters(c, id);
            case "db2":
                return CutoverCatalog.db2Writers(c, id);
            default:
                break;
        }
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
        String isolation = begin(c);
        try (Statement s = c.createStatement()) {
            s.setQueryTimeout(STATEMENT_TIMEOUT_SECONDS);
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
            cnt.put("isolation", isolation);
            cnt.put("oneSnapshot", oneSnapshot); // M10: false = the count and the rows are separate statements and a commit between them shows as a difference
            fr.write(cnt);
            if (!"counts".equals(level)) {
                StringBuilder sel = new StringBuilder("SELECT ");
                for (int i = 0; i < cols.size(); i++) {
                    sel.append(i == 0 ? "" : ", ").append(ident(cols.get(i)));
                }
                sel.append(" FROM ").append(from);
                try (Statement rsS = c.createStatement(ResultSet.TYPE_FORWARD_ONLY, ResultSet.CONCUR_READ_ONLY)) {
                    rsS.setQueryTimeout(STATEMENT_TIMEOUT_SECONDS);
                    rsS.setFetchSize("mysql".equals(kind) ? Integer.MIN_VALUE : 2000); // streamed (MySQL) or fetched in chunks, not held in memory
                    try (ResultSet rs = rsS.executeQuery(sel.toString())) {
                        sendRows(rs, id, table, maxMBps);
                    }
                }
            }
        } finally {
            try {
                c.rollback(); // a read only transaction: nothing to keep
            } catch (SQLException e) {
                // the connection is closed by the caller
            }
        }
    }

    /**
     * Starts the read transaction of a verification and returns the isolation it got (design section 6: PostgreSQL REPEATABLE READ; MySQL and MariaDB a consistent
     * snapshot, read only; SQL Server SNAPSHOT where the database allows it, else READ COMMITTED with a lock timeout of 10 s; Oracle the read consistent default
     * of a read only transaction; Db2 the connection's own isolation with a lock timeout of 10 s).
     */
    private String begin(Connection c) throws SQLException {
        try (Statement s = c.createStatement()) {
            switch (kind) {
                case "mysql":
                case "mariadb":
                    s.execute("SET SESSION time_zone = '+00:00'"); // a TIMESTAMP is read as UTC
                    s.execute("START TRANSACTION WITH CONSISTENT SNAPSHOT, READ ONLY");
                    oneSnapshot = true;
                    return "repeatable read, consistent snapshot";
                case "sqlserver": {
                    boolean snap = false;
                    try (ResultSet rs = s.executeQuery("SELECT snapshot_isolation_state FROM sys.databases WHERE database_id = DB_ID()")) {
                        snap = rs.next() && rs.getInt(1) == 1;
                    }
                    c.rollback(); // the query above started a transaction, and snapshot isolation must be set before the first statement of one
                    if (snap) {
                        s.execute("SET TRANSACTION ISOLATION LEVEL SNAPSHOT");
                        oneSnapshot = true;
                        return "snapshot";
                    }
                    s.execute("SET TRANSACTION ISOLATION LEVEL READ COMMITTED");
                    s.execute("SET LOCK_TIMEOUT 10000");
                    return "read committed (the database does not allow snapshot isolation; a shared lock can hold a straggler's write)";
                }
                case "oracle":
                    s.execute("SET TRANSACTION READ ONLY");
                    oneSnapshot = true; // a read only transaction sees the database as of its start, for every statement
                    return "read only, read consistent";
                case "db2":
                    s.execute("SET CURRENT LOCK TIMEOUT 10");
                    return "cursor stability";
                default:
                    throw new IllegalArgumentException("kind");
            }
        }
    }

    /** One row (or one column value) is above what a frame can carry (M4). The applier gets the code row_too_large with the table and the column. */
    static final class RowTooLarge extends RuntimeException {
        RowTooLarge(String message) {
            super(message);
        }
    }

    /** The bytes a text takes in a JSON frame at most: UTF-8, a control character as a six byte escape, a quote or a backslash as two. */
    static int jsonBytes(String s) {
        int n = 2;
        for (int i = 0; i < s.length(); i++) {
            char c = s.charAt(i);
            if (c < 0x20) {
                n += 6;
            } else if (c == '"' || c == '\\') {
                n += 2;
            } else if (c < 0x80) {
                n += 1;
            } else if (c < 0x800) {
                n += 2;
            } else {
                n += 3; // a surrogate pair is two chars of three bytes here: four bytes in UTF-8, so this over-counts by two, never under
            }
        }
        return n;
    }

    /** The point in time (System.nanoTime) before which the next frame may not be sent so that total bytes since started stay under maxMBps (M8: no overflow of a long, for any table size a long can count in bytes). */
    static long throttleDue(long startedNanos, long totalBytes, long maxMBps) {
        // 1 MB/s is one byte per 1000 ns: the quotient is taken first so that no product can overflow, and a time that no long can hold saturates
        long q = totalBytes / maxMBps;
        long nanos = q > Long.MAX_VALUE / 1000 ? Long.MAX_VALUE : q * 1000 + totalBytes % maxMBps * 1000 / maxMBps;
        return nanos > Long.MAX_VALUE - startedNanos ? Long.MAX_VALUE : startedNanos + nanos;
    }

    /** A frame of rows holds at most this many bytes of values (a quarter of the frame bound, see BYTES_PER_FRAME) and never more than the bound allows with its own fields. */
    private static long rowCap() {
        int max = Integer.getInteger("kingres.cdc.frameMaxBytes", 8 << 20);
        return max - Math.min(64 * 1024, max / 8);
    }

    private void sendRows(ResultSet rs, long id, String table, long maxMBps) throws SQLException, IOException {
        ResultSetMetaData md = rs.getMetaData();
        int n = md.getColumnCount();
        CutoverCanon.Col[] types = new CutoverCanon.Col[n];
        for (int i = 0; i < n; i++) {
            types[i] = new CutoverCanon.Col(md, i + 1);
        }
        long cap = rowCap();
        ObjectNode frame = null;
        ArrayNode batch = null;
        int bytes = 0;
        long started = System.nanoTime();
        long total = 0;
        while (rs.next()) {
            String[] vals = new String[n];
            long rowBytes = 0;
            for (int i = 0; i < n; i++) {
                try {
                    vals[i] = CutoverCanon.canon(kind, rs, i + 1, types[i]);
                } catch (Convert.Unrepresentable e) {
                    throw new SQLException("column " + md.getColumnName(i + 1) + " of " + table + ": " + e.getMessage());
                }
                rowBytes += vals[i] == null ? 5 : jsonBytes(vals[i]) + 1;
            }
            if (rowBytes + 64 > cap) { // a row that no frame can carry: said by name, never an IOException of the writer
                int worst = 0;
                long worstBytes = -1;
                for (int i = 0; i < n; i++) {
                    long b = vals[i] == null ? 0 : jsonBytes(vals[i]);
                    if (b > worstBytes) {
                        worstBytes = b;
                        worst = i;
                    }
                }
                throw new RowTooLarge("a row of table " + table + " is " + rowBytes + " bytes in a frame, above the frame bound of " + Integer.getInteger("kingres.cdc.frameMaxBytes", 8 << 20)
                    + " bytes (cdc.frameMaxBytes); the largest column is " + md.getColumnName(worst + 1) + " (" + worstBytes + " bytes): raise cdc.frameMaxBytes or leave the column out of the verification");
            }
            if (frame != null && bytes + rowBytes > cap) { // this row does not fit with the others: they go first
                total += send(frame, false, bytes);
                frame = null;
                throttle(started, total, maxMBps);
            }
            if (frame == null) {
                frame = Frames.JSON.createObjectNode();
                frame.put("t", "rows");
                frame.put("id", id);
                frame.put("table", table);
                batch = frame.putArray("rows");
                bytes = 0;
            }
            ArrayNode row = batch.addArray();
            for (String s : vals) {
                if (s == null) {
                    row.addNull();
                } else {
                    row.add(s);
                }
            }
            bytes += rowBytes;
            if (batch.size() >= ROWS_PER_FRAME || bytes >= BYTES_PER_FRAME) {
                total += send(frame, false, bytes);
                frame = null;
                throttle(started, total, maxMBps);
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

    private long send(ObjectNode frame, boolean last, int bytes) throws IOException {
        frame.put("last", last);
        fr.write(frame);
        return bytes;
    }

    private static void throttle(long started, long total, long maxMBps) throws IOException {
        if (maxMBps <= 0) {
            return;
        }
        long wait = (throttleDue(started, total, maxMBps) - System.nanoTime()) / 1_000_000L; // the bytes sent so far may not run ahead of the allowed rate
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
