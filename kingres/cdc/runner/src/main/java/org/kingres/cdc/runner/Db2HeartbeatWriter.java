// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import java.sql.Connection;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.function.BooleanSupplier;

/**
 * Writes the one row of the heartbeat table of a Db2 source every few seconds (decision P25-19). The Db2 connector ends a transaction only when the next one starts, and it
 * never starts Debezium's own heartbeat (its streaming loop does not dispatch one, and the scheduled heartbeat is not running while the snapshot waits), so the runner writes the
 * row itself, from the start of the process, over a connection of its own that names itself {@link Props#CONNECTOR_APPLICATION}. The statement is fixed here and is never taken
 * from the start frame. A failed write never ends the runner: it is logged and tried again at the next interval, on a new connection.
 */
final class Db2HeartbeatWriter implements Runnable {
    private final Db2Heartbeat.Opener opener;
    private final String sql;
    private final long periodMillis;
    private final BooleanSupplier stopped;
    private volatile int writes;
    private volatile int failures;

    Db2HeartbeatWriter(Db2Heartbeat.Opener opener, String table, int seconds, BooleanSupplier stopped) {
        this.opener = opener;
        this.sql = statement(table);
        this.periodMillis = seconds * 1000L;
        this.stopped = stopped;
    }

    /** The one statement the connector's heartbeat runs. */
    static String statement(String table) {
        return "UPDATE " + table + " SET TS = CURRENT TIMESTAMP WHERE ID = 1";
    }

    int writes() {
        return writes;
    }

    int failures() {
        return failures;
    }

    @Override
    public void run() {
        Connection c = null;
        int streak = 0;
        try {
            while (!stopped.getAsBoolean()) {
                try {
                    if (c == null) {
                        c = opener.open();
                        c.setAutoCommit(true);
                    }
                    try (Statement s = c.createStatement()) {
                        s.setQueryTimeout(10);
                        if (s.executeUpdate(sql) == 0 && streak == 0) {
                            System.err.println("heartbeat table: the row with ID 1 is not there; nothing was updated");
                            streak = 1;
                        } else {
                            streak = 0;
                        }
                    }
                    writes++;
                } catch (SQLException | RuntimeException e) {
                    failures++;
                    if (failures == 1 || failures % 20 == 0) { // the first, then one in twenty: a revoked right does not fill the log
                        System.err.println("heartbeat table: the write failed (" + failures + " so far): " + e.getMessage());
                    }
                    close(c);
                    c = null;
                }
                long until = System.nanoTime() + periodMillis * 1_000_000L;
                while (!stopped.getAsBoolean() && System.nanoTime() < until) {
                    try {
                        Thread.sleep(Math.min(200L, periodMillis));
                    } catch (InterruptedException e) {
                        Thread.currentThread().interrupt();
                        return;
                    }
                }
            }
        } finally {
            close(c);
        }
    }

    private static void close(Connection c) {
        if (c != null) {
            try {
                c.close();
            } catch (SQLException ignored) {
                // gone
            }
        }
    }
}
