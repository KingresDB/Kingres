// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcmap

import "testing"

func TestTranslateDefaultPostgres(t *testing.T) {
	carried := []struct{ raw, typ, want string }{
		{"0", "numeric", "0"},
		{"'{}'::jsonb", "jsonb", "'{}'::jsonb"},
		{"now()", "timestamp with time zone", "now()"},
		{"CURRENT_TIMESTAMP", "timestamp with time zone", "CURRENT_TIMESTAMP"},
		{"CURRENT_TIMESTAMP(3)", "timestamp(3) with time zone", "CURRENT_TIMESTAMP(3)"},
		{"CURRENT_DATE", "date", "CURRENT_DATE"},
		{"gen_random_uuid()", "uuid", "gen_random_uuid()"},
		{"'-1'::integer", "integer", "'-1'::integer"},
		{"(-1)", "integer", "((-1))"},
		{"'a''b'::text", "text", "'a''b'::text"},
		{`'a\b'::text`, "text", `E'a\\b'::text`},
		{"'x'::character varying", "character varying(5)", "'x'::character varying"},
		{"ARRAY[]::integer[]", "integer[]", "ARRAY[]::integer[]"},
		{"ARRAY['a'::text, 'b'::text]", "text[]", "ARRAY['a'::text, 'b'::text]"},
		{"(now() AT TIME ZONE 'utc'::text)", "timestamp without time zone", "(now() AT TIME ZONE 'utc'::text)"},
		{"timezone('utc'::text, now())", "timestamp without time zone", "timezone('utc'::text, now())"},
		{"'2020-01-01 00:00:00+00'::timestamp with time zone", "timestamp with time zone", "'2020-01-01 00:00:00+00'::timestamp with time zone"},
		{"true", "boolean", "true"},
		{"NULL::character varying", "character varying", ""},
		{"'today'::text", "text", "'today'::text"},
	}
	for _, c := range carried {
		got, ok, why := TranslateDefault(Postgres, DefaultSource{Expression: c.raw}, c.typ)
		if !ok || got != c.want {
			t.Errorf("%s: got %q %v %s, want %q", c.raw, got, ok, why, c.want)
		}
	}
	for _, raw := range []string{
		"nextval('s'::regclass)", "my_func()", "public.now()", "'x'::public.mood", "'t'::regclass", "random()", "(1 + 2)", "0; DROP TABLE x", "0) , (1", "'a' || 'b'",
		"'unterminated", "E'a'", "B'0'", "now() -- c", "CURRENT_USER", "pg_sleep(1)", "now(1)", "('now'::text)::date", "'x'::text COLLATE \"C\"", "",
		"((((((((((((((((((((1))))))))))))))))))))",
	} {
		if got, ok, _ := TranslateDefault(Postgres, DefaultSource{Expression: raw}, "date"); ok {
			t.Errorf("%q is carried as %q", raw, got)
		}
	}
}

func TestDefaultIsConstant(t *testing.T) {
	for _, c := range []string{"0", "'now()'", "'{}'::jsonb", "true", "E'a\\\\b'", "ARRAY['a'::text]", "'-1'::integer"} {
		if !DefaultIsConstant(c) {
			t.Errorf("%q is a constant", c)
		}
	}
	for _, c := range []string{"now()", "CURRENT_TIMESTAMP(0)", "LOCALTIMESTAMP", "gen_random_uuid()", "timezone('UTC'::text, CURRENT_TIMESTAMP)", "(now() AT TIME ZONE 'utc'::text)"} {
		if DefaultIsConstant(c) {
			t.Errorf("%q is not a constant", c)
		}
	}
}

func TestTranslateDefaultOtherEngines(t *testing.T) {
	cases := []struct {
		kind      Kind
		raw       string
		lit       bool
		typ, want string
		ok        bool
	}{
		{MySQL, "0", true, "integer", "'0'", true},
		{MySQL, "a'); DROP TABLE t; --", true, "varchar(40)", "'a''); DROP TABLE t; --'", true},
		{MySQL, "1", true, "boolean", "true", true},
		{MySQL, "b'1'", true, "boolean", "true", true},
		{MySQL, "CURRENT_TIMESTAMP", false, "timestamptz(0)", "CURRENT_TIMESTAMP(0)", true},
		{MySQL, "CURRENT_TIMESTAMP(6)", false, "timestamp(6)", "LOCALTIMESTAMP(6)", true},
		{MySQL, "uuid()", false, "varchar(36)", "", false},
		{MySQL, "0000-00-00 00:00:00", true, "timestamp(0)", "", false},
		{MySQL, "2020-01-01 00:00:00", true, "timestamptz(0)", "", false},
		{MariaDB, "'it''s'", false, "text", "'it''s'", true},
		{MariaDB, "NULL", false, "text", "", true},
		{MariaDB, "current_timestamp()", false, "timestamptz(0)", "CURRENT_TIMESTAMP(0)", true},
		{MariaDB, "concat('a','b')", false, "text", "", false},
		{MariaDB, "'a' 'b'", false, "text", "", false},
		{SQLServer, "((0))", false, "integer", "'0'", true},
		{SQLServer, "(N'x')", false, "varchar(5)", "'x'", true},
		{SQLServer, "('a')+('b')", false, "varchar(5)", "", false},
		{SQLServer, "(getutcdate())", false, "timestamp(3)", "timezone('UTC'::text, CURRENT_TIMESTAMP)", true},
		{SQLServer, "(getdate())", false, "timestamp(3)", "", false},
		{SQLServer, "(sysdatetimeoffset())", false, "timestamptz(6)", "CURRENT_TIMESTAMP", true},
		{Oracle, "0 ", false, "numeric", "'0'", true},
		{Oracle, "SYSTIMESTAMP", false, "timestamptz(6)", "CURRENT_TIMESTAMP", true},
		{Oracle, "SYSDATE", false, "timestamp(0)", "", false},
		{Oracle, "DATE '2020-02-03'", false, "timestamp(0)", "'2020-02-03'", true},
		{Oracle, "''", false, "varchar(5)", "", true},
		{DB2, "'x'", false, "varchar(5)", "'x'", true},
		{DB2, "CURRENT TIMESTAMP", false, "timestamp(6)", "", false},
	}
	for _, c := range cases {
		got, ok, _ := TranslateDefault(c.kind, DefaultSource{Expression: c.raw, Literal: c.lit}, c.typ)
		if ok != c.ok || got != c.want {
			t.Errorf("%s %q %s: got %q %v, want %q %v", c.kind, c.raw, c.typ, got, ok, c.want, c.ok)
		}
	}
}
