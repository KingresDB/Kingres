// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.nio.file.Files;
import java.nio.file.Path;
import java.util.Properties;
import org.junit.jupiter.api.Test;

/** Small checks of the fixes of the review of the runner (M5 to M9). */
class RunnerFindingsTest {
    private static final String HAN = String.valueOf((char) 0x6f22);
    private static final String EACUTE = String.valueOf((char) 0xe9);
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

    /** M5 and M6: the queue has a byte bound, and a dollar sign in a name is a literal in the connector's regular expression. */
    @Test
    void theQueueHasAByteBoundAndNamesAreQuotedAsRegexLiterals() throws Exception {
        Properties p = Props.build("oracle", "o1", Frames.JSON.readTree("{\"host\":\"db.example\",\"port\":1521,\"user\":\"c##u\",\"password\":\"pw\",\"database\":\"FREE\","
            + "\"ssl\":\"verify-full\",\"tables\":[\"APP.V$T\",\"APP.T-2\"],\"columnsExcluded\":[\"APP.V$T.C$1\"],\"acknowledge\":[\"connector_writes:oracle\"]}"), "/s");
        assertEquals(Long.toString(64L << 20), p.getProperty("max.queue.size.in.bytes"));
        assertEquals("APP\\.V\\$T,APP\\.T-2", p.getProperty("table.include.list"));
        assertEquals("APP\\.V\\$T\\.C\\$1", p.getProperty("column.exclude.list"));
        assertTrue(java.util.regex.Pattern.matches(p.getProperty("table.include.list").split(",")[0], "APP.V$T"));
        assertFalse(java.util.regex.Pattern.matches(p.getProperty("table.include.list").split(",")[0], "APP.VXT"));
    }

    /** M7: the connection of a verification read has no socket timeout. */
    @Test
    void aVerificationConnectionHasNoSocketTimeout() {
        assertTrue(Observer.timeouts(false).contains("socketTimeout=60000"));
        assertFalse(Observer.timeouts(true).contains("socketTimeout"));
        assertTrue(Observer.timeouts(true).contains("connectTimeout=10000"));
    }

    /** M8: the throttle of the verification does not overflow after 9.2 GB (a long product of the byte count and 10^9 did). */
    @Test
    void theThrottleDoesNotOverflow() {
        long gb = 1_000_000_000L;
        assertEquals(100_000_000_000L, CutoverReads.throttleDue(0, 10 * gb, 100), "10 GB at 100 MB/s is 100 s");
        assertTrue(CutoverReads.throttleDue(0, 500 * gb, 10) > 0);
        assertEquals(50_000L * gb, CutoverReads.throttleDue(0, 500 * gb, 10), "500 GB at 10 MB/s is 50000 s");
        assertTrue(CutoverReads.throttleDue(5, Long.MAX_VALUE / 2, 1) > 0);
        assertEquals(1000, CutoverReads.throttleDue(0, 1, 1));
    }

    /** M4: the size of a value in a rows frame counts UTF-8 bytes and escapes. */
    @Test
    void valueBytesAreUtf8BytesAndEscapes() {
        assertEquals(2 + 3, CutoverReads.jsonBytes("abc"));
        assertEquals(2 + 4, CutoverReads.jsonBytes(EACUTE + EACUTE), "two bytes each");
        assertEquals(2 + 9, CutoverReads.jsonBytes(HAN.repeat(3)));
        assertEquals(2 + 6, CutoverReads.jsonBytes("\u0001"));
        assertEquals(2 + 2, CutoverReads.jsonBytes("\""));
    }

    /** M9: one trust store file per certificate text and process, removed at the end, and the files of dead processes are swept. */
    @Test
    void theTrustStoreFileIsMadeOnceAndRemoved(@org.junit.jupiter.api.io.TempDir Path dir) throws Exception {
        String pem = CA.replace("\\n", "\n");
        TrustStore.Made a = TrustStore.make(pem, dir, "m1");
        TrustStore.Made b = TrustStore.make(pem, dir, "m1");
        TrustStore.Made c = TrustStore.make(pem, dir, "observer");
        assertEquals(a.path, b.path, "the same certificate text in the same process: the same file");
        assertTrue(!a.path.equals(c.path));
        try (java.util.stream.Stream<Path> s = Files.list(dir)) {
            assertEquals(2, s.count());
        }
        Path stale = Files.createFile(dir.resolve("m1-trust-999999999-abc.p12"));
        TrustStore.sweepStale(dir);
        assertFalse(Files.exists(stale), "a file of a process that is gone");
        assertTrue(Files.exists(a.path), "a file of this process stays");
        TrustStore.cleanup();
        try (java.util.stream.Stream<Path> s = Files.list(dir)) {
            assertEquals(0, s.count());
        }
    }
}
