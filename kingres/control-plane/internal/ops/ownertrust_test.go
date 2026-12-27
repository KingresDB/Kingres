// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The tests of the list of trusted table owners (issue 57, ADR 0068).

func TestTrustRuleBySuperuserListedSwitchAndNobody(t *testing.T) {
	tr := ownerTrust{Group: "g1", byOID: map[uint32]string{16401: "wallet_migrator"}, names: map[string]bool{"wallet_migrator": true}}
	cases := []struct {
		name string
		t    ownerTrust
		w    ownerInfo
		by   string
	}{
		{"superuser", tr, ownerInfo{"postgres", true, 10}, "superuser"},
		{"listed by OID", tr, ownerInfo{"wallet_migrator", false, 16401}, "listed"},
		{"renamed role keeps its OID", tr, ownerInfo{"wallet_migrator_2", false, 16401}, "listed"},
		{"same name, another OID (dropped and made again)", tr, ownerInfo{"wallet_migrator", false, 16999}, ""},
		{"prefix of a listed name", tr, ownerInfo{"wallet_migrator_x", false, 16500}, ""},
		{"case differs", tr, ownerInfo{"Wallet_Migrator", false, 16501}, ""},
		{"not listed", tr, ownerInfo{"other", false, 16402}, ""},
		{"OID 0 never matches", tr, ownerInfo{"wallet_migrator", false, 0}, ""},
		{"the switch trusts every owner", ownerTrust{All: true}, ownerInfo{"other", false, 16402}, "switch"},
		{"the list wins over the switch in the report", ownerTrust{All: true, byOID: tr.byOID, names: tr.names}, ownerInfo{"wallet_migrator", false, 16401}, "listed"},
		{"empty rule trusts nobody", ownerTrust{}, ownerInfo{"other", false, 16402}, ""},
	}
	for _, c := range cases {
		if got := c.t.by(c.w); got != c.by {
			t.Errorf("%s: by = %q, want %q", c.name, got, c.by)
		}
	}
	// a role with a trusted member is not trusted for that reason: the rule looks at the owner only
	if tr.by(ownerInfo{"member_of_wallet_migrator", false, 16777}) != "" {
		t.Error("a member of a listed role is not listed")
	}
	if !tr.changed(ownerInfo{"wallet_migrator", false, 16999}) || tr.changed(ownerInfo{"other", false, 16402}) {
		t.Error("changed is a name on the list with another identity")
	}
	if got := tr.ownerBlockerCode(ownerInfo{"wallet_migrator", false, 16999}); got != "trusted_owner_changed" {
		t.Errorf("blocker code %q", got)
	}
	if got := tr.ownerBlockerCode(ownerInfo{"other", false, 16402}); got != "owner_not_trusted" {
		t.Errorf("blocker code %q", got)
	}
}

func TestTrustTextsSayWhatToDo(t *testing.T) {
	none := ownerTrust{}
	txt := none.ownerNotTrustedText(ownerInfo{"app_owner", false, 1})
	for _, want := range []string{`"app_owner"`, "list of trusted owners", "analytics.trustedOwners", "service role"} {
		if !strings.Contains(txt, want) {
			t.Errorf("text lacks %q: %s", want, txt)
		}
	}
	ch := ownerTrust{names: map[string]bool{"app_owner": true}}.ownerNotTrustedText(ownerInfo{"app_owner", false, 2})
	if !strings.Contains(ch, "not the role that was listed") || !strings.Contains(ch, "add it again") {
		t.Errorf("the changed text: %s", ch)
	}
}

func TestEntriesRoundTripAndCorruptValueTrustsNobody(t *testing.T) {
	es := []trustedEntry{{Name: "b", OIDs: map[string]uint32{"g1": 5}}, {Name: "a", OIDs: map[string]uint32{}}}
	got := decodeEntries(encodeEntries(es))
	if len(got) != 2 || got[0].Name != "a" || got[1].OIDs["g1"] != 5 {
		t.Errorf("round trip: %+v", got)
	}
	for _, bad := range []string{"", "not json", `{"a":1}`, `[1,2]`} {
		if g := decodeEntries([]byte(bad)); len(g) != 0 {
			t.Errorf("%q gives %+v", bad, g)
		}
	}
	if string(encodeEntries(nil)) != "[]" {
		t.Error("an empty list is []")
	}
}

// --------------------------------------------------------------- PostgreSQL

func trustSetup(t *testing.T, c *pgx.Conn) {
	t.Helper()
	if _, err := sysdb.Migrate(context.Background(), c); err != nil {
		t.Fatal(err)
	}
}

func trustUpdate(o *Ops, u api.TrustedOwnersUpdate) (map[string]any, error) {
	ctx, notes := WithAuditNotes(context.Background())
	_, err := o.UpdateClusterSettings(ctx, "admin", api.ClusterSettingsUpdateRequest{Analytics: &api.AnalyticsSettingsUpdate{TrustedOwners: &u}})
	return notes.Details(), err
}

func listJSON(t *testing.T, c *pgx.Conn) string {
	t.Helper()
	return scalar(t, c, `SELECT value FROM kingres_cp.cluster_setting WHERE key = 'analytics.trustedOwners'`)
}

func trustedNames(t *testing.T, o *Ops) []string {
	t.Helper()
	names, _, err := o.TrustedOwnersView(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func errFields(err error) map[string]string {
	out := map[string]string{}
	for _, f := range problemFields(err) {
		out[f.Field] = f.Code
	}
	return out
}

func TestIntegrationTheListIsEmptyByDefaultAndTrustsNobody(t *testing.T) {
	o, c, _, _ := policyOps(t)
	trustSetup(t, c)
	execAll(t, c, `CREATE ROLE wallet_migrator LOGIN`, `ALTER TABLE public.ev OWNER TO wallet_migrator`)
	if n := trustedNames(t, o); len(n) != 0 {
		t.Fatalf("the list is empty by default: %v", n)
	}
	tr, err := o.ownerTrust(context.Background())
	if err != nil || tr.All || len(tr.byOID) != 0 {
		t.Fatalf("%+v %v", tr, err)
	}
	_, err = o.PutPartitionPolicy(context.Background(), "admin", "postgres", "public", "ev", dailyPolicy())
	wantCode(t, err, problem.PartitionPolicyConflict)
}

func TestIntegrationAListedOwnerIsTrustedAndAnUnlistedOneIsStillRefused(t *testing.T) {
	o, c, _, _ := policyOps(t)
	ctx := context.Background()
	trustSetup(t, c)
	execAll(t, c, `CREATE ROLE wallet_migrator LOGIN`, `CREATE ROLE other_owner LOGIN`, `ALTER TABLE public.ev OWNER TO wallet_migrator`)
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.PutPartitionPolicy(ctx, "admin", "postgres", "public", "ev", dailyPolicy()); err != nil {
		t.Fatalf("a listed owner: %v", err)
	}
	pol, err := o.GetPartitionPolicy(ctx, "postgres", "public", "ev")
	if err != nil || pol.OwnerTrusted == nil || !*pol.OwnerTrusted || pol.OwnerTrustedBy == nil || *pol.OwnerTrustedBy != "listed" {
		t.Fatalf("the policy says who trusts the owner: %+v %v", pol, err)
	}
	now := time.Now()
	if _, err := o.PrepareMaintain(ctx, "admin", "postgres", "public", "ev", &now, "manual"); err != nil {
		t.Fatalf("a run for a listed owner: %v", err)
	}
	// another role that is not listed is still refused, with the new text
	execAll(t, c, `ALTER TABLE public.ev OWNER TO other_owner`)
	_, err = o.PrepareMaintain(ctx, "admin", "postgres", "public", "ev", &now, "manual")
	if p := wantCode(t, err, problem.PartitionPolicyConflict); !strings.Contains(p.Detail, `"other_owner"`) || !strings.Contains(p.Detail, "analytics.trustedOwners") {
		t.Errorf("the refusal: %s", p.Detail)
	}
	_, err = o.PutPartitionPolicy(ctx, "admin", "postgres", "public", "ev", dailyPolicy())
	wantCode(t, err, problem.PartitionPolicyConflict)
	// the scheduler is blocked the same way
	_, err = o.PrepareMaintain(ctx, "admin", "postgres", "public", "ev", &now, "schedule")
	if _, ok := err.(*partsched.BlockedError); !ok {
		t.Errorf("the scheduler is blocked: %T %v", err, err)
	}
}

// The security case: a role that is dropped and made again under the same name is NOT trusted, and a renamed role still is.
func TestIntegrationADroppedAndRecreatedRoleWithTheSameNameIsNotTrusted(t *testing.T) {
	o, c, _, _ := policyOps(t)
	ctx := context.Background()
	trustSetup(t, c)
	execAll(t, c, `CREATE ROLE wallet_migrator LOGIN`, `ALTER TABLE public.ev OWNER TO wallet_migrator`)
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.PutPartitionPolicy(ctx, "admin", "postgres", "public", "ev", dailyPolicy()); err != nil {
		t.Fatal(err)
	}
	execAll(t, c, `ALTER TABLE public.ev OWNER TO CURRENT_USER`, `DROP ROLE wallet_migrator`, `CREATE ROLE wallet_migrator LOGIN`, `ALTER TABLE public.ev OWNER TO wallet_migrator`)
	now := time.Now()
	_, err := o.PrepareMaintain(ctx, "admin", "postgres", "public", "ev", &now, "manual")
	if p := wantCode(t, err, problem.PartitionPolicyConflict); !strings.Contains(p.Detail, "not the role that was listed") {
		t.Errorf("the run is refused for the changed identity: %s", p.Detail)
	}
	_, err = o.PutPartitionPolicy(ctx, "admin", "postgres", "public", "ev", dailyPolicy())
	wantCode(t, err, problem.PartitionPolicyConflict)
	pol, err := o.GetPartitionPolicy(ctx, "postgres", "public", "ev")
	if err != nil || pol.OwnerTrusted == nil || *pol.OwnerTrusted || pol.OwnerTrustedBy != nil {
		t.Fatalf("the policy reads as not trusted: %+v %v", pol, err)
	}
	_, infos, err := o.TrustedOwnersView(ctx)
	if err != nil || len(infos) != 1 || infos[0].Identity != "changed" {
		t.Fatalf("the list shows the identity as changed: %+v %v", infos, err)
	}
	// the conversion of a table of that role: the blocker has its own code and names the role
	execAll(t, c, `CREATE TABLE public.plain_t (id int)`, `ALTER TABLE public.plain_t OWNER TO wallet_migrator`)
	prev, err := o.PreviewSetStorage(ctx, "admin", "postgres", "public", "plain_t", "", api.TableStorageRequest{AccessMethod: "columnar"})
	if err != nil || prev.WillConvert {
		t.Fatalf("%+v %v", prev, err)
	}
	found := false
	for _, b := range prev.Blockers {
		if b.Code == "trusted_owner_changed" && b.Owner == "wallet_migrator" {
			found = true
		}
	}
	if !found {
		t.Errorf("blockers %+v", prev.Blockers)
	}
	// removing the entry and adding it again binds the new role: that is the decision about the new role
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Remove: []string{"wallet_migrator"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.PutPartitionPolicy(ctx, "admin", "postgres", "public", "ev", dailyPolicy()); err != nil {
		t.Fatalf("the new role after an explicit add: %v", err)
	}
}

func TestIntegrationARenamedRoleStaysTrustedUnderItsNewName(t *testing.T) {
	o, c, _, _ := policyOps(t)
	ctx := context.Background()
	trustSetup(t, c)
	execAll(t, c, `CREATE ROLE wallet_migrator LOGIN`, `ALTER TABLE public.ev OWNER TO wallet_migrator`)
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}}); err != nil {
		t.Fatal(err)
	}
	execAll(t, c, `ALTER ROLE wallet_migrator RENAME TO wallet_owner`)
	if _, err := o.PutPartitionPolicy(ctx, "admin", "postgres", "public", "ev", dailyPolicy()); err != nil {
		t.Fatalf("a renamed role keeps its identity: %v", err)
	}
	_, infos, _ := o.TrustedOwnersView(ctx)
	if len(infos) != 1 || infos[0].Identity != "renamed" || !infos[0].Exists {
		t.Errorf("shown as renamed: %+v", infos)
	}
	// a new role that takes the old name is not the listed role
	execAll(t, c, `CREATE ROLE wallet_migrator LOGIN`, `CREATE TABLE public.plain_t (id int)`, `ALTER TABLE public.plain_t OWNER TO wallet_migrator`)
	prev, err := o.PreviewSetStorage(ctx, "admin", "postgres", "public", "plain_t", "", api.TableStorageRequest{AccessMethod: "columnar"})
	if err != nil || prev.OwnerTrusted == nil || *prev.OwnerTrusted {
		t.Fatalf("a new role under the old name: %+v %v", prev, err)
	}
}

func TestIntegrationAGroupWithoutARecordedOIDTrustsNothing(t *testing.T) {
	o, c, _, _ := policyOps(t)
	ctx := context.Background()
	trustSetup(t, c)
	execAll(t, c, `CREATE ROLE wallet_migrator LOGIN`, `ALTER TABLE public.ev OWNER TO wallet_migrator`)
	// an entry whose only recorded group is another group: this instance's group has no OID, so the role is trusted nowhere here
	execAll(t, c, `INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ('analytics.trustedOwners', '[{"name":"wallet_migrator","oids":{"g99":12345}}]'::jsonb)`)
	_, err := o.PutPartitionPolicy(ctx, "admin", "postgres", "public", "ev", dailyPolicy())
	wantCode(t, err, problem.PartitionPolicyConflict)
	_, infos, _ := o.TrustedOwnersView(ctx)
	if len(infos) != 1 || infos[0].Identity != "pending" {
		t.Errorf("shown as pending: %+v", infos)
	}
	// the job of the leader does NOT record the OID of the group that has none (a role of the same name there may be another role): it raises a warning
	before := listJSON(t, c)
	sink := &trustAlerts{open: map[partsched.OpenAlert]string{}}
	if err := o.CheckTrustedOwnerAlerts(ctx, sink); err != nil {
		t.Fatal(err)
	}
	if listJSON(t, c) != before {
		t.Fatalf("the job changed the list: %s", listJSON(t, c))
	}
	if sink.keys() != "trustedOwnerMissing role:wallet_migrator [warning]" {
		t.Errorf("a pending group is reported: %q", sink.keys())
	}
	_, err = o.PutPartitionPolicy(ctx, "admin", "postgres", "public", "ev", dailyPolicy())
	wantCode(t, err, problem.PartitionPolicyConflict)
	// an explicit add by an administrator binds the role (it is read and checked on every server) and the alert clears
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.PutPartitionPolicy(ctx, "admin", "postgres", "public", "ev", dailyPolicy()); err != nil {
		t.Fatalf("after the explicit add: %v", err)
	}
	if err := o.CheckTrustedOwnerAlerts(ctx, sink); err != nil || sink.keys() != "" {
		t.Errorf("the alert clears: %v %q", err, sink.keys())
	}
}

func TestIntegrationTheValidationOfTheList(t *testing.T) {
	o, c, _, _ := policyOps(t)
	trustSetup(t, c)
	execAll(t, c, `CREATE ROLE good_login LOGIN`, `CREATE ROLE a_group NOLOGIN`, `CREATE ROLE kingres_ops NOLOGIN`, `CREATE ROLE su_role LOGIN SUPERUSER`)
	bad := func(u api.TrustedOwnersUpdate, field, code string) {
		t.Helper()
		_, err := trustUpdate(o, u)
		wantCode(t, err, problem.ValidationFailed)
		if got := errFields(err)[field]; got != code {
			t.Errorf("%v: field %s has code %q, want %q (%v)", u, field, got, code, errFields(err))
		}
	}
	bad(api.TrustedOwnersUpdate{Add: []string{"no_such_role"}}, "/analytics/trustedOwners/add/0", "not_found")
	bad(api.TrustedOwnersUpdate{Add: []string{"su_role"}}, "/analytics/trustedOwners/add/0", "already_trusted")
	bad(api.TrustedOwnersUpdate{Add: []string{"good_login", "kingres_ops"}}, "/analytics/trustedOwners/add/1", "group_role")
	bad(api.TrustedOwnersUpdate{Add: []string{"a_group"}}, "/analytics/trustedOwners/add/0", "group_role")
	bad(api.TrustedOwnersUpdate{Add: []string{""}}, "/analytics/trustedOwners/add/0", "pattern")
	bad(api.TrustedOwnersUpdate{Add: []string{"good_login"}, Remove: []string{"good_login"}}, "/analytics/trustedOwners/add/0", "conflict")
	bad(api.TrustedOwnersUpdate{}, "/analytics/trustedOwners", "required")
	if n := trustedNames(t, o); len(n) != 0 {
		t.Fatalf("a refused change changes nothing: %v", n)
	}
	// the group role with the confirmation, a duplicate in the request, and the removal of a name that is not there
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"a_group", "good_login", "good_login"}, Remove: []string{"never_listed"}, AllowGroupRole: true}); err != nil {
		t.Fatal(err)
	}
	if n := trustedNames(t, o); fmt.Sprint(n) != "[a_group good_login]" {
		t.Fatalf("sorted, without duplicates: %v", n)
	}
	// the switch alone and the list alone
	_, err := o.UpdateClusterSettings(context.Background(), "admin", api.ClusterSettingsUpdateRequest{Analytics: &api.AnalyticsSettingsUpdate{}})
	wantCode(t, err, problem.ValidationFailed)
}

func TestIntegrationTheListHasAtMostSixtyFourEntries(t *testing.T) {
	o, c, _, _ := policyOps(t)
	trustSetup(t, c)
	var names []string
	for i := 0; i < maxTrustedOwners+1; i++ {
		n := fmt.Sprintf("owner_%02d", i)
		execAll(t, c, `CREATE ROLE `+n+` LOGIN`)
		names = append(names, n)
	}
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: names[:maxTrustedOwners]}); err != nil {
		t.Fatal(err)
	}
	_, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: names[maxTrustedOwners:]})
	wantCode(t, err, problem.ValidationFailed)
	if got := errFields(err)["/analytics/trustedOwners/add"]; got != "too_many" {
		t.Errorf("too_many: %v", errFields(err))
	}
	if n := trustedNames(t, o); len(n) != maxTrustedOwners {
		t.Errorf("%d entries", len(n))
	}
}

func TestIntegrationEveryChangeIsAuditedWithTheOldAndTheNewList(t *testing.T) {
	o, c, _, _ := policyOps(t)
	ctx := context.Background()
	trustSetup(t, c)
	execAll(t, c, `CREATE ROLE a1 LOGIN`, `CREATE ROLE b1 LOGIN`)
	list := func(d map[string]any) map[string]any {
		t.Helper()
		a, _ := d["analytics"].(map[string]any)
		l, _ := a["trustedOwners"].(map[string]any)
		if l == nil {
			t.Fatalf("no analytics.trustedOwners in %v", d)
		}
		return l
	}
	d, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"b1", "a1"}})
	if err != nil {
		t.Fatal(err)
	}
	l := list(d)
	if fmt.Sprint(l["added"]) != "[a1 b1]" || fmt.Sprint(l["removed"]) != "[]" || fmt.Sprint(l["before"]) != "[]" || fmt.Sprint(l["after"]) != "[a1 b1]" || l["switchOn"] != false {
		t.Errorf("add: %v", l)
	}
	d, err = trustUpdate(o, api.TrustedOwnersUpdate{Remove: []string{"a1"}})
	if err != nil {
		t.Fatal(err)
	}
	l = list(d)
	if fmt.Sprint(l["removed"]) != "[a1]" || fmt.Sprint(l["before"]) != "[a1 b1]" || fmt.Sprint(l["after"]) != "[b1]" {
		t.Errorf("remove: %v", l)
	}
	// a call that changes nothing is audited too, with empty added and removed
	d, err = trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"b1"}})
	if err != nil {
		t.Fatal(err)
	}
	l = list(d)
	if fmt.Sprint(l["added"]) != "[]" || fmt.Sprint(l["removed"]) != "[]" || fmt.Sprint(l["after"]) != "[b1]" {
		t.Errorf("no-op: %v", l)
	}
	// the switch gets its old and new value, and the list change says whether the switch is on
	on := true
	ctxN, notes := WithAuditNotes(ctx)
	if _, err := o.UpdateClusterSettings(ctxN, "admin", api.ClusterSettingsUpdateRequest{Analytics: &api.AnalyticsSettingsUpdate{AllowNonSuperuserOwners: &on, TrustedOwners: &api.TrustedOwnersUpdate{Add: []string{"a1"}}}}); err != nil {
		t.Fatal(err)
	}
	a := notes.Details()["analytics"].(map[string]any)
	sw := a["allowNonSuperuserOwners"].(map[string]any)
	if sw["before"] != false || sw["after"] != true {
		t.Errorf("switch: %v", sw)
	}
	if l := a["trustedOwners"].(map[string]any); l["switchOn"] != true {
		t.Errorf("switchOn: %v", l)
	}
	off := false
	ctxN, notes = WithAuditNotes(ctx)
	if _, err := o.UpdateClusterSettings(ctxN, "admin", api.ClusterSettingsUpdateRequest{Analytics: &api.AnalyticsSettingsUpdate{AllowNonSuperuserOwners: &off}}); err != nil {
		t.Fatal(err)
	}
	sw = notes.Details()["analytics"].(map[string]any)["allowNonSuperuserOwners"].(map[string]any)
	if sw["before"] != true || sw["after"] != false {
		t.Errorf("switch off: %v", sw)
	}
	// a refused call records nothing (the handler records the names that were asked for)
	d, err = trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"no_such"}})
	wantCode(t, err, problem.ValidationFailed)
	if len(d) != 0 {
		t.Errorf("a refused call noted %v", d)
	}
}

// The rule is read at the start of each call: a removal takes effect at the next call and a run is refused then (T57-3, the part that does not need a cluster).
func TestIntegrationARemovalTakesEffectAtTheNextCall(t *testing.T) {
	o, c, _, _ := policyOps(t)
	ctx := context.Background()
	trustSetup(t, c)
	execAll(t, c, `CREATE ROLE wallet_migrator LOGIN`, `ALTER TABLE public.ev OWNER TO wallet_migrator`)
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.PutPartitionPolicy(ctx, "admin", "postgres", "public", "ev", dailyPolicy()); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, err := o.PrepareMaintain(ctx, "admin", "postgres", "public", "ev", &now, "manual"); err != nil {
		t.Fatal(err)
	}
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Remove: []string{"wallet_migrator"}}); err != nil {
		t.Fatal(err)
	}
	_, err := o.PrepareMaintain(ctx, "admin", "postgres", "public", "ev", &now, "manual")
	wantCode(t, err, problem.PartitionPolicyConflict)
}

// Every owner the run touches: a partition that another role owns is checked too (F9 of the design).
func TestIntegrationAPartitionOfAnUntrustedOwnerUnderATrustedParentIsRefused(t *testing.T) {
	o, c, _, _ := policyOps(t)
	ctx := context.Background()
	trustSetup(t, c)
	execAll(t, c, `CREATE ROLE wallet_migrator LOGIN`, `CREATE ROLE stranger LOGIN`, `ALTER TABLE public.ev OWNER TO wallet_migrator`, `ALTER TABLE public.ev_old OWNER TO stranger`)
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.PutPartitionPolicy(ctx, "admin", "postgres", "public", "ev", dailyPolicy()); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	_, err := o.PrepareMaintain(ctx, "admin", "postgres", "public", "ev", &now, "manual")
	if p := wantCode(t, err, problem.PartitionPolicyConflict); !strings.Contains(p.Detail, "partition public.ev_old") || !strings.Contains(p.Detail, `"stranger"`) {
		t.Errorf("the refusal names the partition and its owner: %s", p.Detail)
	}
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"stranger"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.PrepareMaintain(ctx, "admin", "postgres", "public", "ev", &now, "manual"); err != nil {
		t.Fatalf("both owners are listed: %v", err)
	}
}

// A role that is dropped through the control plane leaves the list first, as its own audited step.
func TestIntegrationDroppingAListedRoleRemovesItFromTheListFirst(t *testing.T) {
	o, c, _, _ := policyOps(t)
	ctx := context.Background()
	trustSetup(t, c)
	execAll(t, c, `CREATE ROLE wallet_migrator LOGIN`, `CREATE ROLE keep_me LOGIN`)
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator", "keep_me"}}); err != nil {
		t.Fatal(err)
	}
	ctxN, notes := WithAuditNotes(ctx)
	if err := o.dropTrustedEntryFirst(ctxN, "wallet_migrator"); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(notes.Details()["trustedOwnerRemoved"]) != "[wallet_migrator]" {
		t.Errorf("audit: %v", notes.Details())
	}
	if n := trustedNames(t, o); fmt.Sprint(n) != "[keep_me]" {
		t.Errorf("list %v", n)
	}
	// a role that is not listed leaves nothing in the audit
	ctxN, notes = WithAuditNotes(ctx)
	if err := o.dropTrustedEntryFirst(ctxN, "nobody"); err != nil || len(notes.Details()) != 0 {
		t.Errorf("%v %v", err, notes.Details())
	}
	// a role that was renamed is found by its identity, not only by name
	execAll(t, c, `ALTER ROLE keep_me RENAME TO keep_me_2`)
	if err := o.dropTrustedEntryFirst(ctx, "keep_me_2"); err != nil {
		t.Fatal(err)
	}
	if n := trustedNames(t, o); len(n) != 0 {
		t.Errorf("list %v", n)
	}
}

// Two administrators who add different names, on a cluster where the key does not exist yet, both succeed (T57-2b).
func TestIntegrationTwoConcurrentAddsBothSucceed(t *testing.T) {
	o, c, _, _ := policyOps(t)
	trustSetup(t, c)
	execAll(t, c, `CREATE ROLE r1 LOGIN`, `CREATE ROLE r2 LOGIN`, `CREATE ROLE r3 LOGIN`, `CREATE ROLE r4 LOGIN`)
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i, n := range []string{"r1", "r2", "r3", "r4"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{n}})
		}()
	}
	wg.Wait()
	for _, e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	if n := trustedNames(t, o); fmt.Sprint(n) != "[r1 r2 r3 r4]" {
		t.Errorf("no change was lost: %v", n)
	}
}

type trustAlerts struct {
	open map[partsched.OpenAlert]string
}

func (s *trustAlerts) Open(_ context.Context, kinds []string) ([]partsched.OpenAlert, error) {
	var out []partsched.OpenAlert
	for k := range s.open {
		for _, x := range kinds {
			if k.Kind == x {
				out = append(out, k)
			}
		}
	}
	return out, nil
}
func (s *trustAlerts) Raise(_ context.Context, kind, severity, subject, message string) error {
	s.open[partsched.OpenAlert{Kind: kind, Subject: subject}] = severity + ": " + message
	return nil
}
func (s *trustAlerts) Clear(_ context.Context, kind, subject string) error {
	delete(s.open, partsched.OpenAlert{Kind: kind, Subject: subject})
	return nil
}
func (s *trustAlerts) keys() string {
	var k []string
	for a, m := range s.open {
		k = append(k, a.Kind+" "+a.Subject+" ["+strings.SplitN(m, ":", 2)[0]+"]")
	}
	sort.Strings(k)
	return strings.Join(k, "\n")
}

func TestIntegrationTheAlertIsCriticalForAChangedIdentityAndClearsWithTheEntry(t *testing.T) {
	o, c, _, _ := policyOps(t)
	ctx := context.Background()
	trustSetup(t, c)
	execAll(t, c, `CREATE ROLE wallet_migrator LOGIN`)
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}}); err != nil {
		t.Fatal(err)
	}
	sink := &trustAlerts{open: map[partsched.OpenAlert]string{}}
	if err := o.CheckTrustedOwnerAlerts(ctx, sink); err != nil || sink.keys() != "" {
		t.Fatalf("a healthy list raises nothing: %v %q", err, sink.keys())
	}
	execAll(t, c, `DROP ROLE wallet_migrator`)
	if err := o.CheckTrustedOwnerAlerts(ctx, sink); err != nil || sink.keys() != "trustedOwnerMissing role:wallet_migrator [critical]" {
		t.Fatalf("a missing role: %v %q", err, sink.keys())
	}
	execAll(t, c, `CREATE ROLE wallet_migrator LOGIN`)
	if err := o.CheckTrustedOwnerAlerts(ctx, sink); err != nil || sink.keys() != "trustedOwnerMissing role:wallet_migrator [critical]" {
		t.Fatalf("a role made again is still not the listed one: %v %q", err, sink.keys())
	}
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Remove: []string{"wallet_migrator"}}); err != nil {
		t.Fatal(err)
	}
	if err := o.CheckTrustedOwnerAlerts(ctx, sink); err != nil || sink.keys() != "" {
		t.Fatalf("removing the entry clears it: %v %q", err, sink.keys())
	}
}

func TestIntegrationTheViewListsMembersAndLogin(t *testing.T) {
	o, c, _, _ := policyOps(t)
	ctx := context.Background()
	trustSetup(t, c)
	execAll(t, c, `CREATE ROLE wallet_migrator LOGIN`, `CREATE ROLE alice LOGIN`, `GRANT wallet_migrator TO alice`)
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}}); err != nil {
		t.Fatal(err)
	}
	_, infos, err := o.TrustedOwnersView(ctx)
	if err != nil || len(infos) != 1 {
		t.Fatalf("%v %+v", err, infos)
	}
	in := infos[0]
	if in.Name != "wallet_migrator" || !in.Exists || !in.CanLogin || in.Identity != "ok" || fmt.Sprint(in.Members) != "[alice]" {
		t.Errorf("%+v", in)
	}
}

// The storage preview says who trusts the owner and names the owner in the blocker, so that the console can offer to list it.
func TestIntegrationThePreviewNamesTheOwnerAndWhoTrustsIt(t *testing.T) {
	o, c := storageOps(t)
	ctx := context.Background()
	trustSetup(t, c)
	execAll(t, c, `CREATE ROLE wallet_migrator LOGIN`, `CREATE TABLE public.plain_t (id int)`, `ALTER TABLE public.plain_t OWNER TO wallet_migrator`)
	req := api.TableStorageRequest{AccessMethod: "columnar"}
	prev, err := o.PreviewSetStorage(ctx, "admin", "postgres", "public", "plain_t", "", req)
	if err != nil || prev.OwnerTrustedBy != nil {
		t.Fatalf("%+v %v", prev, err)
	}
	if len(prev.Blockers) == 0 || prev.Blockers[0].Code != "owner_not_trusted" || prev.Blockers[0].Owner != "wallet_migrator" {
		t.Fatalf("blockers %+v", prev.Blockers)
	}
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}}); err != nil {
		t.Fatal(err)
	}
	prev, err = o.PreviewSetStorage(ctx, "admin", "postgres", "public", "plain_t", "", req)
	if err != nil || prev.OwnerTrustedBy == nil || *prev.OwnerTrustedBy != "listed" {
		t.Fatalf("%+v %v", prev, err)
	}
	for _, b := range prev.Blockers {
		if strings.HasPrefix(b.Code, "owner_") || b.Code == "trusted_owner_changed" {
			t.Errorf("a listed owner is not a blocker: %+v", b)
		}
	}
}

// --------------------------------------------------------------- the other servers (the review of the first commit)

type trustFan struct{ servers []string }

func (f trustFan) Others(context.Context) ([]OtherServer, error) {
	var out []OtherServer
	for _, s := range f.servers {
		out = append(out, OtherServer{ID: s})
	}
	return out, nil
}
func (trustFan) Apply(context.Context, string, string, any) error    { return nil }
func (trustFan) Register(context.Context, string, OtherServer) error { return nil }

// trustRemote answers the reads of the other servers: no sharding catalogue (the group is the server) and the roles that the test sets per server.
type trustRemote struct {
	mu    sync.Mutex
	roles map[string][][]any // server -> rows of (name, oid, superuser, can login); nil: the server cannot be read
}

func (f *trustRemote) Query(_ context.Context, server, _ string, sql string) ([][]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rows, ok := f.roles[server]
	if !ok {
		return nil, fmt.Errorf("server %s cannot be reached", server)
	}
	if strings.Contains(sql, "to_regclass") {
		return [][]any{{false}}, nil
	}
	var out [][]any
	for _, r := range rows {
		if strings.Contains(sql, "'"+r[0].(string)+"'") {
			if len(r) == 4 { // the attributes as the server reads them, from the flags of the row
				r = append(append([]any{}, r...), fmt.Sprintf("login=%v;superuser=%v;createrole=false;createdb=false;replication=false;bypassrls=false;memberof=;members=", r[3], r[2]))
			}
			out = append(out, r)
		}
	}
	return out, nil
}

func TestIntegrationAnAddChecksTheRoleOfEveryServer(t *testing.T) {
	o, c, _, _ := policyOps(t)
	trustSetup(t, c)
	execAll(t, c, `CREATE ROLE wallet_migrator LOGIN`)
	fr := &trustRemote{roles: map[string][][]any{"s2": {{"wallet_migrator", int64(900), true, true}}}}
	o.Fanout, o.Remote = trustFan{[]string{"s2"}}, fr
	// the role of that name on the other server is a superuser: refused, nothing is bound
	_, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}})
	wantCode(t, err, problem.ValidationFailed)
	if errFields(err)["/analytics/trustedOwners/add/0"] != "already_trusted" {
		t.Errorf("a superuser on another server: %v", errFields(err))
	}
	// a role that cannot log in on the other server: a group, needs the confirmation
	fr.roles["s2"] = [][]any{{"wallet_migrator", int64(900), false, false}}
	_, err = trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}})
	wantCode(t, err, problem.ValidationFailed)
	if errFields(err)["/analytics/trustedOwners/add/0"] != "group_role" {
		t.Errorf("a group on another server: %v", errFields(err))
	}
	if n := trustedNames(t, o); len(n) != 0 {
		t.Fatalf("a refused add binds nothing: %v", n)
	}
	// the same role on both: bound on both groups
	fr.roles["s2"] = [][]any{{"wallet_migrator", int64(900), false, true}}
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}}); err != nil {
		t.Fatal(err)
	}
	var es []trustedEntry
	if err := json.Unmarshal([]byte(listJSON(t, c)), &es); err != nil || len(es) != 1 || es[0].OIDs["s:s2"] != 900 || len(es[0].OIDs) != 2 {
		t.Errorf("bound on both groups: %+v %v", es, err)
	}
}

// The attack of the review: a server that could not be read when the role was listed, and a role of the same name made there later by someone with CREATEROLE. The job must
// not bind it, and the list must not change by itself.
func TestIntegrationAPendingGroupIsNeverFilledByName(t *testing.T) {
	o, c, _, _ := policyOps(t)
	ctx := context.Background()
	trustSetup(t, c)
	execAll(t, c, `CREATE ROLE wallet_migrator LOGIN`)
	fr := &trustRemote{roles: map[string][][]any{}} // s2 cannot be read
	o.Fanout, o.Remote = trustFan{[]string{"s2"}}, fr
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}}); err != nil {
		t.Fatal(err)
	}
	before := listJSON(t, c)
	fr.mu.Lock()
	fr.roles["s2"] = [][]any{{"wallet_migrator", int64(777), false, true}} // the attacker's role
	fr.mu.Unlock()
	sink := &trustAlerts{open: map[partsched.OpenAlert]string{}}
	for i := 0; i < 2; i++ {
		if err := o.CheckTrustedOwnerAlerts(ctx, sink); err != nil {
			t.Fatal(err)
		}
	}
	if listJSON(t, c) != before {
		t.Fatalf("the job changed the list:\n%s\n%s", before, listJSON(t, c))
	}
	if sink.keys() != "trustedOwnerMissing role:wallet_migrator [warning]" {
		t.Errorf("a pending group raises an alert: %q", sink.keys())
	}
	// a rebuilt group whose recorded role is gone is critical
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}}); err != nil {
		t.Fatal(err) // the explicit add reads and checks the role on s2, and binds it
	}
	fr.mu.Lock()
	fr.roles["s2"] = [][]any{{"wallet_migrator", int64(778), false, true}} // dropped and made again
	fr.mu.Unlock()
	if err := o.CheckTrustedOwnerAlerts(ctx, sink); err != nil || sink.keys() != "trustedOwnerMissing role:wallet_migrator [critical]" {
		t.Errorf("a changed identity on another server is critical: %v %q", err, sink.keys())
	}
}

// A removal from the list, or an ALTER OWNER, after the task was prepared is honoured when the run begins (M2 of the review).
func TestIntegrationARunThatWasPreparedIsCheckedAgainWhenItBegins(t *testing.T) {
	for _, how := range []string{"removal", "alter owner"} {
		t.Run(how, func(t *testing.T) {
			o, c, _, _ := policyOps(t)
			ctx := context.Background()
			trustSetup(t, c)
			execAll(t, c, `CREATE ROLE wallet_migrator LOGIN`, `CREATE ROLE stranger LOGIN`, `ALTER TABLE public.ev OWNER TO wallet_migrator`, `ALTER TABLE public.ev_old OWNER TO wallet_migrator`, `ALTER TABLE public.ev_yesterday OWNER TO wallet_migrator`)
			if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}}); err != nil {
				t.Fatal(err)
			}
			if _, err := o.PutPartitionPolicy(ctx, "admin", "postgres", "public", "ev", dailyPolicy()); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			in, err := o.PrepareMaintain(ctx, "admin", "postgres", "public", "ev", &now, "manual")
			if err != nil {
				t.Fatal(err)
			}
			if how == "removal" {
				if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Remove: []string{"wallet_migrator"}}); err != nil {
					t.Fatal(err)
				}
			} else {
				execAll(t, c, `ALTER TABLE public.ev_old OWNER TO stranger`)
			}
			tk, err := o.StartTask(ctx, KindMaintain, "table", "postgres/public.ev", in, "admin")
			if err != nil {
				t.Fatal(err)
			}
			o.Wait()
			got, err := o.Engine().Get(ctx, tk.ID)
			if err != nil || got.State != task.Failed {
				t.Fatalf("the run is refused when it begins: %v %+v", err, got)
			}
			if n := scalar(t, c, `SELECT count(*) FROM kingres.timepart_run_data`); n != "0" {
				t.Errorf("%s runs were made", n)
			}
		})
	}
}

// The whole partition tree is walked (M3 of the review).
func TestIntegrationThePartitionTreeIsWalkedToItsLeaves(t *testing.T) {
	o, c, _, _ := policyOps(t)
	ctx := context.Background()
	trustSetup(t, c)
	if _, err := o.PutPartitionPolicy(ctx, "admin", "postgres", "public", "ev", dailyPolicy()); err != nil { // installs the extension while the owner is a superuser
		t.Fatal(err)
	}
	execAll(t, c, `CREATE ROLE wallet_migrator LOGIN`, `CREATE ROLE stranger LOGIN`,
		`CREATE TABLE public.ev_sub PARTITION OF public.ev FOR VALUES FROM ('2026-02-01 00:00:00+00') TO ('2026-02-02 00:00:00+00') PARTITION BY RANGE (ts)`,
		`CREATE TABLE public.ev_sub_a PARTITION OF public.ev_sub FOR VALUES FROM ('2026-02-01 00:00:00+00') TO ('2026-02-01 12:00:00+00')`,
		`ALTER TABLE public.ev OWNER TO wallet_migrator`, `ALTER TABLE public.ev_old OWNER TO wallet_migrator`, `ALTER TABLE public.ev_yesterday OWNER TO wallet_migrator`,
		`ALTER TABLE public.ev_sub OWNER TO wallet_migrator`, `ALTER TABLE public.ev_sub_a OWNER TO stranger`)
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}}); err != nil {
		t.Fatal(err)
	}
	why, err := o.maintainOwnerCheck(ctx, "postgres", "public", "ev")
	if err != nil || !strings.Contains(why, "public.ev_sub_a") || !strings.Contains(why, `"stranger"`) {
		t.Fatalf("a grandchild of another owner: %q %v", why, err)
	}
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"stranger"}}); err != nil {
		t.Fatal(err)
	}
	if why, err := o.maintainOwnerCheck(ctx, "postgres", "public", "ev"); err != nil || why != "" {
		t.Errorf("both listed: %q %v", why, err)
	}
	// the conversion preview of the table reaches the leaves too
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Remove: []string{"stranger"}}); err != nil {
		t.Fatal(err)
	}
	prev, err := o.PreviewSetStorage(ctx, "admin", "postgres", "public", "ev_sub", "", api.TableStorageRequest{AccessMethod: "columnar"})
	if err == nil && prev.OwnerTrusted != nil && *prev.OwnerTrusted {
		t.Errorf("the conversion of ev_sub reaches ev_sub_a of another owner: %+v", prev)
	}
}

// A same-named role with other attributes on another group may be another role: the add is refused unless it is confirmed by name (review, medium).
func TestIntegrationASameNamedRoleWithOtherAttributesOnAnotherGroupIsRefusedUnlessConfirmed(t *testing.T) {
	o, c, _, _ := policyOps(t)
	ctx := context.Background()
	trustSetup(t, c)
	execAll(t, c, `CREATE ROLE wallet_migrator LOGIN`)
	fr := &trustRemote{roles: map[string][][]any{"s2": {{"wallet_migrator", int64(900), false, true,
		"login=true;superuser=false;createrole=true;createdb=false;replication=false;bypassrls=false;memberof=;members="}}}}
	o.Fanout, o.Remote = trustFan{[]string{"s2"}}, fr
	_, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}})
	wantCode(t, err, problem.ValidationFailed)
	if errFields(err)["/analytics/trustedOwners/add/0"] != "groups_differ" {
		t.Fatalf("the role differs (createrole): %v", errFields(err))
	}
	var msg string
	for _, f := range problemFields(err) {
		msg = f.Message
	}
	if !strings.Contains(msg, "s1") || !strings.Contains(msg, "s2") || !strings.Contains(msg, "createrole") {
		t.Errorf("the message names the servers and the attribute: %s", msg)
	}
	// a membership that differs counts too
	fr.roles["s2"] = [][]any{{"wallet_migrator", int64(900), false, true, "login=true;superuser=false;createrole=false;createdb=false;replication=false;bypassrls=false;memberof=pg_read_all_data/postgres;members="}}
	_, err = trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}})
	if errFields(err)["/analytics/trustedOwners/add/0"] != "groups_differ" {
		t.Errorf("a membership differs: %v", errFields(err))
	}
	if n := trustedNames(t, o); len(n) != 0 {
		t.Fatalf("a refused add binds nothing: %v", n)
	}
	// confirmed by name: bound, and the identity that was bound is in the audit and in the view
	d, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}, ConfirmDifferences: []string{"wallet_migrator"}})
	if err != nil {
		t.Fatal(err)
	}
	bound := d["analytics"].(map[string]any)["trustedOwners"].(map[string]any)["bound"].(map[string]map[string]uint32)
	if bound["wallet_migrator"]["s:s2"] != 900 || bound["wallet_migrator"]["s:s1"] == 0 {
		t.Errorf("the audit holds the bound identity: %v", bound)
	}
	_, infos, _ := o.TrustedOwnersView(ctx)
	if len(infos) != 1 || infos[0].BoundGroups["s:s2"] != 900 {
		t.Errorf("the view shows the bound groups: %+v", infos)
	}
}

// A server that cannot be read gets a warning, and a re-add does not drop the identity that was bound for its group (review, low).
func TestIntegrationAnUnreadServerIsReportedAndKeepsItsBoundIdentity(t *testing.T) {
	o, c, _, _ := policyOps(t)
	trustSetup(t, c)
	execAll(t, c, `CREATE ROLE wallet_migrator LOGIN`)
	fr := &trustRemote{roles: map[string][][]any{"s2": {{"wallet_migrator", int64(900), false, true}}}}
	o.Fanout, o.Remote = trustFan{[]string{"s2"}}, fr
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}}); err != nil {
		t.Fatal(err)
	}
	fr.mu.Lock()
	delete(fr.roles, "s2") // unreadable now
	fr.mu.Unlock()
	d, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}})
	if err != nil {
		t.Fatal(err)
	}
	w, _ := d["trustedOwnersWarnings"].([]string)
	if len(w) == 0 || !strings.Contains(w[0], "s2") {
		t.Errorf("a warning names the unread server: %v", d)
	}
	var es []trustedEntry
	if err := json.Unmarshal([]byte(listJSON(t, c)), &es); err != nil || es[0].OIDs["s:s2"] != 900 {
		t.Errorf("the identity bound for the unread group stays: %+v %v", es, err)
	}
	// a server that is read and has no such role gets a warning and no identity
	fr.mu.Lock()
	fr.roles["s2"] = [][]any{}
	fr.mu.Unlock()
	d, err = trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}})
	if err != nil {
		t.Fatal(err)
	}
	if w, _ := d["trustedOwnersWarnings"].([]string); len(w) == 0 || !strings.Contains(w[0], "no role") {
		t.Errorf("a warning for a server without the role: %v", d)
	}
	var es2 []trustedEntry
	if err := json.Unmarshal([]byte(listJSON(t, c)), &es2); err != nil || es2[0].OIDs["s:s2"] != 0 {
		t.Errorf("a read group without the role loses the binding: %+v %v", es2, err)
	}
}

// The step that does the DDL of a conversion reads the trust again (review, low).
func TestIntegrationTheConvertStepChecksTheTrustAgain(t *testing.T) {
	o, c := storageOps(t)
	ctx := context.Background()
	trustSetup(t, c)
	execAll(t, c, `CREATE ROLE wallet_migrator LOGIN`, `CREATE TABLE public.plain_t (id int)`, `ALTER TABLE public.plain_t OWNER TO wallet_migrator`)
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Add: []string{"wallet_migrator"}}); err != nil {
		t.Fatal(err)
	}
	in, err := o.PrepareSetStorage(ctx, "admin", "postgres", "public", "plain_t", "", api.TableStorageRequest{AccessMethod: "columnar"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := trustUpdate(o, api.TrustedOwnersUpdate{Remove: []string{"wallet_migrator"}}); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(in)
	err = o.stepStorageConvert(ctx, &task.Env{Task: task.Task{Input: raw}})
	if err == nil {
		t.Fatal("the convert step ran for an owner that is no longer trusted")
	}
	if am := scalar(t, c, `SELECT amname FROM pg_class c JOIN pg_am a ON a.oid = c.relam WHERE c.oid = 'public.plain_t'::regclass`); am != "heap" {
		t.Errorf("the table was converted: %s", am)
	}
}

// The owner of a table is read once more in the transaction of the rewrite, after its lock.
func TestIntegrationTheConvertStepChecksTheOwnerUnderTheLock(t *testing.T) {
	o, c := storageOps(t)
	ctx := context.Background()
	trustSetup(t, c)
	execAll(t, c, `CREATE ROLE other_owner LOGIN`, `CREATE TABLE public.plain_t (id int)`)
	in, err := o.PrepareSetStorage(ctx, "admin", "postgres", "public", "plain_t", "", api.TableStorageRequest{AccessMethod: "columnar"})
	if err != nil {
		t.Fatal(err)
	}
	o.copyHook = func(stage string) {
		if stage == "beforeConvert" {
			execAll(t, c, `ALTER TABLE public.plain_t OWNER TO other_owner`)
		}
	}
	raw, _ := json.Marshal(in)
	if err := o.stepStorageConvert(ctx, &task.Env{Task: task.Task{Input: raw}}); err == nil || !strings.Contains(err.Error(), "other_owner") {
		t.Fatalf("the rewrite of a table of another owner: %v", err)
	}
	if am := scalar(t, c, `SELECT amname FROM pg_class c JOIN pg_am a ON a.oid = c.relam WHERE c.oid = 'public.plain_t'::regclass`); am != "heap" {
		t.Errorf("the table was converted: %s", am)
	}
}

// The rows of another server travel as JSON, and a JSON number is a float64: the role that the server has must be read with its OID, not as a role with OID 0 (the add
// warned "server has no role" about every other server and the alert trustedOwnerMissing never closed).
func TestRolesOfAnotherServerAreReadWithTheirOIDs(t *testing.T) {
	var res struct{ Rows [][]any }
	wire := `{"rows": [["m2_owner", 21019, false, true, "login=true;superuser=false;memberof=;members="]]}`
	if err := json.Unmarshal([]byte(wire), &res); err != nil {
		t.Fatal(err)
	}
	groupRows := `{"rows": [[true]]}`
	var gr struct{ Rows [][]any }
	_ = json.Unmarshal([]byte(groupRows), &gr)
	var gid struct{ Rows [][]any }
	_ = json.Unmarshal([]byte(`{"rows": [[1]]}`), &gid)
	n := 0
	o := &Ops{Remote: scriptedRemote(func(sql string) [][]any {
		n++
		switch {
		case strings.Contains(sql, "to_regclass"):
			return gr.Rows
		case strings.Contains(sql, "group_id"):
			return gid.Rows
		}
		return res.Rows
	})}
	views, unread := viewsVia(context.Background(), []serverRunner{{"s2", o.remoteRunner("s2")}}, []string{"m2_owner"}, []uint32{21019})
	if len(unread) != 0 || len(views) != 1 {
		t.Fatalf("views %v unread %v", views, unread)
	}
	v := views[0]
	if v.key != "g1" || v.byName["m2_owner"] != 21019 || v.byOID[21019] != "m2_owner" {
		t.Errorf("the role was not read with its OID: key %q byName %v byOID %v", v.key, v.byName, v.byOID)
	}
}

type scriptedRemote func(sql string) [][]any

func (f scriptedRemote) Query(_ context.Context, _, _, sql string) ([][]any, error) {
	return f(sql), nil
}
