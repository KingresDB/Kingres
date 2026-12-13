// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;

/**
 * GTID sets of MySQL ("uuid:1-5:7,uuid2:1-3") and MariaDB ("domain-server-seq,..."), only as far as the level answer
 * (rule C20, trial R7) needs: whether a set the source reported as its head has been read completely.
 */
final class GtidSets {
    private GtidSets() {}

    /** true when every transaction named by target is in processed (MySQL sets) or covered by it (MariaDB: the sequence of a domain and server is monotone). */
    static boolean covers(String kind, String processed, String target) {
        if (target == null || target.isBlank()) {
            return true;
        }
        switch (kind) {
            case "mariadb":
                return coversMaria(processed, target);
            case "mysql":
                if (isBinlogPosition(target)) { // a source with GTID mode off: the level is the binary log file and offset
                    return processed != null && isBinlogPosition(processed) && compareBinlog(processed, target) >= 0;
                }
                return coversMysql(processed, target);
            case "oracle":
                long want = Long.parseLong(target.trim()); // the target is parsed first: a text that is no position is refused whatever has been read
                return processed != null && !processed.isBlank() && Long.parseLong(processed.trim()) >= want;
            case "db2": // the log sequence number of the commit sequence (the last hex group of a:b:c) against the head, the database's CURRENT_LSN in decimal or the same a:b:c text
                long wantLsn = db2Lsn(target);
                return processed != null && !processed.equalsIgnoreCase("null") && db2Lsn(processed) >= wantLsn;
            default: // sqlserver: a log sequence number as fixed width hex groups, comparable as text
                return processed != null && !processed.equalsIgnoreCase("null") && processed.toLowerCase(java.util.Locale.ROOT).compareTo(target.trim().toLowerCase(java.util.Locale.ROOT)) >= 0;
        }
    }

    /** "mysql-bin.000003:1234": a binary log file name ending in its number, a colon and the offset (a GTID set has a 36 character uuid before its colon). */
    static boolean isBinlogPosition(String s) {
        return s != null && s.trim().matches("[^:\\s,]+\\.\\d+:\\d+");
    }

    /** Compares two binary log positions: the file number, then the offset. */
    static int compareBinlog(String a, String b) {
        String[] x = a.trim().split(":");
        String[] y = b.trim().split(":");
        int c = Long.compare(Long.parseLong(x[0].substring(x[0].lastIndexOf('.') + 1)), Long.parseLong(y[0].substring(y[0].lastIndexOf('.') + 1)));
        return c != 0 ? c : Long.compare(Long.parseLong(x[1]), Long.parseLong(y[1]));
    }

    /** The LSN of a Db2 position: the last hex group of "a:b:c", or a plain decimal number. */
    static long db2Lsn(String s) {
        String t = s.trim();
        int i = t.lastIndexOf(':');
        return i >= 0 ? Long.parseUnsignedLong(t.substring(i + 1), 16) : Long.parseLong(t);
    }

    private static Map<String, List<long[]>> parse(String s) {
        Map<String, List<long[]>> m = new HashMap<>();
        if (s == null) {
            return m;
        }
        for (String part : s.replace("\n", "").split(",")) {
            part = part.trim();
            if (part.isEmpty()) {
                continue;
            }
            String[] f = part.split(":");
            List<long[]> iv = m.computeIfAbsent(f[0].toLowerCase(java.util.Locale.ROOT), k -> new ArrayList<>());
            for (int i = 1; i < f.length; i++) {
                String[] r = f[i].split("-");
                long lo = Long.parseLong(r[0]);
                iv.add(new long[] {lo, r.length > 1 ? Long.parseLong(r[1]) : lo});
            }
        }
        for (List<long[]> iv : m.values()) {
            iv.sort((a, b) -> Long.compare(a[0], b[0]));
            for (int i = 1; i < iv.size();) {
                if (iv.get(i)[0] <= iv.get(i - 1)[1] + 1) {
                    iv.get(i - 1)[1] = Math.max(iv.get(i - 1)[1], iv.get(i)[1]);
                    iv.remove(i);
                } else {
                    i++;
                }
            }
        }
        return m;
    }

    static boolean coversMysql(String processed, String target) {
        Map<String, List<long[]>> p = parse(processed);
        for (Map.Entry<String, List<long[]>> e : parse(target).entrySet()) {
            List<long[]> have = p.getOrDefault(e.getKey(), List.of());
            for (long[] t : e.getValue()) {
                boolean ok = false;
                for (long[] h : have) {
                    if (h[0] <= t[0] && t[1] <= h[1]) {
                        ok = true;
                        break;
                    }
                }
                if (!ok) {
                    return false;
                }
            }
        }
        return true;
    }

    static boolean coversMaria(String processed, String target) {
        Map<String, Long> have = new HashMap<>();
        for (String g : (processed == null ? "" : processed).split(",")) {
            String[] f = g.trim().split("-");
            if (f.length == 3) {
                have.merge(f[0] + "-" + f[1], Long.parseLong(f[2]), Math::max);
            }
        }
        for (String g : target.split(",")) {
            String[] f = g.trim().split("-");
            if (f.length == 3) {
                Long h = have.get(f[0] + "-" + f[1]);
                if (h == null || h < Long.parseLong(f[2])) {
                    return false;
                }
            }
        }
        return true;
    }

    /** Adds one transaction id (uuid:n or domain-server-seq) to a set text. */
    static String add(String kind, String set, String id) {
        if (id == null || id.isEmpty()) {
            return set;
        }
        return (set == null || set.isEmpty()) ? id : set + "," + id;
    }
}
