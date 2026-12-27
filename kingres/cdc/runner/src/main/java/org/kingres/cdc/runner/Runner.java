// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.node.ArrayNode;
import com.fasterxml.jackson.databind.node.ObjectNode;
import io.debezium.embedded.Connect;
import io.debezium.engine.ChangeEvent;
import io.debezium.engine.DebeziumEngine;
import java.io.FileDescriptor;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.OutputStream;
import java.util.ArrayDeque;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Properties;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.atomic.AtomicBoolean;
import org.apache.kafka.connect.data.Field;
import org.apache.kafka.connect.data.Schema;
import org.apache.kafka.connect.data.Struct;
import org.apache.kafka.connect.source.SourceRecord;

/**
 * The runner of phase 25 (design section 8): one process for one mirror (or one observer session). It speaks the
 * framed protocol on its standard input and output (the accepted connection of the socket unit), starts one
 * Debezium engine from the closed property list, converts the records into CCE frames, and holds them in a bounded
 * window until the applier acknowledges them. It never decides a position: the token it was started with came from
 * kingresd, and the offsets the engine keeps are in memory and are not read by anyone.
 */
public class Runner {
    static final int CCE_VERSION = 1;
    static final String RUNNER_VERSION = "0.1.0";

    private final Frames fr;
    private final long inflightCap;
    private volatile int frameMax;
    private final Object winLock = new Object();
    private long inflight;
    private final ArrayDeque<long[]> windowQ = new ArrayDeque<>(); // {seq, bytes}
    private volatile long lastRx = System.nanoTime();
    private final AtomicBoolean done = new AtomicBoolean();

    // per-run state (the engine thread only)
    private String kind;
    private String prefix;
    private String password = "";
    private long seq;
    private final Map<String, int[]> structIds = new HashMap<>(); // table -> {structureId}
    private final Map<String, String> structDigest = new HashMap<>();
    private int nextStructId = 1;
    // Written by the engine thread, read by the reader thread (a Level frame): volatile, and the order of the writes is the proof of a level answer (see transaction())
    private volatile Open open;
    private final List<ObjectNode> snapEvents = new ArrayList<>();
    private volatile int snapCount; // snapEvents.size(), readable from the reader thread
    private volatile boolean started; // a Start or Observe frame arrived: the start guard is over
    private final List<Long> snapSizes = new ArrayList<>();
    private Object snapOffset;
    private long snapBytes;
    private volatile DebeziumEngine<ChangeEvent<SourceRecord, SourceRecord>> engine;
    private volatile String levelNonce;
    private volatile String levelTarget;
    private volatile String processedGtids = ""; // set only after the Txn that reaches it is written (H1)
    private volatile JsonNode streamSpec; // the connection properties of the streaming session, for Observe frames
    private String signalKey; // schema.table of the signal table, whose events are never sent on
    private String heartbeatKey; // schema.table of the heartbeat table of a Db2 source (P25-19): the same

    private static final class Open {
        String id;
        final List<ObjectNode> events = new ArrayList<>();
        long bytes;
        int fragment;
        long received;
        Map<String, ?> lastOffset; // the offset of the last data event of the transaction (Db2: the END record carries the next transaction's position, see transaction())
    }

    Runner(Frames fr, long inflightCap, int frameMax) {
        this.fr = fr;
        this.inflightCap = inflightCap;
        this.frameMax = frameMax;
    }

    public static void main(String[] args) throws Exception {
        OutputStream real = new java.io.BufferedOutputStream(new FileOutputStream(FileDescriptor.out), 1 << 16);
        System.setOut(System.err); // no library may write on the frame stream (design section 8)
        int frameMax = Integer.getInteger("kingres.cdc.frameMaxBytes", 8 << 20);
        long inflight = Long.getLong("kingres.cdc.inflightBytes", 32L << 20);
        Frames fr = new Frames(System.in, real, frameMax);
        int rc;
        try {
            rc = new Runner(fr, inflight, frameMax).run();
        } catch (Exception e) { // e.g. a malformed hello or Start: no stack trace, whose message could quote the frame
            System.err.println("runner stopped: " + redact(String.valueOf(e), ""));
            rc = 1;
        }
        System.err.flush();
        System.exit(rc);
    }

    int run() throws Exception {
        List<String> bad = Convert.selfTest();
        if (!bad.isEmpty()) {
            error("conversion_selftest_failed", String.join("; ", bad));
            return 3;
        }
        try {
            StateDir.get();
        } catch (IllegalArgumentException e) { // no default: the history and the trust store would land in the working directory
            error("state_directory_missing", e.getMessage());
            return 2;
        }
        if (!peerAllowed()) {
            error("peer_refused", "the peer of the connection is not the service user");
            return 4;
        }
        Thread startGuard = new Thread(() -> {
            try {
                Thread.sleep(10_000);
            } catch (InterruptedException e) {
                return;
            }
            if (!started) { // the guard covers the peer's hello and Start only: what the runner does after a Start (the identity read, the engine build) has its own bounds
                System.err.println("no Start within 10 s");
                halt(5);
            }
        }, "start-guard");
        startGuard.setDaemon(true);
        startGuard.start();

        JsonNode hello = fr.read();
        if (hello == null || !"hello".equals(hello.path("t").asText()) || hello.path("cceVersion").asInt() != CCE_VERSION) {
            error("runner_incompatible", "protocol version differs");
            return 2;
        }
        ObjectNode h = Frames.JSON.createObjectNode();
        h.put("t", "hello");
        h.put("cceVersion", CCE_VERSION);
        h.put("producer", "runner");
        h.put("producerVersion", RUNNER_VERSION);
        fr.write(h);
        JsonNode start = fr.read();
        started = true;
        if (start != null && "observe".equals(start.path("t").asText())) {
            return runObserver(start);
        }
        if (start == null || !"start".equals(start.path("t").asText())) {
            error("bad_start", "the first frame after hello must be start");
            return 2;
        }
        Thread alive = new Thread(this::aliveLoop, "alive");
        alive.setDaemon(true);
        alive.start();
        Thread wd = new Thread(this::watchdog, "watchdog");
        wd.setDaemon(true);
        wd.start();
        try {
            String root = System.getProperty("kingres.cdc.root");
            if (root != null) { // the launcher always sets it; a test harness that puts the drivers on the class path itself does not
                DriverCheck.verify(java.nio.file.Path.of(root));
            }
            startEngine(start);
        } catch (DriverCheck.Mismatch e) {
            error("driver_digest_mismatch", redact(e.getMessage()));
            return 2;
        } catch (IllegalArgumentException e) {
            error("property_rejected", redact(e.getMessage()));
            return 2;
        }
        // the reader loop of the applier's frames
        while (true) {
            JsonNode f;
            try {
                f = fr.read();
            } catch (IOException | RuntimeException e) { // a malformed or over-size frame from the peer (L1): end the session at once, the engine thread would keep the JVM alive
                System.err.println("bad frame from kingresd: " + redact(String.valueOf(e)));
                try {
                    error("bad_frame", redact(e.getMessage()));
                } catch (IOException ignored) {
                    // gone
                }
                shutdown();
                return 1;
            }
            lastRx = System.nanoTime();
            if (f == null) {
                break; // end of file: the applier is gone, stop
            }
            switch (f.path("t").asText()) {
                case "ack":
                    release(f.path("upToSeq").asLong());
                    break;
                case "stop":
                    shutdown();
                    return 0;
                case "level":
                    level(f);
                    break;
                case "signal":
                    signal(f);
                    break;
                case "observe":
                    observeInStream(f);
                    break;
                case "keepalive":
                    break;
                default:
                    error("unknown_frame", f.path("t").asText());
            }
        }
        shutdown();
        return 0;
    }

    /** A Level frame of the applier (R7), on the reader thread. The target is written before the nonce: the engine thread tests the nonce first. */
    void level(JsonNode f) throws IOException {
        if (!levelProvable(kind)) { // owner decision P25-17: the Db2 connector has no heartbeat, so the level cannot be proved
            ObjectNode u = Frames.JSON.createObjectNode();
            u.put("t", "levelUnprovable");
            u.put("nonce", f.path("nonce").asText());
            u.put("reason", "db2_no_heartbeat");
            fr.write(u);
            return;
        }
        if ("sqlserver".equals(kind) && streamSpec != null) { // the head is the end of the log: two stages (SqlServerLevel)
            levelSqlServer(f.path("target").asText(), f.path("nonce").asText());
            return;
        }
        levelTarget = f.path("target").asText();
        levelNonce = f.path("nonce").asText();
        checkLevel();
    }

    private volatile String sqlLevelNonce;

    /** SQL Server: a thread waits for the capture to pass the head and turns it into the newest change of the selected tables, then the usual check runs. */
    private void levelSqlServer(String head, String nonce) {
        sqlLevelNonce = nonce;
        JsonNode spec = streamSpec;
        List<String> tables = new ArrayList<>();
        for (JsonNode t : spec.path("tables")) {
            tables.add(t.asText());
        }
        Thread th = new Thread(() -> {
            try (java.sql.Connection c = new Observer(fr, kind, spec).connect()) {
                while (!done.get() && nonce.equals(sqlLevelNonce)) {
                    String eff = SqlServerLevel.read(c, head, tables);
                    if (eff != null) {
                        levelTarget = eff;
                        levelNonce = nonce;
                        checkLevel();
                        return;
                    }
                    Thread.sleep(500);
                }
            } catch (Exception e) { // the head is not taken as the target: on an idle source the connector never reaches it and the cutover would wait for its timeout; the level is refused with the reason
                String why = redact(e.getMessage());
                System.err.println("sqlserver level probe: " + why);
                try {
                    ObjectNode u = Frames.JSON.createObjectNode();
                    u.put("t", "levelUnprovable");
                    u.put("nonce", nonce);
                    u.put("reason", "sqlserver_level_probe_failed: " + why);
                    fr.write(u);
                } catch (IOException ignored) {
                    // gone
                }
            }
        }, "level-sqlserver");
        th.setDaemon(true);
        th.start();
    }

    /** Test seam: the state a runner has after startEngine, for a runner that was not started through run(). */
    void setState(String k, String topicPrefix, String signalTable) {
        kind = k;
        prefix = topicPrefix;
        signalKey = signalTable;
    }

    /** Test seam: the heartbeat table a runner that was not started through run() ignores. */
    void setHeartbeatTable(String schemaDotTable) {
        heartbeatKey = schemaDotTable;
    }

    /** A table whose events never leave the runner: the signal table and the heartbeat table (key is schema.table; a name of more parts is taken by its last two). */
    boolean ignoredTable(String key) {
        if (key == null) {
            return false;
        }
        String[] sp = key.replace("\"", "").replace("`", "").split("\\.");
        String k = sp.length >= 2 ? sp[sp.length - 2] + "." + sp[sp.length - 1] : key;
        return k.equals(signalKey) || k.equals(heartbeatKey);
    }

    /** The capabilities of the producer for a kind (design section 4, Hello): Db2 has no levelAnswer (P25-17). */
    static boolean levelProvable(String kind) {
        return !"db2".equals(kind);
    }

    static List<String> capabilities(String kind) {
        List<String> c = new ArrayList<>(List.of("txnMetadata", "snapshotInitial", "snapshotIncremental", "beforeImage"));
        if (!"db2".equals(kind)) {
            c.add("levelAnswer");
        }
        return c;
    }

    /** sourceVersion and sourceId of the hello (design section 4): one read-only query each, left out when unreadable. */
    private ObjectNode sourceIdentity() {
        JsonNode spec = streamSpec;
        return spec == null ? Frames.JSON.createObjectNode() : new Observer(fr, kind, spec).identity();
    }

    private void sendReady() throws IOException {
        ObjectNode r = Frames.JSON.createObjectNode();
        r.put("t", "ready");
        r.put("kind", kind);
        r.setAll(sourceIdentity());
        ArrayNode caps = r.putArray("capabilities");
        for (String c : capabilities(kind)) {
            caps.add(c);
        }
        fr.write(r);
    }

    /** An observer session (design section 8): the Observe frame stands in for Start; the answers are sent and the process ends. */
    private int runObserver(JsonNode req) throws Exception {
        kind = req.path("kind").asText();
        JsonNode spec = req.get("properties");
        if (spec == null) {
            error("bad_observe", "an observer session needs the properties");
            return 2;
        }
        password = spec.path("password").asText("");
        streamSpec = spec;
        try {
            Props.build(kind, req.path("mirrorId").asText(), spec, StateDir.get(), false);
            sendReady();
            // A read of the source (a COUNT(*) or the rows of a large table for the verification) can run for hours and kingresd
            // sends nothing meanwhile, so there is no silence watchdog here (H3): a reader thread takes what comes, ends the
            // session on Stop or on the end of the connection, and a write to a closed connection ends it too.
            Thread rd = new Thread(this::observerReader, "observer-reader");
            rd.setDaemon(true);
            rd.start();
            new Observer(fr, kind, spec).answer(req);
        } catch (IllegalArgumentException e) {
            error("property_rejected", redact(e.getMessage()));
            return 2;
        }
        // the applier ends the session with Stop (or by closing the connection); 10 s at most
        done.set(true);
        return 0;
    }

    /** The frames of the applier in an observer session: all ignored but Stop and the end of the connection, which end the process (a read of the source may be running). */
    private void observerReader() {
        try {
            while (true) {
                JsonNode f = fr.read();
                if (f == null || "stop".equals(f.path("t").asText())) {
                    break;
                }
            }
        } catch (IOException | RuntimeException e) {
            System.err.println("bad frame from kingresd: " + redact(String.valueOf(e)));
        }
        halt(0);
    }

    private void observeInStream(JsonNode req) {
        JsonNode spec = streamSpec;
        if (spec == null) {
            return;
        }
        Thread t = new Thread(() -> {
            try {
                new Observer(fr, kind, spec).answer(req);
            } catch (IOException | RuntimeException e) {
                System.err.println("observe: " + redact(String.valueOf(e)));
            }
        }, "observe");
        t.setDaemon(true);
        t.start();
    }

    private boolean peerAllowed() {
        return peerAllowed(System.getenv("KINGRES_CDC_PEER_USER"));
    }

    /**
     * A peer is checked whenever the service names the user it expects (the unit and the container launcher always do). With no
     * name set (a test harness that pipes the frames through standard input) nothing is checked; with a name set, an inherited
     * channel that is not a socket, or none at all, is refused (L4: it used to pass).
     */
    boolean peerAllowed(String want) {
        if (want == null) {
            return true;
        }
        try {
            java.nio.channels.Channel c = inheritedChannel();
            if (c instanceof java.nio.channels.SocketChannel sc) {
                Object p = sc.getOption(jdk.net.ExtendedSocketOptions.SO_PEERCRED);
                return p instanceof jdk.net.UnixDomainPrincipal u && u.user().getName().equals(want);
            }
        } catch (Exception e) {
            return false;
        }
        return false;
    }

    /** Test seam. */
    java.nio.channels.Channel inheritedChannel() throws IOException {
        return System.inheritedChannel();
    }

    private void startEngine(JsonNode start) throws Exception {
        kind = start.path("kind").asText();
        String mirror = start.path("mirrorId").asText();
        JsonNode token = start.get("token");
        MemoryOffsetStore.seed = token == null || token.isNull() ? null : Frames.JSON.writeValueAsString(token);
        JsonNode spec = start.get("properties");
        if (spec.has("frameMaxBytes")) { // cdc.frameMaxBytes of the cluster (the receiver and the runner use one bound)
            frameMax = Props.frameMaxOf(spec);
            fr.setMax(frameMax);
        }
        streamSpec = spec;
        password = spec.path("password").asText("");
        if (spec.has("signalTable")) {
            String[] sp = spec.get("signalTable").asText().split("\\.");
            signalKey = sp.length >= 2 ? sp[sp.length - 2] + "." + sp[sp.length - 1] : spec.get("signalTable").asText();
        }
        String stateDir = StateDir.get();
        if (spec.has("heartbeatTable")) {
            heartbeatKey = spec.get("heartbeatTable").asText();
        }
        if (mirror.matches("[A-Za-z0-9_-]{1,64}")) { // Props.build rejects any other id below
            boolean hasToken = token != null && !token.isNull();
            Props.discardStaleHistory(stateDir, mirror, hasToken);
            // a resume whose schema history is gone (a new pod, a new leader) starts in recovery mode; an intact history keeps the plain resume
            if (hasToken && spec instanceof com.fasterxml.jackson.databind.node.ObjectNode on) {
                String asked = spec.has("snapshotMode") ? spec.get("snapshotMode").asText() : "initial";
                String mode = Props.snapshotModeFor(asked, true, Props.historyMissing(stateDir, mirror));
                if (!mode.equals(asked)) {
                    on.put("snapshotMode", mode);
                }
            }
        }
        Properties p = Props.build(kind, mirror, spec, stateDir);
        if ("sqlserver".equals(kind)) { // one point in time for the snapshot when the database allows it (found by the end-to-end trial: a delete during the read left an update to replay on a row that was not there)
            try (java.sql.Connection c = new Observer(fr, kind, spec).connect()) {
                if (SqlServerLevel.snapshotIsolation(c)) {
                    p.put("snapshot.isolation.mode", "snapshot");
                }
            } catch (Exception e) {
                System.err.println("sqlserver snapshot isolation not read: " + redact(e.getMessage()));
            }
        }
        prefix = p.getProperty("topic.prefix");
        if (heartbeatKey != null) { // Db2 (P25-19): the runner writes the heartbeat row itself, from now on (see Db2HeartbeatWriter)
            Observer named = new Observer(fr, kind, spec).named(Props.CONNECTOR_APPLICATION);
            Thread w = new Thread(new Db2HeartbeatWriter(named::connect, heartbeatKey, Props.heartbeatSeconds(spec), done::get), "db2-heartbeat");
            w.setDaemon(true);
            w.start();
        }
        sendReady();
        java.util.Queue<String[]> replaced = new java.util.concurrent.ConcurrentLinkedQueue<>();
        ZeroDates.converted = (table, column) -> replaced.add(new String[] {table, column});
        // told only when an event of the table has passed the key check: a key column pauses the mirror and its value is never written
        replacedColumns = table -> {
            for (String column : takeReplaced(replaced, table)) {
            try {
                ObjectNode j = Frames.JSON.createObjectNode();
                j.put("t", "journal");
                j.put("code", "zero_date_converted");
                j.put("table", table);
                j.put("column", column);
                fr.write(j);
            } catch (IOException e) {
                System.err.println("journal frame not sent: " + redact(e.getMessage()));
            }
            }
        };
        KingresNotificationChannel.handler = n -> {
            try {
                ObjectNode m = Frames.JSON.createObjectNode();
                m.put("t", "snapshotMark");
                m.put("type", n.getType());
                // L10: this frame is written by the connector's notification thread and can overtake rows of the same table that are still
                // queued (design section 8): a table with rows is complete at the event whose snapshot.last is true, and only a table with
                // no row at all needs a mark. The frame itself is unchanged so that the recorded corpora stay valid.
                m.put("aggregateType", n.getAggregateType());
                m.set("data", Frames.JSON.valueToTree(n.getAdditionalData()));
                fr.write(m);
            } catch (IOException e) {
                System.err.println("snapshot mark not sent: " + redact(e.getMessage()));
            }
        };
        ExecutorService ex = Executors.newSingleThreadExecutor(r -> new Thread(r, "engine"));
        DebeziumEngine<ChangeEvent<SourceRecord, SourceRecord>> e = DebeziumEngine.create(Connect.class)
            .using(p)
            .using((success, message, error) -> {
                if (!done.get()) {
                    if (error != null && "1".equals(System.getenv("KINGRES_CDC_TEST_PLAINTEXT"))) {
                        error.printStackTrace(); // the trials only: the stack of an engine failure
                    }
                    String code = success ? "engine_ended" : mapFailure(message, error);
                    try {
                        // a conversion failure names its column; its causes can quote the value, so they are not sent
                        String text = "conversion_failed".equals(code) ? withoutValues(message, error) : safeCauses(message, error) + probe(message);
                        error(code, redact(text + where(error)));
                    } catch (IOException ignored) {
                        // the connection is gone
                    }
                    halt(success ? 0 : 1);
                }
            })
            .notifying(this::handleBatch)
            .build();
        engine = e;
        ex.execute(e);
    }

    /** Debezium reports a failed connection or TLS validation without the driver's reason (the cause chain is empty). The runner repeats the connection once with the same properties and the same driver and adds what the driver says (a refused password, an untrusted certificate, a closed port). */
    private String probe(String message) {
        JsonNode spec = streamSpec;
        if (spec == null || message == null || !(message.contains("connection") || message.contains("Connection") || message.contains("validation") || message.contains("Unable to connect") || message.contains("not valid"))) {
            return "";
        }
        try (java.sql.Connection c = new Observer(fr, kind, spec).connect()) {
            return " | probe: the same connection from the runner succeeded";
        } catch (Exception e) {
            return " | probe: " + withCauses(e.getClass().getSimpleName() + ": " + e.getMessage(), e.getCause());
        }
    }

    /** The first frames of the innermost cause (a failure like "NoSuchElementException: No value present" says nothing of where it came from). */
    static String where(Throwable t) {
        if (t == null) {
            return "";
        }
        Throwable r = t;
        for (int i = 0; i < 20 && r.getCause() != null && r.getCause() != r; i++) {
            r = r.getCause();
        }
        StackTraceElement[] st = r.getStackTrace();
        StringBuilder b = new StringBuilder(" | at");
        for (int i = 0; i < Math.min(14, st.length); i++) {
            b.append(' ').append(st[i].getClassName().replaceAll("^.*\\.", "")).append('.').append(st[i].getMethodName()).append(':').append(st[i].getLineNumber());
        }
        return st.length == 0 ? "" : b.toString();
    }

    static String mapFailure(String message, Throwable t) {
        String m = String.valueOf(message) + (t == null ? "" : " " + t);
        if (m.contains("no longer available") || m.contains("Could not find first log file name")
            || m.contains("purged") || m.contains("not available") && m.contains("binlog")) {
            return "position_lost";
        }
        if (t instanceof Convert.Unrepresentable || m.contains("Unrepresentable")) {
            return "unrepresentable_value";
        }
        // Debezium names the table and the column; the same value fails at every start, so the mirror pauses and is not restarted
        Throwable c = t;
        for (int i = 0; i < 20 && c != null; i++, c = c.getCause()) {
            m += " " + c.getMessage();
        }
        if (m.contains("Failed to properly convert")) {
            return "conversion_failed";
        }
        // MariaDB says only in a cause that the binary log is gone. Narrow texts: the causes of another failure can hold names and statements of the source
        if (m.contains("Could not find first log file name") || m.contains("Could not find GTID state requested") || m.contains("binlog files have been purged")
            || m.contains("purged required binary logs")) {
            return "position_lost";
        }
        return "engine_failed";
    }

    private void handleBatch(List<ChangeEvent<SourceRecord, SourceRecord>> records,
                             DebeziumEngine.RecordCommitter<ChangeEvent<SourceRecord, SourceRecord>> committer) throws InterruptedException {
        try {
            for (ChangeEvent<SourceRecord, SourceRecord> ce : records) {
                handle(ce.value());
                committer.markProcessed(ce);
            }
            flushSnapshot();
            committer.markBatchFinished();
        } catch (IOException | RuntimeException ex) {
            try {
                String code = codeOf(ex);
                // an unexpected failure's message can quote a row's value: only its class and place are sent
                String text = "conversion_failed".equals(code) && !(ex instanceof IOException) ? ex.getClass().getSimpleName() + where(ex) : ex.getMessage();
                error(code, redact(text));
            } catch (IOException ignored) {
                // gone
            }
            halt(1);
        }
    }

    /** The kinds of exception whose text quotes the value that could not be handled. */
    private static boolean quotesValues(Throwable c) {
        return c instanceof IllegalArgumentException || c instanceof java.time.DateTimeException || c instanceof ArithmeticException || c instanceof ClassCastException
            || c instanceof org.apache.kafka.connect.errors.DataException || c instanceof com.fasterxml.jackson.core.JsonProcessingException
            || c instanceof java.sql.SQLDataException || c instanceof java.sql.SQLIntegrityConstraintViolationException;
    }

    /** Words of the failures a user has to act on: connection, permission, log position, configuration. */
    private static final java.util.regex.Pattern SAFE_TEXT = java.util.regex.Pattern.compile("(?i)access denied|permission (was )?denied|insufficient privileges|not authori[sz]ed|SQL0551N|ORA-01017|ORA-01031"
        + "|communications link failure|connection (refused|reset|timed out|closed)|unable to connect"
        + "|no longer available|could not find first log file|purged|binlog_format|binlog_row_image|binary log is not|server_id|server_uuid"
        + "|connector configuration is not valid|db history topic is missing|not enabled for (cdc|change data capture)|cdc is not enabled|supplemental log|archivelog");

    /** Whether the text of this cause is known to hold no row value. */
    static boolean safeText(Throwable c) {
        String type = c.getClass().getName();
        if (c instanceof Convert.Unrepresentable || type.equals("io.debezium.text.ParsingException")) {
            return true; // our own fixed texts; a DDL statement of the source (the control plane reads this one)
        }
        if (quotesValues(c)) {
            return false;
        }
        if (c instanceof java.net.SocketException || c instanceof java.net.UnknownHostException || c instanceof java.net.SocketTimeoutException
            || c instanceof javax.net.ssl.SSLException || c instanceof java.security.GeneralSecurityException || c instanceof java.nio.file.FileSystemException
            || type.startsWith("com.github.shyiko.mysql.binlog.network.")) {
            return true;
        }
        if (c instanceof java.sql.SQLException s) {
            String state = String.valueOf(s.getSQLState());
            if (state.startsWith("08") || state.startsWith("28")) {
                return true;
            }
        }
        return c.getMessage() != null && SAFE_TEXT.matcher(c.getMessage()).find();
    }

    /** The class names of up to six causes, with the texts of those that hold no row value. */
    static String safeCauses(String message, Throwable t) {
        String head = message == null ? "" : message;
        boolean values = false;
        int depth = 0;
        for (Throwable c = t; c != null && depth < 20; c = c.getCause() == c ? null : c.getCause(), depth++) {
            if (quotesValues(c)) {
                values = true;
                String m = c.getMessage();
                if (m != null && !m.isBlank() && head.contains(m)) {
                    head = ""; // the engine's sentence is the value's own text, with or without a colon
                }
            }
        }
        // Debezium's own sentence can end in the text of the exception: past the colon it is kept only for the failures a user has to act on
        if (head.indexOf(':') >= 0 && (values || !SAFE_TEXT.matcher(head).find())) {
            head = head.substring(0, head.indexOf(':'));
        }
        StringBuilder b = new StringBuilder(head);
        int n = 0;
        for (Throwable c = t; c != null && n < 6; c = c.getCause() == c ? null : c.getCause(), n++) {
            b.append(b.isEmpty() ? "" : " | ").append(c.getClass().getSimpleName());
            if (c.getMessage() != null && safeText(c)) {
                b.append(": ").append(c.getMessage());
            }
        }
        return b.toString();
    }

    /** The class names of the causes, and only the texts that Debezium writes about a column (table, column and type, never a value). */
    static String withoutValues(String message, Throwable t) {
        StringBuilder b = new StringBuilder();
        int n = 0;
        for (Throwable c = t; c != null && n < 6; c = c.getCause() == c ? null : c.getCause(), n++) {
            b.append(b.isEmpty() ? "" : " | ").append(c.getClass().getSimpleName());
            String m = c.getMessage();
            if (m != null && m.startsWith("Failed to properly convert")) {
                java.util.regex.Matcher w = CONVERT_TEXT.matcher(m);
                if (w.find()) {
                    b.append(": ").append(w.group());
                }
            }
        }
        return b.isEmpty() ? "the engine could not convert a value" : b.toString();
    }

    private static final java.util.regex.Pattern CONVERT_TEXT = java.util.regex.Pattern.compile("^Failed to properly convert (?:data|key|default) value for '[^']*' of type [A-Za-z0-9_ ]+");

    /** A failure that ends the session with a code of its own (txn_incomplete, row_too_large). */
    static final class Fatal extends RuntimeException {
        final String code;

        Fatal(String code, String message) {
            super(message);
            this.code = code;
        }
    }

    private java.util.function.Consumer<String> replacedColumns = table -> { };

    /** Takes the columns of one table out of the queue of replaced values; the other tables wait for their own event. */
    static List<String> takeReplaced(java.util.Queue<String[]> replaced, String table) {
        List<String> out = new ArrayList<>();
        for (var i = replaced.iterator(); i.hasNext(); ) {
            String[] r = i.next();
            if (r[0].equals(table)) {
                out.add(r[1]);
                i.remove();
            }
        }
        return out;
    }

    /**
     * A zero date that was replaced in a key column: the source's distinct keys would be one key on the target, and a later row would overwrite
     * an earlier one. The mirror pauses before anything of such a column is applied.
     */
    static void zeroDateKey(String table, Schema keySchema) {
        if (keySchema == null) {
            return;
        }
        for (org.apache.kafka.connect.data.Field f : keySchema.fields()) {
            if (ZeroDates.substituted(table, f.name())) {
                throw new Fatal("zero_date_in_key", "the key column " + table + "." + f.name() + " holds a zero date, which the target cannot keep apart from other keys");
            }
        }
    }

    static String codeOf(Exception ex) {
        if (ex instanceof Fatal f) {
            return f.code;
        }
        return ex instanceof Convert.Unrepresentable ? "unrepresentable_value" : "conversion_failed";
    }

    /** Ends the process at once (no shutdown hooks run): the trust store files made for the drivers are removed first (M9). */
    static void halt(int rc) {
        TrustStore.cleanup();
        Runtime.getRuntime().halt(rc);
    }

    // ---------------------------------------------------------------- records

    void handle(SourceRecord r) throws IOException {
        String topic = r.topic();
        if (topic.equals(prefix + ".transaction")) {
            transaction(r);
        } else if (topic.startsWith("__debezium-heartbeat")) {
            heartbeat(r);
        } else if (topic.equals(prefix)) {
            schemaChange(r);
        } else if (r.value() instanceof Struct v && v.schema().field("op") != null) {
            data(r, v);
        }
    }

    private void transaction(SourceRecord r) throws IOException {
        Struct v = (Struct) r.value();
        String status = v.getString("status");
        String id = v.getString("id");
        if ("BEGIN".equals(status)) {
            if (open != null) { // the connectors deliver one transaction at a time: a second BEGIN would silently drop the events buffered so far (M2)
                throw new Fatal("txn_incomplete", "transaction " + id + " begins while " + open.id + " is open with " + open.received + " events");
            }
            flushSnapshot();
            Open nw = new Open();
            nw.id = id;
            open = nw;
            return;
        }
        if (open == null || !open.id.equals(id)) {
            return; // the END of the transaction we were resumed after (R3): nothing to send
        }
        long expected = 0;
        List<Struct> dcs = v.getArray("data_collections");
        if (dcs != null) {
            for (Struct dc : dcs) {
                expected += dc.getInt64("event_count");
            }
        }
        if (expected != open.received) {
            throw new Fatal("txn_incomplete", "transaction " + id + " has " + open.received + " events, END says " + expected);
        }
        Open o = open;
        boolean positional = "db2".equals(kind) || "sqlserver".equals(kind);
        if (positional && o.lastOffset == null) {
            // Only events of the signal table (never sent on): the END record of these two kinds carries the position of the NEXT
            // transaction, which is not ours to commit (M1). Nothing is sent and nothing advances; the next transaction or heartbeat moves the position.
            open = null;
            if (levelNonce != null) {
                checkLevel();
            }
            return;
        }
        Map<String, ?> endOff = positional ? o.lastOffset : r.sourceOffset();
        String processed = processedOf(kind, endOff, o.id);
        long commitMicros = v.getInt64("ts_ms") * 1000L;
        // H1: the transaction stays "open" and the processed position stays behind until the Txn frame is written. emitTxn can wait for the
        // window, and a Level frame that arrived meanwhile must not be answered before the last Txn it covers.
        emitTxn(o.id, o.events, o.fragment, true, commitMicros, position(endOff, o.id, false));
        processedGtids = processed;
        open = null;
        if (levelNonce != null) { // after the writes above: either this thread sees the nonce, or the reader thread sees open == null
            checkLevel();
        }
    }

    /** The ordering key of a record for the kinds that have no GTID: the commit LSN or SCN as the connector writes it. */
    static String orderOf(String kind, Map<String, ?> off) {
        Object v = "oracle".equals(kind) ? off.get("commit_scn") : off.get("commit_lsn");
        if (v == null) {
            return null;
        }
        String s = String.valueOf(v);
        if ("NULL".equals(s)) { // a snapshot offset of SQL Server and Db2 carries the text NULL: no order yet
            return null;
        }
        // Oracle (Debezium 3.7): commit_scn is "<scn>:<n>:<transaction id>"; the order is the SCN alone, decimal (the transaction id is the tie breaker, design section 4)
        return "oracle".equals(kind) && s.indexOf(':') > 0 ? s.substring(0, s.indexOf(':')) : s;
    }

    /** What a level answer compares: the executed GTID set (MySQL kinds) or the position the reading has reached. */
    static String processedOf(String kind, Map<String, ?> off, String txnId) {
        switch (kind) {
            case "mysql":
            case "mariadb":
                if ("mysql".equals(kind) && (off.get("gtids") == null || String.valueOf(off.get("gtids")).isBlank()) && off.get("file") != null && off.get("pos") != null) {
                    return off.get("file") + ":" + off.get("pos"); // GTID mode off: the binary log coordinates
                }
                return GtidSets.add(kind, String.valueOf(off.get("gtids")), txnId);
            case "oracle":
                return String.valueOf(off.get("scn"));
            default:
                Object c = off.get("commit_lsn");
                return c == null || "NULL".equals(String.valueOf(c)) ? null : String.valueOf(c);
        }
    }

    private ObjectNode position(SourceRecord r, String gtid, boolean snapshot) {
        return position(r.sourceOffset(), gtid, snapshot);
    }

    private ObjectNode position(Map<String, ?> off, String gtid, boolean snapshot) {
        ObjectNode p = Frames.JSON.createObjectNode();
        p.put("kind", kind);
        boolean gtidOn = "mariadb".equals(kind) || ("mysql".equals(kind) && off.get("gtids") != null && !String.valueOf(off.get("gtids")).isBlank());
        if (gtid != null && gtidOn) { // only the GTID kinds have one (MySQL with GTID mode off is ordered by its binary log coordinates and its transaction id is not a GTID); the others are ordered by "order" and tied by the transaction id
            p.put("gtid", gtid);
        }
        p.set("token", Frames.JSON.valueToTree(off));
        String ord = orderOf(kind, off);
        if (ord != null) {
            p.put("order", ord);
        }
        if (off.get("file") != null) {
            p.put("file", String.valueOf(off.get("file")));
            p.put("pos", Long.parseLong(String.valueOf(off.get("pos"))));
        }
        if (snapshot) {
            p.put("snapshot", true);
        }
        return p;
    }

    private void data(SourceRecord r, Struct v) throws IOException {
        String op = v.getString("op");
        Struct src = v.getStruct("source");
        String schema = src.schema().field("schema") != null && src.getString("schema") != null ? src.getString("schema") : src.getString("db");
        String table = src.getString("table");
        Schema rowSchema = (v.schema().field("after") != null ? v.schema().field("after") : v.schema().field("before")).schema();
        String key = schema + "." + table;
        if (ignoredTable(key)) { // an event of the signal or the heartbeat table is the connector's own bookkeeping: counted for the END check, never sent
            if (open != null) {
                open.received++;
            }
            return;
        }
        ObjectNode ev = Frames.JSON.createObjectNode();
        ev.put("op", op);
        int sid;
        if (!"t".equals(op)) {
            sid = structure(key, schema, table, rowSchema, r.keySchema());
        } else if (structIds.containsKey(key)) {
            sid = structIds.get(key)[0];
        } else {
            // a truncate that is the first event of the table in this process (a restart replays it): the record has no key schema, so the structure is read from the source
            sid = structureFromSource(key, schema, table);
        }
        ev.put("structureId", sid);
        zeroDateKey(key, r.keySchema());
        replacedColumns.accept(key);
        List<Field> cols = rowSchema.fields();
        long bytes = 64;
        if (v.get("before") != null && !"r".equals(op) && !"c".equals(op)) {
            Struct b = v.getStruct("before");
            if (b != null) {
                ev.set("before", Convert.row(b, cols));
                bytes += jsonBytes(ev.get("before"));
            }
        }
        Struct a = v.schema().field("after") == null ? null : v.getStruct("after");
        if (a != null) {
            ev.set("after", Convert.row(a, cols));
            bytes += jsonBytes(ev.get("after"));
        }
        if (bytes > frameCap()) { // M4: sizes are serialized bytes, and one event that cannot fit in any frame is said by name
            throw new Fatal("row_too_large", rowTooLarge(key, ev, cols, bytes));
        }
        if ("r".equals(op)) {
            String s = src.getString("snapshot");
            ObjectNode sn = ev.putObject("snapshot");
            sn.put("last", "last".equals(s) || "last_in_data_collection".equals(s));
            sn.put("table", key);
            snapEvents.add(ev);
            snapSizes.add(bytes);
            snapCount = snapEvents.size();
            snapOffset = position(r, null, true);
            snapBytes += bytes;
            if (snapEvents.size() >= 500 || snapBytes > frameMax / 3) {
                flushSnapshot();
            }
            return;
        }
        Open o = open;
        if (o != null) {
            if (!o.events.isEmpty() && o.bytes + bytes > frameCap()) { // this event does not fit with the others: they go first
                emitFragment(o);
            }
            o.lastOffset = r.sourceOffset();
            ev.put("ord", o.received);
            o.received++;
            o.events.add(ev);
            o.bytes += bytes;
            if (o.bytes > frameMax / 3) { // a large transaction goes out in fragments
                emitFragment(o);
            }
            return;
        }
        // an event outside any transaction (a truncate; an engine that sends no BEGIN/END): its own Txn at its own position
        ev.put("ord", 0);
        String id = src.schema().field("gtid") != null && src.getString("gtid") != null ? src.getString("gtid")
            : "pos-" + r.sourceOffset().get("file") + ":" + r.sourceOffset().get("pos");
        List<ObjectNode> one = new ArrayList<>();
        one.add(ev);
        emitTxn(id, one, 0, true, src.getInt64("ts_ms") * 1000L, position(r, id, false));
    }

    /** The structure of a table that no row of this process has named yet, read from the source's catalog (the observer's read); 0 when it cannot be read. */
    private static final long STRUCT_RETRY_NANOS = 30_000_000_000L;
    private final java.util.Map<String, Long> structFailed = new java.util.concurrent.ConcurrentHashMap<>();

    private int structureFromSource(String key, String schema, String table) throws IOException {
        if (streamSpec == null) {
            return 0;
        }
        Long failedAt = structFailed.get(key);
        if (failedAt != null && System.nanoTime() - failedAt < STRUCT_RETRY_NANOS) { // a table that could not be read is not looked up again for a while
            return 0;
        }
        Observer o = new Observer(fr, kind, streamSpec);
        try (java.sql.Connection c = o.connect()) {
            ObjectNode d = o.structure(c, 0, schema + "." + table);
            d.remove("observeId");
            d.put("fromCatalog", true); // not the connector's own descriptor: the control plane plans with it but does not record or compare it (C8)
            int sid = nextStructId++;
            d.put("structureId", sid);
            structIds.put(key, new int[] {sid});
            structDigest.put(key, ""); // a row of the table later brings the connector's own descriptor, which replaces this one under a new id
            fr.write(d);
            return sid;
        } catch (java.sql.SQLException e) {
            System.err.println("structure of " + key + " not read: " + redact(e.getMessage()));
            structFailed.put(key, System.nanoTime());
            return 0;
        }
    }

    private int structure(String key, String schema, String table, Schema rowSchema, Schema keySchema) throws IOException {
        ObjectNode d = Convert.descriptor(schema, table, rowSchema, keySchema, 0);
        String digest = d.get("digest").asText();
        int[] id = structIds.get(key);
        if (id != null && digest.equals(structDigest.get(key))) {
            return id[0];
        }
        int sid = nextStructId++;
        d.put("structureId", sid);
        structIds.put(key, new int[] {sid});
        structDigest.put(key, digest);
        fr.write(d);
        return sid;
    }

    /** The serialized size of a JSON value, in bytes (M4: the frame bound is in bytes, a character can be up to six). */
    static long jsonBytes(com.fasterxml.jackson.databind.JsonNode n) throws IOException {
        return Frames.JSON.writeValueAsBytes(n).length;
    }

    /** What one event may weigh: the frame bound less the room of the frame's own fields. */
    long frameCap() {
        return frameMax - Math.min(64 * 1024, frameMax / 8);
    }

    private String rowTooLarge(String table, ObjectNode ev, List<Field> cols, long bytes) throws IOException {
        String worst = "";
        long worstBytes = -1;
        for (String img : new String[] {"before", "after"}) {
            JsonNode row = ev.get(img);
            for (int i = 0; row != null && i < row.size() && i < cols.size(); i++) {
                long b = jsonBytes(row.get(i));
                if (b > worstBytes) {
                    worstBytes = b;
                    worst = cols.get(i).name();
                }
            }
        }
        return "a change of table " + table + " is " + bytes + " bytes, above the frame bound of " + frameMax + " bytes (cdc.frameMaxBytes); the largest column is "
            + worst + " (" + worstBytes + " bytes): raise cdc.frameMaxBytes or leave the column out of the mirror";
    }

    /** Sends the events collected so far of a large transaction as a fragment that is not final. */
    private void emitFragment(Open o) throws IOException {
        emitTxn(o.id, new ArrayList<>(o.events), o.fragment++, false, 0, null);
        o.events.clear();
        o.bytes = 0;
    }

    /**
     * Sends the buffered snapshot rows (initial or incremental) as Txn frames of their own. While fragments of a transaction are
     * in flight nothing else may take a sequence number between them (H2: the receiver checks every fragment against the number
     * of its transaction), so the rows wait for the final fragment; they are sent at the end of the batch or at the next BEGIN.
     */
    void flushSnapshot() throws IOException {
        Open o = open;
        if (snapEvents.isEmpty() || o != null && o.fragment > 0) {
            return;
        }
        List<ObjectNode> ev = new ArrayList<>(snapEvents);
        List<Long> sz = new ArrayList<>(snapSizes);
        ObjectNode pos = (ObjectNode) snapOffset;
        snapEvents.clear();
        snapSizes.clear();
        snapBytes = 0;
        int from = 0;
        long acc = 0;
        for (int i = 0; i <= ev.size(); i++) {
            boolean end = i == ev.size();
            if (!end && i > from && acc + sz.get(i) > frameMax / 3 || end && i > from) {
                List<ObjectNode> part = new ArrayList<>(ev.subList(from, i));
                for (int k = 0; k < part.size(); k++) {
                    part.get(k).put("ord", k);
                }
                emitTxn("snapshot-" + (seq + 1), part, 0, true, System.currentTimeMillis() * 1000L, pos);
                from = i;
                acc = 0;
            }
            if (!end) {
                acc += sz.get(i);
            }
        }
        snapCount = 0;
    }

    void emitTxn(String id, List<ObjectNode> events, int fragment, boolean fin, long commitMicros, ObjectNode pos)
        throws IOException {
        ObjectNode t = Frames.JSON.createObjectNode();
        t.put("t", "txn");
        t.put("txnId", id);
        long mySeq = fin ? ++seq : seq + 1;
        t.put("seq", mySeq);
        t.put("fragment", fragment);
        t.put("final", fin);
        if (fin) {
            t.put("commitTime", commitMicros);
            t.set("position", pos);
        }
        ArrayNode ea = t.putArray("events");
        for (ObjectNode e : events) {
            ea.add(e);
        }
        long size = Frames.JSON.writeValueAsBytes(t).length + 4L;
        // A fragment that is not final is not counted in the window: the applier acknowledges a transaction only when it is
        // whole (C4), so a transaction above the window would wait for an ack that cannot come (found by the X5 trial of a
        // 400000 row transaction). The bound for the fragments is the connection itself: a receiver that stops reading blocks
        // this write, and the spool's quota is what makes it stop.
        if (fin) {
            acquire(size);
            synchronized (winLock) {
                windowQ.add(new long[] {mySeq, size});
            }
        }
        fr.write(t);
    }

    void heartbeat(SourceRecord r) throws IOException {
        if (open != null || snapCount > 0) {
            return; // a position taken inside a transaction would be past something a crash loses (section 4)
        }
        processedGtids = processedOf(kind, r.sourceOffset(), null);
        if (levelNonce != null) {
            checkLevel();
        }
        ObjectNode h = Frames.JSON.createObjectNode();
        h.put("t", "heartbeat");
        long hseq = ++seq; // the same counter as the transactions (cce.Heartbeat.Seq): an Ack of it releases the window of an idle producer
        h.put("seq", hseq);
        h.set("position", position(r, null, false));
        Struct v = (Struct) r.value();
        h.put("commitTime", v.getInt64("ts_ms") * 1000L);
        fr.write(h);
    }


    /** The answer to a Level frame (R7): sent once the reading has passed the target, after every Txn up to there. */
    private synchronized void checkLevel() {
        String nonce = levelNonce;
        if (nonce == null || open != null || snapCount > 0) {
            return;
        }
        if (levelTarget == null || levelTarget.isBlank()) {
            levelNonce = null;
            try {
                error("level_target_empty", "the level target is empty");
            } catch (IOException ignored) {
                // gone
            }
            return;
        }
        String reached = processedGtids;
        boolean covered;
        try {
            covered = GtidSets.covers(kind, reached, levelTarget);
        } catch (RuntimeException e) { // a target that is not a position of this kind (a NumberFormatException of the Oracle or Db2 text, L9): an answer for the applier, not the end of the runner
            levelNonce = null;
            try {
                error("level_target_invalid", "the level target is not a position of the " + kind + " kind");
            } catch (IOException ignored) {
                // gone
            }
            return;
        }
        if (!covered) {
            return;
        }
        levelNonce = null;
        try {
            ObjectNode a = Frames.JSON.createObjectNode();
            a.put("t", "levelReached");
            a.put("nonce", nonce);
            a.put("readPosition", reached);
            fr.write(a);
        } catch (IOException e) {
            System.err.println("level answer not sent: " + redact(e.getMessage()));
        }
    }

    private void schemaChange(SourceRecord r) throws IOException {
        if (!(r.value() instanceof Struct v) || v.schema().field("ddl") == null) {
            return;
        }
        String ddl = v.getString("ddl");
        if (ddl != null && ddl.length() > 8192) {
            ddl = ddl.substring(0, 8192);
        }
        List<Struct> tcs = v.schema().field("tableChanges") == null ? null : v.getArray("tableChanges");
        if (tcs == null || tcs.isEmpty()) {
            sendSchemaChange(null, "other", ddl, r);
            return;
        }
        for (Struct tc : tcs) {
            if (ignoredTable(tc.getString("id"))) { // the heartbeat table and the signal table are not the mirror's: no frame about their structure
                continue;
            }
            String k = tc.getString("type").toLowerCase(java.util.Locale.ROOT);
            sendSchemaChange(tc.getString("id"), k, ddl, r);
        }
    }

    private void sendSchemaChange(String table, String k, String ddl, SourceRecord r) throws IOException {
        ObjectNode s = Frames.JSON.createObjectNode();
        s.put("t", "schemaChange");
        s.put("table", table == null ? "" : table.replace("\"", "").replace("`", ""));
        s.put("kind", k);
        s.put("text", ddl == null ? "" : ddl);
        s.set("position", position(r, null, false));
        fr.write(s);
    }

    // ---------------------------------------------------------------- window, signals, supervision

    private void acquire(long bytes) {
        synchronized (winLock) {
            while (inflight > 0 && inflight + bytes > inflightCap && !done.get()) {
                try {
                    winLock.wait(1000);
                } catch (InterruptedException e) {
                    Thread.currentThread().interrupt();
                    return;
                }
            }
            inflight += bytes;
        }
    }

    void release(long upToSeq) {
        synchronized (winLock) {
            while (!windowQ.isEmpty() && windowQ.peekFirst()[0] <= upToSeq) {
                inflight -= windowQ.pollFirst()[1];
            }
            winLock.notifyAll();
        }
    }

    private void signal(JsonNode f) throws IOException {
        DebeziumEngine<?> e = engine;
        if (e == null) {
            return;
        }
        String type = f.path("type").asText();
        if (!type.equals("execute-snapshot") && !type.equals("stop-snapshot") && !type.equals("pause-snapshot")
            && !type.equals("resume-snapshot")) {
            error("signal_refused", type);
            return;
        }
        JsonNode spec = streamSpec;
        java.util.Set<String> tables = new java.util.HashSet<>();
        if (spec != null) {
            for (JsonNode t : spec.path("tables")) {
                tables.add(t.asText());
            }
        }
        String bad = signalDataProblem(type, f.get("data"), tables);
        if (bad != null) {
            error("signal_refused", type + ": " + bad);
            return;
        }
        Map<String, Object> add = new HashMap<>();
        e.getSignaler().signal(new DebeziumEngine.Signal(f.path("id").asText(), type, f.has("data") ? f.get("data").toString() : "{}", add));
    }

    private static final java.util.regex.Pattern SIGNAL_ID = java.util.regex.Pattern.compile("[A-Za-z0-9_$.#-]{1,200}");
    private static final String FILTER_COL = "[`\"\\[]?[A-Za-z0-9_$#]{1,128}[`\"\\]]?";
    private static final String FILTER_LIT = "(?:-?[0-9]{1,40}(?:\\.[0-9]{1,40})?|'[^'\\\\;\\u0000-\\u001f]{0,200}')";
    private static final String FILTER_TERM = FILTER_COL + " ?(?:=|<>|!=|<=|>=|<|>) ?" + FILTER_LIT;
    private static final java.util.regex.Pattern SIGNAL_FILTER = java.util.regex.Pattern.compile(FILTER_TERM + "(?: AND " + FILTER_TERM + "){0,15}");

    /** A table of the mirror, as the spec names it or with the connector's database part in front of it. */
    private static boolean inMirror(java.util.Set<String> mirror, String name) {
        for (String m : mirror) {
            if (name.equals(m) || name.endsWith("." + m)) {
                return true;
            }
        }
        return false;
    }

    /**
     * The closed list for the data of a signal (C9, L3): only the names the product uses, tables that are in the mirror, a chunk
     * type of the two Debezium knows, and conditions made only of a column, a comparison and a number or a plain quoted text joined
     * by AND. Returns the reason for a refusal, or null.
     */
    static String signalDataProblem(String type, JsonNode data, java.util.Set<String> mirrorTables) {
        if (data == null || data.isNull() || data.isMissingNode()) {
            return null;
        }
        if (!data.isObject()) {
            return "data is not an object";
        }
        if (type.equals("pause-snapshot") || type.equals("resume-snapshot")) {
            return data.size() == 0 ? null : "this signal takes no data";
        }
        for (java.util.Iterator<String> it = data.fieldNames(); it.hasNext();) {
            String n = it.next();
            if (!java.util.Set.of("data-collections", "type", "additional-conditions", "surrogate-key").contains(n)) {
                return "data name not in the closed list: " + n;
            }
        }
        JsonNode dc = data.get("data-collections");
        if (dc != null) {
            if (!dc.isArray() || dc.size() > 1000) {
                return "data-collections is not a list";
            }
            for (JsonNode t : dc) {
                if (!t.isTextual() || !SIGNAL_ID.matcher(t.asText()).matches() || !inMirror(mirrorTables, t.asText())) {
                    return "a data collection that is not a table of the mirror";
                }
            }
        }
        JsonNode ty = data.get("type");
        if (ty != null && !(ty.isTextual() && (ty.asText().equals("incremental") || ty.asText().equals("blocking")))) {
            return "type must be incremental or blocking";
        }
        JsonNode sk = data.get("surrogate-key");
        if (sk != null && !(sk.isTextual() && SIGNAL_ID.matcher(sk.asText()).matches())) {
            return "surrogate-key shape";
        }
        JsonNode ac = data.get("additional-conditions");
        if (ac != null) {
            if (!ac.isArray() || ac.size() > 1000) {
                return "additional-conditions is not a list";
            }
            for (JsonNode c : ac) {
                JsonNode t = c.get("data-collection");
                JsonNode fl = c.get("filter");
                if (!c.isObject() || c.size() != 2 || t == null || fl == null || !t.isTextual() || !fl.isTextual()
                    || !inMirror(mirrorTables, t.asText()) || !SIGNAL_FILTER.matcher(fl.asText()).matches()) {
                    return "an additional condition outside the closed grammar";
                }
            }
        }
        return null;
    }

    private void aliveLoop() {
        while (!done.get()) {
            try {
                Thread.sleep(5000);
                ObjectNode a = Frames.JSON.createObjectNode();
                a.put("t", "alive");
                Runtime rt = Runtime.getRuntime();
                a.put("rssBytes", rt.totalMemory() - rt.freeMemory());
                synchronized (winLock) {
                    a.put("queuedBytes", inflight);
                }
                a.put("connectorState", engine == null ? "starting" : "running");
                fr.write(a);
            } catch (Exception e) {
                return;
            }
        }
    }

    private void watchdog() {
        while (!done.get()) {
            try {
                Thread.sleep(2000);
            } catch (InterruptedException e) {
                return;
            }
            if (System.nanoTime() - lastRx > 60_000_000_000L) {
                System.err.println("no frame from kingresd for 60 s");
                halt(6);
            }
        }
    }

    private void shutdown() {
        done.set(true);
        synchronized (winLock) {
            winLock.notifyAll();
        }
        try {
            if (engine != null) {
                engine.close();
            }
        } catch (IOException ignored) {
            // closing
        }
    }

    void error(String code, String message) throws IOException {
        ObjectNode e = Frames.JSON.createObjectNode();
        e.put("t", "error");
        e.put("code", code);
        e.put("message", message == null ? "" : message);
        fr.write(e);
    }

    /** Removes the password (and anything that looks like one inside the text) from a message before it leaves the process. */
    /** The message of the engine plus the class and message of up to four causes (the driver's reason is only there). */
    static String withCauses(String message, Throwable t) {
        StringBuilder b = new StringBuilder(message == null ? "" : message);
        int n = 0;
        for (Throwable c = t; c != null && n < 4; c = c.getCause() == c ? null : c.getCause(), n++) {
            b.append(" | ").append(c.getClass().getSimpleName());
            if (c.getMessage() != null) {
                b.append(": ").append(c.getMessage());
            }
        }
        return b.toString();
    }

    String redact(String m) {
        return redact(m, password);
    }

    private static final java.util.regex.Pattern PASSWORD_FIELD = java.util.regex.Pattern.compile("\"password\"\\s*:\\s*\"(?:[^\"\\\\]|\\\\.)*\"?");

    static String redact(String m, String password) {
        if (m == null) {
            return "";
        }
        if (password != null && !password.isEmpty()) {
            m = m.replace(password, "***");
        }
        m = PASSWORD_FIELD.matcher(m).replaceAll("\"password\":\"***\""); // a parse error before the password is known can quote the Start frame
        return m.length() > 2000 ? m.substring(0, 2000) : m;
    }
}
