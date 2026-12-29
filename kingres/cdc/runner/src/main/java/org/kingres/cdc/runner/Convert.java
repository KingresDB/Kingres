// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import com.fasterxml.jackson.databind.node.ArrayNode;
import com.fasterxml.jackson.databind.node.ObjectNode;
import java.math.BigDecimal;
import java.nio.ByteBuffer;
import java.security.MessageDigest;
import java.time.Instant;
import java.time.LocalDate;
import java.time.LocalDateTime;
import java.time.OffsetDateTime;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import org.apache.kafka.connect.data.Field;
import org.apache.kafka.connect.data.Schema;
import org.apache.kafka.connect.data.Struct;

/**
 * Conversion of a Debezium (Kafka Connect) value into the canonical text of the CCE families (design section 4):
 * nothing is rounded, no zone is converted but to UTC, a NUL in a string is an error. The functions are pure so that
 * the self test (the canary of rule C7) can run them without a source.
 */
final class Convert {
    private Convert() {}

    /** Thrown when a value cannot be carried; the runner stops the mirror and names table and column, never the value. */
    static final class Unrepresentable extends RuntimeException {
        Unrepresentable(String m) {
            super(m);
        }
    }

    static final String UNAVAILABLE = "\u0000unavailable";

    /** One value, or null. */
    static String value(Schema s, Object v) {
        if (v == null) {
            return null;
        }
        String n = s.name();
        if (n != null) {
            switch (n) {
                case "io.debezium.time.Date":
                    return LocalDate.ofEpochDay(((Number) v).longValue()).toString();
                case "io.debezium.time.Timestamp":
                    return ts(Math.floorDiv(((Number) v).longValue(), 1000L), (int) Math.floorMod(((Number) v).longValue(), 1000L) * 1_000_000);
                case "io.debezium.time.MicroTimestamp":
                    return ts(Math.floorDiv(((Number) v).longValue(), 1_000_000L), (int) Math.floorMod(((Number) v).longValue(), 1_000_000L) * 1000);
                case "io.debezium.time.NanoTimestamp":
                    return ts(Math.floorDiv(((Number) v).longValue(), 1_000_000_000L), (int) Math.floorMod(((Number) v).longValue(), 1_000_000_000L));
                case "io.debezium.time.Time":
                    return time(Math.multiplyExact(((Number) v).longValue(), 1_000_000L));
                case "io.debezium.time.MicroTime":
                    return time(Math.multiplyExact(((Number) v).longValue(), 1_000L));
                case "io.debezium.time.NanoTime":
                    return time(((Number) v).longValue());
                case "io.debezium.time.ZonedTimestamp":
                    return tstz((String) v);
                case "io.debezium.time.ZonedTime":
                    return (String) v;
                case "io.debezium.time.Year":
                    return Long.toString(((Number) v).longValue());
                case "org.apache.kafka.connect.data.Decimal":
                    return ((BigDecimal) v).toPlainString();
                case "io.debezium.data.Bits":
                    return bits(s, v);
                case "io.debezium.data.Json":
                case "io.debezium.data.Enum":
                case "io.debezium.data.EnumSet":
                case "io.debezium.data.Uuid":
                    return text((String) v);
                default:
                    break;
            }
        }
        switch (s.type()) {
            case BOOLEAN:
                return ((Boolean) v) ? "t" : "f";
            case INT8:
            case INT16:
            case INT32:
            case INT64:
                return Long.toString(((Number) v).longValue());
            case FLOAT32:
                return flt(((Number) v).floatValue());
            case FLOAT64:
                return flt(((Number) v).doubleValue());
            case STRING:
                return text((String) v);
            case BYTES:
                return hex(v);
            default:
                throw new Unrepresentable("unsupported connect type " + s.type());
        }
    }

    /** A BIT(n) value: the connector sends the bytes little-endian; the CCE carries the bit string, most significant bit first, n digits. */
    static String bits(Schema s, Object v) {
        byte[] b = v instanceof ByteBuffer ? hexBytes((ByteBuffer) v) : (byte[]) v;
        int len = Integer.parseInt(s.parameters().get("length"));
        StringBuilder sb = new StringBuilder(len);
        for (int i = len - 1; i >= 0; i--) {
            int byteIx = i / 8;
            boolean on = byteIx < b.length && ((b[byteIx] >> (i % 8)) & 1) == 1;
            sb.append(on ? (char) 49 : (char) 48);
        }
        return sb.toString();
    }

    private static byte[] hexBytes(ByteBuffer bb) {
        ByteBuffer d = bb.duplicate();
        byte[] r = new byte[d.remaining()];
        d.get(r);
        return r;
    }

    static String text(String s) {
        if (s.indexOf('\u0000') >= 0) {
            throw new Unrepresentable("NUL in a string");
        }
        return s;
    }

    static String flt(double d) {
        if (Double.isNaN(d)) {
            return "NaN";
        }
        if (Double.isInfinite(d)) {
            return d > 0 ? "Infinity" : "-Infinity";
        }
        if (d == 0.0 && 1 / d < 0) {
            return "-0";
        }
        return Double.toString(d);
    }

    static String flt(float f) {
        if (Float.isNaN(f) || Float.isInfinite(f) || f == 0.0f) {
            return flt((double) f);
        }
        return Float.toString(f);
    }

    static String hex(Object v) {
        if (v instanceof String) {
            return ((String) v).toLowerCase(java.util.Locale.ROOT);
        }
        byte[] b;
        if (v instanceof ByteBuffer) {
            ByteBuffer bb = ((ByteBuffer) v).duplicate();
            b = new byte[bb.remaining()];
            bb.get(b);
        } else {
            b = (byte[]) v;
        }
        StringBuilder sb = new StringBuilder(b.length * 2);
        for (byte x : b) {
            sb.append(Character.forDigit((x >> 4) & 15, 16)).append(Character.forDigit(x & 15, 16));
        }
        return sb.toString();
    }

    /** Fraction of a second as ".ddd" with trailing zeros stripped (the CCE writes the digits the value has), or "". */
    private static String frac(long nanos) {
        if (nanos == 0) {
            return "";
        }
        String f = String.format("%09d", nanos);
        int e = f.length();
        while (f.charAt(e - 1) == '0') {
            e--;
        }
        return "." + f.substring(0, e);
    }

    /** nanoseconds since 1970-01-01T00:00:00 as "YYYY-MM-DD HH:MM:SS[.f]"; years before 1 carry BC. */
    static String ts(long secs, long nanos) {
        LocalDateTime t = LocalDateTime.ofEpochSecond(secs, 0, ZoneOffset.UTC);
        return date(t.toLocalDate()) + " " + String.format("%02d:%02d:%02d", t.getHour(), t.getMinute(), t.getSecond())
            + frac(nanos) + (t.getYear() < 1 ? " BC" : "");
    }

    private static String date(LocalDate d) {
        int y = d.getYear();
        if (y < 1) {
            y = 1 - y;
        }
        return String.format("%04d-%02d-%02d", y, d.getMonthValue(), d.getDayOfMonth());
    }

    /** nanoseconds of a time (may exceed a day, or be negative: MySQL TIME). */
    static String time(long nanos) {
        String sign = nanos < 0 ? "-" : "";
        long a = Math.abs(nanos);
        long secs = a / 1_000_000_000L;
        return sign + String.format("%02d:%02d:%02d", secs / 3600, (secs / 60) % 60, secs % 60) + frac(a % 1_000_000_000L);
    }

    static String tstz(String iso) {
        OffsetDateTime o = OffsetDateTime.parse(iso).withOffsetSameInstant(ZoneOffset.UTC);
        return ts(o.toEpochSecond(), o.getNano()) + "+00";
    }

    static String sha256(String s) {
        try {
            byte[] d = MessageDigest.getInstance("SHA-256").digest(s.getBytes(java.nio.charset.StandardCharsets.UTF_8));
            return hex(d);
        } catch (java.security.NoSuchAlgorithmException e) {
            throw new IllegalStateException(e);
        }
    }

    /** A row as an array parallel to the descriptor's columns. */
    /** The connectors' placeholder for a value the log did not carry (a string, or the same text as bytes). */
    static final String CONNECTOR_UNAVAILABLE = "__debezium_unavailable_value";

    static boolean isUnavailable(Object v) {
        if (v instanceof String) {
            return CONNECTOR_UNAVAILABLE.equals(v);
        }
        if (v instanceof ByteBuffer) {
            return CONNECTOR_UNAVAILABLE.equals(new String(hexBytes((ByteBuffer) v), java.nio.charset.StandardCharsets.ISO_8859_1));
        }
        if (v instanceof byte[]) {
            return CONNECTOR_UNAVAILABLE.equals(new String((byte[]) v, java.nio.charset.StandardCharsets.ISO_8859_1));
        }
        return false;
    }

    static ArrayNode row(Struct row, List<Field> columns) {
        ArrayNode a = Frames.JSON.createArrayNode();
        for (Field f : columns) {
            // getWithoutDefault, never get: Struct.get answers a NULL with the default of the schema, which the connector takes from the column's default at the source, so a NULL of
            // the source would arrive as the default (found with issue 121)
            Object v = row.getWithoutDefault(f.name());
            if (isUnavailable(v)) { // a LOB the log did not carry (Oracle without the LOB mode): the marker, never a value (rule E5)
                a.addObject().put("unavailable", true);
                continue;
            }
            String t = value(f.schema(), v);
            if (t == null) {
                a.addNull();
            } else {
                a.add(t);
            }
        }
        return a;
    }

    /** The structure descriptor of a table from the record's after (or before) schema and the key schema. */
    static ObjectNode descriptor(String schema, String table, Schema rowSchema, Schema keySchema, int structureId) {
        ObjectNode d = Frames.JSON.createObjectNode();
        d.put("t", "structure");
        d.put("structureId", structureId);
        ObjectNode tb = d.putObject("table");
        tb.put("schema", schema);
        tb.put("name", table);
        ArrayNode cols = d.putArray("columns");
        StringBuilder canon = new StringBuilder();
        int ord = 0;
        for (Field f : rowSchema.fields()) {
            ord++;
            ObjectNode c = cols.addObject();
            Map<String, String> p = f.schema().parameters();
            String st = p == null ? null : p.get("__debezium.source.column.type");
            String len = p == null ? null : p.get("__debezium.source.column.length");
            String sc = p == null ? null : p.get("__debezium.source.column.scale");
            int key = 0;
            if (keySchema != null) {
                int k = 0;
                for (Field kf : keySchema.fields()) {
                    k++;
                    if (kf.name().equals(f.name())) {
                        key = k;
                    }
                }
            }
            c.put("name", f.name());
            c.put("ordinal", ord);
            c.put("sourceType", st == null ? "" : st);
            c.put("length", len == null ? 0 : Integer.parseInt(len));
            c.put("precision", len == null ? 0 : Integer.parseInt(len));
            c.put("scale", sc == null ? 0 : Integer.parseInt(sc));
            c.put("nullable", f.schema().isOptional());
            c.put("keyOrdinal", key);
            canon.append(f.name()).append('|').append(ord).append('|').append(st).append('|').append(len).append('|')
                .append(sc).append('|').append(f.schema().isOptional()).append('|').append(key).append('\n');
        }
        d.put("digest", sha256(canon.toString()));
        return d;
    }

    /** The canary of rule C7 for the conversion code itself: fixed inputs, fixed answers; false means do not start. */
    static List<String> selfTest() {
        List<String> bad = new ArrayList<>();
        chk(bad, "date", value(io.debezium.time.Date.schema(), 20455), "2026-01-02");
        chk(bad, "microts", value(io.debezium.time.MicroTimestamp.schema(), 1767323045123456L), "2026-01-02 03:04:05.123456");
        chk(bad, "microts0", value(io.debezium.time.MicroTimestamp.schema(), 1767323045000000L), "2026-01-02 03:04:05");
        chk(bad, "neg time", value(io.debezium.time.MicroTime.schema(), -3_700_500_000L), "-01:01:40.5");
        chk(bad, "long time", value(io.debezium.time.MicroTime.schema(), 838L * 3600_000_000L), "838:00:00");
        chk(bad, "tstz", value(io.debezium.time.ZonedTimestamp.schema(), "2026-01-02T05:04:05.5+02:00"), "2026-01-02 03:04:05.5+00");
        chk(bad, "bc", ts(LocalDate.of(0, 12, 31).toEpochDay() * 86400L, 0), "0001-12-31 00:00:00 BC");
        chk(bad, "negzero", flt(-0.0d), "-0");
        chk(bad, "nan", flt(Double.NaN), "NaN");
        chk(bad, "bool", value(Schema.BOOLEAN_SCHEMA, true), "t");
        chk(bad, "bytes", hex(new byte[] {(byte) 0xAB, 0x01}), "ab01");
        chk(bad, "decimal", value(org.apache.kafka.connect.data.Decimal.schema(0), new BigDecimal("1E+3")), "1000");
        chk(bad, "bits", bits(io.debezium.data.Bits.schema(12), new byte[] {(byte) 0xA5, 0x0F}), "111110100101");
        chk(bad, "epoch", Instant.EPOCH.toString(), "1970-01-01T00:00:00Z");
        return bad;
    }

    private static void chk(List<String> bad, String what, String got, String want) {
        if (!want.equals(got)) {
            bad.add(what + ": got " + got + " want " + want);
        }
    }
}
