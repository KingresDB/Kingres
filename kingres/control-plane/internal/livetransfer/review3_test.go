// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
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

// F5: what only an adopted table uses is not made; it is listed for the preflight, which requires it on the target.
func TestSupportOnlyAnAdoptedTableUsesIsNotMade(t *testing.T) {
	sup, err := SupportOf(supportPre, "", supportTables, map[string]bool{"public.t_plain": true, "app.items": true})
	if err != nil {
		t.Fatal(err)
	}
	var made, needed []string
	for _, o := range sup.Objects {
		made = append(made, o.Name)
	}
	for _, n := range sup.Needed {
		needed = append(needed, n.Kind+" "+n.Name)
	}
	if len(made) != 1 || made[0] != "public.shared_seq" {
		t.Errorf("made %v", made)
	}
	want := map[string]bool{"sequence public.t_plain_id_seq": true, "type app.mood": true, "domain app.moody": true}
	if len(needed) != len(want) {
		t.Fatalf("needed %v", needed)
	}
	for _, n := range needed {
		if !want[n] {
			t.Errorf("needed %v", needed)
		}
	}
	// an object that an adopted and a normal table both use is made
	sup, _ = SupportOf(supportPre+"CREATE TABLE public.t_two (id int DEFAULT nextval('public.shared_seq'::regclass));\n", "", append([]Table{{Schema: "public", Name: "t_two"}}, supportTables...), map[string]bool{"public.other": true})
	found := false
	for _, o := range sup.Objects {
		if o.Name == "public.shared_seq" {
			found = true
		}
	}
	if !found {
		t.Error("a sequence that a normal table uses was not made")
	}
}

// F9: a dot in the name of an object is refused at the plan.
func TestSupportRefusesADotInAName(t *testing.T) {
	pre := `CREATE TABLE public.t (a int DEFAULT nextval('"public"."a.b"'::regclass));
CREATE SEQUENCE public."a.b";
`
	if _, err := SupportOf(pre, "", []Table{{Schema: "public", Name: "t"}}, nil); err == nil {
		t.Error("a sequence with a dot in its name was accepted")
	}
}

// F11: a domain default that calls nextval finds its sequence made before it.
func TestADomainDefaultThatUsesASequenceComesAfterIt(t *testing.T) {
	pre := `CREATE SEQUENCE public.d_seq;
CREATE DOMAIN public.dd AS integer DEFAULT nextval('public.d_seq'::regclass);
CREATE TABLE public.t (a public.dd);
`
	sup, err := SupportOf(pre, "", []Table{{Schema: "public", Name: "t"}}, nil)
	if err != nil || len(sup.Objects) != 2 || sup.Objects[0].Name != "public.d_seq" || sup.Objects[1].Name != "public.dd" {
		t.Fatalf("%+v %v", sup, err)
	}
}

func TestAFailedPrepareReportsWhatItMadeOnTheTarget(t *testing.T) {
	r, _, _, tg, _ := newRun()
	r.Tables = supportTables
	r.Structure = func(tb Table) ([]Stmt, error) { return []Stmt{{SQL: "CREATE TABLE " + tb.Name}}, nil }
	tg.failOn = "CREATE SUBSCRIPTION"
	d, _, _ := driverFor(r)
	var got error
	d.OnPrepareFailed = func(_ context.Context, _ int64, _ StepID, err error) { got = err }
	for _, st := range []StepID{StepPrepareRoles, StepPrepareSource, StepPreparePush} {
		if err := d.Do(context.Background(), st, TaskInput{TransferID: 7}); err != nil {
			break
		}
	}
	var le *PrepareLeftError
	if !errors.As(got, &le) || len(le.Left) == 0 {
		t.Fatalf("%v", got)
	}
}
