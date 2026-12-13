// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import java.math.BigDecimal;
import java.sql.ResultSet;
import java.sql.ResultSetMetaData;
import java.sql.SQLException;
import java.sql.Types;
import java.time.LocalDate;
import java.time.LocalDateTime;
import java.time.LocalTime;
import java.time.OffsetDateTime;
import java.time.ZoneOffset;
import java.util.Locale;

/**
 * The canonical text of a JDBC value for the verification of the cutover (design section 6): the same texts that the snapshot of the connector
 * produces through {@link Convert}, read here through the driver's own types. The cluster side canonises both sides again (cdcmap.Canon), so a
 * formatting difference of the kind "2026-01-02 03:04:05.100000" against "2026-01-02 03:04:05.1" is harmless; a different value is not. A type this
 * class does not know is an {@link Convert.Unrepresentable} error that names the type, never a guess.
 */
final class CutoverCanon {
    private CutoverCanon() {}

    /** One column of the result set: the driver's type name (upper case), its JDBC type and its precision. */
    static final class Col {
        final String type;
        final String base;
        final int jdbc;
        final int precision;

        Col(ResultSetMetaData md, int i) throws SQLException {
            this.type = md.getColumnTypeName(i).toUpperCase(Locale.ROOT);
            this.base = type.split(" ")[0];
            this.jdbc = md.getColumnType(i);
            this.precision = md.getPrecision(i);
        }
    }

    static String canon(String kind, ResultSet rs, int i, Col c) throws SQLException {
        switch (kind) {
            case "mysql":
            case "mariadb":
                return mysql(kind, rs, i, c);
            case "sqlserver":
                return sqlserver(rs, i, c);
            case "oracle":
                return oracle(rs, i, c);
            case "db2":
                return db2(rs, i, c);
            default:
                throw new IllegalArgumentException("kind");
        }
    }

    // ------------------------------------------------------------------------------------------ shared pieces

    private static String lng(ResultSet rs, int i) throws SQLException {
        long x = rs.getLong(i);
        return rs.wasNull() ? null : Long.toString(x);
    }

    private static String dec(ResultSet rs, int i) throws SQLException {
        BigDecimal d = rs.getBigDecimal(i);
        return d == null ? null : d.toPlainString();
    }

    private static String flt(ResultSet rs, int i) throws SQLException {
        float f = rs.getFloat(i);
        return rs.wasNull() ? null : Convert.flt(f);
    }

    private static String dbl(ResultSet rs, int i) throws SQLException {
        double d = rs.getDouble(i);
        return rs.wasNull() ? null : Convert.flt(d);
    }

    private static String txt(ResultSet rs, int i) throws SQLException {
        String s = rs.getString(i);
        return s == null ? null : Convert.text(s);
    }

    private static String bin(ResultSet rs, int i) throws SQLException {
        byte[] x = rs.getBytes(i);
        return x == null ? null : Convert.hex(x);
    }

    private static String bool(ResultSet rs, int i) throws SQLException {
        boolean b = rs.getBoolean(i);
        return rs.wasNull() ? null : b ? "t" : "f";
    }

    private static String date(ResultSet rs, int i) throws SQLException {
        LocalDate d = rs.getObject(i, LocalDate.class);
        return d == null ? null : Convert.ts(d.toEpochDay() * 86400L, 0).substring(0, 10);
    }

    private static String stamp(ResultSet rs, int i) throws SQLException {
        LocalDateTime d = rs.getObject(i, LocalDateTime.class);
        return d == null ? null : Convert.ts(d.toEpochSecond(ZoneOffset.UTC), d.getNano());
    }

    private static String stampTz(ResultSet rs, int i) throws SQLException {
        OffsetDateTime d = rs.getObject(i, OffsetDateTime.class);
        return d == null ? null : Convert.tstz(d.toString());
    }

    private static String timeOfDay(ResultSet rs, int i) throws SQLException {
        LocalTime t = rs.getObject(i, LocalTime.class);
        return t == null ? null : Convert.time(t.toNanoOfDay());
    }

    /** A BIT(n) value read as bytes, most significant byte first (the drivers' order), as the bit string of n digits. */
    private static String bitString(byte[] b, int n) {
        StringBuilder sb = new StringBuilder(n);
        for (int k = n - 1; k >= 0; k--) {
            int fromEnd = k / 8;
            int ix = b.length - 1 - fromEnd;
            boolean on = ix >= 0 && ((b[ix] >> (k % 8)) & 1) == 1;
            sb.append(on ? '1' : '0');
        }
        return sb.toString();
    }

    private static Convert.Unrepresentable unknown(Col c) {
        return new Convert.Unrepresentable("the verification of the type " + c.type + " is not built");
    }

    // ------------------------------------------------------------------------------------------ MySQL and MariaDB

    private static String mysql(String kind, ResultSet rs, int i, Col c) throws SQLException {
        switch (c.base) {
            case "TINYINT":
            case "SMALLINT":
            case "MEDIUMINT":
            case "INT":
            case "INTEGER":
            case "YEAR":
                return lng(rs, i);
            case "BIGINT": {
                BigDecimal d = rs.getBigDecimal(i);
                return d == null ? null : d.toBigInteger().toString();
            }
            case "DECIMAL":
            case "NUMERIC":
                return dec(rs, i);
            case "FLOAT":
                return flt(rs, i);
            case "DOUBLE":
            case "REAL":
                return dbl(rs, i);
            case "BIT": { // BIT(1) is a flag for the connector (the snapshot's boolean), BIT(n) a bit string
                byte[] b = rs.getBytes(i);
                if (b == null) {
                    return null;
                }
                return c.precision == 1 ? (b[b.length - 1] == 0 ? "f" : "t") : bitString(b, c.precision);
            }
            case "CHAR":
            case "VARCHAR":
            case "TINYTEXT":
            case "TEXT":
            case "MEDIUMTEXT":
            case "LONGTEXT":
            case "ENUM":
            case "SET":
            case "JSON":
            case "UUID":
            case "INET4":
            case "INET6":
                return txt(rs, i);
            case "BINARY":
            case "VARBINARY":
            case "TINYBLOB":
            case "BLOB":
            case "MEDIUMBLOB":
            case "LONGBLOB":
                return bin(rs, i);
            case "DATE":
            case "DATETIME": { // the text as the server prints it (a zero date stays "0000-00-00": the mapper's forward function takes it)
                String s = rs.getString(i);
                return s;
            }
            case "TIMESTAMP": { // the connection's session zone is UTC (set by the verification), so the text is UTC
                String s = rs.getString(i);
                return s == null ? null : s + "+00";
            }
            case "TIME": {
                String s = rs.getString(i);
                return s == null ? null : timeText(s);
            }
            default:
                throw unknown(c);
        }
    }

    /** MySQL TIME text ([-]HH:MM:SS[.ffffff], hours up to 838) as the text the snapshot's TIME gives. */
    static String timeText(String s) {
        boolean neg = s.startsWith("-");
        String a = neg ? s.substring(1) : s;
        String[] hms = a.split(":");
        long h = Long.parseLong(hms[0]);
        long m = Long.parseLong(hms[1]);
        String sec = hms[2];
        long nanos = 0;
        int dot = sec.indexOf('.');
        if (dot >= 0) {
            nanos = Long.parseLong((sec.substring(dot + 1) + "000000000").substring(0, 9));
            sec = sec.substring(0, dot);
        }
        long total = ((h * 60 + m) * 60 + Long.parseLong(sec)) * 1_000_000_000L + nanos;
        return Convert.time(neg ? -total : total);
    }

    // ------------------------------------------------------------------------------------------ SQL Server

    private static String sqlserver(ResultSet rs, int i, Col c) throws SQLException {
        switch (c.base) {
            case "TINYINT":
            case "SMALLINT":
            case "INT":
            case "BIGINT":
                return lng(rs, i);
            case "BIT":
                return bool(rs, i);
            case "DECIMAL":
            case "NUMERIC":
            case "MONEY":
            case "SMALLMONEY":
                return dec(rs, i);
            case "REAL":
                return flt(rs, i);
            case "FLOAT":
                return dbl(rs, i);
            case "CHAR":
            case "VARCHAR":
            case "NCHAR":
            case "NVARCHAR":
            case "TEXT":
            case "NTEXT":
            case "XML":
            case "UNIQUEIDENTIFIER":
                return txt(rs, i);
            case "BINARY":
            case "VARBINARY":
            case "IMAGE":
            case "TIMESTAMP": // rowversion
            case "ROWVERSION":
                return bin(rs, i);
            case "DATE":
                return date(rs, i);
            case "TIME":
                return timeOfDay(rs, i);
            case "DATETIME":
            case "DATETIME2":
            case "SMALLDATETIME":
                return stamp(rs, i);
            case "DATETIMEOFFSET":
                return stampTz(rs, i);
            default:
                throw unknown(c);
        }
    }

    // ------------------------------------------------------------------------------------------ Oracle

    private static String oracle(ResultSet rs, int i, Col c) throws SQLException {
        String b = c.type;
        if (b.equals("BINARY_FLOAT")) {
            return flt(rs, i);
        }
        if (b.equals("BINARY_DOUBLE")) {
            return dbl(rs, i);
        }
        if (b.equals("NUMBER")) {
            return dec(rs, i);
        }
        if (b.equals("FLOAT")) {
            return dec(rs, i);
        }
        if (b.startsWith("TIMESTAMP") && (b.contains("TIME ZONE") || b.equals("TIMESTAMPTZ") || b.equals("TIMESTAMPLTZ"))) {
            return stampTz(rs, i);
        }
        if (b.startsWith("TIMESTAMP") || b.equals("DATE")) { // an Oracle DATE has a time of day: the connector gives it as a timestamp
            return stamp(rs, i);
        }
        if (b.equals("CHAR") || b.equals("VARCHAR2") || b.equals("NCHAR") || b.equals("NVARCHAR2") || b.equals("CLOB") || b.equals("NCLOB") || b.equals("ROWID")
            || b.equals("JSON")) {
            return txt(rs, i);
        }
        if (b.startsWith("INTERVAL")) { // the snapshot gives an ISO 8601 duration
            String x = rs.getString(i);
            return x == null ? null : interval(x.trim());
        }
        if (b.equals("RAW") || b.equals("BLOB") || b.equals("LONG RAW")) {
            return bin(rs, i);
        }
        throw unknown(c);
    }

    private static final java.util.regex.Pattern YM = java.util.regex.Pattern.compile("([+-]?)(\\d+)-(\\d+)");
    private static final java.util.regex.Pattern DS = java.util.regex.Pattern.compile("([+-]?)(\\d+) (\\d+):(\\d+):(\\d+)(?:\\.(\\d+))?");

    /** An Oracle INTERVAL as the connector writes it: P{years}Y{months}M{days}DT{hours}H{minutes}M{seconds}S (a minus sign in front for a negative one). */
    static String interval(String x) {
        java.util.regex.Matcher m = YM.matcher(x);
        if (m.matches()) {
            return ("-".equals(m.group(1)) ? "-" : "") + "P" + Long.parseLong(m.group(2)) + "Y" + Long.parseLong(m.group(3)) + "M0DT0H0M0S";
        }
        m = DS.matcher(x);
        if (m.matches()) {
            String f = m.group(6) == null ? "" : "." + m.group(6);
            return ("-".equals(m.group(1)) ? "-" : "") + "P0Y0M" + Long.parseLong(m.group(2)) + "DT" + Long.parseLong(m.group(3)) + "H" + Long.parseLong(m.group(4)) + "M" + Long.parseLong(m.group(5)) + f + "S";
        }
        throw new Convert.Unrepresentable("an interval text that is not understood");
    }

    // ------------------------------------------------------------------------------------------ Db2

    private static String db2(ResultSet rs, int i, Col c) throws SQLException {
        switch (c.base) {
            case "SMALLINT":
            case "INTEGER":
            case "BIGINT":
                return lng(rs, i);
            case "DECIMAL":
            case "NUMERIC":
            case "DECFLOAT":
                return dec(rs, i);
            case "REAL":
                return flt(rs, i);
            case "DOUBLE":
            case "FLOAT":
                return dbl(rs, i);
            case "BOOLEAN":
                return bool(rs, i);
            case "CHAR":
            case "CHARACTER":
            case "VARCHAR":
            case "LONG":
            case "CLOB":
            case "GRAPHIC":
            case "VARGRAPHIC":
            case "DBCLOB":
            case "XML":
                if (c.jdbc == Types.BINARY || c.jdbc == Types.VARBINARY || c.jdbc == Types.LONGVARBINARY) { // FOR BIT DATA
                    return bin(rs, i);
                }
                return txt(rs, i);
            case "BINARY":
            case "VARBINARY":
            case "BLOB":
                return bin(rs, i);
            case "DATE":
            case "TIME":
            case "TIMESTAMP": // the driver's own text: every digit of a TIMESTAMP(12), no zone of the JVM involved (the getters of the driver fail on a NULL)
                return rs.getString(i);
            default:
                throw unknown(c);
        }
    }
}
