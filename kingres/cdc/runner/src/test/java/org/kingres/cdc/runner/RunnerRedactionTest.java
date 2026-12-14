// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertNotNull;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.fasterxml.jackson.databind.JsonNode;
import java.io.ByteArrayInputStream;
import java.io.ByteArrayOutputStream;
import java.io.PrintStream;
import java.nio.charset.StandardCharsets;
import org.junit.jupiter.api.Test;

/** Review of the runner, M6 and the lows: no secret reaches stderr, the SQL Server level fails with a reason, there is no default state directory. */
class RunnerRedactionTest {
    private static final String PW = "s3cr3t-Pw!9";

    private static byte[] frame(String json) {
        byte[] b = json.getBytes(StandardCharsets.UTF_8);
        byte[] f = new byte[b.length + 4];
        f[0] = (byte) (b.length >>> 24);
        f[1] = (byte) (b.length >>> 16);
        f[2] = (byte) (b.length >>> 8);
        f[3] = (byte) b.length;
        System.arraycopy(b, 0, f, 4, b.length);
        return f;
    }

    /** A malformed Start frame that carries the password: neither the parse error nor its redacted form quotes it. */
    @Test
    void aMalformedStartFrameDoesNotQuoteThePassword() {
        Frames fr = new Frames(new ByteArrayInputStream(frame("{\"t\":\"start\",\"password\":\"" + PW + "\", \"host\": oops")), new ByteArrayOutputStream(), 1 << 20);
        Exception e = assertThrows(Exception.class, fr::read);
        assertFalse(String.valueOf(e).contains(PW), String.valueOf(e));
        assertFalse(Runner.redact(String.valueOf(e), "").contains(PW));
    }

    /** A message that does quote a password field (an older library, a driver) is cleaned by the field name when the password is not known yet. */
    @Test
    void aPasswordFieldInAMessageIsRedactedWithoutKnowingTheValue() {
        String m = Runner.redact("Unexpected character at: {\"t\":\"start\",\"password\":\"" + PW + "\",\"host\":\"h\"}", "");
        assertFalse(m.contains(PW), m);
        assertTrue(m.contains("\"password\":\"***\""), m);
        assertFalse(Runner.redact("cut: \"password\" : \"" + PW, null).contains(PW));
        assertEquals("login failed for jdbc:x;password=***", Runner.redact("login failed for jdbc:x;password=" + PW, PW));
    }

    /** SQL Server level probe: a driver failure that carries the password is not printed, and the level is refused with a reason instead of taking the head as the target. */
    @Test
    void aFailedSqlServerLevelProbeIsRefusedAndNeverPrintsThePassword() throws Exception {
        ByteArrayOutputStream out = new ByteArrayOutputStream();
        ByteArrayOutputStream err = new ByteArrayOutputStream();
        PrintStream old = System.err;
        System.setErr(new PrintStream(err, true, StandardCharsets.UTF_8));
        try {
            Runner r = new Runner(new Frames(new ByteArrayInputStream(new byte[0]), out, 1 << 20), 1 << 20, 1 << 20) {
                @Override
                String redact(String m) {
                    return super.redact(m + " [driver echo: " + PW + "]");
                }
            };
            r.setState("sqlserver", "kp", null);
            JsonNode spec = Frames.JSON.readTree("{\"host\":\"127.0.0.1\",\"port\":1,\"user\":\"u\",\"password\":\"" + PW + "\",\"database\":\"d\",\"ssl\":\"verify-full\",\"tables\":[\"dbo.t\"]}");
            java.lang.reflect.Field f = Runner.class.getDeclaredField("streamSpec");
            f.setAccessible(true);
            f.set(r, spec);
            java.lang.reflect.Field p = Runner.class.getDeclaredField("password");
            p.setAccessible(true);
            p.set(r, PW);
            r.level(Frames.JSON.readTree("{\"t\":\"level\",\"nonce\":\"n9\",\"target\":\"0000002A:00000010:0001\"}"));
            JsonNode a = null;
            for (int i = 0; i < 100 && a == null; i++) {
                Thread.sleep(100);
                Frames in = new Frames(new ByteArrayInputStream(out.toByteArray()), new ByteArrayOutputStream(), 1 << 20);
                a = in.read();
            }
            assertNotNull(a, "an answer frame");
            assertEquals("levelUnprovable", a.path("t").asText());
            assertEquals("n9", a.path("nonce").asText());
            assertTrue(a.path("reason").asText().startsWith("sqlserver_level_probe_failed"), a.toString());
            assertFalse(a.toString().contains(PW), a.toString());
        } finally {
            System.setErr(old);
        }
        assertFalse(err.toString(StandardCharsets.UTF_8).contains(PW), err.toString(StandardCharsets.UTF_8));
    }

    /** There is no default for the state directory. */
    @Test
    void theStateDirectoryHasNoDefault() {
        String old = System.getProperty("kingres.cdc.state");
        try {
            System.setProperty("kingres.cdc.state", "/some/dir");
            assertEquals("/some/dir", StateDir.get());
            System.clearProperty("kingres.cdc.state");
            if (System.getenv("STATE_DIRECTORY") == null || System.getenv("STATE_DIRECTORY").isEmpty()) {
                IllegalArgumentException e = assertThrows(IllegalArgumentException.class, StateDir::get);
                assertTrue(e.getMessage().contains("STATE_DIRECTORY"));
            }
        } finally {
            if (old != null) {
                System.setProperty("kingres.cdc.state", old);
            }
        }
    }
}
