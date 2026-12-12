// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"strings"
	"testing"
)

func TestForeignKeyStatementsAreUnderstood(t *testing.T) {
	for _, c := range []struct{ sql, table, name string }{
		{`ALTER TABLE ONLY public.ib ADD CONSTRAINT ib_a_id_fkey FOREIGN KEY (a_id) REFERENCES public.ia(id)`, "public.ib", "ib_a_id_fkey"},
		{"ALTER TABLE \"S\".\"T\" ADD CONSTRAINT \"Fk \"\"1\" FOREIGN KEY (x) REFERENCES t2(id)", "\"S\".\"T\"", "\"Fk \"\"1\""},
		{"alter table t add constraint c foreign key (a) references u(id) on delete cascade", "t", "c"},
	} {
		m := fkRe.FindStringSubmatch(c.sql)
		if m == nil || m[1] != c.table || m[2] != c.name {
			t.Errorf("%q: %v", c.sql, m)
		}
	}
	if fkRe.MatchString("ALTER TABLE t ADD CONSTRAINT c CHECK (a > 0)") {
		t.Error("a check is no foreign key")
	}
}

func TestForeignKeyStatementsWithQuotedNamesAreUnderstood(t *testing.T) {
	for st, want := range map[string][2]string{
		`ALTER TABLE ONLY public.ib ADD CONSTRAINT ib_a_fkey FOREIGN KEY (a) REFERENCES public.ia(id);`:      {"public.ib", "ib_a_fkey"},
		`ALTER TABLE ONLY "My Schema"."Order Lines" ADD CONSTRAINT "fk 1" FOREIGN KEY (a) REFERENCES t(id);`: {`"My Schema"."Order Lines"`, `"fk 1"`},
		`ALTER TABLE ONLY "S"."a.b" ADD CONSTRAINT x FOREIGN KEY (a) REFERENCES t(id);`:                      {`"S"."a.b"`, "x"},
	} {
		m := fkRe.FindStringSubmatch(st)
		if m == nil || m[1] != want[0] || m[2] != want[1] {
			t.Errorf("%s: %v", st, m)
		}
	}
}

func TestQuietVerdict(t *testing.T) {
	if refuse, _, _ := quietVerdict(0, 0); refuse {
		t.Fatal("a quiet source is not refused")
	}
	refuse, back, reason := quietVerdict(3, 0)
	if !refuse || !back || !strings.HasPrefix(reason, "writers_active:") {
		t.Fatalf("committed changes above the level send the transfer back to the cutover: %v %v %q", refuse, back, reason)
	}
	refuse, back, reason = quietVerdict(0, 2)
	if !refuse || back || !strings.HasPrefix(reason, "writers_active:") {
		t.Fatalf("an open writer is waited for, not sent back: %v %v %q", refuse, back, reason)
	}
}
