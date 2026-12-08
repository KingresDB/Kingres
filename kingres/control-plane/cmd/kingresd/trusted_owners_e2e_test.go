// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"strings"
	"testing"
)

// Issue 57 (ADR 0068) over the real API: the list of trusted table owners is empty by default, a change is validated and audited with the old and the new list, the
// storage preview says who trusts the owner, and a role that is dropped through the API leaves the list first. A cluster test: it needs the PostgreSQL install with
// kingres_timepart and kingres_columnar (the preview reads the extensions).
func TestTrustedOwnersEndToEnd(t *testing.T) {
	e := shared(t)
	// The shared cluster may carry the deprecated global switch: the fixture of the database export turns it on and leaves it on, and with it every owner is
	// "trusted by switch". This test is about the list, so the switch is off while it runs and goes back to what it was.
	was, _ := e.expect(t, 200, "GET", "/settings/cluster", nil)["analytics"].(map[string]any)["allowNonSuperuserOwners"].(bool)
	e.expect(t, 200, "PATCH", "/settings/cluster", map[string]any{"analytics": map[string]any{"allowNonSuperuserOwners": false}})
	t.Cleanup(func() {
		e.expect(t, 200, "PATCH", "/settings/cluster", map[string]any{"analytics": map[string]any{"allowNonSuperuserOwners": was}})
	})
	q := xferDB(t, e, "db_trusted")
	settings := func() map[string]any {
		return e.expect(t, 200, "GET", "/settings/cluster", nil)["analytics"].(map[string]any)
	}
	if a := settings(); len(a["trustedOwners"].([]any)) != 0 {
		t.Fatalf("the list is empty by default: %v", a)
	}
	owner := e.expect(t, 201, "POST", "/roles", map[string]any{"name": "tr57_owner", "password": "Passw0rd-tr57-xyz", "canLogin": true})
	_ = owner
	q("grant create on schema public to tr57_owner") // PostgreSQL 15 and later: the new owner of a table needs CREATE on its schema, and the caller has to be able to SET ROLE to it
	q("grant tr57_owner to root_admin")
	q("create table public.t57 (id int primary key, v text)")
	q("alter table public.t57 owner to tr57_owner")
	q("revoke tr57_owner from root_admin") // the caller must not be able to SET ROLE to the owner, or the preview says "switch" and the owner is trusted without being listed
	preview := func() map[string]any {
		return e.expect(t, 200, "PUT", "/databases/db_trusted/schemas/public/tables/t57/storage?dryRun=true", map[string]any{"accessMethod": "columnar"})
	}
	p := preview()
	if p["ownerTrusted"] != false || p["ownerTrustedBy"] != nil || !strings.Contains(toJSON(p["blockers"]), "owner_not_trusted") || !strings.Contains(toJSON(p["blockers"]), "tr57_owner") {
		t.Fatalf("an unlisted owner is refused: %v", p)
	}
	// validation: a role that does not exist, a cluster role, a superuser
	st, out, _ := e.call("PATCH", "/settings/cluster", map[string]any{"analytics": map[string]any{"trustedOwners": map[string]any{"add": []string{"no_such_role_57"}}}}, nil)
	if st != 422 && st != 400 || !strings.Contains(toJSON(out), "/analytics/trustedOwners/add/0") {
		t.Errorf("a role that does not exist: %d %v", st, out)
	}
	if st, out, _ := e.call("PATCH", "/settings/cluster", map[string]any{"analytics": map[string]any{"trustedOwners": map[string]any{"add": []string{"kingres_admin"}}}}, nil); st == 200 {
		t.Errorf("a cluster role is refused: %d %v", st, out)
	}
	// add: the owner is trusted now, the answer lists it, the preview says who trusts it
	got := e.expect(t, 200, "PATCH", "/settings/cluster", map[string]any{"analytics": map[string]any{"trustedOwners": map[string]any{"add": []string{"tr57_owner"}}}})
	a := got["analytics"].(map[string]any)
	if toJSON(a["trustedOwners"]) != `["tr57_owner"]` {
		t.Errorf("the answer lists the owner: %v", a)
	}
	if info := a["trustedOwnersInfo"].([]any); len(info) != 1 || info[0].(map[string]any)["identity"] != "ok" || info[0].(map[string]any)["canLogin"] != true {
		t.Errorf("the identity: %v", a["trustedOwnersInfo"])
	}
	if p := preview(); p["ownerTrusted"] != true || p["ownerTrustedBy"] != "listed" || strings.Contains(toJSON(p["blockers"]), "owner_not_trusted") {
		t.Errorf("a listed owner: %v", p)
	}
	// the audit event of the change holds the old and the new list and nothing but role names
	audit := e.expect(t, 200, "GET", "/audit?action=updateClusterSettings", nil)
	if s := toJSON(audit["items"]); !strings.Contains(s, `"trustedOwners"`) || !strings.Contains(s, `"added":["tr57_owner"]`) || !strings.Contains(s, `"before":[]`) || !strings.Contains(s, `"after":["tr57_owner"]`) {
		t.Errorf("the audit of the change: %s", s)
	}
	// dropping the role through the API removes it from the list first, and says so in its audit event
	e.expect(t, 200, "PATCH", "/settings/cluster", map[string]any{"analytics": map[string]any{"trustedOwners": map[string]any{"add": []string{"tr57_owner"}}}})
	q("grant tr57_owner to root_admin") // to give the table back the caller can SET ROLE to the owner again
	q("alter table public.t57 owner to current_user")
	q("revoke create on schema public from tr57_owner")
	e.expect(t, 204, "DELETE", "/roles/tr57_owner", nil)
	if a := settings(); len(a["trustedOwners"].([]any)) != 0 {
		t.Errorf("the dropped role left the list: %v", a)
	}
	if s := toJSON(e.expect(t, 200, "GET", "/audit?action=deleteRole", nil)["items"]); !strings.Contains(s, "trustedOwnerRemoved") {
		t.Errorf("the audit of the drop: %s", s)
	}
}
