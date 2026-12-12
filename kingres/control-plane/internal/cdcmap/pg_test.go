// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcmap_test

import (
	"context"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The target side of trial X16 (design section 6, "One canonical form for both engines"): a value in the canonical text of its family is written to a column of the
// target type as a typed text parameter (as the applier does, E7), read back under the fixed formats of rule C7, and must meet the same canonical text. It runs on
// whatever PostgreSQL major KINGRES_PG_BIN points at.
func TestCanonRoundTripThroughPostgreSQL(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set")
	}
	c := pgtest.Start(t, nil).Connect(t, "postgres")
	ctx := context.Background()
	for _, q := range []string{`SET TimeZone = 'UTC'`, `SET DateStyle = 'ISO, YMD'`, `SET bytea_output = 'hex'`, `SET extra_float_digits = 3`, `SET IntervalStyle = 'iso_8601'`} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	type tc struct {
		fam  cdcmap.Family
		typ  string
		bits int
		in   []string
	}
	cases := []tc{
		{cdcmap.FamInt, "smallint", 0, []string{"-32768", "32767", "0"}},
		{cdcmap.FamInt, "bigint", 0, []string{"-9223372036854775808", "9223372036854775807"}},
		{cdcmap.FamDecimal, "numeric", 0, []string{"12345678901234567890.123456789", "-0.5", "0", "NaN", "100000000000000000000", "0.000000000000000000001"}},
		{cdcmap.FamDecimal, "numeric(20,0)", 0, []string{"18446744073709551615"}},
		{cdcmap.FamFloat, "real", 32, []string{"1e-45", "3.4028235e+38", "0.1", "-0", "NaN", "Infinity", "-Infinity", "1.6777216e+07", "100000"}},
		{cdcmap.FamFloat, "double precision", 64, []string{"1.7976931348623157e+308", "5e-324", "0.1", "-0", "NaN", "-Infinity", "123456.789"}},
		{cdcmap.FamBool, "boolean", 0, []string{"t", "f"}},
		{cdcmap.FamDate, "date", 0, []string{"0001-01-01", "9999-12-31", "0044-03-15 BC", "2020-02-29", "infinity", "-infinity"}},
		{cdcmap.FamTime, "time", 0, []string{"00:00:00", "23:59:59.999999", "24:00:00", "12:30:15.5"}},
		{cdcmap.FamTimestamp, "timestamp", 0, []string{"0001-01-01 00:00:00", "2020-02-29 23:59:59.999999", "0044-03-15 12:00:00 BC", "9999-12-31 23:59:59", "infinity"}},
		{cdcmap.FamTimestampTZ, "timestamptz", 0, []string{"2020-01-01 04:30:00+00", "0001-01-01 00:00:00+00", "2020-06-15 12:00:00.123456+00", "-infinity"}},
		{cdcmap.FamInterval, "interval", 0, []string{"P2Y2M", "P1DT2H3M4.5S", "PT838H59M59S", "P-1DT-2H", "PT0S", "PT-1H-30M-0.5S", "P7D", "PT0.000001S"}},
		{cdcmap.FamBytes, "bytea", 0, []string{"", "deadbeef", "00"}},
		{cdcmap.FamJSON, "jsonb", 0, []string{`{"a":[true,null,"x"],"b":1}`, `[]`, `"é"`, `{"n":1.5}`, `null`}},
		{cdcmap.FamUUID, "uuid", 0, []string{"6f9619ff-8b86-d011-b42d-00c04fc964ff"}},
		{cdcmap.FamText, "text", 0, []string{"", "plain", "héllo \U0001F600 \U00010348", "tab\there", "quote'\"\\"}},
	}
	for _, k := range cases {
		for _, in := range k.in {
			canon, err := cdcmap.Canon(k.fam, in, k.bits)
			if err != nil || canon != in {
				t.Errorf("%s %q: the input is not canonical: %q %v", k.typ, in, canon, err)
				continue
			}
			var out *string
			// the value goes in as text and is parsed by the target's own input function; it is read back as text
			q := "SELECT (($1::text)::" + k.typ + ")::text"
			if err := c.QueryRow(ctx, q, cdcmap.TargetInput(k.fam, in)).Scan(&out); err != nil {
				t.Errorf("%s %q: %v", k.typ, in, err)
				continue
			}
			got, err := cdcmap.Canon(k.fam, *out, k.bits)
			if err != nil {
				t.Errorf("%s %q: the target printed %q, which is not canonical text of the family: %v", k.typ, in, *out, err)
				continue
			}
			if got != in {
				t.Errorf("%s %q: came back as %q (printed %q)", k.typ, in, got, *out)
			}
		}
	}
	// the forward functions' outputs are accepted by the target
	m := cdcmap.Map(cdcmap.SQLServer, cdcmap.Column{SourceType: "datetime2", Precision: 7}, cdcmap.Options{})
	v := "2020-01-01 10:00:00.1234567"
	cv, _ := m.Convert(&v, false)
	var back string
	if err := c.QueryRow(ctx, "SELECT (($1::text)::"+m.Target+")::text", *cv).Scan(&back); err != nil || back != "2020-01-01 10:00:00.123456" {
		t.Errorf("a truncated datetime2(7): %q %v", back, err)
	}
	mt := cdcmap.Map(cdcmap.MySQL, cdcmap.Column{SourceType: "time"}, cdcmap.Options{})
	tv := "838:59:59"
	cv, _ = mt.Convert(&tv, false)
	if err := c.QueryRow(ctx, "SELECT (($1::text)::interval)::text", *cv).Scan(&back); err != nil || back != "PT838H59M59S" {
		t.Errorf("a MySQL TIME: %q %v", back, err)
	}
}
