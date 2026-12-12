// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import io.debezium.engine.ChangeEvent;
import io.debezium.engine.DebeziumEngine;
import io.debezium.embedded.Connect;
import java.io.FileInputStream;
import java.util.Properties;
import java.util.concurrent.Executors;
import org.apache.kafka.connect.source.SourceRecord;

/** Engine smoke test (step 0 follow-up): starts a connector with the in-memory store and prints the records. */
public final class Smoke {
    public static void main(String[] a) throws Exception {
        Properties p = new Properties();
        try (FileInputStream f = new FileInputStream(a[0])) {
            p.load(f);
        }
        if (a.length > 1) {
            MemoryOffsetStore.seed = a[1];
        }
        int max = a.length > 2 ? Integer.parseInt(a[2]) : 8;
        int[] n = {0};
        DebeziumEngine<ChangeEvent<SourceRecord, SourceRecord>> e = DebeziumEngine.create(Connect.class)
            .using(p)
            .notifying((records, committer) -> {
                for (ChangeEvent<SourceRecord, SourceRecord> r : records) {
                    SourceRecord s = r.value();
                    System.out.println("REC topic=" + s.topic() + " off=" + s.sourceOffset()
                        + " val=" + (s.value() == null ? null : s.value().toString().replaceAll("\\s+", " ")));
                    committer.markProcessed(r);
                    n[0]++;
                }
                committer.markBatchFinished();
            })
            .build();
        var ex = Executors.newSingleThreadExecutor();
        ex.execute(e);
        long end = System.currentTimeMillis() + 40000;
        while (System.currentTimeMillis() < end && n[0] < max) {
            Thread.sleep(200);
        }
        e.close();
        ex.shutdown();
        System.out.println("DONE n=" + n[0]);
    }
}
