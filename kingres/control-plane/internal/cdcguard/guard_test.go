// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcguard

import (
	"strings"
	"testing"
)

func spec() Spec { return Spec{MirrorID: 7, ServiceRole: "kingresd", SelectTo: []string{"reader"}} }

func TestSetupAndTableSteps(t *testing.T) {
	setup, err := SetupSteps(spec())
	if err != nil {
		t.Fatal(err)
	}
	all := Statements(setup)
	for _, want := range []string{
		`CREATE ROLE "kingres_mirror_7" NOLOGIN`,
		`CREATE ROLE "kingres_mirror_apply_7" LOGIN`,
		`PASSWORD NULL`,
		`GRANT "kingres_mirror_apply_7" TO "kingresd"`,
		`CREATE SCHEMA IF NOT EXISTS "kingres_mirror" AUTHORIZATION "kingresd"`,
		`SECURITY INVOKER SET search_path = pg_catalog, pg_temp`,
		`ERRCODE = '42501'`,
	} {
		if !strings.Contains(all, want) {
			t.Errorf("setup lacks %q", want)
		}
	}
	if strings.Contains(strings.ToUpper(all), "SECURITY DEFINER") || strings.Contains(strings.ToUpper(all), "SUPERUSER ") && !strings.Contains(all, "NOSUPERUSER") {
		t.Error("the roles must not be superusers and the function not security definer")
	}
	steps, err := TableSteps(spec(), Table{Schema: "public", Name: "orders"}, KindDistributed)
	if err != nil {
		t.Fatal(err)
	}
	txt := Statements(steps)
	for _, want := range []string{
		`REVOKE ALL ON "public"."orders" FROM PUBLIC`,
		`REVOKE ALL ON "public"."orders" FROM "kingres_mirror_7"`,
		`GRANT SELECT, INSERT, UPDATE, DELETE, TRUNCATE ON "public"."orders" TO "kingres_mirror_apply_7"`,
		`GRANT SELECT ON "public"."orders" TO "reader"`,
		`CREATE TRIGGER "kingres_mirror_guard" BEFORE INSERT OR UPDATE OR DELETE ON "public"."orders" FOR EACH ROW EXECUTE FUNCTION "kingres_mirror".guard('kingres_mirror_apply_7')`,
		`CREATE TRIGGER "kingres_mirror_guard_truncate" BEFORE TRUNCATE ON "public"."orders" FOR EACH STATEMENT EXECUTE FUNCTION "kingres_mirror".guard('kingres_mirror_apply_7')`,
	} {
		if !strings.Contains(txt, want) {
			t.Errorf("table steps lack %q", want)
		}
	}
	// never ENABLE ALWAYS: the trigger must not fire in the replica role (a bucket move still moves rows)
	if strings.Contains(strings.ToUpper(txt), "ENABLE ALWAYS") || strings.Contains(strings.ToUpper(txt), "ENABLE REPLICA") {
		t.Error("the trigger must be of kind O")
	}
	// the router cannot drop a trigger of a distributed table, so no step of the preparation drops one; each trigger is made only if it is missing
	if strings.Contains(txt, "DROP TRIGGER") || strings.Count(txt, "IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_trigger") != 2 {
		t.Error("triggers must be made only when missing")
	}
	for _, st := range steps {
		if st.Kind == "trigger" && st.Scope != ScopeEachNode {
			t.Errorf("a trigger of a distributed table is made on every node: %s", st.Scope)
		}
	}
	// decision P25-16: a reference table has no trigger (the router refuses it), only the privileges
	ref, _ := TableSteps(spec(), Table{Schema: "public", Name: "refs"}, KindReference)
	if len(ref) == 0 {
		t.Fatal("a reference table has the privilege steps")
	}
	for _, st := range ref {
		if st.Kind == "trigger" {
			t.Errorf("a reference table has a trigger step: %s", st.Name)
		}
	}
	rel, _ := ReleaseSteps(spec(), Table{Schema: "public", Name: "refs"}, KindReference, "bob")
	for _, st := range rel {
		if st.Kind == "trigger" {
			t.Errorf("the release of a reference table has a trigger step")
		}
	}
}

func TestStepsRefuseBadNames(t *testing.T) {
	if _, err := TableSteps(spec(), Table{Schema: "public", Name: "x\x00y"}, KindLocal); err == nil {
		t.Error("NUL in a table name")
	}
	bad := spec()
	bad.ServiceRole = ""
	if _, err := SetupSteps(bad); err == nil {
		t.Error("empty service role")
	}
	bad = spec()
	bad.MirrorID = 0
	if _, err := SetupSteps(bad); err == nil {
		t.Error("mirror id 0")
	}
	// a hostile name is quoted, never spliced
	steps, err := TableSteps(spec(), Table{Schema: `p"; DROP TABLE x; --`, Name: "t"}, KindLocal)
	if err == nil && strings.Contains(Statements(steps), `p"; DROP`) {
		t.Error("a name broke out of its quotes")
	}
	rel, err := ReleaseSteps(spec(), Table{Schema: "public", Name: "orders"}, KindDistributed, "app")
	if err != nil || !strings.Contains(Statements(rel), `ALTER TABLE "public"."orders" OWNER TO "app"`) {
		t.Errorf("release: %v", err)
	}
	for _, st := range rel {
		if st.Kind == "trigger" && st.Scope != ScopeEachNode {
			t.Errorf("DROP TRIGGER of a distributed table runs on every node: %s", st.Scope)
		}
	}
	dr, _ := DropRoleSteps(spec())
	if !strings.Contains(Statements(dr), `DROP ROLE IF EXISTS "kingres_mirror_apply_7"`) {
		t.Error("drop roles")
	}
	if own, _ := OwnerSQL(spec(), Table{Schema: "public", Name: "orders"}); own != `ALTER TABLE "public"."orders" OWNER TO "kingres_mirror_7"` {
		t.Errorf("owner: %s", own)
	}
	if len(GuardFunctionDigest()) != 64 {
		t.Error("digest")
	}
}

func cleanObs() Obs {
	return Obs{
		Node: "n1", FuncExists: true, FuncOwner: "kingresd", FuncBodyDigest: GuardFunctionDigest(), FuncConfig: "{search_path=pg_catalog,pg_temp}",
		OwnerRoleExists: true, ApplyRoleExists: true, ApplyCanLogin: true, ApplyRoleMembers: []string{"kingresd"},
		Tables: []TableObs{{
			Table: Table{Schema: "public", Name: "orders"}, Exists: true, OID: 100, Owner: "kingres_mirror_7",
			ACL: []ACLEntry{{"kingres_mirror_apply_7", "SELECT"}, {"kingres_mirror_apply_7", "INSERT"}, {"kingres_mirror_apply_7", "UPDATE"},
				{"kingres_mirror_apply_7", "DELETE"}, {"kingres_mirror_apply_7", "TRUNCATE"}, {"reader", "SELECT"}},
			Triggers: []TriggerObs{
				{TriggerName, "O", rowTriggerType, "kingres_mirror.guard", "kingres_mirror_apply_7"},
				{TriggerName + "_truncate", "O", truncateTriggerType, "kingres_mirror.guard", "kingres_mirror_apply_7"},
			},
		}},
	}
}

func TestAudit(t *testing.T) {
	exp := Expected{MirrorID: 7, ServiceRole: "kingresd", TableOIDs: map[string]int64{"public.orders": 100}}
	if f := Audit(exp, cleanObs()); len(f) != 0 {
		t.Fatalf("a clean guard raised findings: %v", f)
	}
	mut := map[string]func(*Obs){
		FOIDChanged:         func(o *Obs) { o.Tables[0].OID = 101 },
		FTableMissing:       func(o *Obs) { o.Tables[0].Exists = false },
		FOwnerChanged:       func(o *Obs) { o.Tables[0].Owner = "someone" },
		FPublicPrivilege:    func(o *Obs) { o.Tables[0].ACL = append(o.Tables[0].ACL, ACLEntry{"", "INSERT"}) },
		FOwnerCanWrite:      func(o *Obs) { o.Tables[0].ACL = append(o.Tables[0].ACL, ACLEntry{"kingres_mirror_7", "UPDATE"}) },
		FOtherCanWrite:      func(o *Obs) { o.Tables[0].ACL = append(o.Tables[0].ACL, ACLEntry{"bob", "DELETE"}) },
		FApplierPrivilege:   func(o *Obs) { o.Tables[0].ACL = o.Tables[0].ACL[:3] },
		FTriggerMissing:     func(o *Obs) { o.Tables[0].Triggers = o.Tables[0].Triggers[:1] },
		FTriggerNotOrigin:   func(o *Obs) { o.Tables[0].Triggers[0].Enabled = "A" },
		FTriggerWrongShape:  func(o *Obs) { o.Tables[0].Triggers[0].Type = 7 },
		FTriggerWrongFunc:   func(o *Obs) { o.Tables[0].Triggers[1].Func = "public.noop" },
		FTriggerWrongArg:    func(o *Obs) { o.Tables[0].Triggers[0].Arg = "kingresd" },
		FFunctionMissing:    func(o *Obs) { o.FuncExists = false },
		FFunctionChanged:    func(o *Obs) { o.FuncBodyDigest = "00" },
		FFunctionOwner:      func(o *Obs) { o.FuncOwner = "evil" },
		FFunctionSettings:   func(o *Obs) { o.FuncSecDef = true },
		FOwnerRoleMember:    func(o *Obs) { o.OwnerRoleMembers = []string{"bob"} },
		FApplyRoleMember:    func(o *Obs) { o.ApplyRoleMembers = append(o.ApplyRoleMembers, "bob") },
		FWriteAllDataMember: func(o *Obs) { o.WriteAllDataMember = []string{"bob"} },
		FSetReplicationRole: func(o *Obs) { o.SetReplRoleGrantee = []string{""} },
		FApplierPassword:    func(o *Obs) { o.ApplyHasPassword = true },
		FApplierNoLogin:     func(o *Obs) { o.ApplyCanLogin = false },
		FApplierSuperuser:   func(o *Obs) { o.ApplyIsSuperuser = true },
		FRoleMissing:        func(o *Obs) { o.OwnerRoleExists = false },
	}
	for code, m := range mut {
		o := cleanObs()
		o.Tables = append([]TableObs(nil), o.Tables...)
		o.Tables[0].ACL = append([]ACLEntry(nil), o.Tables[0].ACL...)
		o.Tables[0].Triggers = append([]TriggerObs(nil), o.Tables[0].Triggers...)
		m(&o)
		found := false
		for _, f := range Audit(exp, o) {
			if f.Code == code {
				found = true
			}
			if f.Node != "n1" {
				t.Errorf("%s: finding without the node: %v", code, f)
			}
		}
		if !found {
			t.Errorf("%s: not raised", code)
		}
	}
	// the service role may be a member of the applier role and of pg_write_all_data without a finding
	o := cleanObs()
	o.WriteAllDataMember = []string{"kingresd"}
	if f := Audit(exp, o); len(f) != 0 {
		t.Errorf("service role flagged: %v", f)
	}
	// the result is stable
	o = cleanObs()
	o.Tables[0].Owner = "x"
	o.FuncOwner = "y"
	a, b := Audit(exp, o), Audit(exp, o)
	if len(a) != len(b) || a[0] != b[0] {
		t.Error("unstable order")
	}
}

// Decision P25-16: on a reference table no trigger is expected, and a write-capable grant is still found (the keeper turns it into an alert).
func TestAuditReferenceTable(t *testing.T) {
	exp := Expected{MirrorID: 7, ServiceRole: "kingresd", TableOIDs: map[string]int64{"public.orders": 100}}
	o := cleanObs()
	o.Tables = append([]TableObs(nil), o.Tables...)
	o.Tables[0].Table.Reference = true
	o.Tables[0].ACL = append([]ACLEntry(nil), o.Tables[0].ACL...)
	o.Tables[0].Triggers = nil
	if f := Audit(exp, o); len(f) != 0 {
		t.Fatalf("a reference table without a trigger raised findings: %v", f)
	}
	o.Tables[0].ACL = append(o.Tables[0].ACL, ACLEntry{"bob", "INSERT"})
	o.WriteAllDataMember = []string{"wad"}
	got := map[string]bool{}
	for _, f := range Audit(exp, o) {
		got[f.Code] = true
	}
	if !got[FOtherCanWrite] || !got[FWriteAllDataMember] || got[FTriggerMissing] {
		t.Errorf("findings %v", got)
	}
}

// Review rev25mir L2: the readers of a mirror in a schema that is not public get USAGE on the schema on every node.
func TestReadersGetUsageOnTheSchema(t *testing.T) {
	sp := spec()
	sp.SelectTo = []string{"alice"}
	steps, err := TableSteps(sp, Table{Schema: "sales", Name: "t"}, KindDistributed)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range steps {
		if strings.Contains(s.SQL, `GRANT USAGE ON SCHEMA "sales" TO "alice"`) && s.Scope == ScopeEachNode {
			found = true
		}
	}
	if !found {
		t.Fatal("no USAGE for the reader")
	}
}
