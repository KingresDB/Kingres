// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.node.ArrayNode;
import com.fasterxml.jackson.databind.node.ObjectNode;
import java.io.IOException;
import java.sql.Connection;
import java.sql.DatabaseMetaData;
import java.sql.DriverManager;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.ArrayList;
import java.util.List;
import java.util.Locale;
import java.util.Properties;
import java.util.Set;

/**
 * The read-only questions of design section 8 ("Observer sessions") and section 11: how much log the source still has
 * (Retention), where its head is (Head), and what its tables look like now (Structure). It runs in a session of its own
 * (an Observe frame in place of Start) or inside a streaming session over the same connection, with a second JDBC
 * connection built from the same properties; it only reads (every connection is set read-only and no statement here
 * changes anything).
 *
 * <p>Answers: {@code retention}, {@code head}, one {@code structure} (with {@code observeId}) per table, then
 * {@code observed}; a failure is an {@code error} frame with the request id. What a kind cannot answer by SQL is
 * left out of the frame and said in {@code detail}, never invented.
 */
final class Observer {
    private final Frames fr;
    private final String kind;
    private final JsonNode spec;

    Observer(Frames fr, String kind, JsonNode spec) {
        this.fr = fr;
        this.kind = kind;
        this.spec = spec;
    }

    /** Answers one Observe request. Never throws for a source problem: it sends an error frame with the id. */
    void answer(JsonNode req) throws IOException {
        long id = req.path("id").asLong();
        Set<String> what = new java.util.HashSet<>();
        for (JsonNode w : req.path("what")) {
            what.add(w.asText());
        }
        List<String> tables = new ArrayList<>();
        for (JsonNode t : req.path("tables")) {
            if (!t.asText().matches("[A-Za-z0-9_$.#-]{1,200}")) {
                error(id, "observe_failed", "table name shape: " + t.asText());
                return;
            }
            tables.add(t.asText());
        }
        try (Connection c = connect(what.contains("verify"))) {
            c.setReadOnly(true);
            if (what.contains("retention")) {
                fr.write(retention(c, id, tables));
            }
            if (what.contains("head")) {
                fr.write(head(c, id));
            }
            if (what.contains("heartbeatTable")) {
                if (!"db2".equals(kind) || !spec.has("heartbeatTable") || !Props.HEARTBEAT_TABLE.matcher(spec.get("heartbeatTable").asText()).matches()) {
                    error(id, "observe_failed", "no heartbeat table is named for this source");
                    return;
                }
                fr.write(Db2Heartbeat.check(c, this::connect, id, spec.get("heartbeatTable").asText()));
            }
            if (what.contains("structure")) {
                for (String t : tables) {
                    fr.write(structure(c, id, t));
                }
            }
            if (what.contains("catalog") || what.contains("writers") || what.contains("verify")) { // the reads of the cutover (design sections 4 and 6)
                if (!CutoverReads.built(kind)) {
                    error(id, "cutover_reads_not_built", "the cutover reads of the " + kind + " kind are not built in this version of the runner");
                    return;
                }
                CutoverReads cr = new CutoverReads(fr, kind);
                if (what.contains("catalog")) {
                    fr.write(cr.catalog(c, id, tables));
                }
                if (what.contains("writers")) {
                    fr.write(cr.writers(c, id));
                }
                if (what.contains("verify")) {
                    cr.verify(c, id, req.path("verify"));
                }
            }
            ObjectNode o = Frames.JSON.createObjectNode();
            o.put("t", "observed");
            o.put("id", id);
            fr.write(o);
        } catch (CutoverReads.RowTooLarge e) {
            error(id, "row_too_large", redacted(e.getMessage()));
        } catch (SQLException | RuntimeException e) {
            error(id, "observe_failed", redacted(Runner.withCauses(e.getMessage(), e)));
        } catch (IOException e) { // a frame that cannot be written (above the bound): the applier is told, a closed connection ends the session
            error(id, "observe_failed", redacted("a frame could not be written: " + e.getMessage()));
        }
    }

    /** An error text leaves the process only without the password (L2: the driver's message can repeat the connection string). */
    private String redacted(String m) {
        return Runner.redact(m, spec.path("password").asText(""));
    }

    private void error(long id, String code, String message) throws IOException {
        ObjectNode e = Frames.JSON.createObjectNode();
        e.put("t", "error");
        e.put("id", id);
        e.put("code", code);
        e.put("message", message == null ? "" : message);
        fr.write(e);
    }

    // ------------------------------------------------------------------------------------------ connection

    private String text(String name, String re) {
        JsonNode v = spec.get(name);
        if (v == null || !v.isTextual() || !v.asText().matches(re)) {
            throw new IllegalArgumentException("property " + name);
        }
        return v.asText();
    }

    /** The timeouts in the URL of a MySQL or MariaDB connection. A verification read (rows) has no socket timeout (M7): its COUNT(*) of a large table is silent for longer than 60 s, and the read has the statement timeout of CutoverReads instead. */
    static String timeouts(boolean rows) {
        return "connectTimeout=10000" + (rows ? "" : "&socketTimeout=60000");
    }

    private String clientName;

    /** The connections of this observer name themselves to a Db2 source (CLIENT_APPLNAME), so that the cutover's check for writers can tell them. */
    Observer named(String name) {
        clientName = name;
        return this;
    }

    Connection connect() throws SQLException {
        return connect(false);
    }

    /** rows: the connection of a verification read, which wants the drivers' plain column types (no TINYINT(1) as a boolean, no YEAR as a date). */
    Connection connect(boolean rows) throws SQLException {
        DriverManager.setLoginTimeout(10);
        return connectNoLogin(rows);
    }

    private Connection connectNoLogin() throws SQLException {
        return connectNoLogin(false);
    }

    private Connection connectNoLogin(boolean rows) throws SQLException {
        String host = text("host", "[A-Za-z0-9._:-]{1,255}");
        int port = spec.path("port").asInt();
        Properties p = new Properties();
        p.setProperty("user", text("user", "[^\\u0000\\n\\r]{1,128}"));
        p.setProperty("password", text("password", "[^\\u0000]{0,1024}"));
        String ssl = spec.has("ssl") ? spec.get("ssl").asText() : "verify-full";
        boolean plain = "disabled".equals(ssl) && "1".equals(System.getenv("KINGRES_CDC_TEST_PLAINTEXT"));
        if (!plain && !Set.of("verify-full", "verify-ca").contains(ssl)) {
            throw new IllegalArgumentException("ssl mode");
        }
        TrustStore.Made trust = null;
        if (spec.has("sslRootCert") && !plain) {
            String stateDir = System.getProperty("kingres.cdc.state", System.getenv().getOrDefault("STATE_DIRECTORY", "."));
            trust = TrustStore.make(spec.get("sslRootCert").asText(), java.nio.file.Path.of(stateDir), "observer");
        }
        if (trust == null && !plain && Set.of("mariadb", "oracle", "db2").contains(kind)) {
            trust = TrustStore.jvmDefault();
        }
        String url;
        switch (kind) {
            case "mysql":
                url = "jdbc:mysql://" + host + ":" + port + "/?" + timeouts(rows);
                p.setProperty("sslMode", plain ? "DISABLED" : "verify-full".equals(ssl) ? "VERIFY_IDENTITY" : "VERIFY_CA");
                if (rows) {
                    p.setProperty("tinyInt1isBit", "false");
                    p.setProperty("transformedBitIsBoolean", "false");
                    p.setProperty("yearIsDateType", "false");
                }
                if (trust != null) {
                    p.setProperty("trustCertificateKeyStoreUrl", trust.path.toUri().toString());
                    p.setProperty("trustCertificateKeyStorePassword", trust.password);
                    p.setProperty("trustCertificateKeyStoreType", "PKCS12");
                }
                break;
            case "mariadb":
                url = "jdbc:mariadb://" + host + ":" + port + "/?" + timeouts(rows);
                p.setProperty("sslMode", plain ? "disable" : ssl);
                if (rows) {
                    p.setProperty("tinyInt1isBit", "false");
                    p.setProperty("transformedBitIsBoolean", "false");
                    p.setProperty("yearIsDateType", "false");
                }
                if (trust != null) {
                    p.setProperty("trustStore", trust.path.toString());
                    p.setProperty("trustStorePassword", trust.password);
                    p.setProperty("trustStoreType", "PKCS12");
                }
                break;
            case "sqlserver":
                url = "jdbc:sqlserver://" + host + ":" + port + ";databaseName=" + text("databaseNames", "[A-Za-z0-9_$#@-]{1,128}")
                    + ";loginTimeout=10;encrypt=" + (plain ? "false" : "true") + ";trustServerCertificate=false";
                if (trust != null) {
                    url += ";trustStore=" + trust.path + ";trustStorePassword=" + trust.password;
                }
                break;
            case "oracle":
                // the tables live in the PDB: a CDB with a PDB is reached through the PDB's service, so that the catalog the observer reads and the container name of the identity are the PDB's
                String service = spec.has("pdb") && !spec.get("pdb").asText().isEmpty() ? text("pdb", "[A-Za-z0-9_$#]{1,128}") : text("database", "[A-Za-z0-9_$#]{1,128}");
                url = "jdbc:oracle:thin:@" + (plain ? "//" : "tcps://") + host + ":" + port + "/" + service;
                if (!plain) {
                    p.setProperty("oracle.net.ssl_server_dn_match", "verify-full".equals(ssl) ? "true" : "false");
                    p.setProperty("javax.net.ssl.trustStore", trust.path.toString());
                    p.setProperty("javax.net.ssl.trustStoreType", "PKCS12");
                    p.setProperty("javax.net.ssl.trustStorePassword", trust.password);
                }
                break;
            case "db2":
                url = "jdbc:db2://" + host + ":" + port + "/" + text("database", "[A-Za-z0-9_$#]{1,128}");
                if (clientName != null) {
                    p.setProperty("clientApplicationInformation", clientName);
                }
                if (!plain) {
                    p.setProperty("sslConnection", "true");
                    p.setProperty("sslTrustStoreLocation", trust.path.toString());
                    p.setProperty("sslTrustStoreType", "PKCS12");
                    p.setProperty("sslTrustStorePassword", trust.password);
                    p.setProperty("sslClientHostnameValidation", "verify-full".equals(ssl) ? "BASIC" : "OFF");
                }
                break;
            default:
                throw new IllegalArgumentException("kind");
        }
        return DriverManager.getConnection(url, p);
    }

    // ------------------------------------------------------------------------------------------ retention

    ObjectNode retention(Connection c, long id, List<String> tables) throws SQLException {
        ObjectNode r = Frames.JSON.createObjectNode();
        r.put("t", "retention");
        r.put("id", id);
        ObjectNode detail = r.putObject("detail");
        switch (kind) {
            case "mysql":
            case "mariadb": {
                Long secs = one(c, "SELECT @@global.binlog_expire_logs_seconds");
                if (secs != null && secs == 0 && "mysql".equals(kind)) {
                    Long days = one(c, "SELECT @@global.expire_logs_days");
                    secs = days == null ? null : days * 86400;
                }
                if (secs != null) {
                    r.put("retentionSeconds", secs); // 0 means the binary logs are never removed by age
                }
                String first = null;
                int files = 0;
                try (Statement s = c.createStatement(); ResultSet rs = s.executeQuery("SHOW BINARY LOGS")) {
                    while (rs.next()) {
                        files++;
                        if (first == null) {
                            first = rs.getString(1);
                        }
                    }
                }
                detail.put("oldestFile", first == null ? "" : first);
                detail.put("files", Integer.toString(files));
                // No SQL gives the time of a binary log's first event, so oldestLogTime is left out (the headroom is then
                // judged from retentionSeconds and the age of the committed position).
                detail.put("oldestLogTime", "not readable by SQL");
                break;
            }
            case "sqlserver": {
                try { // the job table is in msdb: the connector user needs SELECT on msdb.dbo.cdc_jobs (a grant of the preflight text)
                    Long minutes = one(c, "SELECT TOP 1 CAST(retention AS bigint) FROM msdb.dbo.cdc_jobs WHERE database_id = DB_ID() AND job_type = 'cleanup'");
                    if (minutes != null) {
                        r.put("retentionSeconds", minutes * 60);
                    }
                } catch (SQLException e) {
                    detail.put("retentionSeconds", "not readable: " + e.getMessage());
                }
                try { // the capture job's polling interval: the least time a change can wait for the capture (the quiet window of the cutover is at least twice it)
                    Long poll = one(c, "SELECT TOP 1 CAST(pollinginterval AS bigint) FROM msdb.dbo.cdc_jobs WHERE database_id = DB_ID() AND job_type = 'capture'");
                    if (poll != null) {
                        detail.put("pollingIntervalSeconds", Long.toString(poll));
                    }
                } catch (SQLException e) {
                    // the same grant as the retention above
                }
                // fn_cdc_map_lsn_to_time answers in the server's local time: the offset to UTC is taken from the server
                Long micros = one(c, "SELECT MIN(DATEDIFF_BIG(MICROSECOND, '1970-01-01', DATEADD(SECOND, DATEDIFF(SECOND, GETDATE(), GETUTCDATE()),"
                    + " sys.fn_cdc_map_lsn_to_time(sys.fn_cdc_get_min_lsn(capture_instance))))) FROM cdc.change_tables");
                if (micros != null) {
                    r.put("oldestLogTime", micros);
                }
                break;
            }
            case "oracle": {
                Long micros = one(c, "SELECT CAST((CAST(MIN(FIRST_TIME) AS DATE) - DATE '1970-01-01') * 86400000000 AS NUMBER(20)) FROM V$ARCHIVED_LOG"
                    + " WHERE DELETED = 'NO' AND NAME IS NOT NULL");
                if (micros != null) {
                    // DATE has no zone: it is the database's time zone; the offset to UTC is taken from the session
                    Long off = one(c, "SELECT EXTRACT(TIMEZONE_HOUR FROM SYSTIMESTAMP) * 3600 + EXTRACT(TIMEZONE_MINUTE FROM SYSTIMESTAMP) * 60 FROM DUAL");
                    r.put("oldestLogTime", micros - (off == null ? 0 : off) * 1_000_000L);
                }
                detail.put("retention", "archived logs stay until the deletion policy or the recovery area removes them");
                break;
            }
            case "db2": {
                try { // the capture's commit interval: a change reaches the change data tables at the next commit of the capture (default 30 s; 1 s for a low lag)
                    Long ci = one(c, "SELECT CAST(COMMIT_INTERVAL AS BIGINT) FROM ASNCDC.IBMSNAP_CAPPARMS");
                    if (ci != null) {
                        detail.put("commitIntervalSeconds", Long.toString(ci));
                    }
                } catch (SQLException e) {
                    detail.put("commitIntervalSeconds", "not readable: " + e.getMessage());
                }
                Long minutes = one(c, "SELECT CAST(RETENTION_LIMIT AS BIGINT) FROM ASNCDC.IBMSNAP_CAPPARMS");
                if (minutes != null) {
                    r.put("retentionSeconds", minutes * 60);
                }
                // the capture prunes its unit-of-work table together with the change data tables, so its oldest commit time is the oldest change the source still has
                // (the change data tables of an ASNCDC registration carry no log marker of their own)
                Long best = null;
                try (Statement s = c.createStatement();
                     ResultSet rs = s.executeQuery("SELECT MIN(IBMSNAP_LOGMARKER) FROM ASNCDC.IBMSNAP_UOW")) {
                    if (rs.next() && rs.getTimestamp(1) != null) {
                        best = rs.getTimestamp(1).toInstant().getEpochSecond() * 1_000_000L;
                    }
                }
                if (best != null) {
                    r.put("oldestLogTime", best);
                }
                break;
            }
            default:
                throw new IllegalArgumentException("kind");
        }
        return r;
    }

    // ------------------------------------------------------------------------------------------ head

    ObjectNode head(Connection c, long id) throws SQLException {
        ObjectNode h = Frames.JSON.createObjectNode();
        h.put("t", "head");
        h.put("id", id);
        ObjectNode pos = h.putObject("position");
        pos.put("kind", kind);
        ObjectNode token = pos.putObject("token");
        String text;
        switch (kind) {
            case "mysql":
                text = str(c, "SELECT @@global.gtid_executed").replace("\n", "").replace("\r", "");
                token.put("gtids", text);
                pos.put("gtid", ""); // the executed set is in the token; a head has no transaction of its own
                if (text.isBlank()) { // GTID mode off: the head is the end of the binary log, file and offset (MySQL 8.4 SHOW BINARY LOG STATUS, older SHOW MASTER STATUS)
                    String file = null;
                    long offset = 0;
                    for (String q : new String[] {"SHOW BINARY LOG STATUS", "SHOW MASTER STATUS"}) {
                        try (Statement s = c.createStatement(); ResultSet rs = s.executeQuery(q)) {
                            if (rs.next()) {
                                file = rs.getString(1);
                                offset = rs.getLong(2);
                            }
                            break;
                        } catch (SQLException e) {
                            // the other spelling
                        }
                    }
                    if (file == null) {
                        throw new SQLException("the binary log status is empty (is the binary log on?)");
                    }
                    pos.put("file", file);
                    pos.put("pos", offset);
                    token.put("file", file);
                    token.put("pos", offset);
                    text = file + ":" + offset;
                }
                break;
            case "mariadb":
                text = str(c, "SELECT @@global.gtid_binlog_pos");
                token.put("gtids", text);
                break;
            case "sqlserver": {
                // the end of the log (fn_cdc_get_max_lsn lags it: it is the last LSN the capture job has processed); reading it needs VIEW SERVER PERFORMANCE STATE
                try {
                    text = str(c, "SELECT log_end_lsn FROM sys.dm_db_log_stats(DB_ID())");
                    h.putObject("detail").put("source", "log_end_lsn");
                } catch (SQLException e) {
                    String hex = str(c, "SELECT CONVERT(varchar(20), sys.fn_cdc_get_max_lsn(), 2)");
                    if (hex == null || hex.length() != 20) {
                        throw new SQLException(hex == null ? "the head cannot be read: without VIEW SERVER PERFORMANCE STATE the head comes from fn_cdc_get_max_lsn, which is NULL until the capture job has processed a transaction" : "fn_cdc_get_max_lsn gave " + hex);
                    }
                    text = hex.substring(0, 8) + ":" + hex.substring(8, 16) + ":" + hex.substring(16);
                    h.putObject("detail").put("source", "cdc_max_lsn (it lags the log; grant VIEW SERVER PERFORMANCE STATE): " + e.getMessage());
                }
                text = text.toLowerCase(Locale.ROOT);
                token.put("commit_lsn", text);
                pos.put("order", text);
                break;
            }
            case "oracle":
                text = str(c, "SELECT TO_CHAR(CURRENT_SCN) FROM V$DATABASE");
                token.put("scn", text);
                pos.put("order", text);
                break;
            case "db2":
                // the head of the log, a decimal on the scale of the last group of a commit sequence (GtidSets.db2Lsn); it has no order of its own
                text = str(c, "SELECT CAST(CURRENT_LSN AS VARCHAR(30)) FROM TABLE(MON_GET_TRANSACTION_LOG(-1))");
                token.put("current_lsn", text);
                break;
            default:
                throw new IllegalArgumentException("kind");
        }
        h.put("text", text == null ? "" : text);
        return h;
    }

    // ------------------------------------------------------------------------------------------ structure

    private static final Set<String> SIZED = Set.of("CHAR", "VARCHAR", "NCHAR", "NVARCHAR", "BINARY", "VARBINARY", "DECIMAL", "NUMERIC", "NUMBER",
        "VARCHAR2", "NVARCHAR2", "RAW", "GRAPHIC", "VARGRAPHIC", "DATETIME", "TIMESTAMP", "DATETIME2", "TIME", "BIT");

    ObjectNode structure(Connection c, long id, String table) throws SQLException {
        String[] sp = table.split("\\.");
        if (sp.length < 2) {
            throw new SQLException("table needs a schema: " + table);
        }
        String schema = sp[sp.length - 2];
        String name = sp[sp.length - 1];
        DatabaseMetaData md = c.getMetaData();
        // MySQL and MariaDB: the database is the catalog
        String cat = "mysql".equals(kind) || "mariadb".equals(kind) ? schema : null;
        String sch = cat != null ? null : schema;
        java.util.Map<String, Integer> pk = new java.util.HashMap<>();
        try (ResultSet rs = md.getPrimaryKeys(cat, sch, name)) {
            while (rs.next()) {
                pk.put(rs.getString("COLUMN_NAME"), rs.getInt("KEY_SEQ"));
            }
        }
        ObjectNode d = Frames.JSON.createObjectNode();
        d.put("t", "structure");
        d.put("observeId", id);
        d.put("structureId", 0);
        ObjectNode tb = d.putObject("table");
        tb.put("schema", schema);
        tb.put("name", name);
        ArrayNode cols = d.putArray("columns");
        int n = 0;
        try (ResultSet rs = md.getColumns(cat, sch, name, "%")) {
            while (rs.next()) {
                n++;
                ObjectNode col = cols.addObject();
                String type = rs.getString("TYPE_NAME").toUpperCase(Locale.ROOT);
                String base = type.split(" ")[0];
                int size = rs.getInt("COLUMN_SIZE");
                int digits = rs.getInt("DECIMAL_DIGITS");
                boolean sized = SIZED.contains(base);
                boolean temporal = Set.of("DATETIME", "TIMESTAMP", "TIME", "DATETIME2").contains(base);
                if (temporal) { // the stream's descriptors carry the fractional digits as the length
                    if (digits == 0 && size > 20 && !"TIME".equals(base)) { // a driver that reports only the column size: 19 characters, a point and the digits
                        digits = size - 20;
                    }
                    size = digits;
                    digits = 0;
                }
                col.put("name", rs.getString("COLUMN_NAME"));
                col.put("ordinal", rs.getInt("ORDINAL_POSITION"));
                col.put("sourceType", type);
                col.put("length", sized ? size : 0);
                col.put("precision", sized ? size : 0);
                col.put("scale", sized && !rs.wasNull() ? digits : 0);
                col.put("nullable", "YES".equals(rs.getString("IS_NULLABLE")));
                col.put("keyOrdinal", pk.getOrDefault(rs.getString("COLUMN_NAME"), 0));
            }
        }
        if (n == 0) {
            throw new SQLException("table " + table + " not found or not visible to the connector user");
        }
        return d;
    }


    // ------------------------------------------------------------------------------------------ identity (hello: sourceVersion, sourceId)

    /**
     * The server's version text and the identity of the source as design section 4 names it (MySQL server_uuid, SQL Server database_id and server name,
     * Oracle container DBID and name, Db2 database name, MariaDB server_id: MariaDB has no uuid and continues by GTID anyway). One read-only connection,
     * login timeout 5 s; a field that cannot be read is left out, never guessed. Used by the ready frame.
     */
    ObjectNode identity() {
        ObjectNode o = Frames.JSON.createObjectNode();
        String[] q = identityQueries(kind);
        if (q == null) {
            return o;
        }
        try {
            DriverManager.setLoginTimeout(5);
            try (Connection c = connectNoLogin()) {
                c.setReadOnly(true);
                put(o, "sourceVersion", c, q[0], q.length > 2 ? q[2] : null);
                put(o, "sourceId", c, q[1], q.length > 3 ? q[3] : null);
            }
        } catch (SQLException | RuntimeException e) {
            System.err.println("identity not read: " + redacted(e.getMessage()));
        }
        return o;
    }

    private static void put(ObjectNode o, String name, Connection c, String sql, String fallback) {
        for (String s : new String[] {sql, fallback}) {
            if (s == null) {
                continue;
            }
            try {
                String v = str(c, s);
                if (v != null && !v.isBlank()) {
                    o.put(name, v);
                    return;
                }
            } catch (SQLException e) {
                // try the fallback
            }
        }
    }

    static String[] identityQueries(String kind) {
        switch (kind) {
            case "mysql":
                return new String[] {"SELECT VERSION()", "SELECT @@server_uuid"};
            case "mariadb":
                return new String[] {"SELECT VERSION()", "SELECT CONCAT('server_id:', @@server_id)"};
            case "sqlserver":
                return new String[] {"SELECT CAST(SERVERPROPERTY('ProductVersion') AS varchar(64)) + ' ' + CAST(SERVERPROPERTY('Edition') AS varchar(128))",
                    "SELECT CAST(DB_ID() AS varchar(11)) + ':' + CAST(@@SERVERNAME AS varchar(256))"};
            case "oracle":
                return new String[] {"SELECT version_full FROM product_component_version WHERE ROWNUM = 1",
                    "SELECT SYS_CONTEXT('USERENV', 'CON_DBID') || ':' || SYS_CONTEXT('USERENV', 'CON_NAME') FROM dual",
                    "SELECT version FROM product_component_version WHERE ROWNUM = 1", null};
            case "db2":
                return new String[] {"SELECT service_level FROM TABLE(sysproc.env_get_inst_info())", "SELECT CURRENT SERVER FROM sysibm.sysdummy1"};
            default:
                return null;
        }
    }

    // ------------------------------------------------------------------------------------------ helpers

    private static Long one(Connection c, String sql) throws SQLException {
        try (Statement s = c.createStatement(); ResultSet rs = s.executeQuery(sql)) {
            if (rs.next()) {
                long v = rs.getLong(1);
                return rs.wasNull() ? null : v;
            }
            return null;
        }
    }

    private static String str(Connection c, String sql) throws SQLException {
        try (Statement s = c.createStatement(); ResultSet rs = s.executeQuery(sql)) {
            return rs.next() ? rs.getString(1) : null;
        }
    }
}
