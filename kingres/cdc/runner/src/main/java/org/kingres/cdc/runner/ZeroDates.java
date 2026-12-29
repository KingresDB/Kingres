// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import io.debezium.spi.converter.CustomConverter;
import io.debezium.spi.converter.RelationalColumn;
import io.debezium.time.Date;
import io.debezium.time.MicroTimestamp;
import io.debezium.time.Timestamp;
import io.debezium.time.ZonedTimestamp;
import java.time.LocalDate;
import java.time.LocalDateTime;
import java.time.ZoneOffset;
import java.time.ZonedDateTime;
import java.time.temporal.ChronoField;
import java.time.temporal.TemporalAccessor;
import java.util.Locale;
import java.util.Properties;
import java.util.Set;
import java.util.concurrent.ConcurrentHashMap;
import java.util.function.BiConsumer;
import org.apache.kafka.connect.data.SchemaBuilder;

/**
 * The DATE, DATETIME and TIMESTAMP columns of MySQL and MariaDB (design cdc-phase25 section 10). A zero or partial-zero date (0000-00-00, 2020-00-15) reaches the converter
 * as no value. In a column that takes NULL it stays NULL; in a NOT NULL column it becomes 0001-01-01, the value that the cutover verification expects. Without this
 * converter the connector puts the column's DEFAULT, or 1970-01-01, there. The values themselves are encoded by the same functions of Debezium as before.
 */
public final class ZeroDates implements CustomConverter<SchemaBuilder, RelationalColumn> {
    static final LocalDate ZERO = LocalDate.of(1, 1, 1);

    /** Told the first zero date of a NOT NULL column (table "database.table", column); set by the runner. */
    static volatile BiConsumer<String, String> converted = (t, c) -> { };
    private static final Set<String> REPORTED = ConcurrentHashMap.newKeySet();

    @Override
    public void configure(Properties props) {
        // nothing to configure
    }

    @Override
    public void converterFor(RelationalColumn column, ConverterRegistration<SchemaBuilder> registration) {
        String type = column.typeName().toUpperCase(Locale.ROOT);
        boolean optional = column.isOptional();
        int precision = column.length().orElse(-1);
        String table = column.dataCollection();
        String name = column.name();
        switch (type) {
            case "DATE" -> registration.register(Date.builder(), v -> {
                if (v instanceof Number n) {
                    return n.intValue();
                }
                Object x = present(v, optional, table, name);
                return x == null ? null : Date.toEpochDay(x == MISSING ? ZERO : x, null);
            });
            case "DATETIME" -> {
                if (precision <= 3) {
                    registration.register(Timestamp.builder(), v -> {
                        if (v instanceof Number n) {
                            return n.longValue();
                        }
                        Object x = present(v, optional, table, name);
                        return x == null ? null : Timestamp.toEpochMillis(x == MISSING ? ZERO.atStartOfDay() : local(x), null);
                    });
                } else {
                    registration.register(MicroTimestamp.builder(), v -> {
                        if (v instanceof Number n) {
                            return n.longValue();
                        }
                        Object x = present(v, optional, table, name);
                        return x == null ? null : MicroTimestamp.toEpochMicros(x == MISSING ? ZERO.atStartOfDay() : local(x), null);
                    });
                }
            }
            case "TIMESTAMP" -> registration.register(ZonedTimestamp.builder(), v -> {
                if (v instanceof CharSequence s) {
                    return s.toString();
                }
                Object x = present(v, optional, table, name);
                return x == null ? null : ZonedTimestamp.toIsoString(x == MISSING ? ZonedDateTime.of(ZERO.atStartOfDay(), ZoneOffset.UTC) : x, ZoneOffset.UTC, null, precision);
            });
            default -> {
                // every other type is converted by the connector
            }
        }
    }

    private static final Object MISSING = new Object();

    /** The value to encode: null for NULL, MISSING for the zero date of a NOT NULL column, else the value itself. A text is only ever a column's default, never a row's value. */
    private static Object present(Object v, boolean optional, String table, String column) {
        boolean zero = v == null || v instanceof CharSequence || v instanceof TemporalAccessor t && t.isSupported(ChronoField.YEAR) && t.get(ChronoField.YEAR) <= 0
            || v instanceof java.util.Date d && beforeYearOne(d);
        if (!zero) {
            return v;
        }
        if (optional) {
            return null;
        }
        if (!(v instanceof CharSequence) && REPORTED.add(table + "\u0000" + column)) {
            converted.accept(table, column);
        }
        return MISSING;
    }

    /** Whether a column has had a zero date of a NOT NULL column replaced in this process: a key column of that kind could now hold two rows under one key. */
    static boolean substituted(String table, String column) {
        return REPORTED.contains(table + "\u0000" + column);
    }

    /** Year 0 (and earlier) of a JDBC value: java.sql.Timestamp has no year field, and toLocalDateTime would give the year 1. */
    private static boolean beforeYearOne(java.util.Date d) {
        java.util.GregorianCalendar c = new java.util.GregorianCalendar();
        c.setTime(d);
        return c.get(java.util.Calendar.ERA) == java.util.GregorianCalendar.BC;
    }

    private static Object local(Object v) {
        return v instanceof java.sql.Timestamp t ? t.toLocalDateTime() : v;
    }
}
