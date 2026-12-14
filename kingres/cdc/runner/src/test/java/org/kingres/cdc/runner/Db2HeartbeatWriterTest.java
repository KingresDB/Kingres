// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.lang.reflect.Proxy;
import java.sql.Connection;
import java.sql.SQLException;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicInteger;
import org.junit.jupiter.api.Test;

/** The writer of the heartbeat row of a Db2 source (decision P25-19), against a connection that only records what it is asked. */
class Db2HeartbeatWriterTest {
    private final List<String> executed = Collections.synchronizedList(new ArrayList<>());
    private final AtomicInteger opened = new AtomicInteger();
    private final AtomicInteger closed = new AtomicInteger();

    private Connection fake(int failFirst, int rows) {
        Object st = Proxy.newProxyInstance(getClass().getClassLoader(), new Class<?>[] {java.sql.Statement.class}, (p, m, a) -> {
            switch (m.getName()) {
                case "executeUpdate":
                    executed.add((String) a[0]);
                    if (executed.size() <= failFirst) {
                        throw new SQLException("SQL0551N no privilege");
                    }
                    return rows;
                case "close":
                case "setQueryTimeout":
                    return null;
                default:
                    throw new UnsupportedOperationException(m.getName());
            }
        });
        return (Connection) Proxy.newProxyInstance(getClass().getClassLoader(), new Class<?>[] {Connection.class}, (p, m, a) -> {
            switch (m.getName()) {
                case "createStatement":
                    return st;
                case "setAutoCommit":
                    assertEquals(true, a[0], "one statement, one transaction: committed at once");
                    return null;
                case "close":
                    closed.incrementAndGet();
                    return null;
                default:
                    throw new UnsupportedOperationException(m.getName());
            }
        });
    }

    @Test
    void theStatementIsFixedAndNamesOnlyTheTable() {
        assertEquals("UPDATE SRC.KINGRES_HB SET TS = CURRENT TIMESTAMP WHERE ID = 1", Db2HeartbeatWriter.statement("SRC.KINGRES_HB"));
    }

    @Test
    void writesTheRowEveryIntervalUntilStopped() throws Exception {
        AtomicBoolean stop = new AtomicBoolean();
        Db2HeartbeatWriter w = new Db2HeartbeatWriter(() -> {
            opened.incrementAndGet();
            return fake(0, 1);
        }, "SRC.KINGRES_HB", 1, stop::get);
        Thread t = new Thread(w);
        t.start();
        for (int i = 0; i < 100 && w.writes() < 2; i++) {
            Thread.sleep(100);
        }
        stop.set(true);
        t.join(5000);
        assertTrue(w.writes() >= 2, "a row at the start and one an interval later: " + w.writes());
        assertEquals(1, opened.get(), "one connection for all the writes");
        assertEquals(1, closed.get(), "closed at the end");
        assertEquals("UPDATE SRC.KINGRES_HB SET TS = CURRENT TIMESTAMP WHERE ID = 1", executed.get(0));
        assertEquals(0, w.failures());
    }

    @Test
    void aFailedWriteIsRetriedOnANewConnectionAndNeverEndsTheRunner() throws Exception {
        AtomicBoolean stop = new AtomicBoolean();
        Db2HeartbeatWriter w = new Db2HeartbeatWriter(() -> {
            opened.incrementAndGet();
            return fake(1, 1);
        }, "SRC.KINGRES_HB", 1, stop::get);
        Thread t = new Thread(w);
        t.start();
        for (int i = 0; i < 100 && w.writes() < 1; i++) {
            Thread.sleep(100);
        }
        stop.set(true);
        t.join(5000);
        assertEquals(1, w.failures(), "the first write failed");
        assertTrue(w.writes() >= 1, "the next interval wrote");
        assertTrue(opened.get() >= 2, "a failed write closes the connection and the next one opens another");
        assertTrue(!t.isAlive());
    }

    @Test
    void anOpenThatFailsIsAlsoRetried() throws Exception {
        AtomicBoolean stop = new AtomicBoolean();
        AtomicInteger tries = new AtomicInteger();
        Db2HeartbeatWriter w = new Db2HeartbeatWriter(() -> {
            if (tries.incrementAndGet() == 1) {
                throw new SQLException("connection refused");
            }
            return fake(0, 1);
        }, "SRC.KINGRES_HB", 1, stop::get);
        Thread t = new Thread(w);
        t.start();
        for (int i = 0; i < 100 && w.writes() < 1; i++) {
            Thread.sleep(100);
        }
        stop.set(true);
        t.join(5000);
        assertEquals(1, w.failures());
        assertTrue(w.writes() >= 1);
    }
}
