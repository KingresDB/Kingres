// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.util.List;
import org.junit.jupiter.api.Test;

/** The two stages of the SQL Server level (found by the end-to-end trial: the head is the end of the log, which the connector's position never reaches on an idle database). */
class SqlServerLevelTest {
    @Test
    void lsnTextIsTheConnectorsForm() {
        assertEquals("0000002e:00001768:0160", SqlServerLevel.lsnText("0000002E000017680160"));
        assertNull(SqlServerLevel.lsnText("0000"));
        assertNull(SqlServerLevel.lsnText(null));
    }

    @Test
    void theTargetWaitsForTheCaptureAndThenIsTheNewestChange() {
        String head = "0000002e:00001b80:0001";
        List<String> newest = List.of("0000002e:00001768:0160", "0000002e:00001b68:0003");
        assertNull(SqlServerLevel.target("0000002e:00001768:0160", head, newest), "the capture has not scanned past the head");
        assertNull(SqlServerLevel.target(null, head, newest));
        // the capture is past the head: the connector has to deliver the newest change of the tables, not the head (the end of the log is no change)
        assertEquals("0000002e:00001b68:0003", SqlServerLevel.target("0000002e:000022a0:0003", head, newest));
        assertEquals("0000002e:00001b68:0003", SqlServerLevel.target(head, head, newest), "the head itself counts as scanned");
    }

    @Test
    void noChangeAtAllGivesTheSmallestTarget() {
        assertEquals("00000000:00000000:0000", SqlServerLevel.target("0000002e:000022a0:0003", "0000002e:00001b80:0001", List.of()));
        assertEquals("0000002e:00000010:0001", SqlServerLevel.newest(java.util.Arrays.asList(null, "0000002e:00000010:0001")));
        assertTrue(SqlServerLevel.captureReached("0000002E:000022A0:0003", "0000002e:00001b80:0001"));
        assertFalse(SqlServerLevel.captureReached("0000002e:00001b7f:0001", "0000002e:00001b80:0001"));
    }
}
