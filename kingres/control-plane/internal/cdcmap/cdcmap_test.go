// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcmap

import (
	"errors"
	"math/rand"
	"strings"
	"testing"
)

func sp(s string) *string { return &s }

func TestMapGolden(t *testing.T) {
	type tc struct {
		kind Kind
		col  Column
		out  Outcome
		tgt  string
		fam  Family
		acks []string
	}
	cases := []tc{
		// MySQL and MariaDB
		{MySQL, Column{SourceType: "TINYINT", Precision: 3}, Carried, "smallint", FamInt, nil},
		{MySQL, Column{SourceType: "tinyint", Length: 1}, Carried, "smallint", FamInt, nil},
		{MySQL, Column{SourceType: "mediumint"}, Carried, "integer", FamInt, nil},
		{MySQL, Column{SourceType: "int unsigned"}, Carried, "bigint", FamInt, nil},
		{MariaDB, Column{SourceType: "INT", Unsigned: true}, Carried, "bigint", FamInt, nil},
		{MySQL, Column{SourceType: "bigint unsigned"}, Carried, "numeric(20,0)", FamDecimal, nil},
		{MySQL, Column{SourceType: "decimal", Precision: 10, Scale: 2}, Carried, "numeric(10,2)", FamDecimal, nil},
		{MySQL, Column{SourceType: "float"}, Carried, "real", FamFloat, nil},
		{MySQL, Column{SourceType: "double"}, Carried, "double precision", FamFloat, nil},
		{MySQL, Column{SourceType: "bit", Length: 5}, Carried, "bit(5)", FamOther, nil},
		{MySQL, Column{SourceType: "year"}, Carried, "smallint", FamInt, nil},
		{MySQL, Column{SourceType: "datetime", Precision: 3}, Carried, "timestamp(3)", FamTimestamp, nil},
		{MySQL, Column{SourceType: "timestamp", Precision: 6}, Carried, "timestamptz(6)", FamTimestampTZ, nil},
		{MySQL, Column{SourceType: "time"}, Carried, "interval", FamInterval, nil},
		{MySQL, Column{SourceType: "varchar", Length: 30}, Carried, "varchar(30)", FamText, nil},
		{MySQL, Column{SourceType: "enum"}, Carried, "text", FamText, nil},
		{MySQL, Column{SourceType: "longblob"}, Carried, "bytea", FamBytes, nil},
		{MySQL, Column{SourceType: "json"}, Carried, "jsonb", FamJSON, nil},
		// SQL Server
		{SQLServer, Column{SourceType: "tinyint"}, Carried, "smallint", FamInt, nil},
		{SQLServer, Column{SourceType: "bit"}, Carried, "boolean", FamBool, nil},
		{SQLServer, Column{SourceType: "money"}, Carried, "numeric(19,4)", FamDecimal, nil},
		{SQLServer, Column{SourceType: "smallmoney"}, Carried, "numeric(10,4)", FamDecimal, nil},
		{SQLServer, Column{SourceType: "float", Precision: 53}, Carried, "double precision", FamFloat, nil},
		{SQLServer, Column{SourceType: "float", Precision: 24}, Carried, "real", FamFloat, nil},
		{SQLServer, Column{SourceType: "datetime"}, Carried, "timestamp(3)", FamTimestamp, nil},
		{SQLServer, Column{SourceType: "smalldatetime"}, Carried, "timestamp(0)", FamTimestamp, nil},
		{SQLServer, Column{SourceType: "datetime2", Precision: 6}, Carried, "timestamp(6)", FamTimestamp, nil},
		{SQLServer, Column{SourceType: "datetime2", Precision: 7}, Acknowledged, "timestamp(6)", FamTimestamp, []string{"datetime2_7_truncated"}},
		{SQLServer, Column{SourceType: "time", Precision: 7}, Acknowledged, "time(6)", FamTime, []string{"time_7_truncated"}},
		{SQLServer, Column{SourceType: "datetimeoffset", Precision: 3}, Acknowledged, "timestamptz(3)", FamTimestampTZ, []string{"offset_dropped"}},
		{SQLServer, Column{SourceType: "datetimeoffset", Precision: 7}, Acknowledged, "timestamptz(6)", FamTimestampTZ, []string{"offset_dropped", "datetime2_7_truncated"}},
		{SQLServer, Column{SourceType: "nvarchar", Length: -1}, Carried, "text", FamText, nil},
		{SQLServer, Column{SourceType: "nvarchar", Length: 40}, Carried, "varchar(40)", FamText, nil},
		{SQLServer, Column{SourceType: "uniqueidentifier"}, Carried, "uuid", FamUUID, nil},
		{SQLServer, Column{SourceType: "rowversion"}, Carried, "bytea", FamBytes, nil},
		{SQLServer, Column{SourceType: "sql_variant"}, Refused, "", "", nil},
		{SQLServer, Column{SourceType: "geography"}, Refused, "", "", nil},
		// Oracle
		{Oracle, Column{SourceType: "NUMBER", Precision: Unspecified, Scale: Unspecified}, Carried, "numeric", FamDecimal, nil},
		{Oracle, Column{SourceType: "NUMBER", Precision: 4, Scale: 0}, Carried, "smallint", FamInt, nil},
		{Oracle, Column{SourceType: "NUMBER", Precision: 9, Scale: 0}, Carried, "integer", FamInt, nil},
		{Oracle, Column{SourceType: "NUMBER", Precision: 18, Scale: 0}, Carried, "bigint", FamInt, nil},
		{Oracle, Column{SourceType: "NUMBER", Precision: 19, Scale: 0}, Carried, "numeric(19,0)", FamDecimal, nil},
		{Oracle, Column{SourceType: "NUMBER", Precision: 10, Scale: 2}, Carried, "numeric(10,2)", FamDecimal, nil},
		{Oracle, Column{SourceType: "NUMBER", Precision: 5, Scale: -2}, Carried, "numeric(5,-2)", FamDecimal, nil},
		{Oracle, Column{SourceType: "FLOAT", Precision: 126}, Carried, "numeric", FamDecimal, nil},
		{Oracle, Column{SourceType: "BINARY_FLOAT"}, Carried, "real", FamFloat, nil},
		{Oracle, Column{SourceType: "DATE"}, Carried, "timestamp(0)", FamTimestamp, nil},
		{Oracle, Column{SourceType: "TIMESTAMP", Precision: 6}, Carried, "timestamp(6)", FamTimestamp, nil},
		{Oracle, Column{SourceType: "TIMESTAMP", Precision: 9}, Acknowledged, "timestamp(6)", FamTimestamp, []string{"timestamp_over_6"}},
		{Oracle, Column{SourceType: "TIMESTAMP WITH TIME ZONE", Precision: 6}, Acknowledged, "timestamptz(6)", FamTimestampTZ, []string{"zone_dropped"}},
		{Oracle, Column{SourceType: "TIMESTAMP WITH LOCAL TIME ZONE", Precision: 6}, Carried, "timestamptz(6)", FamTimestampTZ, nil},
		{Oracle, Column{SourceType: "INTERVAL DAY TO SECOND"}, Refused, "", "", nil},
		{Oracle, Column{SourceType: "VARCHAR2", Length: 100}, Carried, "varchar(100)", FamText, nil},
		{Oracle, Column{SourceType: "CLOB"}, Refused, "", "", nil},
		{Oracle, Column{SourceType: "RAW", Length: 16}, Carried, "bytea", FamBytes, nil},
		{Oracle, Column{SourceType: "LONG"}, Refused, "", "", nil},
		{Oracle, Column{SourceType: "XMLTYPE"}, Refused, "", "", nil},
		// DB2
		{DB2, Column{SourceType: "SMALLINT"}, Carried, "smallint", FamInt, nil},
		{DB2, Column{SourceType: "DECIMAL", Precision: 31, Scale: 5}, Carried, "numeric(31,5)", FamDecimal, nil},
		{DB2, Column{SourceType: "DECFLOAT", Precision: 34}, Acknowledged, "numeric", FamDecimal, []string{"decfloat"}},
		{DB2, Column{SourceType: "TIME"}, Carried, "time(0)", FamTime, nil},
		{DB2, Column{SourceType: "TIMESTAMP", Precision: 12}, Acknowledged, "timestamp(6)", FamTimestamp, []string{"timestamp_over_6"}},
		{DB2, Column{SourceType: "VARCHAR", Length: 10}, Acknowledged, "varchar(10)", FamText, []string{"codepage"}},
		{DB2, Column{SourceType: "VARGRAPHIC", Length: 10}, Acknowledged, "varchar(10)", FamText, []string{"graphic_length"}},
		{DB2, Column{SourceType: "VARCHAR FOR BIT DATA", Length: 10}, Carried, "bytea", FamBytes, nil},
		{DB2, Column{SourceType: "BLOB"}, Carried, "bytea", FamBytes, nil},
		{DB2, Column{SourceType: "BOOLEAN"}, Carried, "boolean", FamBool, nil},
		{DB2, Column{SourceType: "XML"}, Refused, "", "", nil},
	}
	for _, c := range cases {
		m := Map(c.kind, c.col, Options{})
		if m.Outcome != c.out {
			t.Errorf("%s %q: outcome %s, want %s", c.kind, c.col.SourceType, m.Outcome, c.out)
			continue
		}
		if c.out == Refused {
			if m.Refusal == "" {
				t.Errorf("%s %q: refused with no code", c.kind, c.col.SourceType)
			}
			continue
		}
		if m.Target != c.tgt || m.Family != c.fam {
			t.Errorf("%s %q: got %s/%s, want %s/%s", c.kind, c.col.SourceType, m.Target, m.Family, c.tgt, c.fam)
		}
		if strings.Join(m.Acks, ",") != strings.Join(c.acks, ",") {
			t.Errorf("%s %q: acks %v, want %v", c.kind, c.col.SourceType, m.Acks, c.acks)
		}
	}
}

func TestMapOptionsAndRefusals(t *testing.T) {
	m := Map(DB2, Column{SourceType: "CHAR", Length: 3}, Options{DB2Unicode: true})
	if m.Outcome != Carried || m.Target != "varchar(3)" {
		t.Fatalf("db2 unicode: %+v", m)
	}
	m = Map(Oracle, Column{SourceType: "INTERVAL YEAR TO MONTH"}, Options{OracleIntervalExact: true})
	if m.Outcome != Carried || m.Family != FamInterval || m.Trial != "X7" {
		t.Fatalf("oracle interval after X7: %+v", m)
	}
	m = Map(MySQL, Column{SourceType: "int", Generated: "virtual"}, Options{})
	if m.Outcome != Refused || m.Refusal != RefGenerated || !m.Excludable {
		t.Fatalf("virtual generated: %+v", m)
	}
	if m := Map(MySQL, Column{SourceType: "int", Generated: "stored"}, Options{}); m.Outcome != Carried {
		t.Fatalf("stored generated: %+v", m)
	}
	m = Map(MySQL, Column{SourceType: "frobnicate"}, Options{})
	if m.Outcome != Refused || m.Refusal != RefUnknownType {
		t.Fatalf("unknown type: %+v", m)
	}
	if m := Map(Kind("sybase"), Column{SourceType: "int"}, Options{}); m.Outcome != Refused {
		t.Fatalf("unknown kind: %+v", m)
	}
	if !Postgres.Valid() || Kind("x").Valid() {
		t.Fatal("Kind.Valid")
	}
	// every mapping that is not refused names a target and a family, every refusal a code
	for _, k := range Kinds {
		for _, ty := range []string{"int", "bigint", "varchar", "date", "timestamp", "number", "clob", "geometry", "decfloat", "xml", "uniqueidentifier"} {
			m := Map(k, Column{SourceType: ty, Length: 10, Precision: 5, Scale: 1}, Options{})
			switch m.Outcome {
			case Carried, Acknowledged:
				if m.Target == "" || m.Family == "" {
					t.Errorf("%s %s: empty target or family", k, ty)
				}
			case Refused:
				if m.Refusal == "" {
					t.Errorf("%s %s: empty refusal", k, ty)
				}
			default:
				t.Errorf("%s %s: bad outcome", k, ty)
			}
		}
	}
}

func TestResolve(t *testing.T) {
	m := Map(SQLServer, Column{SourceType: "datetimeoffset", Precision: 7}, Options{})
	r := Resolve(m, "dbo.t", "c", map[string]bool{}, nil)
	if r.Mirrorable || len(r.Missing) != 2 || r.Missing[0] != "type:dbo.t.c:offset_dropped" {
		t.Fatalf("missing: %+v", r)
	}
	r = Resolve(m, "dbo.t", "c", map[string]bool{"type:dbo.t.c:offset_dropped": true, "type:dbo.t.c:datetime2_7_truncated": true}, nil)
	if !r.Mirrorable || r.Target != "timestamptz(6)" {
		t.Fatalf("acked: %+v", r)
	}
	g := Map(MySQL, Column{SourceType: "point"}, Options{})
	if r := Resolve(g, "t", "g", nil, nil); r.Mirrorable || r.Reason != RefUnsupported {
		t.Fatalf("geometry refused: %+v", r)
	}
	if r := Resolve(g, "t", "g", map[string]bool{"type:t.g:as_bytes": true}, nil); !r.Mirrorable || r.Target != "bytea" || r.Family != FamBytes {
		t.Fatalf("as_bytes: %+v", r)
	}
	if r := Resolve(g, "t", "g", map[string]bool{"column_excluded:t.g": true}, nil); !r.Mirrorable || !r.Excluded {
		t.Fatalf("excluded: %+v", r)
	}
	d := Map(MySQL, Column{SourceType: "date"}, Options{})
	if r := Resolve(d, "t", "d", nil, nil); !r.Mirrorable {
		t.Fatalf("zero date not found needs nothing: %+v", r)
	}
	if r := Resolve(d, "t", "d", nil, []string{"mysql_zero_date"}); r.Mirrorable || len(r.Missing) != 1 {
		t.Fatalf("zero date found needs the code: %+v", r)
	}
	if AckItem("a.b", "c", "x") != "type:a.b.c:x" {
		t.Fatal("AckItem")
	}
}

func TestCanonGolden(t *testing.T) {
	cases := []struct {
		f    Family
		bits int
		in   string
		want string
	}{
		{FamInt, 0, "+0042", "42"},
		{FamInt, 0, "-0", "0"},
		{FamInt, 0, "-007", "-7"},
		{FamDecimal, 0, "1.50", "1.5"},
		{FamDecimal, 0, "-0.00", "0"},
		{FamDecimal, 0, "1E+3", "1000"},
		{FamDecimal, 0, "1.5e-3", "0.0015"},
		{FamDecimal, 0, "00012.3400", "12.34"},
		{FamDecimal, 0, "1E+2", "100"},
		{FamDecimal, 0, "nan", "NaN"},
		{FamDecimal, 0, "-inf", "-Infinity"},
		{FamDecimal, 0, ".5", "0.5"},
		{FamFloat, 64, "0.1", "0.1"},
		{FamFloat, 64, "-0", "-0"},
		{FamFloat, 64, "1e10", "1e+10"},
		{FamFloat, 64, "100000", "100000"},
		{FamFloat, 32, "0.1", "0.1"},
		{FamFloat, 32, "16777217", "1.6777216e+07"},
		{FamFloat, 64, "Infinity", "Infinity"},
		{FamFloat, 64, "NaN", "NaN"},
		{FamBool, 0, "TRUE", "t"},
		{FamBool, 0, "0", "f"},
		{FamDate, 0, "2020-02-29", "2020-02-29"},
		{FamDate, 0, "0044-03-15 BC", "0044-03-15 BC"},
		{FamDate, 0, "infinity", "infinity"},
		{FamTime, 0, "07:08:09.500000", "07:08:09.5"},
		{FamTime, 0, "24:00:00", "24:00:00"},
		{FamTimestamp, 0, "2020-01-02T03:04:05.120", "2020-01-02 03:04:05.12"},
		{FamTimestamp, 0, "2020-01-02 03:04:05", "2020-01-02 03:04:05"},
		{FamTimestamp, 0, "2020-12-31 24:00:00", "2021-01-01 00:00:00"},
		{FamTimestamp, 0, "0001-01-01 00:00:00 BC", "0001-01-01 00:00:00 BC"},
		{FamTimestampTZ, 0, "2020-01-01 10:00:00+05:30", "2020-01-01 04:30:00+00"},
		{FamTimestampTZ, 0, "2020-01-01 00:30:00.250-01", "2020-01-01 01:30:00.25+00"},
		{FamTimestampTZ, 0, "2020-01-01T10:00:00Z", "2020-01-01 10:00:00+00"},
		{FamTimestampTZ, 0, "2020-01-01 00:00:00+01", "2019-12-31 23:00:00+00"},
		{FamTimestampTZ, 0, "0001-01-01 00:00:00+00", "0001-01-01 00:00:00+00"},
		{FamInterval, 0, "P1Y14M", "P2Y2M"},
		{FamInterval, 0, "PT90M", "PT1H30M"},
		{FamInterval, 0, "P1W", "P7D"},
		{FamInterval, 0, "PT0S", "PT0S"},
		{FamInterval, 0, "P0D", "PT0S"},
		{FamInterval, 0, "P1DT2H3M4.5S", "P1DT2H3M4.5S"},
		{FamInterval, 0, "-P1DT2H", "P-1DT-2H"},
		{FamInterval, 0, "PT838H59M59S", "PT838H59M59S"},
		{FamInterval, 0, "PT1.000000S", "PT1S"},
		{FamText, 0, "héllo \U0001F600", "héllo \U0001F600"},
		{FamBytes, 0, "\\xDEADbeef", "deadbeef"},
		{FamBytes, 0, "0xAB", "ab"},
		{FamBytes, 0, "", ""},
		{FamUUID, 0, "{6F9619FF-8B86-D011-B42D-00C04FC964FF}", "6f9619ff-8b86-d011-b42d-00c04fc964ff"},
		{FamJSON, 0, `{"b": 1.0, "a": [true, null, "x"]}`, `{"a":[true,null,"x"],"b":1}`},
		{FamJSON, 0, `{"a":1,"a":2}`, `{"a":2}`},
		{FamOther, 0, "0101", "0101"},
	}
	for _, c := range cases {
		got, err := Canon(c.f, c.in, c.bits)
		if err != nil || got != c.want {
			t.Errorf("Canon(%s, %q) = %q, %v; want %q", c.f, c.in, got, err, c.want)
		}
		// canonical text is a fixed point
		if err == nil {
			again, err2 := Canon(c.f, got, c.bits)
			if err2 != nil || again != got {
				t.Errorf("Canon(%s) not idempotent on %q: %q, %v", c.f, got, again, err2)
			}
		}
	}
}

func TestCanonRejects(t *testing.T) {
	bad := []struct {
		f  Family
		in string
	}{
		{FamInt, "1.5"}, {FamInt, ""}, {FamInt, "1e3"},
		{FamDecimal, "abc"}, {FamDecimal, "1e999999"}, {FamDecimal, ""},
		{FamFloat, "x"}, {FamFloat, "1e999"},
		{FamBool, "maybe"},
		{FamDate, "2021-02-29"}, {FamDate, "0000-01-01"}, {FamDate, "2020-13-01"}, {FamDate, "2020/01/01"},
		{FamTime, "25:00:00"}, {FamTime, "24:00:01"}, {FamTime, "1"},
		{FamTimestamp, "2020-01-01"}, {FamTimestampTZ, "2020-01-01 10:00:00"},
		{FamInterval, "1 day"}, {FamInterval, "P1.5D"}, {FamInterval, "PT1.5H"}, {FamInterval, "P"}, {FamInterval, "PT1"},
		{FamText, "a\x00b"}, {FamText, "\xff"},
		{FamBytes, "abc"}, {FamBytes, "zz"},
		{FamUUID, "1234"}, {FamJSON, "{"}, {FamJSON, "1 2"},
	}
	for _, c := range bad {
		if got, err := Canon(c.f, c.in, 64); err == nil {
			t.Errorf("Canon(%s, %q) = %q, want an error", c.f, c.in, got)
		} else if strings.Contains(err.Error(), c.in) && c.in != "" && len(c.in) > 3 {
			t.Errorf("the error of Canon(%s) carries the value: %v", c.f, err)
		}
	}
	if _, err := Canon(Family("nope"), "x", 0); err == nil {
		t.Error("unknown family accepted")
	}
}

// The same value read from the two engines must meet in the same text (the property that test 31 of the design relies on).
func TestCanonMeeting(t *testing.T) {
	pairs := []struct {
		f    Family
		a, b string
	}{
		{FamDecimal, "12.30", "12.3"},
		{FamDecimal, "1.23E+1", "12.3"},
		{FamTimestampTZ, "2020-06-01 12:00:00+02", "2020-06-01 10:00:00+00"},
		{FamTimestamp, "2020-06-01T12:00:00.000000", "2020-06-01 12:00:00"},
		{FamBytes, "\\x00FF", "00ff"},
		{FamInterval, "PT36H", "PT36H"},
		{FamInterval, "P1Y2M", "P14M"},
		{FamBool, "t", "true"},
		{FamUUID, "6F9619FF8B86D011B42D00C04FC964FF", "6f9619ff-8b86-d011-b42d-00c04fc964ff"},
	}
	for _, p := range pairs {
		a, e1 := Canon(p.f, p.a, 64)
		b, e2 := Canon(p.f, p.b, 64)
		if e1 != nil || e2 != nil || a != b {
			t.Errorf("%s: %q -> %q (%v) and %q -> %q (%v) do not meet", p.f, p.a, a, e1, p.b, b, e2)
		}
	}
}

func TestConvert(t *testing.T) {
	ds := Map(SQLServer, Column{SourceType: "datetime2", Precision: 7}, Options{})
	v, err := ds.Convert(sp("2020-01-01 10:00:00.1234567"), false)
	if err != nil || *v != "2020-01-01 10:00:00.123456" {
		t.Fatalf("truncate6: %v %v", v, err)
	}
	v, _ = ds.Convert(sp("2020-01-01 10:00:00.1000009"), false)
	if *v != "2020-01-01 10:00:00.1" {
		t.Fatalf("truncate6 trailing zeros: %s", *v)
	}
	v, _ = Map(SQLServer, Column{SourceType: "datetimeoffset", Precision: 7}, Options{}).Convert(sp("2020-01-01 10:00:00.1234567+00"), false)
	if *v != "2020-01-01 10:00:00.123456+00" {
		t.Fatalf("truncate6 keeps the zone: %s", *v)
	}
	if v, err := ds.Convert(nil, false); v != nil || err != nil {
		t.Fatal("NULL stays NULL")
	}

	// the verification reads the source's own text (a TIMESTAMP with the zone the runner's observer adds) and compares it with the row the runner wrote: forward and
	// Canon of both must meet, for every date type and precision. The literals on the right are those of RunnerUnitTest.theZeroDateOfEveryTypeAndPrecisionIsWrittenAsOneLiteral.
	type zeroCase struct{ typ, source, written string }
	cases := []zeroCase{{"date", "0000-00-00", "0001-01-01"}, {"date", "2020-00-15", "0001-01-01"}}
	for p := 0; p <= 6; p++ {
		frac := ""
		if p > 0 {
			frac = "." + strings.Repeat("0", p)
		}
		cases = append(cases, zeroCase{"datetime", "0000-00-00 00:00:00" + frac, "0001-01-01 00:00:00"},
			zeroCase{"datetime", "2020-00-15 12:34:56" + frac, "0001-01-01 00:00:00"},
			zeroCase{"timestamp", "0000-00-00 00:00:00" + frac + "+00", "0001-01-01 00:00:00+00"})
	}
	for _, c := range cases {
		m := Map(MySQL, Column{SourceType: c.typ}, Options{})
		out, err := m.Convert(sp(c.source), false)
		if err != nil || out == nil {
			t.Fatalf("%s %q: %v %v", c.typ, c.source, out, err)
		}
		got, err := Canon(m.Family, *out, 0)
		if err != nil {
			t.Fatalf("%s %q: forward gave %q: %v", c.typ, c.source, *out, err)
		}
		want, err := Canon(m.Family, c.written, 0)
		if err != nil || got != want {
			t.Errorf("%s %q: %q, the runner's row is %q (%v)", c.typ, c.source, got, want, err)
		}
	}

	zd := Map(MySQL, Column{SourceType: "datetime"}, Options{})
	if v, _ := zd.Convert(sp("0000-00-00 00:00:00"), true); v != nil {
		t.Fatalf("zero date nullable: %v", *v)
	}
	// a partly zero date with a time keeps no half-true time: the runner writes midnight of year 1 too
	for _, in := range []string{"2020-00-00 12:34:56", "2020-05-00 00:00:01", "0000-06-15 12:00:00"} {
		if v, _ := zd.Convert(sp(in), false); v == nil || *v != "0001-01-01 00:00:00" {
			t.Errorf("%q: %v", in, v)
		}
	}
	if v, _ := zd.Convert(sp("0000-00-00 00:00:00"), false); v == nil || *v != "0001-01-01 00:00:00" {
		t.Fatalf("zero date not null: %v", v)
	}
	if v, _ := zd.Convert(sp("2020-00-05 01:02:03"), true); v != nil {
		t.Fatal("zero month")
	}
	if v, _ := zd.Convert(sp("2020-01-05 01:02:03"), true); v == nil || *v != "2020-01-05 01:02:03" {
		t.Fatal("a real date is untouched")
	}

	df := Map(DB2, Column{SourceType: "DECFLOAT"}, Options{})
	if v, _ := df.Convert(sp("-0.000"), false); *v != "0" {
		t.Fatalf("decfloat signed zero: %s", *v)
	}
	if v, _ := df.Convert(sp("NaN"), false); *v != "NaN" {
		t.Fatal("decfloat NaN")
	}
	if _, err := df.Convert(sp("sNaN"), false); !errors.Is(err, ErrUnrepresentable) {
		t.Fatalf("signalling NaN: %v", err)
	}

	mt := Map(MySQL, Column{SourceType: "time"}, Options{})
	if v, err := mt.Convert(sp("838:59:59"), false); err != nil || *v != "PT838H59M59S" {
		t.Fatalf("mysql time: %v %v", v, err)
	}
	if v, _ := mt.Convert(sp("-01:30:00.5"), false); *v != "PT-1H-30M-0.5S" {
		t.Fatalf("mysql negative time: %s", *v)
	}
	if v, _ := mt.Convert(sp("PT1H"), false); *v != "PT1H" {
		t.Fatal("mysql time already ISO")
	}
	if _, err := mt.Convert(sp("12:99:00"), false); !errors.Is(err, ErrUnrepresentable) {
		t.Fatal("bad minutes")
	}
	// an error never carries the value
	if _, err := mt.Convert(sp("garbage-value"), false); err == nil || strings.Contains(err.Error(), "garbage") {
		t.Fatalf("error carries the value: %v", err)
	}
}

func TestDigestOrderIndependent(t *testing.T) {
	var rows [][]*string
	for i := 0; i < 500; i++ {
		var n *string
		if i%7 != 0 {
			n = sp(strings.Repeat("x", i%11))
		}
		rows = append(rows, []*string{sp(string(rune('a' + i%26))), n, sp("k")})
	}
	var a, b TableDigest
	for _, r := range rows {
		a.AddValues(r)
	}
	rnd := rand.New(rand.NewSource(7))
	rnd.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
	for _, r := range rows {
		b.AddValues(r)
	}
	if !a.Equal(b) || a.Rows != 500 {
		t.Fatalf("order changed the digest: %s vs %s", a, b)
	}
	// parts read in parallel merge to the whole
	var p1, p2 TableDigest
	for i, r := range rows {
		if i%2 == 0 {
			p1.AddValues(r)
		} else {
			p2.AddValues(r)
		}
	}
	p1.Merge(p2)
	if !p1.Equal(a) {
		t.Fatal("merge")
	}
	// NULL and the empty string differ; the boundary between two columns matters
	if RowDigest([]*string{nil}) == RowDigest([]*string{sp("")}) {
		t.Fatal("NULL equals the empty string")
	}
	if RowDigest([]*string{sp("ab"), sp("c")}) == RowDigest([]*string{sp("a"), sp("bc")}) {
		t.Fatal("column boundary lost")
	}
}

func TestDigestGolden(t *testing.T) {
	// SHA-256 of 01 00000001 31 00, first eight bytes (computed independently with sha256sum when this test was written)
	if got := RowDigest([]*string{sp("1"), nil}); got != goldenRow1Null {
		t.Fatalf("RowDigest changed: %016x", got)
	}
}

func TestCompareLevels(t *testing.T) {
	var s, d TableDigest
	s.Add(1)
	s.Add(2)
	d.Add(1)
	d.Add(2)
	if diff, _ := Compare(LevelKeys, s, d); diff != DiffNone {
		t.Fatal("equal")
	}
	d.Add(5)
	if diff, _ := Compare(LevelCounts, s, d); diff != DiffCount {
		t.Fatal("count")
	}
	var d2 TableDigest
	d2.Add(1)
	d2.Add(3)
	if diff, _ := Compare(LevelCounts, s, d2); diff != DiffNone {
		t.Fatal("counts level does not see a changed row")
	}
	if diff, _ := Compare(LevelKeys, s, d2); diff != DiffKeys {
		t.Fatal("keys")
	}
	if diff, _ := Compare(LevelChecksums, s, d2); diff != DiffChecksum {
		t.Fatal("checksum")
	}
	if _, err := Compare(VerifyLevel("none"), s, d); !errors.Is(err, ErrNoVerifyLevel) {
		t.Fatal("no level that skips the check")
	}
}

func FuzzCanonIdempotent(f *testing.F) {
	for _, s := range []string{"1", "-0", "1e3", "2020-01-01 10:00:00+05:30", "P1Y14M", "{\"a\":1}", "\\xAB", "", "NaN"} {
		f.Add(s)
	}
	fams := []Family{FamInt, FamDecimal, FamFloat, FamBool, FamDate, FamTime, FamTimestamp, FamTimestampTZ, FamInterval, FamText, FamBytes, FamJSON, FamUUID, FamOther}
	f.Fuzz(func(t *testing.T, s string) {
		for _, fam := range fams {
			c, err := Canon(fam, s, 64)
			if err != nil {
				continue
			}
			c2, err := Canon(fam, c, 64)
			if err != nil || c2 != c {
				t.Fatalf("%s: %q -> %q -> %q (%v)", fam, s, c, c2, err)
			}
		}
	})
}

const goldenRow1Null uint64 = 0xc6c98f5cb5fcc0e8

func TestTargetInput(t *testing.T) {
	if TargetInput(FamBytes, "00ff") != `\x00ff` || TargetInput(FamText, "x") != "x" || TargetInput(FamInt, "1") != "1" {
		t.Fatal("TargetInput")
	}
}

// The Oracle driver names a timestamp with its digits; the mapping must still know it (found by the end-to-end trial on Oracle).
func TestOracleTimestampNamesWithDigits(t *testing.T) {
	for _, tc := range []struct {
		src, want, ack string
	}{
		{"TIMESTAMP(6)", "timestamp(6)", ""},
		{"TIMESTAMP(3)", "timestamp(3)", ""},
		{"TIMESTAMP(0)", "timestamp(0)", ""},
		{"TIMESTAMP(9)", "timestamp(6)", "timestamp_over_6"},
		{"TIMESTAMP(6) WITH TIME ZONE", "timestamptz(6)", "zone_dropped"},
		{"TIMESTAMP(6) WITH LOCAL TIME ZONE", "timestamptz(6)", ""},
	} {
		m := Map(Oracle, Column{Name: "c", SourceType: tc.src, Nullable: true}, Options{})
		if m.Outcome == Refused || m.Target != tc.want {
			t.Errorf("%s: %+v, want %s", tc.src, m, tc.want)
			continue
		}
		if tc.ack != "" {
			found := false
			for _, a := range m.Acks {
				found = found || a == tc.ack
			}
			if !found {
				t.Errorf("%s: acks %v, want %s", tc.src, m.Acks, tc.ack)
			}
		}
	}
}

// SQL Server's driver names an identity column with the word identity; the mapping is the one of the plain type (found by the end-to-end trial on SQL Server).
func TestSQLServerIdentityColumnsMapAsTheirType(t *testing.T) {
	for src, want := range map[string]string{"int identity": "integer", "bigint identity": "bigint", "smallint identity": "smallint", "tinyint identity": "smallint"} {
		m := Map(SQLServer, Column{Name: "id", SourceType: src}, Options{})
		if m.Outcome == Refused || m.Target != want {
			t.Errorf("%s: %+v, want %s", src, m, want)
		}
	}
}
