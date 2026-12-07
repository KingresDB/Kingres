// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"strings"
	"testing"
)

// F1 of the third review: a transfer that was never rotated has only the base role. After its teardown nothing of the source may stay created or planned, or the keeper
// opens the ended transfer at every pass for ever.
func TestTeardownOfABaseRoleOnlyLeavesNothingCreated(t *testing.T) {
	r, j, _, tg, _ := preparedRun(t)
	tg.marker = mustMarker(t, r)
	rem, err := r.Teardown(context.Background(), TeardownOptions{})
	if err != nil || !rem.Empty() {
		t.Fatalf("%v %+v", err, rem)
	}
	for _, o := range j.objs {
		if o.Side == SideSource && o.State != ObjDropped {
			t.Errorf("%s stays %s after a complete teardown", o.key(), o.State)
		}
	}
}

// F8: the kept verbs are closed: a statement with more than one action, or a constraint that only has the word in its text, is never carried.
func TestStructureKeepsOnlyWhatItsVerbSays(t *testing.T) {
	pre := `CREATE TABLE public.t (a int, b int);
ALTER TABLE ONLY public.t ALTER COLUMN a SET DEFAULT 1, OWNER TO bob;
ALTER TABLE ONLY public.t ADD CONSTRAINT "unique" CHECK ((a > 0));
ALTER TABLE ONLY public.t ADD CONSTRAINT chk CHECK ((a > 0)) NOT VALID, ADD CONSTRAINT x UNIQUE (b);
ALTER TABLE ONLY public.t ADD CONSTRAINT t_pkey PRIMARY KEY (a);
ALTER TABLE ONLY public.t ADD CONSTRAINT t_b UNIQUE (b);
ALTER TABLE ONLY public.t ADD CONSTRAINT fk FOREIGN KEY (b) REFERENCES public.t(a) ON DELETE SET NULL;
ALTER TABLE ONLY public.t ALTER COLUMN b SET DEFAULT 2;
`
	f, err := StructureOf(pre, "", []Table{{Schema: "public", Name: "t"}})
	if err != nil {
		t.Fatal(err)
	}
	sts, _ := f(Table{Schema: "public", Name: "t"})
	var all string
	for _, s := range sts {
		all += s.SQL + "\n"
	}
	for _, bad := range []string{"OWNER TO", "CHECK", "FOREIGN KEY", "NOT VALID"} {
		if strings.Contains(all, bad) {
			t.Errorf("%q was carried:\n%s", bad, all)
		}
	}
	for _, good := range []string{"PRIMARY KEY (a)", "UNIQUE (b)", "SET DEFAULT 2"} {
		if !strings.Contains(all, good) {
			t.Errorf("%q was not carried:\n%s", good, all)
		}
	}
}
