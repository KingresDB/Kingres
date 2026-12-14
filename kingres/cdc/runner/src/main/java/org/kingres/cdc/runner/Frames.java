// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import java.io.DataInputStream;
import java.io.EOFException;
import java.io.IOException;
import java.io.OutputStream;

/** Framing of the runner protocol: a 4 byte big-endian length, then a JSON payload (design section 8). */
final class Frames {
    // the source text is left out of a parse error's location: a malformed Start frame would otherwise quote its "password" in the message
    static final ObjectMapper JSON = new ObjectMapper(com.fasterxml.jackson.core.JsonFactory.builder()
        .disable(com.fasterxml.jackson.core.StreamReadFeature.INCLUDE_SOURCE_IN_LOCATION).build());
    private final DataInputStream in;
    private final OutputStream out;
    private volatile int maxBytes;

    Frames(java.io.InputStream in, OutputStream out, int maxBytes) {
        this.in = new DataInputStream(in);
        this.out = out;
        this.maxBytes = maxBytes;
    }

    /** The bound of a frame is cdc.frameMaxBytes, which the start frame carries (design section 15); it replaces the bound of the process before the connector starts. */
    void setMax(int maxBytes) {
        this.maxBytes = maxBytes;
    }

    /** Reads one frame; returns null at a clean end of file. A frame above the bound closes the connection (IOException). */
    JsonNode read() throws IOException {
        int len;
        try {
            len = in.readInt();
        } catch (EOFException e) {
            return null;
        }
        if (len < 0 || len > maxBytes) {
            throw new IOException("frame length " + len + " above the bound " + maxBytes);
        }
        byte[] b = new byte[len];
        in.readFully(b);
        return JSON.readTree(b);
    }

    synchronized void write(Object frame) throws IOException {
        byte[] b = JSON.writeValueAsBytes(frame);
        if (b.length > maxBytes) {
            throw new IOException("outgoing frame " + b.length + " above the bound " + maxBytes);
        }
        out.write(new byte[] {(byte) (b.length >>> 24), (byte) (b.length >>> 16), (byte) (b.length >>> 8), (byte) b.length});
        out.write(b);
        out.flush();
    }
}
