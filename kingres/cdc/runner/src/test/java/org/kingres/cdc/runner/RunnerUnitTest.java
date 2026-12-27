// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import static org.junit.jupiter.api.Assertions.assertNull;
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
    void frameBoundOfTheClusterIsInTheClosedListAndChecked() throws Exception {
        Props.build("mysql", "m1", spec(BASE + ",\"frameMaxBytes\":2097152}"), "/s");
        assertEquals(2097152, Props.frameMaxOf(spec(BASE + ",\"frameMaxBytes\":2097152}")));
        assertThrows(Props.Rejected.class, () -> Props.build("mysql", "m1", spec(BASE + ",\"frameMaxBytes\":1024}"), "/s"));
        assertThrows(Props.Rejected.class, () -> Props.build("mysql", "m1", spec(BASE + ",\"frameMaxBytes\":\"big\"}"), "/s"));
        Frames f = new Frames(new ByteArrayInputStream(new byte[0]), new ByteArrayOutputStream(), 8 << 20);
        f.setMax(1 << 20);
        assertThrows(IOException.class, () -> f.write(java.util.Map.of("x", "y".repeat(2 << 20))));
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
    void anObserverSessionMayNameNoTableButAStartMayNot() throws Exception {
        String noTables = BASE.replace("\"tables\":[\"src.t1\"]", "\"tables\":[]") + "}";
        assertThrows(Props.Rejected.class, () -> Props.build("mysql", "m1", spec(noTables), "/s"), "a start needs a table");
        assertThrows(Props.Rejected.class, () -> Props.build("mysql", "m1", spec(noTables), "/s", true));
        Properties p = Props.build("mysql", "source-test", spec(noTables), "/s", false);
        assertFalse(p.stringPropertyNames().contains("table.include.list"), "an observer session reads no table");
        assertEquals("initial", p.getProperty("snapshot.mode"));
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
        // an observer session only reads the source: it needs no acknowledgement of the connector's own write, but a malformed list is still refused
        Props.build("oracle", "o1", spec(ORA + "}"), "/s", false);
        assertThrows(Props.Rejected.class, () -> Props.build("oracle", "o1", spec(ORA + ",\"acknowledge\":\"x\"}"), "/s", false));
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

    private static final String CA = "-----BEGIN CERTIFICATE-----\\n"
        + "MIIBizCCATGgAwIBAgIUJXnhK6lkSq69Ilyofvo9YNqfOJwwCgYIKoZIzj0EAwIw\\n"
        + "GjEYMBYGA1UEAwwPa2luZ3Jlcy10ZXN0LWNhMCAXDTI2MTIxMjEyNTc1NloYDzIx\\n"
        + "MjYxMTE4MTI1NzU2WjAaMRgwFgYDVQQDDA9raW5ncmVzLXRlc3QtY2EwWTATBgcq\\n"
        + "hkjOPQIBBggqhkjOPQMBBwNCAAShAnLODiF3gd6lL5aSd1oIKhUpSr54mXuUJHMF\\n"
        + "XNb4GRUCMl4q8w4Hzhh2lgbfLvg82tMESMU1zUPYV2fezoPwo1MwUTAdBgNVHQ4E\\n"
        + "FgQUCcA+wu4/f8jKa0immobo/yPYmmQwHwYDVR0jBBgwFoAUCcA+wu4/f8jKa0im\\n"
        + "mobo/yPYmmQwDwYDVR0TAQH/BAUwAwEB/zAKBggqhkjOPQQDAgNIADBFAiEAt/gt\\n"
        + "u33WBwLj2Sy4cHdPKGcpA5VHR11QSe99fezOpR0CIBA6WCRwZZ9vgElXJr45HZ3u\\n"
        + "9IA1ggeRWfBs80f8a/E+\\n-----END CERTIFICATE-----\\n";

    @Test
    void theRootCertificateBecomesATrustStoreFileOnlyForTheKindsThatHaveBeenProven(@org.junit.jupiter.api.io.TempDir java.nio.file.Path dir) throws Exception {
        Properties p = Props.build("mysql", "m1", spec(BASE + ",\"sslRootCert\":\"" + CA + "\"}"), dir.toString());
        java.nio.file.Path f = java.nio.file.Path.of(p.getProperty("database.ssl.truststore"));
        assertTrue(java.nio.file.Files.exists(f));
        assertEquals("rw-------", java.nio.file.attribute.PosixFilePermissions.toString(java.nio.file.Files.getPosixFilePermissions(f)));
        java.security.KeyStore ks = java.security.KeyStore.getInstance("PKCS12");
        try (java.io.InputStream in = java.nio.file.Files.newInputStream(f)) {
            ks.load(in, p.getProperty("database.ssl.truststore.password").toCharArray());
        }
        assertEquals(1, ks.size());
        assertFalse(p.toString().contains(p.getProperty("database.ssl.truststore.password")), "the trust store password is never printed");
        assertThrows(Props.Rejected.class, () -> Props.build("mysql", "m1", spec(BASE + ",\"sslRootCert\":\"-----BEGIN PRIVATE KEY-----\\nAA\\n-----END PRIVATE KEY-----\"}"), dir.toString()));
        assertThrows(Props.Rejected.class, () -> Props.build("mysql", "m1", spec(BASE + ",\"sslRootCert\":\"not a certificate\"}"), dir.toString()));
        // Oracle: tcps with the trust store and the host name check; the connector's own plain URL is replaced
        Properties o = Props.build("oracle", "o1", spec(ORA + ",\"acknowledge\":[\"connector_writes:oracle\"],\"sslRootCert\":\"" + CA + "\"}"), dir.toString());
        assertEquals("jdbc:oracle:thin:@tcps://db.example:1521/FREE", o.getProperty("database.url"));
        assertEquals("true", o.getProperty("driver.oracle.net.ssl_server_dn_match"));
        assertEquals("PKCS12", o.getProperty("driver.javax.net.ssl.trustStoreType"));
        assertTrue(java.nio.file.Files.exists(java.nio.file.Path.of(o.getProperty("driver.javax.net.ssl.trustStore"))));
        assertFalse(o.toString().contains(o.getProperty("driver.javax.net.ssl.trustStorePassword")), "the trust store password is never printed");
        Properties oc = Props.build("oracle", "o1", spec(ORA.replace("verify-full", "verify-ca") + ",\"acknowledge\":[\"connector_writes:oracle\"]}"), dir.toString());
        assertEquals("false", oc.getProperty("driver.oracle.net.ssl_server_dn_match"));
        assertEquals(TrustStore.jvmDefault().path.toString(), oc.getProperty("driver.javax.net.ssl.trustStore"), "no certificate given: the runtime's own trust store");
        // Db2: sslConnection with the trust store
        String db2 = "{\"host\":\"db.example\",\"port\":50001,\"user\":\"u\",\"password\":\"pw\",\"database\":\"SRC\",\"ssl\":\"verify-full\",\"tables\":[\"DB2INST1.T1\"],\"sslRootCert\":\"" + CA + "\"}";
        Properties d = Props.build("db2", "d1", spec(db2), dir.toString());
        assertEquals("true", d.getProperty("driver.sslConnection"));
        assertEquals("BASIC", d.getProperty("driver.sslClientHostnameValidation"));
        assertEquals("OFF", Props.build("db2", "d1", spec(db2.replace("verify-full", "verify-ca")), dir.toString()).getProperty("driver.sslClientHostnameValidation"));
        assertTrue(java.nio.file.Files.exists(java.nio.file.Path.of(d.getProperty("driver.sslTrustStoreLocation"))));
    }

    private static final String DB2HB = "{\"host\":\"db.example\",\"port\":50001,\"user\":\"u\",\"password\":\"pw\",\"database\":\"SRC\",\"ssl\":\"verify-full\",\"tables\":[\"SRC.T1\"],"
        + "\"heartbeatTable\":\"SRC.KINGRES_HB\",\"heartbeatTableSeconds\":3";

    /** P25-19: the heartbeat table of a Db2 source is captured, written with a fixed statement, and needs the acknowledgement of the connector's write. */
    @Test
    void aDb2HeartbeatTableIsCapturedAndNeedsItsAcknowledgement() throws Exception {
        assertThrows(Props.Rejected.class, () -> Props.build("db2", "d1", spec(DB2HB + "}"), "/s"), "the heartbeat row is a write to the source");
        assertThrows(Props.Rejected.class, () -> Props.build("db2", "d1", spec(DB2HB + ",\"acknowledge\":[\"connector_writes:oracle\"]}"), "/s"));
        Properties p = Props.build("db2", "d1", spec(DB2HB + ",\"acknowledge\":[\"connector_writes:db2\"]}"), "/s");
        assertEquals("SRC\\.T1,SRC\\.KINGRES_HB", p.getProperty("table.include.list"));
        // the runner writes the row itself (Db2HeartbeatWriter): the connector's own heartbeat is not asked to
        assertEquals(null, p.getProperty("heartbeat.action.query"));
        assertEquals(null, p.getProperty("driver.clientApplicationInformation"));
        assertEquals(3, Props.heartbeatSeconds(spec(DB2HB + "}")));
        // an observer session only reads: no acknowledgement
        Properties o = Props.build("db2", "d1", spec(DB2HB + "}"), "/s", false);
        assertEquals("SRC\\.T1,SRC\\.KINGRES_HB", o.getProperty("table.include.list"));
        // no interval named: five seconds; an interval out of its range is refused
        assertEquals(5, Props.heartbeatSeconds(spec(DB2HB.replace(",\"heartbeatTableSeconds\":3", "") + "}")));
        assertThrows(Props.Rejected.class, () -> Props.build("db2", "d1", spec(DB2HB.replace(":3", ":0") + ",\"acknowledge\":[\"connector_writes:db2\"]}"), "/s"));
        assertThrows(Props.Rejected.class, () -> Props.build("db2", "d1", spec(DB2HB.replace(":3", ":301") + ",\"acknowledge\":[\"connector_writes:db2\"]}"), "/s"));
        // without a heartbeat table nothing of it is set
        Properties n = Props.build("db2", "d1", spec(DB2HB.replace(",\"heartbeatTable\":\"SRC.KINGRES_HB\"", "") + "}"), "/s");
        assertEquals("SRC\\.T1", n.getProperty("table.include.list"));
    }

    /** P25-19: the connector's own connection (named by the property above) is not a writer of the source, and so is the capture's. */
    @Test
    void theCutoversWriterCheckOfDb2LeavesTheConnectorOut() {
        String sql = CutoverCatalog.DB2_WRITERS_SQL;
        assertTrue(sql.contains("UPPER(COALESCE(x.CLIENT_APPLNAME, '')) <> 'KINGRES-CDC'"), sql);
        assertTrue(sql.contains("NOT LIKE 'ASN%'"), sql);
        assertEquals("kingres-cdc", Props.CONNECTOR_APPLICATION.toLowerCase(java.util.Locale.ROOT), "the name the runner's heartbeat connection gives itself");
    }

    @Test
    void theHeartbeatTableIsOnlyForDb2AndNeverAMirroredTable() throws Exception {
        String ack = ",\"acknowledge\":[\"connector_writes:db2\"]}";
        assertThrows(Props.Rejected.class, () -> Props.build("mysql", "m1", spec(BASE + ",\"heartbeatTable\":\"SRC.KINGRES_HB\"}"), "/s"));
        for (String bad : new String[] {"kingres_hb", "SRC.KINGRES_HB;DROP", "SRC", "SRC.\\\"HB\\\"", "SRC.A.B", "1SRC.HB", "SRC. HB"}) {
            assertThrows(Props.Rejected.class, () -> Props.build("db2", "d1", spec(DB2HB.replace("SRC.KINGRES_HB", bad) + ack), "/s"), bad);
        }
        assertThrows(Props.Rejected.class, () -> Props.build("db2", "d1", spec(DB2HB.replace("\"SRC.T1\"", "\"SRC.KINGRES_HB\"") + ack), "/s"), "a mirrored table");
        assertThrows(Props.Rejected.class, () -> Props.build("db2", "d1", spec(DB2HB.replace("\"SRC.KINGRES_HB\"", "5") + ack), "/s"));
    }

    @Test
    void driversMustMatchTheManifestAtStart(@org.junit.jupiter.api.io.TempDir java.nio.file.Path root) throws Exception {
        DriverCheck.verify(root); // no drivers directory: nothing to check
        java.nio.file.Path d = java.nio.file.Files.createDirectories(root.resolve("drivers/mysql"));
        java.nio.file.Path j = d.resolve("mysql-connector.jar");
        java.nio.file.Files.write(j, new byte[] {'P', 'K', 3, 4, 1, 2, 3});
        String sha = DriverCheck.sha256(j);
        assertThrows(DriverCheck.Mismatch.class, () -> DriverCheck.verify(root), "a jar the manifest does not name");
        java.nio.file.Path mf = root.resolve("drivers.manifest");
        java.nio.file.Files.writeString(mf, "mysql\tmysql-connector.jar\t7\t" + sha + "\t1.0\t2026-12-12T00:00:00Z\n");
        DriverCheck.verify(root);
        java.nio.file.Files.write(j, new byte[] {'P', 'K', 3, 4, 1, 2, 4});
        assertThrows(DriverCheck.Mismatch.class, () -> DriverCheck.verify(root), "same size, other bytes");
        java.nio.file.Files.write(j, new byte[] {'P', 'K', 3, 4, 1, 2, 3});
        DriverCheck.verify(root);
        java.nio.file.Files.write(d.resolve("planted.jar"), new byte[] {1});
        assertThrows(DriverCheck.Mismatch.class, () -> DriverCheck.verify(root), "a planted second jar");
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
    void mysqlWithoutGtidComparesBinaryLogCoordinates() {
        assertTrue(GtidSets.covers("mysql", "mysql-bin.000003:500", "mysql-bin.000003:500"));
        assertTrue(GtidSets.covers("mysql", "mysql-bin.000004:4", "mysql-bin.000003:900"));
        assertFalse(GtidSets.covers("mysql", "mysql-bin.000003:499", "mysql-bin.000003:500"));
        assertFalse(GtidSets.covers("mysql", "mysql-bin.000002:9999", "mysql-bin.000003:4"));
        assertFalse(GtidSets.covers("mysql", "", "mysql-bin.000003:4"));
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

    private static java.util.List<com.fasterxml.jackson.databind.node.ObjectNode> events(int bytes) {
        com.fasterxml.jackson.databind.node.ObjectNode e = Frames.JSON.createObjectNode();
        e.put("op", "c");
        e.put("structureId", 1);
        e.putArray("after").add("x".repeat(bytes));
        return java.util.List.of(e);
    }

    private static com.fasterxml.jackson.databind.node.ObjectNode pos() {
        com.fasterxml.jackson.databind.node.ObjectNode p = Frames.JSON.createObjectNode();
        p.put("kind", "oracle");
        return p;
    }

    /** A transaction above cdc.inflightBytes must flow (found by X5): only the final fragment is counted, and a lone transaction above the cap passes. */
    @Test
    void aTransactionLargerThanTheWindowFlowsAndTheWindowStillBlocksTheNextOne() throws Exception {
        ByteArrayOutputStream out = new ByteArrayOutputStream();
        Runner r = new Runner(new Frames(new ByteArrayInputStream(new byte[0]), out, 1 << 20), 1000, 1 << 20);
        java.util.concurrent.ExecutorService ex = java.util.concurrent.Executors.newSingleThreadExecutor();
        try {
            // 6 fragments of about 600 bytes: 3600 bytes, far above the cap of 1000, no acknowledgement can come before the final one
            java.util.concurrent.Future<?> big = ex.submit(() -> {
                for (int i = 0; i < 5; i++) {
                    r.emitTxn("t1", events(600), i, false, 0, null);
                }
                r.emitTxn("t1", events(1500), 5, true, 1L, pos());
                return null;
            });
            big.get(5, java.util.concurrent.TimeUnit.SECONDS); // a window that counted the fragments would block here for ever
            // the window holds the big transaction (seq 1, above the cap): the next one waits for its acknowledgement
            java.util.concurrent.Future<?> next = ex.submit(() -> {
                r.emitTxn("t2", events(10), 0, true, 2L, pos());
                return null;
            });
            try {
                next.get(400, java.util.concurrent.TimeUnit.MILLISECONDS);
                org.junit.jupiter.api.Assertions.fail("the window did not block the next transaction");
            } catch (java.util.concurrent.TimeoutException expected) {
                // blocked, as the back-pressure must
            }
            r.release(1);
            next.get(5, java.util.concurrent.TimeUnit.SECONDS);
            // seven frames: six fragments of t1, then t2; the sequence numbers are 1 and 2 (fragments carry the number of their transaction)
            Frames in = new Frames(new ByteArrayInputStream(out.toByteArray()), new ByteArrayOutputStream(), 1 << 20);
            long[] seqs = new long[7];
            for (int i = 0; i < 7; i++) {
                seqs[i] = in.read().get("seq").asLong();
            }
            assertEquals(java.util.List.of(1L, 1L, 1L, 1L, 1L, 1L, 2L), java.util.Arrays.stream(seqs).boxed().toList());
        } finally {
            ex.shutdownNow();
        }
    }

    /** MariaDB Connector/J accepted a self-signed server certificate when no trust store was named (found by the MariaDB TLS trial): the runner always names one. */
    @Test
    void mariadbAlwaysNamesATrustStore() throws Exception {
        Properties p = Props.build("mariadb", "m1", spec(BASE + "}"), "/state");
        String ts = p.getProperty("database.ssl.truststore");
        org.junit.jupiter.api.Assertions.assertNotNull(ts);
        assertTrue(ts.endsWith("cacerts"), ts);
        assertEquals("changeit", p.getProperty("database.ssl.truststore.password"));
        assertEquals("verify-full", p.getProperty("database.ssl.mode"));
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

    @Test
    void everyKindHasAnIdentityQueryForTheHello() {
        for (String k : new String[] {"mysql", "mariadb", "sqlserver", "oracle", "db2"}) {
            String[] q = Observer.identityQueries(k);
            org.junit.jupiter.api.Assertions.assertNotNull(q, k);
            assertTrue(q[0].startsWith("SELECT") && q[1].startsWith("SELECT"), k);
        }
        org.junit.jupiter.api.Assertions.assertNull(Observer.identityQueries("postgres"));
    }

    @Test
    void theCutoverReadsKnowEveryKindAndTheirTextsAreTheSnapshotsTexts() {
        for (String k : new String[] {"mysql", "mariadb", "sqlserver", "oracle", "db2"}) {
            assertTrue(CutoverReads.built(k), k);
        }
        assertEquals(false, CutoverReads.built("postgres"));
        // MySQL TIME: sign, hours above 24, fraction without trailing zeros (the snapshot's text)
        assertEquals("-838:59:59", CutoverCanon.timeText("-838:59:59.000000"));
        assertEquals("00:00:00.000001", CutoverCanon.timeText("00:00:00.000001"));
        assertEquals("838:59:59.5", CutoverCanon.timeText("838:59:59.500000"));
    }

    @Test
    void aStartWithoutTokenDropsTheSchemaHistoryOfAnEarlierRunAndARestartKeepsIt(@org.junit.jupiter.api.io.TempDir java.nio.file.Path dir) throws Exception {
        java.nio.file.Path f = Props.historyFile(dir.toString(), "1");
        assertEquals(f.toString(), Props.build("db2", "1", spec("{\"host\":\"db.example\",\"port\":50001,\"user\":\"u\",\"password\":\"p\",\"database\":\"SRC\","
            + "\"ssl\":\"verify-full\",\"tables\":[\"SRC.T\"]}"), dir.toString()).getProperty("schema.history.internal.file.filename"));
        // a record of another source kind that an earlier run left (an Oracle TIMESTAMP column has no scale; the Db2 value converter fails on it at the restart)
        java.nio.file.Files.writeString(f, "{\"source\":{\"server\":\"k1\"},\"tableChanges\":[]}\n");
        java.nio.file.Path other = Props.historyFile(dir.toString(), "2");
        java.nio.file.Files.writeString(other, "x\n");
        assertFalse(Props.discardStaleHistory(dir.toString(), "1", true), "a restart with a token keeps the file");
        assertTrue(java.nio.file.Files.exists(f));
        assertTrue(Props.discardStaleHistory(dir.toString(), "1", false), "a start without a token removes it");
        assertFalse(java.nio.file.Files.exists(f));
        assertTrue(java.nio.file.Files.exists(other), "the file of another mirror stays");
        assertFalse(Props.discardStaleHistory(dir.toString(), "1", false), "nothing to remove is not an error");
    }

    @Test
    void aResumeUsesRecoveryOnlyWhenTheHistoryIsGone() throws Exception {
        java.nio.file.Path dir = java.nio.file.Files.createTempDirectory("hist");
        java.nio.file.Path f = Props.historyFile(dir.toString(), "1");
        assertTrue(Props.historyMissing(dir.toString(), "1"), "no file");
        java.nio.file.Files.writeString(f, "");
        assertTrue(Props.historyMissing(dir.toString(), "1"), "an empty file");
        java.nio.file.Files.writeString(f, "{\"tableChanges\":[]}\n");
        assertFalse(Props.historyMissing(dir.toString(), "1"), "an intact history");
        // intact history with a token: the plain resume
        assertEquals("initial", Props.snapshotModeFor("initial", true, false));
        // a token and no history: recovery
        assertEquals("recovery", Props.snapshotModeFor("initial", true, true));
        // no token: what was asked, whatever the file
        assertEquals("initial", Props.snapshotModeFor("initial", false, true));
        assertEquals("initial", Props.snapshotModeFor("initial", false, false));
        // another mode that was asked for is kept
        assertEquals("no_data", Props.snapshotModeFor("no_data", true, true));
    }

    @Test
    void aFailureNamesWhereTheInnermostCauseCameFrom() {
        Throwable t = new RuntimeException("outer", new java.util.NoSuchElementException("No value present"));
        String w = Runner.where(t);
        assertTrue(w.startsWith(" | at ") && w.contains("RunnerUnitTest.aFailureNamesWhereTheInnermostCauseCameFrom"), w);
        assertEquals("", Runner.where(null));
    }

    /** A column default of the source is in the record's schema: a NULL must stay NULL and never arrive as the default. */
    @Test
    void aNullStaysNullWhenTheColumnHasADefault() {
        var schema = org.apache.kafka.connect.data.SchemaBuilder.struct()
            .field("state", org.apache.kafka.connect.data.SchemaBuilder.string().optional().defaultValue("new").build()).build();
        var row = new org.apache.kafka.connect.data.Struct(schema);
        assertTrue(Convert.row(row, schema.fields()).get(0).isNull());
    }

    @Test
    void theDefaultsThatAreListedInsteadOfCarried() {
        for (String bare : new String[] {"(NEXT VALUE FOR [src].[s])", "\"SRC\".\"S\".\"NEXTVAL\"", "SRC.S.NEXTVAL", "nextval(`src`.`s`)", "s.nextval", "((0))", "('a')"}) {
            assertFalse(CutoverCatalog.sequenceInsideExpression(bare), bare);
        }
        for (String inside : new String[] {"(CONVERT([varchar](10),NEXT VALUE FOR [src].[s]))", "('A'+CONVERT([varchar],(NEXT VALUE FOR s)))", "'A'||SRC.S.NEXTVAL", "s.nextval+1",
            "concat('A',nextval(`src`.`s`))"}) {
            assertTrue(CutoverCatalog.sequenceInsideExpression(inside), inside);
        }
        assertEquals("('2020-01-02')", CutoverCatalog.msDatetimeDefault("('20200102')", false));
        assertEquals("('2020-01-02 03:04:05')", CutoverCatalog.msDatetimeDefault("(N'2020-01-02T03:04:05.000')", false));
        assertEquals("('2020-01-02 03:04:00')", CutoverCatalog.msDatetimeDefault("('2020-01-02T03:04:00')", true));
        assertNull(CutoverCatalog.msDatetimeDefault("('2020-01-02T03:04:05')", true));
        assertNull(CutoverCatalog.msDatetimeDefault("('2020-01-02')", false));
        assertNull(CutoverCatalog.msDatetimeDefault("('02/01/2020')", false));
        assertNull(CutoverCatalog.msDatetimeDefault("(CONVERT([datetime],'2020-01-02'))", false));
        assertEquals("(getutcdate())", CutoverCatalog.msDatetimeDefault("(getutcdate())", false));
    }

    @Test
    void aValueThatCannotBeConvertedEndsTheMirrorAsConversionFailed() throws IOException {
        for (String kind : new String[] {"mysql", "mariadb"}) {
            Properties p = Props.build(kind, "m1", spec(BASE + "}"), "/s");
            assertEquals("fail", p.getProperty("event.converting.failure.handling.mode"));
            assertEquals("zerodates", p.getProperty("converters"));
            assertEquals(ZeroDates.class.getName(), p.getProperty("zerodates.type"));
            assertEquals("false", p.getProperty("enable.time.adjuster"));
        }
        assertEquals("conversion_failed", Runner.mapFailure("Stopping connector after error.",
            new RuntimeException("wrapped", new RuntimeException("Failed to properly convert data value for 'src.items.d' of type DATE"))));
        assertEquals("engine_failed", Runner.mapFailure("connection reset", null));
        // MariaDB: the purged binary log is named only in a cause
        assertEquals("position_lost", Runner.mapFailure("Stopping connector after error.", new RuntimeException((String) null,
            new IllegalStateException("Could not find GTID state requested by slave in any binlog files. Probably the slave state is too old and required binlog files have been purged."))));
        assertEquals("engine_failed", Runner.mapFailure("Stopping connector after error.", new RuntimeException("x", new IllegalStateException("no column purged"))));
    }

    /** The converter of one column, as the connector asks it. */
    private static java.util.function.Function<Object, Object> zeroDates(String type, int length, boolean optional, String column) {
        @SuppressWarnings("unchecked")
        java.util.function.Function<Object, Object>[] out = new java.util.function.Function[1];
        io.debezium.spi.converter.RelationalColumn c = (io.debezium.spi.converter.RelationalColumn) java.lang.reflect.Proxy.newProxyInstance(
            ZeroDates.class.getClassLoader(), new Class<?>[] {io.debezium.spi.converter.RelationalColumn.class}, (proxy, m, args) -> switch (m.getName()) {
                case "typeName" -> type;
                case "isOptional" -> optional;
                case "length" -> length < 0 ? java.util.OptionalInt.empty() : java.util.OptionalInt.of(length);
                case "name" -> column;
                case "dataCollection" -> "src.items";
                default -> null;
            });
        new ZeroDates().converterFor(c, (schema, conv) -> out[0] = conv::convert);
        return out[0];
    }

    @Test
    void zeroDatesBecomeNullOrTheFirstDayOfYearOne() {
        java.util.List<String> told = new java.util.ArrayList<>();
        ZeroDates.converted = (table, column) -> told.add(table + "." + column);
        try {
            long day = java.time.LocalDate.of(1, 1, 1).toEpochDay();
            long secs = day * 86400L;
            for (Object zero : new Object[] {null, java.time.LocalDate.of(0, 5, 5)}) {
                assertEquals((int) day, zeroDates("DATE", -1, false, "d").apply(zero));
                assertNull(zeroDates("DATE", -1, true, "dn").apply(zero));
            }
            assertEquals(secs * 1000, zeroDates("DATETIME", -1, false, "dt").apply(null));
            assertEquals(secs * 1_000_000, zeroDates("DATETIME", 6, false, "dt6").apply(null));
            assertEquals("0001-01-01T00:00:00Z", String.valueOf(zeroDates("TIMESTAMP", -1, false, "ts").apply(null)).replaceAll("\\.0+Z", "Z"));
            assertNull(zeroDates("TIMESTAMP", 3, true, "tsn").apply(null));
            // real values are what the connector gave before, a year under 100 included
            assertEquals((int) java.time.LocalDate.of(1970, 1, 1).toEpochDay(), zeroDates("DATE", -1, false, "d").apply(java.time.LocalDate.of(1970, 1, 1)));
            assertEquals((int) java.time.LocalDate.of(20, 1, 1).toEpochDay(), zeroDates("DATE", -1, false, "d").apply(java.time.LocalDate.of(20, 1, 1)));
            java.time.LocalDateTime when = java.time.LocalDateTime.of(2026, 1, 2, 3, 4, 5);
            long whenSecs = when.toEpochSecond(java.time.ZoneOffset.UTC);
            assertEquals(whenSecs * 1000, zeroDates("DATETIME", 3, false, "dt").apply(when));
            assertEquals(whenSecs * 1000, zeroDates("DATETIME", 3, false, "dt").apply(java.sql.Timestamp.valueOf(when)));
            assertNull(zeroDates("INT", -1, false, "i"), "other types are the connector's own");
            // the journal is told once per table and column, and never for a column that takes NULL
            assertEquals(java.util.List.of("src.items.d", "src.items.dt", "src.items.dt6", "src.items.ts"), told);
        } finally {
            ZeroDates.converted = (a, b) -> { };
        }
    }

    private static <T> T answering(Class<T> type, java.util.function.Function<java.lang.reflect.Method, Object> answer) {
        return type.cast(java.lang.reflect.Proxy.newProxyInstance(RunnerUnitTest.class.getClassLoader(), new Class<?>[] {type}, (p, m, a) -> answer.apply(m)));
    }

    /** Debezium's own schema build: the default of a column reaches the converter already encoded, and a wrong answer stops the connector. */
    @Test
    void theSchemaOfEveryTemporalColumnIsBuiltWithAndWithoutADefault() {
        var parser = new io.debezium.connector.mysql.antlr.MySqlAntlrDdlParser();
        var tables = new io.debezium.relational.Tables();
        parser.setCurrentSchema("src");
        java.util.List<String> columns = new java.util.ArrayList<>();
        for (String type : new String[] {"DATETIME", "TIMESTAMP"}) {
            for (int p = 0; p <= 6; p++) {
                String t = type + "(" + p + ")";
                String fraction = p == 0 ? "" : "." + "123456".substring(0, p);
                columns.add(t + " NOT NULL");
                columns.add(t + " NULL");
                columns.add(t + " NOT NULL DEFAULT CURRENT_TIMESTAMP(" + p + ")");
                columns.add(t + " NOT NULL DEFAULT '2021-03-04 05:06:07" + fraction + "'");
                columns.add(t + " NULL DEFAULT '2021-03-04 05:06:07" + fraction + "'");
                columns.add(t + " NOT NULL DEFAULT '0000-00-00 00:00:00'");
            }
        }
        columns.add("DATE NOT NULL DEFAULT '2000-01-02'");
        columns.add("DATE NULL DEFAULT '0000-00-00'");
        columns.add("DATE NOT NULL");
        StringBuilder ddl = new StringBuilder("CREATE TABLE every (id int primary key");
        for (int i = 0; i < columns.size(); i++) {
            ddl.append(", c").append(i).append(' ').append(columns.get(i));
        }
        parser.parse(ddl.append(')').toString(), tables);
        var services = answering(io.debezium.service.spi.ServiceRegistry.class, m -> null);
        var values = new io.debezium.connector.mysql.jdbc.MySqlValueConverters(io.debezium.jdbc.JdbcValueConverters.DecimalMode.STRING,
            io.debezium.jdbc.TemporalPrecisionMode.ADAPTIVE_TIME_MICROSECONDS, io.debezium.jdbc.JdbcValueConverters.BigIntUnsignedMode.PRECISE,
            io.debezium.config.CommonConnectorConfig.BinaryHandlingMode.BYTES, x -> x, io.debezium.config.CommonConnectorConfig.EventConvertingFailureHandlingMode.FAIL, services, new byte[0]);
        var registry = new io.debezium.relational.CustomConverterRegistry(java.util.List.of((io.debezium.spi.converter.CustomConverter) new ZeroDates()));
        var source = org.apache.kafka.connect.data.SchemaBuilder.struct().name("x").build();
        var builder = new io.debezium.relational.TableSchemaBuilder(values, new io.debezium.connector.mysql.jdbc.MySqlDefaultValueConverter(values),
            io.debezium.schema.SchemaNameAdjuster.NO_OP, registry, source, source, c -> c.name(), false,
            io.debezium.config.CommonConnectorConfig.EventConvertingFailureHandlingMode.FAIL);
        var naming = answering(io.debezium.spi.topic.TopicNamingStrategy.class, m -> m.getName().equals("recordSchemaPrefix") ? "p"
            : m.getName().endsWith("Augment") ? answering(m.getReturnType(), x -> true) : "p.t");
        var schema = builder.create(naming, tables.forTable("src", null, "every"), null, null, null).valueSchema();
        for (int i = 0; i < columns.size(); i++) {
            assertTrue(schema.field("c" + i) != null, columns.get(i));
        }
    }

    @Test
    void aYearBeforeOneIsAZeroDateAlsoAsAJdbcValueAndAReplacedKeyPauses() {
        java.util.Calendar c = java.util.Calendar.getInstance();
        c.clear();
        c.set(0, java.util.Calendar.JUNE, 15, 1, 2, 3);
        var yearZero = new java.sql.Timestamp(c.getTimeInMillis());
        long first = java.time.LocalDate.of(1, 1, 1).toEpochDay() * 86_400_000L;
        assertEquals(first, zeroDates("DATETIME", 0, false, "y0").apply(yearZero));
        assertNull(zeroDates("DATETIME", 0, true, "y0n").apply(yearZero));
        // a key column that had a value replaced pauses the mirror, any other key does not
        var key = org.apache.kafka.connect.data.SchemaBuilder.struct().field("id", org.apache.kafka.connect.data.Schema.INT32_SCHEMA).build();
        Runner.zeroDateKey("src.items", key);
        var dated = org.apache.kafka.connect.data.SchemaBuilder.struct().field("y0", org.apache.kafka.connect.data.Schema.INT64_SCHEMA).build();
        Runner.Fatal f = assertThrows(Runner.Fatal.class, () -> Runner.zeroDateKey("src.items", dated));
        assertEquals("zero_date_in_key", f.code);
        Runner.zeroDateKey("src.other", dated);
    }

    @Test
    void aConversionFailureDoesNotQuoteTheValue() {
        Throwable t = new io.debezium.DebeziumException("Failed to properly convert data value for 'src.items.n' of type INT for row [secret-value]",
            new NumberFormatException("For input string: \"secret-value\""));
        String text = Runner.withoutValues("Stopping connector after error.", new RuntimeException("x secret-value", t));
        assertFalse(text.contains("secret"), text);
        assertTrue(text.contains("Failed to properly convert data value for 'src.items.n' of type INT"), text);
    }

    @Test
    void anEngineFailureKeepsTheReasonAndNoRowValue() {
        // the common failures stay useful
        Object[][] useful = {
            {new java.net.ConnectException("Connection refused: connect"), "Connection refused"},
            {new java.net.UnknownHostException("db.example"), "db.example"},
            {new javax.net.ssl.SSLHandshakeException("PKIX path building failed"), "PKIX path building failed"},
            {new java.sql.SQLException("Access denied for user 'cdc'@'10.0.0.5' (using password: YES)", "28000", 1045), "Access denied for user"},
            {new java.sql.SQLException("The SELECT permission was denied on the object 'items'", "S0005", 229), "permission was denied"},
            {new java.sql.SQLException("ORA-01031: insufficient privileges", "42000", 1031), "insufficient privileges"},
            {new io.debezium.DebeziumException("The connector is trying to read binlog starting at SourceInfo, but this is no longer available on the server"), "no longer available"},
            {new io.debezium.DebeziumException("The db history topic is missing"), "history topic is missing"},
            {new io.debezium.DebeziumException("Connector configuration is not valid. Error for property 'x'"), "configuration is not valid"},
            {new io.debezium.text.ParsingException(null, "Trying to change column qty in shop.t table, which does not exist"), "does not exist"},
        };
        for (Object[] u : useful) {
            Throwable wrapped = new org.apache.kafka.connect.errors.ConnectException("An exception occurred in the change event producer.", (Throwable) u[0]);
            String text = Runner.safeCauses("Stopping connector after error.", wrapped);
            assertTrue(text.contains((String) u[1]), text);
            assertTrue(text.contains(u[0].getClass().getSimpleName()), text);
        }
        // a planted value in the exceptions of a value, and in Debezium's sentence about it
        String planted = "planted-value-42";
        Throwable[] quoting = {
            new IllegalArgumentException("Unable to convert to LocalTime from unexpected value '" + planted + "'"),
            new java.time.DateTimeException("Invalid date " + planted),
            new NumberFormatException("For input string: \"" + planted + "\""),
            new ClassCastException(planted),
            new org.apache.kafka.connect.errors.DataException("Invalid value " + planted),
            new java.sql.SQLDataException("value " + planted + " connection refused", "22000"),
            new java.sql.SQLException("Duplicate entry '" + planted + "'", "23000", 1062),
            new RuntimeException("row " + planted),
        };
        for (Throwable q : quoting) {
            String text = Runner.safeCauses("Stopping connector after error in the application's handler method: " + q.getMessage(), new RuntimeException("Key " + planted, q));
            assertFalse(text.contains(planted), text);
            assertTrue(text.contains(q.getClass().getSimpleName()), text);
        }
        // the engine's message is the value's own text and has no colon, bare or inside a sentence
        var bare = new IllegalArgumentException("Unable to convert to LocalTime from unexpected value '" + planted + "' of type java.lang.String");
        for (String head : new String[] {bare.getMessage(), "Stopping the task after " + bare.getMessage()}) {
            String text = Runner.safeCauses(head, new RuntimeException("wrapped", bare));
            assertFalse(text.contains(planted), text);
            assertTrue(text.startsWith("RuntimeException | IllegalArgumentException"), text);
        }
    }

    @Test
    void aReplacedValueIsToldOnlyForItsOwnTable() {
        java.util.Queue<String[]> q = new java.util.ArrayDeque<>();
        q.add(new String[] {"src.a", "d"});
        q.add(new String[] {"src.b", "d"});
        q.add(new String[] {"src.a", "e"});
        assertEquals(java.util.List.of("d", "e"), Runner.takeReplaced(q, "src.a"));
        assertEquals(1, q.size());
        assertEquals(java.util.List.of(), Runner.takeReplaced(q, "src.a"));
    }

    /** The literals the runner writes for a zero date of a NOT NULL column; the Go mapper's forward function and Canon are tested against the same ones. */
    @Test
    void theZeroDateOfEveryTypeAndPrecisionIsWrittenAsOneLiteral() {
        ZeroDates.converted = (table, column) -> { };
        assertEquals("0001-01-01", Convert.value(io.debezium.time.Date.schema(), zeroDates("DATE", -1, false, "z").apply(null)));
        for (int p = 0; p <= 6; p++) {
            var dt = p <= 3 ? io.debezium.time.Timestamp.schema() : io.debezium.time.MicroTimestamp.schema();
            assertEquals("0001-01-01 00:00:00", Convert.value(dt, zeroDates("DATETIME", p, false, "z" + p).apply(null)), "datetime " + p);
            assertEquals("0001-01-01 00:00:00+00", Convert.value(io.debezium.time.ZonedTimestamp.schema(), zeroDates("TIMESTAMP", p, false, "zt" + p).apply(null)), "timestamp " + p);
        }
    }

    @Test
    void theSequenceNamesAnySourceAllowsAreRead() {
        for (String bare : new String[] {"(NEXT VALUE FOR [src].[my-seq])", "(NEXT VALUE FOR [s o].[sé q.x])", "\"S\".\"MY-SEQ\".\"NEXTVAL\"", "nextval(`src`.`a b`)"}) {
            assertFalse(CutoverCatalog.sequenceInsideExpression(bare), bare);
        }
        assertTrue(CutoverCatalog.sequenceInsideExpression("('A'+CONVERT([varchar](10),NEXT VALUE FOR [src].[my-seq]))"));
        var m = CutoverCatalog.MS_NEXT.matcher("(NEXT VALUE FOR [s o].[a]]b-c])");
        assertTrue(m.find());
        assertEquals("a]b-c", CutoverCatalog.unquoted(m.group(2), false));
        var o = CutoverCatalog.ORA_NEXT.matcher("\"App\".\"my-seq\".NEXTVAL");
        assertTrue(o.find());
        assertEquals("my-seq", CutoverCatalog.unquoted(o.group(2), true));
        assertEquals("SEQ1", CutoverCatalog.unquoted("seq1", true));
    }
}
