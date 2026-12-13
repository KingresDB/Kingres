// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import java.sql.Connection;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.ArrayList;
import java.util.List;
import java.util.Locale;

/**
 * The level of a SQL Server source in two stages (design section 6: the capture stage first, then the connector's reading of it).
 *
 * <p>The head that the applier asks for is the end of the log. The connector's position (the commit LSN of the last change it
 * delivered, also in a heartbeat) never reaches the end of the log of an idle database, because the log also holds records that are no
 * change of a captured table (the capture job's own writes, checkpoints). So the runner answers in two steps: (1) the capture job
 * has scanned past the head ({@code fn_cdc_get_max_lsn()} is at or above it): from then on every change committed before the head is in
 * the change tables; (2) the connector has delivered the newest change that the change tables of the selected tables hold. The target
 * that the connector's position is compared with is that newest change.
 */
final class SqlServerLevel {
    private SqlServerLevel() {}

    /** The text of an LSN as the connector writes it: "aaaaaaaa:bbbbbbbb:cccc" in lower case, from the 20 hex digits of CONVERT(varchar(20), lsn, 2). */
    static String lsnText(String hex20) {
        if (hex20 == null || hex20.length() != 20) {
            return null;
        }
        String h = hex20.toLowerCase(Locale.ROOT);
        return h.substring(0, 8) + ":" + h.substring(8, 16) + ":" + h.substring(16);
    }

    /** Stage one: the capture has scanned past the head. */
    static boolean captureReached(String maxLsn, String head) {
        return maxLsn != null && maxLsn.toLowerCase(Locale.ROOT).compareTo(head.trim().toLowerCase(Locale.ROOT)) >= 0;
    }

    /** The newest of the commit LSNs (texts as lsnText gives them), or the smallest LSN when the change tables hold none. */
    static String newest(List<String> commitLsns) {
        String best = "00000000:00000000:0000";
        for (String s : commitLsns) {
            if (s != null && s.compareTo(best) > 0) {
                best = s;
            }
        }
        return best;
    }

    /** The target for the connector's position, or null when the capture has not scanned past the head yet. */
    static String target(String maxLsn, String head, List<String> newestPerTable) {
        return captureReached(maxLsn, head) ? newest(newestPerTable) : null;
    }

    /** Whether the database allows snapshot isolation: then the connector's snapshot reads one point in time (snapshot.isolation.mode=snapshot); else its default (repeatable read) lets a change made during the read show in the snapshot and again in the stream. */
    static boolean snapshotIsolation(Connection c) throws SQLException {
        try (Statement st = c.createStatement(); ResultSet rs = st.executeQuery("SELECT snapshot_isolation_state FROM sys.databases WHERE database_id = DB_ID()")) {
            return rs.next() && rs.getInt(1) == 1;
        }
    }

    /** Reads stage one and two from the source for the selected tables ("schema.table"); null while the capture has not reached the head. */
    static String read(Connection c, String head, List<String> tables) throws SQLException {
        String max;
        try (Statement st = c.createStatement(); ResultSet rs = st.executeQuery("SELECT CONVERT(varchar(20), sys.fn_cdc_get_max_lsn(), 2)")) {
            max = rs.next() ? lsnText(rs.getString(1)) : null;
        }
        if (!captureReached(max, head)) {
            return null;
        }
        List<String> instances = new ArrayList<>();
        try (Statement st = c.createStatement();
             ResultSet rs = st.executeQuery("SELECT s.name + '.' + t.name, ct.capture_instance FROM cdc.change_tables ct JOIN sys.tables t ON t.object_id = ct.source_object_id"
                 + " JOIN sys.schemas s ON s.schema_id = t.schema_id")) {
            while (rs.next()) {
                String full = rs.getString(1);
                for (String sel : tables) {
                    if (sel.equalsIgnoreCase(full) && rs.getString(2).matches("[A-Za-z0-9_$#@ -]{1,128}")) {
                        instances.add(rs.getString(2));
                    }
                }
            }
        }
        List<String> newest = new ArrayList<>();
        for (String inst : instances) {
            try (Statement st = c.createStatement(); ResultSet rs = st.executeQuery("SELECT CONVERT(varchar(20), MAX(__$start_lsn), 2) FROM cdc.[" + inst + "_CT]")) {
                if (rs.next()) {
                    newest.add(lsnText(rs.getString(1)));
                }
            }
        }
        return target(max, head, newest);
    }
}
