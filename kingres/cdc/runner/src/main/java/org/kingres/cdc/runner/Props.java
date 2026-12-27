// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import com.fasterxml.jackson.databind.JsonNode;
import java.util.ArrayList;
import java.util.Iterator;
import java.util.List;
import java.util.Map;
import java.util.Properties;
import java.util.Set;
import java.util.TreeMap;

/**
 * The closed property list (design section 8, rule C9). kingresd sends values for a closed set of names; the runner
 * rejects any name outside the set for the kind and any value of a wrong shape, and fills in the fixed properties
 * itself. Nothing here is free-form and nothing a user typed reaches the connector as a property name.
 */
final class Props {
    private Props() {}

    static final Set<String> KINDS = Set.of("mysql", "mariadb", "sqlserver", "oracle", "db2");

    /** The names kingresd may send (all kinds); kind-specific ones are checked below. */
    private static final Set<String> COMMON = Set.of("host", "port", "user", "password", "database", "tables", "columnsExcluded",
        "readOnly", "snapshotMode", "snapshotLocking", "snapshotThreads", "chunkSize", "heartbeatSeconds", "frameMaxBytes", "ssl", "sslRootCert", "signalTable",
        "heartbeatTable", "heartbeatTableSeconds", "acknowledge");
    private static final Map<String, Set<String>> SPECIFIC = Map.of(
        "mysql", Set.of("serverId"), "mariadb", Set.of("serverId"),
        "sqlserver", Set.of("databaseNames"), "oracle", Set.of("pdb"), "db2", Set.of());
    private static final Set<String> SNAPSHOT_MODES = Set.of("initial", "initial_only", "no_data", "recovery");

    static final Map<String, String> CONNECTOR = Map.of(
        "mysql", "io.debezium.connector.mysql.MySqlConnector",
        "mariadb", "io.debezium.connector.mariadb.MariaDbConnector",
        "sqlserver", "io.debezium.connector.sqlserver.SqlServerConnector",
        "oracle", "io.debezium.connector.oracle.OracleConnector",
        "db2", "io.debezium.connector.db2.Db2Connector");

    /** Bytes of the queue between the connector and the runner (Debezium's own estimate of the records it holds). */
    static final long QUEUE_BYTES = 64L << 20;

    /** A table or column name as a literal in the connector's regular-expression lists: every character the name shape allows that a regex reads as a meta character is escaped (M6: `$` was not). */
    static String quote(String name) {
        StringBuilder b = new StringBuilder();
        for (char c : name.toCharArray()) {
            if (c == '.' || c == '$') {
                b.append('\\');
            }
            b.append(c);
        }
        return b.toString();
    }

    static final class Rejected extends IllegalArgumentException {
        Rejected(String m) {
            super(m);
        }
    }

    /** The file of the connector's schema history for a mirror. */
    static java.nio.file.Path historyFile(String stateDir, String mirrorId) {
        return java.nio.file.Path.of(stateDir, mirrorId + "-history.dat");
    }

    /**
     * A start without a token reads the source from the beginning (a snapshot), so the schema history of an earlier run must not be replayed: the engine appends to the
     * file and recovers every record in it at the next restart. Records left by an earlier run with the same mirror id (another source kind, an older snapshot that was
     * cut short) come back as tables of this mirror; a TIMESTAMP column of an Oracle record has no scale and the Db2 value converter fails on it
     * (NoSuchElementException in Db2ValueConverters.getTimePrecision). A start with a token keeps the file: the restart recovers the schema from it.
     * Returns true when a file was removed.
     */
    static boolean discardStaleHistory(String stateDir, String mirrorId, boolean hasToken) throws java.io.IOException {
        if (hasToken) {
            return false;
        }
        return java.nio.file.Files.deleteIfExists(historyFile(stateDir, mirrorId));
    }

    /** True when the schema history file of a mirror is missing or empty (a new pod or a new leader on Kubernetes, a wiped state directory). */
    static boolean historyMissing(String stateDir, String mirrorId) {
        java.nio.file.Path f = historyFile(stateDir, mirrorId);
        try {
            return !java.nio.file.Files.isRegularFile(f) || java.nio.file.Files.size(f) == 0;
        } catch (java.io.IOException e) {
            return true;
        }
    }

    /**
     * The snapshot mode to start the connector with. A start with no token takes what was asked for. A start with a token resumes from the committed position and the connector replays
     * its schema history: when that file is intact the plain mode is kept (an ordinary restart rebuilds nothing). Only when the history is missing or empty is the mode "recovery", which
     * rebuilds the history from the source's CURRENT structure; a DDL that was committed after the last shutdown can then be decoded with the new structure, and the mirror's own
     * structure check blocks the changed table until it is copied again (ADR 0086). The decision is the runner's: it is the one that sees the file.
     */
    static String snapshotModeFor(String requested, boolean hasToken, boolean historyMissing) {
        if (hasToken && historyMissing && "initial".equals(requested)) {
            return "recovery";
        }
        return requested;
    }

    /** Builds the connector's property map; stateDir is where the schema history lives (a cache, never read for a position). */
    static Properties build(String kind, String mirrorId, JsonNode spec, String stateDir) {
        return build(kind, mirrorId, spec, stateDir, true);
    }

    /** writes is false for an observer session, which only reads the source: the acknowledgement of a write by the connector (Oracle flush table) is then not asked for. */
    static Properties build(String kind, String mirrorId, JsonNode spec, String stateDir, boolean writes) {
        if (!KINDS.contains(kind)) {
            throw new Rejected("unknown kind");
        }
        Set<String> allowed = new java.util.HashSet<>(COMMON);
        allowed.addAll(SPECIFIC.get(kind));
        for (Iterator<String> it = spec.fieldNames(); it.hasNext();) {
            String n = it.next();
            if (!allowed.contains(n)) {
                throw new Rejected("property not in the closed list for " + kind + ": " + n);
            }
        }
        if (!mirrorId.matches("[A-Za-z0-9_-]{1,64}")) {
            throw new Rejected("bad mirror id");
        }
        Properties p = new Properties();
        // fixed
        p.put("name", "kingres-" + mirrorId);
        p.put("connector.class", CONNECTOR.get(kind));
        p.put("topic.prefix", "k" + mirrorId.replace('-', '_'));
        p.put("tombstones.on.delete", "false");
        p.put("provide.transaction.metadata", "true");
        p.put("include.schema.changes", "true");
        p.put("skipped.operations", "none"); // truncates are skipped by default; rule E4 needs them
        p.put("event.processing.failure.handling.mode", "fail");
        // a value that cannot be converted ends the mirror; with the default (warn) the column would be left out and arrive as NULL
        p.put("event.converting.failure.handling.mode", "fail");
        if ("mysql".equals(kind) || "mariadb".equals(kind)) {
            p.put("converters", "zerodates"); // zero dates: NULL or 0001-01-01, never the column's default or 1970-01-01 (see ZeroDates)
            p.put("zerodates.type", ZeroDates.class.getName());
            p.put("enable.time.adjuster", "false"); // the adjuster adds 1900 or 2000 to a year under 100: the value of the source is kept
        }
        p.put("errors.max.retries", "0");
        p.put("decimal.handling.mode", "string");
        p.put("bigint.unsigned.handling.mode", "precise");
        p.put("column.propagate.source.type", ".*");
        p.put("include.unknown.datatypes", "false");
        p.put("offset.storage", MemoryOffsetStore.class.getName());
        p.put("offset.flush.interval.ms", "1000");
        p.put("schema.history.internal", "io.debezium.storage.file.history.FileSchemaHistory");
        p.put("schema.history.internal.file.filename", historyFile(stateDir, mirrorId).toString());
        p.put("max.batch.size", "2048");
        p.put("max.queue.size", "8192");
        p.put("max.queue.size.in.bytes", Long.toString(QUEUE_BYTES)); // M5: the count alone lets 8192 large rows fill the heap
        p.put("poll.interval.ms", "100");
        // connection
        p.put("database.hostname", str(spec, "host", true, "[A-Za-z0-9._:-]{1,255}"));
        p.put("database.port", Integer.toString(num(spec, "port", 1, 65535)));
        p.put("database.user", str(spec, "user", true, "[^\\u0000\\n\\r]{1,128}"));
        p.put("database.password", str(spec, "password", true, "[^\\u0000]{0,1024}"));
        checkAcknowledgements(kind, spec, writes);
        if ("oracle".equals(kind)) {
            // the container database (or the SID of a non-CDB) and, for a CDB, the pluggable database to read
            p.put("database.dbname", str(spec, "database", true, "[A-Za-z0-9_$#]{1,128}"));
            if (spec.has("pdb")) {
                p.put("database.pdb.name", str(spec, "pdb", true, "[A-Za-z0-9_$#]{1,128}"));
            }
            p.put("database.connection.adapter", "logminer");
            p.put("log.mining.strategy", "online_catalog"); // puts no dictionary into the redo; DDL is found by rule C8
            p.put("log.mining.buffer.type", "memory");
            p.put("interval.handling.mode", "string"); // ISO 8601 text; the numeric form approximates a year as 365.25 days (X7)
            p.put("lob.enabled", "false"); // decision P25-2: no LOB columns; a LOB value in a change is the marker "unavailable"
            p.put("snapshot.locking.mode", "none"); // the snapshot reads as of an SCN; no table lock (section 9)
        }
        if ("db2".equals(kind)) {
            p.put("database.dbname", str(spec, "database", true, "[A-Za-z0-9_$#]{1,128}"));
        }
        if (spec.has("databaseNames")) {
            p.put("database.names", str(spec, "databaseNames", true, "[A-Za-z0-9_$#@-]{1,128}"));
        }
        if (spec.has("serverId")) {
            p.put("database.server.id", Long.toString(lng(spec, "serverId", 1, 4294967295L)));
        }
        String ssl = spec.has("ssl") ? spec.get("ssl").asText() : "verify-full";
        boolean testPlain = "disabled".equals(ssl) && "1".equals(System.getenv("KINGRES_CDC_TEST_PLAINTEXT"));
        if (!testPlain && !Set.of("verify-full", "verify-ca").contains(ssl)) {
            throw new Rejected("ssl mode");
        }
        // the root certificate of the source: a trust store made from the PEM text of the start frame (never a path)
        TrustStore.Made trust = null;
        if (spec.has("sslRootCert") && !testPlain) {
            trust = TrustStore.make(spec.get("sslRootCert").asText(), java.nio.file.Path.of(stateDir), mirrorId);
        }
        if (trust == null && !testPlain && Set.of("mariadb", "oracle", "db2").contains(kind)) {
            trust = TrustStore.jvmDefault();
        }
        if ("oracle".equals(kind) && !testPlain) {
            // tcps with the trust store of the start frame (a PKCS12 file, no wallet): the connector's own JDBC URL is replaced by the tcps form
            p.put("database.url", "jdbc:oracle:thin:@tcps://" + p.getProperty("database.hostname") + ":" + p.getProperty("database.port") + "/" + p.getProperty("database.dbname"));
            p.put("driver.oracle.net.ssl_server_dn_match", "verify-full".equals(ssl) ? "true" : "false");
            p.put("driver.javax.net.ssl.trustStore", trust.path.toString());
            p.put("driver.javax.net.ssl.trustStoreType", "PKCS12");
            p.put("driver.javax.net.ssl.trustStorePassword", trust.password);
        }
        if ("db2".equals(kind) && !testPlain) {
            p.put("driver.sslConnection", "true");
            p.put("driver.sslTrustStoreLocation", trust.path.toString());
            p.put("driver.sslTrustStoreType", "PKCS12");
            p.put("driver.sslTrustStorePassword", trust.password);
            p.put("driver.sslClientHostnameValidation", "verify-full".equals(ssl) ? "BASIC" : "OFF");
        }
        if ("sqlserver".equals(kind)) {
            p.put("driver.encrypt", testPlain ? "false" : "true");
            p.put("driver.trustServerCertificate", "false");
            if (trust != null) {
                p.put("driver.trustStore", trust.path.toString());
                p.put("driver.trustStorePassword", trust.password);
            }
        }
        if (trust != null && ("mysql".equals(kind) || "mariadb".equals(kind))) {
            p.put("database.ssl.truststore", trust.path.toString());
            p.put("database.ssl.truststore.password", trust.password);
        }
        if ("mysql".equals(kind)) {
            p.put("database.ssl.mode", testPlain ? "disabled" : ("verify-full".equals(ssl) ? "verify_identity" : "verify_ca"));
        } else if ("mariadb".equals(kind)) {
            p.put("database.ssl.mode", testPlain ? "disable" : ssl);
        }
        // what to read
        List<String> tables = new ArrayList<>();
        for (JsonNode t : spec.get("tables")) {
            tables.add(t.asText());
        }
        // an observer session (writes is false) may name no table: the test of a source asks for the retention and the head, which read no table
        if (tables.isEmpty() && writes) {
            throw new Rejected("no tables");
        }
        StringBuilder inc = new StringBuilder();
        for (String t : tables) {
            if (!t.matches("[A-Za-z0-9_$.#-]{1,200}")) {
                throw new Rejected("table name shape: " + t);
            }
            inc.append(inc.length() == 0 ? "" : ",").append(quote(t));
        }
        String hb = heartbeatTable(kind, spec);
        if (hb != null) {
            // the heartbeat table of a Db2 source (decision P25-19): captured, so that the row the connector writes closes the open transaction of the capture; its events never leave the runner
            inc.append(",").append(quote(hb));
        }
        if (inc.length() > 0) {
            p.put("table.include.list", inc.toString());
        }
        if (spec.has("columnsExcluded")) {
            StringBuilder ex = new StringBuilder();
            for (JsonNode c : spec.get("columnsExcluded")) {
                if (!c.asText().matches("[A-Za-z0-9_$.#-]{1,300}")) {
                    throw new Rejected("column name shape");
                }
                ex.append(ex.length() == 0 ? "" : ",").append(quote(c.asText()));
            }
            p.put("column.exclude.list", ex.toString());
        }
        // snapshot
        String sm = spec.has("snapshotMode") ? spec.get("snapshotMode").asText() : "initial";
        if (!SNAPSHOT_MODES.contains(sm)) {
            throw new Rejected("snapshot mode (when_needed and the others are forbidden): " + sm);
        }
        p.put("snapshot.mode", sm);
        p.put("incremental.snapshot.chunk.size", Integer.toString(spec.has("chunkSize") ? num(spec, "chunkSize", 128, 100000) : 1024));
        p.put("snapshot.max.threads", Integer.toString(spec.has("snapshotThreads") ? num(spec, "snapshotThreads", 1, 16) : 1));
        if (spec.has("readOnly") && spec.get("readOnly").asBoolean()) {
            if (!"mysql".equals(kind) && !"mariadb".equals(kind)) {
                throw new Rejected("readOnly incremental snapshot is not available for " + kind);
            }
            p.put("read.only", "true"); // the binlog connectors: watermarks from the GTID set, nothing is written to the source
        }
        p.put("signal.enabled.channels", spec.has("signalTable") ? "in-process,source" : "in-process");
        p.put("notification.enabled.channels", "kingres");
        if (spec.has("signalTable")) {
            p.put("signal.data.collection", str(spec, "signalTable", true, "[A-Za-z0-9_$.#-]{1,200}"));
        }
        if (spec.has("frameMaxBytes")) {
            frameMaxOf(spec); // the shape is checked here; the runner applies the value
        }
        if (spec.has("heartbeatSeconds")) {
            p.put("heartbeat.interval.ms", Integer.toString(num(spec, "heartbeatSeconds", 1, 3600) * 1000));
        }
        if (hb != null) {
            heartbeatSeconds(spec); // the shape is checked here; the runner's own writer (Db2HeartbeatWriter) applies the value
        }
        return new TreeMapProps(p);
    }

    /** How the runner's connection that writes the heartbeat row names itself (CLIENT_APPLNAME); the cutover's check for writers leaves it out. */
    static final String CONNECTOR_APPLICATION = "kingres-cdc";

    /** The shape of the heartbeat table of a Db2 source: SCHEMA.TABLE, upper case, as the catalog holds the names of an unquoted identifier. */
    static final java.util.regex.Pattern HEARTBEAT_TABLE = java.util.regex.Pattern.compile("[A-Z][A-Z0-9_$#]{0,127}\\.[A-Z][A-Z0-9_$#]{0,127}");

    /** The seconds between two rows of the heartbeat table (1 to 300; 5 when the frame names none). */
    static int heartbeatSeconds(JsonNode spec) {
        return spec.has("heartbeatTableSeconds") ? num(spec, "heartbeatTableSeconds", 1, 300) : 5;
    }

    /** The heartbeat table the start frame names, or null; only a Db2 source has one, and it is never one of the mirrored tables. */
    static String heartbeatTable(String kind, JsonNode spec) {
        if (!spec.has("heartbeatTable")) {
            return null;
        }
        if (!"db2".equals(kind)) {
            throw new Rejected("a heartbeat table is only for a Db2 source");
        }
        JsonNode v = spec.get("heartbeatTable");
        if (!v.isTextual() || !HEARTBEAT_TABLE.matcher(v.asText()).matches()) {
            throw new Rejected("value shape of heartbeatTable");
        }
        for (JsonNode t : spec.path("tables")) {
            if (t.asText().equalsIgnoreCase(v.asText())) {
                throw new Rejected("the heartbeat table cannot be a mirrored table: " + v.asText());
            }
        }
        return v.asText();
    }

    /** Acknowledgements the start frame carries by name (decision P25-10); a kind that writes to its source by itself needs its own. */
    private static void checkAcknowledgements(String kind, JsonNode spec, boolean writes) {
        Set<String> given = new java.util.HashSet<>();
        if (spec.has("acknowledge")) {
            if (!spec.get("acknowledge").isArray()) {
                throw new Rejected("value shape of acknowledge");
            }
            for (JsonNode a : spec.get("acknowledge")) {
                if (!a.isTextual() || !a.asText().matches("[a-z_]{1,40}(:[A-Za-z0-9_$.#-]{1,200})?")) {
                    throw new Rejected("value shape of acknowledge");
                }
                given.add(a.asText());
            }
        }
        // the heartbeat of a Db2 source is a row the connector writes in a table of the DBA's (P25-19)
        if (writes && "db2".equals(kind) && spec.has("heartbeatTable") && !given.contains("connector_writes:db2")) {
            throw new Rejected("the connector writes a heartbeat row to the Db2 source: acknowledge connector_writes:db2");
        }
        // Oracle's connector creates its own flush table in the connector user's schema and writes to it (X4)
        if (writes && "oracle".equals(kind) && !given.contains("connector_writes:oracle")) {
            throw new Rejected("the connector writes a flush table to the Oracle source: acknowledge connector_writes:oracle");
        }
    }

    /** Properties whose toString never shows the password (a property map is never logged, section 3 C12). */
    private static final class TreeMapProps extends Properties {
        TreeMapProps(Properties src) {
            putAll(src);
        }

        @Override
        public synchronized String toString() {
            Map<Object, Object> m = new TreeMap<>(this);
            m.replaceAll((k, v) -> String.valueOf(k).toLowerCase(java.util.Locale.ROOT).contains("password") ? "***" : v);
            return m.toString();
        }
    }

    private static String str(JsonNode s, String n, boolean required, String re) {
        JsonNode v = s.get(n);
        if (v == null || v.isNull()) {
            if (required) {
                throw new Rejected("missing " + n);
            }
            return "";
        }
        if (!v.isTextual() || !v.asText().matches(re)) {
            throw new Rejected("value shape of " + n);
        }
        return v.asText();
    }

    /** cdc.frameMaxBytes as the start frame carries it: 1 MiB to 64 MiB. */
    static int frameMaxOf(JsonNode spec) {
        return num(spec, "frameMaxBytes", 1 << 20, 64 << 20);
    }

    private static int num(JsonNode s, String n, int lo, int hi) {
        return (int) lng(s, n, lo, hi);
    }

    private static long lng(JsonNode s, String n, long lo, long hi) {
        JsonNode v = s.get(n);
        if (v == null || !v.isIntegralNumber() || v.asLong() < lo || v.asLong() > hi) {
            throw new Rejected("value of " + n);
        }
        return v.asLong();
    }
}
