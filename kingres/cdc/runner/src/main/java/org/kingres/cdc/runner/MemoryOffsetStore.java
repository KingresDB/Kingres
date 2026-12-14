// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import java.nio.ByteBuffer;
import java.nio.charset.StandardCharsets;
import java.util.Collection;
import java.util.HashMap;
import java.util.Map;
import java.util.concurrent.Future;
import org.apache.kafka.connect.runtime.WorkerConfig;
import org.apache.kafka.connect.storage.MemoryOffsetBackingStore;

/**
 * The engine's offset store: in memory, seeded with the token that kingresd holds (decision C9). One connector
 * means one source partition, so the seed answers for any partition key; nothing is ever written to disk and the
 * engine's own flushes only fill the memory.
 */
public final class MemoryOffsetStore extends MemoryOffsetBackingStore {
    /** The offset map as JSON text (the engine's JsonConverter format, schemas off); null for a first start. */
    static volatile String seed;

    @Override
    public java.util.Set<java.util.Map<String, Object>> connectorPartitions(String connectorName) {
        return java.util.Set.of();
    }

    @Override
    public void configure(WorkerConfig config) {
        super.configure(config);
    }

    @Override
    public Future<Map<ByteBuffer, ByteBuffer>> get(Collection<ByteBuffer> keys) {
        Map<ByteBuffer, ByteBuffer> r = new HashMap<>();
        String s = seed;
        if (s != null) {
            for (ByteBuffer k : keys) {
                r.put(k, ByteBuffer.wrap(s.getBytes(StandardCharsets.UTF_8)));
            }
        }
        return java.util.concurrent.CompletableFuture.completedFuture(r);
    }
}
