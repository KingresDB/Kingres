// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package cdcmap is the pure part of the value path of phase 25 (change data capture): the mapping of the source types of every kind to PostgreSQL types
// (design section 10, rule C7), the conversion functions that the applier calls before it builds a statement (E7), the one canonical text of every value family
// (section 4) and the order-independent digests that the cutover compares across two engines (section 6, rule C20, trial X16).
//
// Nothing here opens a connection or reads a clock. The tables are the writer's proposal of the design and are marked in code with the trial that settles each
// uncertain row (Mapping.Trial): a mapping that a trial contradicts is corrected here, never in a caller.
package cdcmap

import (
	"fmt"
	"strings"
)

// Kind is the kind of a source.
type Kind string

// The six kinds of phase 25.
const (
	Postgres  Kind = "postgres"
	MySQL     Kind = "mysql"
	MariaDB   Kind = "mariadb"
	SQLServer Kind = "sqlserver"
	Oracle    Kind = "oracle"
	DB2       Kind = "db2"
)

// Kinds lists every kind in a fixed order.
var Kinds = []Kind{Postgres, MySQL, MariaDB, SQLServer, Oracle, DB2}

// Valid reports whether k is one of the six kinds.
func (k Kind) Valid() bool {
	for _, x := range Kinds {
		if x == k {
			return true
		}
	}
	return false
}

// Family is the value family of a column: the form of its canonical text (design section 4, "Values").
type Family string

// The families.
const (
	FamInt         Family = "int"
	FamDecimal     Family = "decimal"
	FamFloat       Family = "float"
	FamBool        Family = "bool"
	FamDate        Family = "date"
	FamTime        Family = "time"
	FamTimestamp   Family = "timestamp"
	FamTimestampTZ Family = "timestamptz"
	FamInterval    Family = "interval"
	FamText        Family = "text"
	FamBytes       Family = "bytes"
	FamJSON        Family = "json"
	FamUUID        Family = "uuid"
	FamOther       Family = "other"
)

// Outcome is the verdict of the mapping of one column (rule C7).
type Outcome string

// The three outcomes.
const (
	// Carried: the target type holds every value of the source type and the text round-trips.
	Carried Outcome = "carried"
	// Acknowledged: the mapping can change some value; the request must name every code of Mapping.Acks.
	Acknowledged Outcome = "acknowledged"
	// Refused: the table cannot be mirrored unless the column is excluded (when Excludable) or the request names Mapping.RefusedUnless.
	Refused Outcome = "refused"
)

// Unspecified is the value of a length, precision or scale that the source's catalog does not give (Oracle NUMBER without a precision, VARCHAR(MAX)).
const Unspecified = -1

// Column is what the preflight read of one column in the source's catalog.
type Column struct {
	Name string
	// SourceType is the type name as the catalog gives it. It is compared in lower case; for MySQL and MariaDB a trailing "unsigned" or "zerofill" is read as Unsigned.
	SourceType string
	// Length is the character or byte length (Unspecified for MAX, or when the type has none).
	Length int
	// Precision is the numeric precision, or for a temporal type the fractional digits.
	Precision int
	// Scale is the numeric scale.
	Scale int
	// Unsigned is set for a MySQL or MariaDB unsigned integer.
	Unsigned bool
	// Charset is the character set of a text column as the source reports it ("" when unknown).
	Charset string
	// Generated is "", "stored" or "virtual".
	Generated string
	Nullable  bool
}

// Options are the facts about the source that change a mapping and that are not in a column.
type Options struct {
	// OracleIntervalExact is true once trial X7 showed that the connector sends the exact duration of an INTERVAL (design section 10, Oracle).
	OracleIntervalExact bool
	// DB2Unicode is true when the DB2 database's code set is Unicode.
	DB2Unicode bool
}

// Forward names the conversion function that the applier (and the verification) apply to the canonical text of a value before it is written or hashed.
type Forward string

// The forward functions.
const (
	FwdNone Forward = ""
	// FwdTruncate6 cuts the fractional seconds to six digits (never rounds).
	FwdTruncate6 Forward = "truncate6"
	// FwdMySQLZeroDate makes a MySQL zero date NULL for a nullable column and 0001-01-01 for a not null one.
	FwdMySQLZeroDate Forward = "mysql_zero_date"
	// FwdDecfloat holds NaN and the infinities, makes a signed zero 0 and refuses a signalling NaN.
	FwdDecfloat Forward = "decfloat"
	// FwdMySQLTime turns a MySQL TIME (hours up to 838) into an ISO 8601 duration.
	FwdMySQLTime Forward = "mysql_time"
)

// Mapping is the verdict and the target of one column.
type Mapping struct {
	Outcome Outcome
	// Target is the PostgreSQL type text for the generator (a closed set of words and digits, never a source's text).
	Target string
	Family Family
	// FloatBits is 32 or 64 for the family float, else 0.
	FloatBits int
	Forward   Forward
	// Acks are the codes the request must name as type:<table.column>:<code> when Outcome is Acknowledged.
	Acks []string
	// Conditional is a code needed only when the data holds the value it concerns (the preflight scans for it): a MySQL zero date.
	Conditional []string
	// Refusal is the code of a refusal (Outcome Refused).
	Refusal string
	// Excludable says that the column may be left out of the target by column_excluded:<table.column>.
	Excludable bool
	// RefusedUnless is the one code that turns a refusal into the mapping in AltTarget (as_bytes).
	RefusedUnless string
	AltTarget     string
	AltFamily     Family
	// Note is the sentence the console shows beside a carried or acknowledged column.
	Note string
	// Trial names the trial of the design that settles an uncertain row ("" when the row is settled by reading).
	Trial string
}

// Refusal codes.
const (
	RefUnknownType   = "unknown_type"
	RefLOB           = "lob_blocker"
	RefGenerated     = "generated_virtual"
	RefUnsupported   = "unsupported_type"
	RefIntervalTrial = "interval_not_verified"
)

func carried(target string, fam Family, note string) Mapping {
	return Mapping{Outcome: Carried, Target: target, Family: fam, Note: note}
}

func acked(target string, fam Family, fwd Forward, note string, codes ...string) Mapping {
	return Mapping{Outcome: Acknowledged, Target: target, Family: fam, Forward: fwd, Acks: codes, Note: note}
}

func refused(code string, excludable bool) Mapping {
	return Mapping{Outcome: Refused, Refusal: code, Excludable: excludable}
}

func refusedAsBytes(code string) Mapping {
	m := refused(code, true)
	m.RefusedUnless = "as_bytes"
	m.AltTarget = "bytea"
	m.AltFamily = FamBytes
	return m
}

func withTrial(m Mapping, trial string) Mapping {
	m.Trial = trial
	return m
}

func withFloat(m Mapping, bits int) Mapping {
	m.FloatBits = bits
	return m
}

// normType lower-cases and trims a type name and folds its internal spaces.
func normType(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

func varcharOrText(length int) string {
	if length > 0 {
		return fmt.Sprintf("varchar(%d)", length)
	}
	return "text"
}

func temporal(base string, p int) string {
	if p < 0 {
		p = 0
	}
	if p > 6 {
		p = 6
	}
	return fmt.Sprintf("%s(%d)", base, p)
}

func numeric(p, s int) string {
	if p <= 0 {
		return "numeric"
	}
	return fmt.Sprintf("numeric(%d,%d)", p, s)
}

// Map returns the mapping of a column of a source of the kind. A generated virtual column is refused for every kind (excludable); a type the table does not know is refused
// with unknown_type (never guessed).
func Map(kind Kind, c Column, o Options) Mapping {
	t := normType(c.SourceType)
	if c.Generated == "virtual" && kind != Postgres {
		m := refused(RefGenerated, true)
		m.Trial = "X1"
		return m
	}
	switch kind {
	case Postgres:
		return Mapping{Outcome: Carried, Target: c.SourceType, Family: FamOther, Note: "the same type as the source (phase 24's path)"}
	case MySQL, MariaDB:
		return mapMySQL(t, c)
	case SQLServer:
		return mapSQLServer(t, c)
	case Oracle:
		return mapOracle(t, c, o)
	case DB2:
		return mapDB2(t, c, o)
	}
	return refused(RefUnknownType, true)
}

func mapMySQL(t string, c Column) Mapping {
	unsigned := c.Unsigned
	for _, suf := range []string{" unsigned", " zerofill"} {
		if strings.HasSuffix(t, suf) {
			t = strings.TrimSuffix(t, suf)
			unsigned = true
		}
	}
	if strings.HasSuffix(t, " unsigned") {
		t = strings.TrimSuffix(t, " unsigned")
	}
	p := c.Precision
	switch t {
	case "tinyint":
		if c.Length == 1 || c.Precision == 1 {
			return carried("smallint", FamInt, "TINYINT(1) is the source's boolean alias; it stays a number")
		}
		return carried("smallint", FamInt, "")
	case "smallint":
		if unsigned {
			return carried("integer", FamInt, "")
		}
		return carried("smallint", FamInt, "")
	case "mediumint":
		return carried("integer", FamInt, "")
	case "int", "integer":
		if unsigned {
			return carried("bigint", FamInt, "")
		}
		return carried("integer", FamInt, "")
	case "bigint":
		if unsigned {
			return carried("numeric(20,0)", FamDecimal, "BIGINT UNSIGNED is widened; the column is not an integer type any more")
		}
		return carried("bigint", FamInt, "")
	case "decimal", "numeric", "dec", "fixed":
		return carried(numeric(p, c.Scale), FamDecimal, "")
	case "float":
		return withTrial(withFloat(carried("real", FamFloat, ""), 32), "X7")
	case "double", "double precision", "real":
		return withTrial(withFloat(carried("double precision", FamFloat, ""), 64), "X7")
	case "bit":
		n := c.Length
		if n <= 0 {
			n = p
		}
		if n <= 0 {
			n = 1
		}
		return carried(fmt.Sprintf("bit(%d)", n), FamOther, "")
	case "year":
		return carried("smallint", FamInt, "YEAR is carried as a number")
	case "date":
		m := carried("date", FamDate, "")
		m.Conditional = []string{"mysql_zero_date"}
		m.Forward = FwdMySQLZeroDate
		m.Trial = "X7"
		return m
	case "datetime":
		m := carried(temporal("timestamp", p), FamTimestamp, "")
		m.Conditional = []string{"mysql_zero_date"}
		m.Forward = FwdMySQLZeroDate
		m.Trial = "X7"
		return m
	case "timestamp":
		m := carried(temporal("timestamptz", p), FamTimestampTZ, "the instant, in UTC")
		m.Conditional = []string{"mysql_zero_date"}
		m.Forward = FwdMySQLZeroDate
		return m
	case "time":
		m := carried("interval", FamInterval, "TIME runs from -838:59:59 to 838:59:59, which the target's time cannot hold")
		m.Forward = FwdMySQLTime
		return m
	case "char", "varchar":
		return carried(varcharOrText(c.Length), FamText, "collations: the source's are usually case-insensitive and ignore trailing spaces, the target's varchar is not")
	case "tinytext", "text", "mediumtext", "longtext":
		return carried("text", FamText, "")
	case "enum", "set":
		return carried("text", FamText, "the order and the index of the values are lost")
	case "binary", "varbinary", "tinyblob", "blob", "mediumblob", "longblob":
		return carried("bytea", FamBytes, "")
	case "json":
		return carried("jsonb", FamJSON, "the text form changes (key order and spacing)")
	case "geometry", "point", "linestring", "polygon", "multipoint", "multilinestring", "multipolygon", "geometrycollection", "geomcollection":
		return refusedAsBytes(RefUnsupported)
	}
	return refused(RefUnknownType, true)
}

func mapSQLServer(t string, c Column) Mapping {
	// the driver names an identity column "int identity", "bigint identity" (found by the end-to-end trial on SQL Server); the identity itself is the sequence rule of the cutover
	t = strings.TrimSuffix(t, " identity")
	p := c.Precision
	switch t {
	case "tinyint", "smallint":
		return carried("smallint", FamInt, "")
	case "int":
		return carried("integer", FamInt, "")
	case "bigint":
		return carried("bigint", FamInt, "")
	case "bit":
		return carried("boolean", FamBool, "")
	case "decimal", "numeric":
		return carried(numeric(p, c.Scale), FamDecimal, "")
	case "money":
		return withTrial(carried("numeric(19,4)", FamDecimal, ""), "X7")
	case "smallmoney":
		return withTrial(carried("numeric(10,4)", FamDecimal, ""), "X7")
	case "float":
		if p > 24 || p <= 0 {
			return withFloat(carried("double precision", FamFloat, ""), 64)
		}
		return withFloat(carried("real", FamFloat, ""), 32)
	case "real":
		return withFloat(carried("real", FamFloat, ""), 32)
	case "datetime":
		return carried("timestamp(3)", FamTimestamp, "the source's internal tick of 1/300 s shows as .000, .003 or .007")
	case "smalldatetime":
		return carried("timestamp(0)", FamTimestamp, "")
	case "datetime2":
		if p >= 7 {
			return acked("timestamp(6)", FamTimestamp, FwdTruncate6, "100 ns precision: the last digit is cut", "datetime2_7_truncated")
		}
		return carried(temporal("timestamp", p), FamTimestamp, "")
	case "time":
		if p >= 7 {
			return acked("time(6)", FamTime, FwdTruncate6, "100 ns precision: the last digit is cut", "time_7_truncated")
		}
		return carried(temporal("time", p), FamTime, "")
	case "date":
		return carried("date", FamDate, "")
	case "datetimeoffset":
		if p >= 7 {
			return acked("timestamptz(6)", FamTimestampTZ, FwdTruncate6, "the instant is kept in UTC, the source's own offset is not; the last digit is cut", "offset_dropped", "datetime2_7_truncated")
		}
		return acked(temporal("timestamptz", p), FamTimestampTZ, FwdNone, "the instant is kept in UTC, the source's own offset is not", "offset_dropped")
	case "char", "varchar", "nchar", "nvarchar":
		return carried(varcharOrText(c.Length), FamText, "")
	case "text", "ntext":
		return carried("text", FamText, "")
	case "binary", "varbinary", "image":
		return carried("bytea", FamBytes, "")
	case "uniqueidentifier":
		return carried("uuid", FamUUID, "the sort order differs")
	case "xml":
		return carried("text", FamText, "the text the source gives")
	case "rowversion", "timestamp":
		return carried("bytea", FamBytes, "changes at every update of the source row and is of no use to a reader: exclude it")
	case "sql_variant":
		return refused(RefUnsupported, true)
	case "hierarchyid", "geography", "geometry":
		return refusedAsBytes(RefUnsupported)
	}
	return refused(RefUnknownType, true)
}

func mapOracle(t string, c Column, o Options) Mapping {
	t, c = oracleTypeText(t, c)
	p, s := c.Precision, c.Scale
	switch t {
	case "number":
		switch {
		case p < 0 || p == 0:
			return carried("numeric", FamDecimal, "")
		case s == 0:
			switch {
			case p <= 4:
				return carried("smallint", FamInt, "")
			case p <= 9:
				return carried("integer", FamInt, "")
			case p <= 18:
				return carried("bigint", FamInt, "")
			}
			return carried(fmt.Sprintf("numeric(%d,0)", p), FamDecimal, "")
		case s > 0:
			return carried(numeric(p, s), FamDecimal, "")
		default:
			return carried(numeric(p, s), FamDecimal, "negative scale (the source rounds on write); needs PostgreSQL 15 or later")
		}
	case "float":
		return carried("numeric", FamDecimal, "a decimal of binary precision")
	case "binary_float":
		return withFloat(carried("real", FamFloat, ""), 32)
	case "binary_double":
		return withFloat(carried("double precision", FamFloat, ""), 64)
	case "date":
		return carried("timestamp(0)", FamTimestamp, "an Oracle DATE has a time of day to the second, so it is a timestamp")
	case "timestamp":
		if p > 6 {
			return acked("timestamp(6)", FamTimestamp, FwdTruncate6, "fractional digits above six are cut", "timestamp_over_6")
		}
		return carried(temporal("timestamp", p), FamTimestamp, "")
	case "timestamp with time zone":
		if p > 6 {
			return acked("timestamptz(6)", FamTimestampTZ, FwdTruncate6, "the instant is kept, the zone is not; digits above six are cut", "zone_dropped", "timestamp_over_6")
		}
		return acked(temporal("timestamptz", p), FamTimestampTZ, FwdNone, "the instant is kept, the zone is not", "zone_dropped")
	case "timestamp with local time zone":
		if p > 6 {
			return acked("timestamptz(6)", FamTimestampTZ, FwdTruncate6, "digits above six are cut", "timestamp_over_6")
		}
		return carried(temporal("timestamptz", p), FamTimestampTZ, "")
	case "interval year to month", "interval day to second":
		if !o.OracleIntervalExact {
			m := refused(RefIntervalTrial, true)
			m.Trial = "X7"
			return m
		}
		return withTrial(carried("interval", FamInterval, ""), "X7")
	case "varchar2", "nvarchar2", "char", "nchar":
		return carried(varcharOrText(c.Length), FamText, "an empty string is NULL in the source, and NULL is what is carried")
	case "clob", "nclob", "blob":
		m := refused(RefLOB, true)
		m.Trial = "X4"
		return m
	case "raw":
		return carried("bytea", FamBytes, "")
	case "rowid", "urowid":
		return carried("varchar", FamText, "the source's row address as text")
	}
	return refused(RefUnsupported, true)
}

func mapDB2(t string, c Column, o Options) Mapping {
	p := c.Precision
	bitData := strings.HasSuffix(t, "for bit data")
	t = strings.TrimSpace(strings.TrimSuffix(t, "for bit data"))
	switch t {
	case "smallint":
		return carried("smallint", FamInt, "")
	case "integer", "int":
		return carried("integer", FamInt, "")
	case "bigint":
		return carried("bigint", FamInt, "")
	case "decimal", "numeric", "dec":
		return carried(numeric(p, c.Scale), FamDecimal, "")
	case "real":
		return withFloat(carried("real", FamFloat, ""), 32)
	case "double", "double precision":
		return withFloat(carried("double precision", FamFloat, ""), 64)
	case "float":
		if p > 0 && p <= 24 {
			return withFloat(carried("real", FamFloat, ""), 32)
		}
		return withFloat(carried("double precision", FamFloat, ""), 64)
	case "decfloat":
		return acked("numeric", FamDecimal, FwdDecfloat, "a signed zero becomes 0; NaN and the infinities are held; a signalling NaN stops the mirror", "decfloat")
	case "date":
		return carried("date", FamDate, "")
	case "time":
		return carried("time(0)", FamTime, "")
	case "timestamp":
		if p > 6 {
			return acked("timestamp(6)", FamTimestamp, FwdTruncate6, "fractional digits above six are cut", "timestamp_over_6")
		}
		return carried(temporal("timestamp", p), FamTimestamp, "")
	case "char", "varchar", "character", "character varying", "long varchar", "clob":
		if bitData {
			return carried("bytea", FamBytes, "")
		}
		target := "text"
		if t == "char" || t == "varchar" || t == "character" || t == "character varying" {
			target = varcharOrText(c.Length)
		}
		if !o.DB2Unicode {
			return acked(target, FamText, FwdNone, "a non-Unicode code page is converted by the driver and an unmappable byte is substituted", "codepage")
		}
		return carried(target, FamText, "")
	case "graphic", "vargraphic", "dbclob":
		target := "text"
		if t != "dbclob" {
			target = varcharOrText(c.Length)
		}
		return acked(target, FamText, FwdNone, "the source counts double-byte code units, the target counts characters", "graphic_length")
	case "binary", "varbinary", "blob":
		return carried("bytea", FamBytes, "")
	case "boolean":
		return carried("boolean", FamBool, "")
	}
	return refused(RefUnsupported, true)
}

// AckItem is the text a request carries for an acknowledged mapping: type:<table.column>:<code> (section 10).
func AckItem(table, column, code string) string {
	return "type:" + table + "." + column + ":" + code
}

// Resolution is what a request's acknowledgements make of a mapping.
type Resolution struct {
	// Mirrorable is true when the column can be mirrored (carried, or every code named, or the AltTarget code named).
	Mirrorable bool
	// Excluded is true when the column is left out by column_excluded.
	Excluded bool
	Target   string
	Family   Family
	// Missing are the acknowledgement items still to be named, in order.
	Missing []string
	// Reason is the refusal code when the column cannot be mirrored.
	Reason string
}

// Resolve applies the acknowledged items of a request (a set of full items: type:<t.c>:<code> and column_excluded:<t.c>) to the mapping of the column table.column.
// needConditional lists the conditional codes (a zero date found) that the preflight's scan says apply.
func Resolve(m Mapping, table, column string, acks map[string]bool, needConditional []string) Resolution {
	col := table + "." + column
	if acks["column_excluded:"+col] {
		return Resolution{Mirrorable: true, Excluded: true}
	}
	switch m.Outcome {
	case Carried, Acknowledged:
		var missing []string
		for _, code := range m.Acks {
			it := AckItem(table, column, code)
			if !acks[it] {
				missing = append(missing, it)
			}
		}
		for _, code := range needConditional {
			for _, want := range m.Conditional {
				if code == want {
					it := AckItem(table, column, code)
					if !acks[it] {
						missing = append(missing, it)
					}
				}
			}
		}
		return Resolution{Mirrorable: len(missing) == 0, Target: m.Target, Family: m.Family, Missing: missing}
	}
	if m.RefusedUnless != "" && acks[AckItem(table, column, m.RefusedUnless)] {
		return Resolution{Mirrorable: true, Target: m.AltTarget, Family: m.AltFamily}
	}
	return Resolution{Reason: m.Refusal}
}

// oracleTypeText takes the digits that the Oracle driver writes into the type name (TIMESTAMP(6), TIMESTAMP(6) WITH TIME ZONE, INTERVAL DAY(2) TO SECOND(6)) out of the name:
// the mapping knows a type by its words, and the fractional digits of a timestamp are its precision. The observer of the runner reports the name with the digits and the
// precision 0 (found by the end-to-end trial on Oracle: a TIMESTAMP(6) column was refused as unsupported_type).
func oracleTypeText(t string, c Column) (string, Column) {
	if !strings.Contains(t, "(") {
		return t, c
	}
	var words []string
	digits := -1
	for rest := t; rest != ""; {
		i := strings.IndexByte(rest, '(')
		if i < 0 {
			words = append(words, rest)
			break
		}
		j := strings.IndexByte(rest[i:], ')')
		if j < 0 {
			return t, c
		}
		words = append(words, rest[:i])
		if digits < 0 {
			if _, err := fmt.Sscanf(rest[i+1:i+j], "%d", &digits); err != nil {
				digits = -1
			}
		}
		rest = rest[i+j+1:]
	}
	out := normType(strings.Join(words, ""))
	if strings.HasPrefix(out, "timestamp") && digits >= 0 && c.Precision == 0 {
		c.Precision = digits
	}
	return out, c
}
