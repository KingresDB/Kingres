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
public final class Runner {
    static final int CCE_VERSION = 1;
    static final String RUNNER_VERSION = "0.1.0";

    private final Frames fr;
    private final long inflightCap;
    private final int frameMax;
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
    private Open open;
    private final List<ObjectNode> snapEvents = new ArrayList<>();
    private Object snapOffset;
    private long snapBytes;
    private volatile DebeziumEngine<ChangeEvent<SourceRecord, SourceRecord>> engine;
    private volatile String levelNonce;
    private volatile String levelTarget;
    private String processedGtids = "";
    private volatile JsonNode streamSpec; // the connection properties of the streaming session, for Observe frames
    private String signalKey; // schema.table of the signal table, whose events are never sent on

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
        int rc = new Runner(fr, inflight, frameMax).run();
        System.err.flush();
        System.exit(rc);
    }

    int run() throws Exception {
        List<String> bad = Convert.selfTest();
        if (!bad.isEmpty()) {
            error("conversion_selftest_failed", String.join("; ", bad));
            return 3;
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
            if (engine == null) {
                System.err.println("no Start within 10 s");
                Runtime.getRuntime().halt(5);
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
            error("driver_digest_mismatch", e.getMessage());
            return 2;
        } catch (IllegalArgumentException e) {
            error("property_rejected", redact(e.getMessage()));
            return 2;
        }
        // the reader loop of the applier's frames
        while (true) {
            JsonNode f = fr.read();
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
                    if (!levelProvable(kind)) { // owner decision P25-17: the Db2 connector has no heartbeat, so the level cannot be proved
                        ObjectNode u = Frames.JSON.createObjectNode();
                        u.put("t", "levelUnprovable");
                        u.put("nonce", f.path("nonce").asText());
                        u.put("reason", "db2_no_heartbeat");
                        fr.write(u);
                        break;
                    }
                    levelNonce = f.path("nonce").asText();
                    levelTarget = f.path("target").asText();
                    checkLevel();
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
            Props.build(kind, req.path("mirrorId").asText(), spec, System.getProperty("kingres.cdc.state", System.getenv().getOrDefault("STATE_DIRECTORY", ".")));
            sendReady();
            lastRx = System.nanoTime();
            Thread wd = new Thread(this::watchdog, "watchdog");
            wd.setDaemon(true);
            wd.start();
            new Observer(fr, kind, spec).answer(req);
        } catch (IllegalArgumentException e) {
            error("property_rejected", redact(e.getMessage()));
            return 2;
        }
        // the applier ends the session with Stop (or by closing the connection); 10 s at most
        done.set(true);
        return 0;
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
                System.err.println("observe: " + e);
            }
        }, "observe");
        t.setDaemon(true);
        t.start();
    }

    private boolean peerAllowed() {
        try {
            java.nio.channels.Channel c = System.inheritedChannel();
            String want = System.getenv("KINGRES_CDC_PEER_USER");
            if (c instanceof java.nio.channels.SocketChannel sc && want != null) {
                Object p = sc.getOption(jdk.net.ExtendedSocketOptions.SO_PEERCRED);
                return p instanceof jdk.net.UnixDomainPrincipal u && u.user().getName().equals(want);
            }
        } catch (Exception e) {
            return false;
        }
        return true;
    }

    private void startEngine(JsonNode start) throws Exception {
        kind = start.path("kind").asText();
        String mirror = start.path("mirrorId").asText();
        JsonNode token = start.get("token");
        MemoryOffsetStore.seed = token == null || token.isNull() ? null : Frames.JSON.writeValueAsString(token);
        JsonNode spec = start.get("properties");
        streamSpec = spec;
        password = spec.path("password").asText("");
        if (spec.has("signalTable")) {
            String[] sp = spec.get("signalTable").asText().split("\\.");
            signalKey = sp.length >= 2 ? sp[sp.length - 2] + "." + sp[sp.length - 1] : spec.get("signalTable").asText();
        }
        String stateDir = System.getProperty("kingres.cdc.state", System.getenv().getOrDefault("STATE_DIRECTORY", "."));
        Properties p = Props.build(kind, mirror, spec, stateDir);
        prefix = p.getProperty("topic.prefix");
        sendReady();
        KingresNotificationChannel.handler = n -> {
            try {
                ObjectNode m = Frames.JSON.createObjectNode();
                m.put("t", "snapshotMark");
                m.put("type", n.getType());
                m.put("aggregateType", n.getAggregateType());
                m.set("data", Frames.JSON.valueToTree(n.getAdditionalData()));
                fr.write(m);
            } catch (IOException e) {
                System.err.println("snapshot mark not sent: " + e.getMessage());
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
                        error(code, redact(withCauses(message, error) + probe(message)));
                    } catch (IOException ignored) {
                        // the connection is gone
                    }
                    Runtime.getRuntime().halt(success ? 0 : 1);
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
        if (spec == null || message == null || !(message.contains("connection") || message.contains("Connection") || message.contains("validation"))) {
            return "";
        }
        try (java.sql.Connection c = new Observer(fr, kind, spec).connect()) {
            return " | probe: the same connection from the runner succeeded";
        } catch (Exception e) {
            return " | probe: " + withCauses(e.getClass().getSimpleName() + ": " + e.getMessage(), e.getCause());
        }
    }

    private String mapFailure(String message, Throwable t) {
        String m = String.valueOf(message) + (t == null ? "" : " " + t);
        if (m.contains("no longer available") || m.contains("Could not find first log file name")
            || m.contains("purged") || m.contains("not available") && m.contains("binlog")) {
            return "position_lost";
        }
        if (t instanceof Convert.Unrepresentable || m.contains("Unrepresentable")) {
            return "unrepresentable_value";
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
                error(ex instanceof Convert.Unrepresentable ? "unrepresentable_value" : "conversion_failed", redact(ex.getMessage()));
            } catch (IOException ignored) {
                // gone
            }
            Runtime.getRuntime().halt(1);
        }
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
            flushSnapshot();
            open = new Open();
            open.id = id;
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
            error("txn_incomplete", "transaction " + id + " has " + open.received + " events, END says " + expected);
            Runtime.getRuntime().halt(1);
        }
        Open o = open;
        open = null;
        Map<String, ?> endOff = ("db2".equals(kind) || "sqlserver".equals(kind)) && o.lastOffset != null ? o.lastOffset : r.sourceOffset();
        processedGtids = processedOf(kind, endOff, o.id);
        long commitMicros = v.getInt64("ts_ms") * 1000L;
        emitTxn(o.id, o.events, o.fragment, true, commitMicros, position(endOff, o.id, false));
        if (levelNonce != null) {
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
        if (key.equals(signalKey)) { // an event of the signal table is the connector's own bookkeeping: counted for the END check, never sent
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
        List<Field> cols = rowSchema.fields();
        long bytes = 64;
        if (v.get("before") != null && !"r".equals(op) && !"c".equals(op)) {
            Struct b = v.getStruct("before");
            if (b != null) {
                ev.set("before", Convert.row(b, cols));
                bytes += ev.get("before").toString().length();
            }
        }
        Struct a = v.schema().field("after") == null ? null : v.getStruct("after");
        if (a != null) {
            ev.set("after", Convert.row(a, cols));
            bytes += ev.get("after").toString().length();
        }
        if ("r".equals(op)) {
            String s = src.getString("snapshot");
            ObjectNode sn = ev.putObject("snapshot");
            sn.put("last", "last".equals(s) || "last_in_data_collection".equals(s));
            sn.put("table", key);
            {
                snapEvents.add(ev);
                snapOffset = position(r, null, true);
                snapBytes += bytes;
                if (snapEvents.size() >= 500 || snapBytes > frameMax / 3) {
                    flushSnapshot();
                }
                return;
            }
        }
        if (open != null) {
            open.lastOffset = r.sourceOffset();
            ev.put("ord", open.received);
            open.received++;
            open.events.add(ev);
            open.bytes += bytes;
            if (open.bytes > frameMax / 3) { // a large transaction goes out in fragments
                emitTxn(open.id, new ArrayList<>(open.events), open.fragment++, false, 0, null);
                open.events.clear();
                open.bytes = 0;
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
    private int structureFromSource(String key, String schema, String table) throws IOException {
        if (streamSpec == null) {
            return 0;
        }
        Observer o = new Observer(fr, kind, streamSpec);
        try (java.sql.Connection c = o.connect()) {
            ObjectNode d = o.structure(c, 0, schema + "." + table);
            d.remove("observeId");
            int sid = nextStructId++;
            d.put("structureId", sid);
            structIds.put(key, new int[] {sid});
            structDigest.put(key, ""); // a row of the table later brings the connector's own descriptor, which replaces this one under a new id
            fr.write(d);
            return sid;
        } catch (java.sql.SQLException e) {
            System.err.println("structure of " + key + " not read: " + e.getMessage());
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

    private void flushSnapshot() throws IOException {
        if (snapEvents.isEmpty()) {
            return;
        }
        List<ObjectNode> ev = new ArrayList<>(snapEvents);
        for (int i = 0; i < ev.size(); i++) {
            ev.get(i).put("ord", i);
        }
        snapEvents.clear();
        snapBytes = 0;
        emitTxn("snapshot-" + (seq + 1), ev, 0, true, System.currentTimeMillis() * 1000L, (ObjectNode) snapOffset);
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
        if (open != null || !snapEvents.isEmpty()) {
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
        if (nonce == null || open != null || !snapEvents.isEmpty()) {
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
        if (!GtidSets.covers(kind, processedGtids, levelTarget)) {
            return;
        }
        levelNonce = null;
        try {
            ObjectNode a = Frames.JSON.createObjectNode();
            a.put("t", "levelReached");
            a.put("nonce", nonce);
            a.put("readPosition", processedGtids);
            fr.write(a);
        } catch (IOException e) {
            System.err.println("level answer not sent: " + e.getMessage());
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
        Map<String, Object> add = new HashMap<>();
        e.getSignaler().signal(new DebeziumEngine.Signal(f.path("id").asText(), type, f.path("data").toString(), add));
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
                Runtime.getRuntime().halt(6);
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
        if (m == null) {
            return "";
        }
        if (!password.isEmpty()) {
            m = m.replace(password, "***");
        }
        return m.length() > 2000 ? m.substring(0, 2000) : m;
    }
}
