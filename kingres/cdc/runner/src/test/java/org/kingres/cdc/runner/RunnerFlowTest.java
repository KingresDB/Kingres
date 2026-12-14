// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertNotNull;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.fasterxml.jackson.databind.JsonNode;
import java.io.ByteArrayInputStream;
import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;
import org.apache.kafka.connect.data.Schema;
import org.apache.kafka.connect.data.SchemaBuilder;
import org.apache.kafka.connect.data.Struct;
import org.apache.kafka.connect.source.SourceRecord;
import org.junit.jupiter.api.Test;

/** The record handling of the runner with hand-made connector records: the order of the frames, the level answer, the sizes. */
class RunnerFlowTest {
    private static final String HAN = String.valueOf((char) 0x6f22);
    private static final String PREFIX = "kp";
    private static final String UUID = "1f175f5f-f616-11f1-a83b-82a8f1df7139";

    private static final Schema DC = SchemaBuilder.struct().field("data_collection", Schema.STRING_SCHEMA).field("event_count", Schema.INT64_SCHEMA).build();
    private static final Schema TXN = SchemaBuilder.struct().field("status", Schema.STRING_SCHEMA).field("id", Schema.STRING_SCHEMA)
        .field("ts_ms", Schema.INT64_SCHEMA).field("data_collections", SchemaBuilder.array(DC).optional().build()).build();
    private static final Schema SRC = SchemaBuilder.struct().field("db", Schema.STRING_SCHEMA).field("table", Schema.STRING_SCHEMA)
        .field("snapshot", Schema.OPTIONAL_STRING_SCHEMA).field("ts_ms", Schema.INT64_SCHEMA).build();
    private static final Schema ROW = SchemaBuilder.struct().field("id", Schema.INT32_SCHEMA).field("body", Schema.OPTIONAL_STRING_SCHEMA).build();
    private static final Schema EV = SchemaBuilder.struct().field("op", Schema.STRING_SCHEMA).field("source", SRC)
        .field("before", SchemaBuilder.struct().field("id", Schema.INT32_SCHEMA).field("body", Schema.OPTIONAL_STRING_SCHEMA).optional().build())
        .field("after", SchemaBuilder.struct().field("id", Schema.INT32_SCHEMA).field("body", Schema.OPTIONAL_STRING_SCHEMA).optional().build()).build();

    private final ByteArrayOutputStream out = new ByteArrayOutputStream();

    private Runner runner(long window, int frameMax, String kind, String signal) {
        Runner r = new Runner(new Frames(new ByteArrayInputStream(new byte[0]), out, frameMax), window, frameMax);
        r.setState(kind, PREFIX, signal);
        return r;
    }

    private List<JsonNode> frames() throws IOException {
        Frames in = new Frames(new ByteArrayInputStream(out.toByteArray()), new ByteArrayOutputStream(), 1 << 28);
        List<JsonNode> l = new ArrayList<>();
        for (JsonNode f = in.read(); f != null; f = in.read()) {
            l.add(f);
        }
        return l;
    }

    private static List<String> kinds(List<JsonNode> fs) {
        List<String> k = new ArrayList<>();
        for (JsonNode f : fs) {
            String t = f.path("t").asText();
            k.add("txn".equals(t) ? "txn#" + f.path("seq").asLong() + (f.path("final").asBoolean() ? "F" : "f") + f.path("fragment").asInt() : t);
        }
        return k;
    }

    private static SourceRecord txnRecord(String status, String id, long events, Map<String, Object> offset) {
        Struct v = new Struct(TXN).put("status", status).put("id", id).put("ts_ms", 1000L);
        if ("END".equals(status)) {
            v.put("data_collections", List.of(new Struct(DC).put("data_collection", "src.t1").put("event_count", events)));
        }
        return new SourceRecord(Map.of("s", "x"), offset, PREFIX + ".transaction", TXN, v);
    }

    private static SourceRecord dataRecord(String op, String table, int id, String body, String snapshot, Map<String, Object> offset) {
        Struct src = new Struct(SRC).put("db", "src").put("table", table).put("ts_ms", 1000L);
        if (snapshot != null) {
            src.put("snapshot", snapshot);
        }
        Struct after = new Struct(EV.field("after").schema()).put("id", id).put("body", body);
        Struct v = new Struct(EV).put("op", op).put("source", src).put("after", after);
        return new SourceRecord(Map.of("s", "x"), offset, PREFIX + ".src." + table, EV, v);
    }

    private static Map<String, Object> off(String gtids) {
        return Map.of("gtids", gtids, "file", "bin.000001", "pos", 4L);
    }

    private static com.fasterxml.jackson.databind.node.ObjectNode event(int bytes) {
        com.fasterxml.jackson.databind.node.ObjectNode e = Frames.JSON.createObjectNode();
        e.put("op", "c");
        e.put("structureId", 1);
        e.putArray("after").add("x".repeat(bytes));
        return e;
    }

    private static com.fasterxml.jackson.databind.node.ObjectNode pos() {
        com.fasterxml.jackson.databind.node.ObjectNode p = Frames.JSON.createObjectNode();
        p.put("kind", "mysql");
        return p;
    }

    private static void waitUntilBlocked(Thread t) throws InterruptedException {
        for (int i = 0; i < 200 && t.getState() == Thread.State.RUNNABLE; i++) {
            Thread.sleep(10);
        }
        Thread.sleep(200);
    }

    /** H1: the level answer is written after the Txn frame of the last transaction it covers, also when that Txn waits for the window. */
    @Test
    void aLevelAnswerNeverPrecedesTheTxnFrameItCovers() throws Exception {
        Runner r = runner(100, 1 << 20, "mysql", null);
        ExecutorService ex = Executors.newSingleThreadExecutor();
        try {
            r.emitTxn("filler", java.util.List.of(event(300)), 0, true, 1L, pos()); // seq 1 fills the window above its cap
            r.handle(txnRecord("BEGIN", UUID + ":7", 0, off(UUID + ":1-6")));
            r.handle(dataRecord("c", "t1", 1, "a", null, off(UUID + ":1-6")));
            Thread[] engine = new Thread[1];
            Future<?> end = ex.submit(() -> {
                engine[0] = Thread.currentThread();
                r.handle(txnRecord("END", UUID + ":7", 1, off(UUID + ":1-6")));
                return null;
            });
            while (engine[0] == null) {
                Thread.sleep(10);
            }
            waitUntilBlocked(engine[0]); // the engine thread is parked in the window: the Txn of :7 is not written yet
            r.level(Frames.JSON.readTree("{\"t\":\"level\",\"nonce\":\"n1\",\"target\":\"" + UUID + ":1-7\"}"));
            assertFalse(kinds(frames()).contains("levelReached"), "answered before the Txn of the last transaction was written: " + kinds(frames()));
            r.release(1);
            end.get(5, TimeUnit.SECONDS);
            List<String> k = kinds(frames());
            assertEquals(List.of("txn#1F0", "structure", "txn#2F0", "levelReached"), k);
        } finally {
            ex.shutdownNow();
        }
    }

    /** H2 (sender): nothing takes a sequence number between the fragments of a transaction; a snapshot chunk waits, a structure may come. */
    @Test
    void aSnapshotChunkWaitsForTheLastFragmentAndAStructureMayComeBetween() throws Exception {
        int fm = 1 << 16;
        Runner r = runner(1 << 30, fm, "mysql", null);
        String big = "x".repeat(9000);
        r.handle(txnRecord("BEGIN", UUID + ":1", 0, off(UUID + ":1-1")));
        for (int i = 0; i < 3; i++) { // 3 x 9 KB passes a third of the frame bound: fragment 0 goes out
            r.handle(dataRecord("c", "t1", i, big, null, off(UUID + ":1-1")));
        }
        r.handle(dataRecord("r", "t9", 1, "snap", "true", off(UUID + ":1-1")));
        r.flushSnapshot(); // the end of a batch
        r.handle(dataRecord("c", "t2", 1, "other table", null, off(UUID + ":1-1"))); // a new table inside the open transaction: its structure
        r.flushSnapshot();
        r.handle(txnRecord("END", UUID + ":1", 4, off(UUID + ":1-1")));
        r.flushSnapshot();
        List<String> k = kinds(frames());
        assertEquals(List.of("structure", "txn#1f0", "structure", "structure", "txn#1F1", "txn#2F0"), k,
            "fragments of one transaction carry one sequence number, the snapshot chunk follows it");
    }

    /** M1: a transaction of signal-table events only sends nothing for the kinds whose END record carries the next position. */
    @Test
    void aTransactionOfOnlySignalEventsDoesNotAdvanceTheNextPositionKinds() throws Exception {
        Runner r = runner(1 << 20, 1 << 20, "sqlserver", "src.sig");
        r.handle(txnRecord("BEGIN", "100", 0, Map.of("commit_lsn", "00000010:00000001:0001")));
        r.handle(dataRecord("c", "sig", 1, "x", null, Map.of("commit_lsn", "00000010:00000001:0001")));
        r.handle(txnRecord("END", "100", 1, Map.of("commit_lsn", "00000020:00000002:0002"))); // the END record names the next transaction's position
        assertEquals(List.of(), kinds(frames()));
        // a mysql transaction with only signal events keeps its (empty) Txn: its END position is its own
        out.reset();
        Runner m = runner(1 << 20, 1 << 20, "mysql", "src.sig");
        m.handle(txnRecord("BEGIN", UUID + ":3", 0, off(UUID + ":1-2")));
        m.handle(dataRecord("c", "sig", 1, "x", null, off(UUID + ":1-2")));
        m.handle(txnRecord("END", UUID + ":3", 1, off(UUID + ":1-2")));
        assertEquals(List.of("txn#1F0"), kinds(frames()));
    }

    /** P25-19: the events of the heartbeat table of a Db2 source never leave the runner, and a transaction of nothing else does not advance the position (the END of Db2 names the next one). */
    @Test
    void theHeartbeatTableOfDb2IsNeverSentOn() throws Exception {
        Runner r = runner(1 << 20, 1 << 20, "db2", null);
        r.setHeartbeatTable("src.kingres_hb");
        assertTrue(r.ignoredTable("src.kingres_hb"));
        assertTrue(r.ignoredTable("\"SRC\".\"src\".\"kingres_hb\""), "the table id of a schema change names the database too");
        assertFalse(r.ignoredTable("src.t1"));
        assertFalse(r.ignoredTable(null));
        // a heartbeat transaction closes the transaction before it (its BEGIN comes after the END of the one before), and is itself sent as nothing
        r.handle(txnRecord("BEGIN", "100", 0, Map.of("commit_lsn", "00000010:00000001:0001")));
        r.handle(dataRecord("c", "t1", 1, "x", null, Map.of("commit_lsn", "00000010:00000001:0001")));
        r.handle(txnRecord("END", "100", 1, Map.of("commit_lsn", "00000020:00000002:0002")));
        r.handle(txnRecord("BEGIN", "101", 0, Map.of("commit_lsn", "00000020:00000002:0002")));
        r.handle(dataRecord("u", "kingres_hb", 1, "x", null, Map.of("commit_lsn", "00000020:00000002:0002")));
        r.handle(txnRecord("END", "101", 1, Map.of("commit_lsn", "00000030:00000003:0003")));
        List<String> k = kinds(frames());
        assertEquals(List.of("structure", "txn#1F0"), k, "the row of t1 is delivered, nothing is sent for the heartbeat");
    }

    /** M2: a BEGIN while a transaction is open is an error, not a silent loss of the buffered events. */
    @Test
    void aBeginInsideAnOpenTransactionIsRefused() throws Exception {
        Runner r = runner(1 << 20, 1 << 20, "mysql", null);
        r.handle(txnRecord("BEGIN", UUID + ":1", 0, off(UUID + ":1-1")));
        r.handle(dataRecord("c", "t1", 1, "a", null, off(UUID + ":1-1")));
        Runner.Fatal f = assertThrows(Runner.Fatal.class, () -> r.handle(txnRecord("BEGIN", UUID + ":2", 0, off(UUID + ":1-1"))));
        assertEquals("txn_incomplete", f.code);
        assertEquals("txn_incomplete", Runner.codeOf(f));
    }

    /** M4: sizes are serialized bytes. Events of three-byte characters used to be counted as one byte each and the frame went over its bound. */
    @Test
    void frameSizesAreMeasuredInBytes() throws Exception {
        int fm = 1 << 16;
        Runner r = runner(1 << 30, fm, "mysql", null);
        String cjk = HAN.repeat(6000); // 18000 bytes in UTF-8, 6000 characters
        r.handle(txnRecord("BEGIN", UUID + ":1", 0, off(UUID + ":1-1")));
        for (int i = 0; i < 10; i++) {
            r.handle(dataRecord("c", "t1", i, cjk, null, off(UUID + ":1-1")));
        }
        r.handle(txnRecord("END", UUID + ":1", 10, off(UUID + ":1-1"))); // a write above the bound would throw here
        for (JsonNode f : frames()) {
            assertTrue(Frames.JSON.writeValueAsBytes(f).length <= fm);
        }
    }

    @Test
    void aRowThatNoFrameCanCarryIsNamedByTableAndColumn() throws Exception {
        int fm = 1 << 16;
        Runner r = runner(1 << 30, fm, "mysql", null);
        r.handle(txnRecord("BEGIN", UUID + ":1", 0, off(UUID + ":1-1")));
        Runner.Fatal f = assertThrows(Runner.Fatal.class, () -> r.handle(dataRecord("c", "t1", 1, HAN.repeat(40000), null, off(UUID + ":1-1"))));
        assertEquals("row_too_large", f.code);
        assertTrue(f.getMessage().contains("src.t1") && f.getMessage().contains("body"), f.getMessage());
    }

    /** L9: a target that is not a position of the kind is an error frame, not an exception that ends the runner. */
    @Test
    void aMalformedLevelTargetIsAnAnswerNotACrash() throws Exception {
        Runner r = runner(1 << 20, 1 << 20, "oracle", null);
        r.level(Frames.JSON.readTree("{\"t\":\"level\",\"nonce\":\"n1\",\"target\":\"12x\"}"));
        List<JsonNode> fs = frames();
        assertEquals(1, fs.size());
        assertEquals("level_target_invalid", fs.get(0).path("code").asText());
    }

    /** L4: with a peer user named, an inherited channel that is not a socket is refused. */
    @Test
    void thePeerCheckFailsClosedWhenTheUserIsNamed() {
        Runner none = new Runner(new Frames(new ByteArrayInputStream(new byte[0]), out, 1024), 1, 1024) {
            @Override
            java.nio.channels.Channel inheritedChannel() {
                return null;
            }
        };
        assertFalse(none.peerAllowed("kingres"), "no inherited channel but a user is named");
        assertTrue(none.peerAllowed(null), "no user named: a harness that pipes frames");
    }

    /** L3: the data of a signal is checked against a closed list. */
    @Test
    void signalDataIsAClosedList() throws Exception {
        Set<String> t = Set.of("src.t1");
        assertNull(Runner.signalDataProblem("execute-snapshot", Frames.JSON.readTree("{\"data-collections\":[\"src.t1\"],\"type\":\"incremental\"}"), t));
        assertNull(Runner.signalDataProblem("execute-snapshot", Frames.JSON.readTree(
            "{\"data-collections\":[\"db.src.t1\"],\"additional-conditions\":[{\"data-collection\":\"src.t1\",\"filter\":\"id > 100 AND name >= 'abc'\"}],\"surrogate-key\":\"id\"}"), t));
        assertNotNull(Runner.signalDataProblem("execute-snapshot", Frames.JSON.readTree("{\"data-collections\":[\"src.other\"]}"), t));
        assertNotNull(Runner.signalDataProblem("execute-snapshot", Frames.JSON.readTree("{\"extra\":1}"), t));
        assertNotNull(Runner.signalDataProblem("execute-snapshot", Frames.JSON.readTree("{\"type\":\"drop\"}"), t));
        assertNotNull(Runner.signalDataProblem("execute-snapshot", Frames.JSON.readTree(
            "{\"additional-conditions\":[{\"data-collection\":\"src.t1\",\"filter\":\"id > 1; DROP TABLE x\"}]}"), t));
        assertNotNull(Runner.signalDataProblem("execute-snapshot", Frames.JSON.readTree(
            "{\"additional-conditions\":[{\"data-collection\":\"src.t1\",\"filter\":\"id > (SELECT 1)\"}]}"), t));
        assertNotNull(Runner.signalDataProblem("pause-snapshot", Frames.JSON.readTree("{\"x\":1}"), t));
        assertNull(Runner.signalDataProblem("pause-snapshot", null, t));
    }
}
