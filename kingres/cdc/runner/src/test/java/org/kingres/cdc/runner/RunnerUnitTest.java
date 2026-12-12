// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.fasterxml.jackson.databind.JsonNode;
import java.io.ByteArrayInputStream;
import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.util.Properties;
import org.junit.jupiter.api.Test;

class RunnerUnitTest {
    private static JsonNode spec(String json) throws IOException {
        return Frames.JSON.readTree(json);
    }

    private static final String BASE = "{\"host\":\"db.example\",\"port\":3306,\"user\":\"u\",\"password\":\"secret-pw\",\"serverId\":5001,"
        + "\"ssl\":\"verify-full\",\"tables\":[\"src.t1\"]";

    @Test
    void selfTestHasNoFailure() {
        assertEquals(java.util.List.of(), Convert.selfTest());
    }

    @Test
    void closedListBuildsAndFixesTheDangerousOnes() throws Exception {
        Properties p = Props.build("mysql", "m1", spec(BASE + "}"), "/state");
        assertEquals("none", p.getProperty("skipped.operations"));
        assertEquals("false", p.getProperty("tombstones.on.delete"));
        assertEquals("true", p.getProperty("provide.transaction.metadata"));
        assertEquals("initial", p.getProperty("snapshot.mode"));
        assertEquals("src\\.t1", p.getProperty("table.include.list"));
        assertEquals("verify_identity", p.getProperty("database.ssl.mode"));
        assertFalse(p.stringPropertyNames().contains("heartbeat.action.query"));
        assertFalse(p.toString().contains("secret-pw"), "a property map is never printed with the password");
    }

    @Test
    void refusesWhatIsNotInTheList() throws Exception {
        assertThrows(Props.Rejected.class, () -> Props.build("mysql", "m1", spec(BASE + ",\"heartbeat.action.query\":\"x\"}"), "/s"));
        assertThrows(Props.Rejected.class, () -> Props.build("mysql", "m1", spec(BASE + ",\"snapshotMode\":\"when_needed\"}"), "/s"));
        assertThrows(Props.Rejected.class, () -> Props.build("mysql", "m1", spec(BASE + ",\"snapshotMode\":\"never\"}"), "/s"));
        assertThrows(Props.Rejected.class, () -> Props.build("mysql", "m1", spec(BASE.replace("verify-full", "disabled") + "}"), "/s"),
            "a plain connection needs the test switch");
        assertThrows(Props.Rejected.class, () -> Props.build("mysql", "../x", spec(BASE + "}"), "/s"));
        assertThrows(Props.Rejected.class, () -> Props.build("sqlserver", "m1", spec(BASE + "}"), "/s"), "serverId is not a SQL Server property");
        assertThrows(Props.Rejected.class, () -> Props.build("db2", "m1", spec(BASE.replace(",\"serverId\":5001", "") + ",\"readOnly\":true}"), "/s"));
    }

    private static final String ORA = "{\"host\":\"db.example\",\"port\":1521,\"user\":\"c##u\",\"password\":\"pw\",\"database\":\"FREE\","
        + "\"pdb\":\"FREEPDB1\",\"ssl\":\"verify-full\",\"tables\":[\"APP.T1\"]";

    @Test
    void oracleNeedsTheAcknowledgementOfItsOwnWrites() throws Exception {
        assertThrows(Props.Rejected.class, () -> Props.build("oracle", "o1", spec(ORA + "}"), "/s"));
        assertThrows(Props.Rejected.class, () -> Props.build("oracle", "o1", spec(ORA + ",\"acknowledge\":[\"connector_writes:mysql\"]}"), "/s"));
        assertThrows(Props.Rejected.class, () -> Props.build("oracle", "o1", spec(ORA + ",\"acknowledge\":\"connector_writes:oracle\"}"), "/s"));
        Properties p = Props.build("oracle", "o1", spec(ORA + ",\"acknowledge\":[\"connector_writes:oracle\"]}"), "/s");
        assertEquals("false", p.getProperty("lob.enabled"));
        assertEquals("FREEPDB1", p.getProperty("database.pdb.name"));
        assertEquals("none", p.getProperty("snapshot.locking.mode"));
        // the other kinds do not need it
        Props.build("mysql", "m1", spec(BASE + "}"), "/s");
    }

    @Test
    void oracleOrderIsTheCommitScnAndTheUnavailableMarkerIsRecognised() {
        assertEquals("2294997", Runner.orderOf("oracle", java.util.Map.of("commit_scn", "2294997:1:010009004d020000")));
        assertEquals("77", Runner.orderOf("oracle", java.util.Map.of("commit_scn", "77")));
        assertEquals(null, Runner.orderOf("oracle", java.util.Map.of("scn", "1")));
        assertTrue(Convert.isUnavailable("__debezium_unavailable_value"));
        assertTrue(Convert.isUnavailable(java.nio.ByteBuffer.wrap("__debezium_unavailable_value".getBytes(java.nio.charset.StandardCharsets.UTF_8))));
        assertFalse(Convert.isUnavailable("x"));
        assertFalse(Convert.isUnavailable(null));
    }

    @Test
    void tableNamesAreChecked() {
        assertThrows(Props.Rejected.class, () -> Props.build("mysql", "m1",
            spec(BASE.replace("\"src.t1\"", "\"src.t1,.*\"") + "}"), "/s"));
    }

    @Test
    void mysqlGtidSetsMergeAdjacentIntervals() {
        String u = "1f175f5f-f616-11f1-a83b-82a8f1df7139";
        assertTrue(GtidSets.covers("mysql", u + ":1-31," + u + ":32", u + ":1-32"));
        assertFalse(GtidSets.covers("mysql", u + ":1-31", u + ":1-32"));
        assertTrue(GtidSets.covers("mysql", u + ":1-5:7-9", u + ":2-4"));
        assertFalse(GtidSets.covers("mysql", u + ":1-5:7-9", u + ":6"));
        assertTrue(GtidSets.covers("mysql", "", ""));
    }

    @Test
    void mariaGtidIsPerDomainAndServer() {
        assertTrue(GtidSets.covers("mariadb", "0-2-47", "0-2-46"));
        assertFalse(GtidSets.covers("mariadb", "0-2-45", "0-2-46"));
        assertFalse(GtidSets.covers("mariadb", "0-3-99", "0-2-46"));
        assertTrue(GtidSets.covers("mariadb", "0-2-5,1-2-9", "0-2-5,1-2-8"));
    }

    @Test
    void lsnAndScnPositions() {
        assertTrue(GtidSets.covers("sqlserver", "0000002a:00000e18:0003", "0000002a:00000e18:0002"));
        assertFalse(GtidSets.covers("sqlserver", "0000002a:00000e18:0001", "0000002a:00000e18:0002"));
        assertTrue(GtidSets.covers("db2", "00000000:000021c2:0000000000052669", "337513"), "0x52669 is 337513");
        assertFalse(GtidSets.covers("db2", "00000000:000021c2:0000000000052669", "337514"));
        assertTrue(GtidSets.covers("db2", "00000000:000021c2:0000000000052669", "00000000:00000000:0000000000052600"));
        assertFalse(GtidSets.covers("db2", null, "5"));
        assertTrue(GtidSets.covers("oracle", "100200", "100199"));
        assertFalse(GtidSets.covers("oracle", "100199", "100200"));
    }

    @Test
    void framesRoundTripAndRefuseOversizedFrames() throws Exception {
        ByteArrayOutputStream out = new ByteArrayOutputStream();
        Frames w = new Frames(new ByteArrayInputStream(new byte[0]), out, 1024);
        w.write(java.util.Map.of("t", "ack", "upToSeq", 7));
        Frames r = new Frames(new ByteArrayInputStream(out.toByteArray()), new ByteArrayOutputStream(), 1024);
        assertEquals(7, r.read().get("upToSeq").asInt());
        assertEquals(null, r.read(), "a clean end of file is null");
        byte[] big = {0, 0, 4, 1};
        assertThrows(IOException.class, () -> new Frames(new ByteArrayInputStream(big), new ByteArrayOutputStream(), 1024).read());
        assertThrows(IOException.class, () -> w.write("x".repeat(2000)));
    }

    @Test
    void conversionsOfTheTrickyFamilies() {
        assertEquals("-0", Convert.flt(-0.0d));
        assertEquals("NaN", Convert.flt(Double.NaN));
        assertEquals("-Infinity", Convert.flt(Double.NEGATIVE_INFINITY));
        assertEquals("1000", new java.math.BigDecimal("1E+3").toPlainString());
        assertThrows(Convert.Unrepresentable.class, () -> Convert.text("a\u0000b"));
        assertEquals("838:59:59", Convert.time(838L * 3600_000_000_000L + 59 * 60_000_000_000L + 59_000_000_000L));
        assertEquals("2026-01-02 03:04:05.5+00", Convert.tstz("2026-01-02T05:04:05.5+02:00"));
    }
}
