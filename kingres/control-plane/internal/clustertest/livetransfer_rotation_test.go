// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestLiveTransferARotationThatCannotDropTheOldRole is the real-server check of the rotation path of an old role that stays: the old role owns a database, so
// that DROP ROLE fails on the group. The rotation answers 409 (the password is rotated, the old role could not be removed yet); the old role is NOLOGIN with a
// NULL password at once on that group, the stream goes on through the new role, and once the database is gone the keeper drops the old role on a later pass.
func TestLiveTransferARotationThatCannotDropTheOldRole(t *testing.T) {
	r := newLiveRig(t, 3, false)
	id := r.start()
	r.waitState(id, 6*time.Minute, "streaming")
	tgt := r.ext.admin("landing")
	r.waitTargetCount(tgt, "public.orders", 300, time.Minute)
	// the observer rotates once by itself soon after the copy: that one is waited for, so that the rotation by hand is the next one
	r.waitRoles(func(n string) bool { return strings.HasSuffix(n, "_r2") }, 3*time.Minute)
	g := r.groupConns("ltx")[0]
	rolesOnG := func() []string { // one connection for the whole test: every groupConns call opens (and keeps) new ones
		rows, err := g.Query(context.Background(), `SELECT rolname FROM pg_roles WHERE rolname LIKE 'kingres_xfer_%' ORDER BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var n string
			_ = rows.Scan(&n)
			out = append(out, n)
		}
		return out
	}
	old := rolesOnG()[0]
	ctx := context.Background()
	if _, err := g.Exec(ctx, fmt.Sprintf(`CREATE DATABASE kr_hold OWNER "%s"`, old)); err != nil {
		t.Fatalf("a database owned by the old role: %v", err)
	}
	r.leader.Expect(409, "POST", fmt.Sprintf("/live-transfers/%d/secret-rotations", id), nil)
	var login, nullPw bool
	if err := g.QueryRow(ctx, `SELECT rolcanlogin, rolpassword IS NULL FROM pg_authid WHERE rolname = $1`, old).Scan(&login, &nullPw); err != nil {
		t.Fatalf("the old role %s is gone although it owns a database: %v", old, err)
	}
	if login || !nullPw {
		t.Errorf("the old role %s that could not be dropped is login-capable: %v, has no password: %v; it must be NOLOGIN with no password", old, login, nullPw)
	}
	if names := rolesOnG(); len(names) != 2 {
		t.Errorf("roles on the group: %v, wanted the old one and the new one", names)
	}
	// the stream runs through the new role
	r.leader.Expect(200, "POST", "/query", map[string]any{"database": "ltx", "sql": "insert into public.orders select g, 3, 'after a rotation that kept a role' from generate_series(301, 310) g"})
	r.waitTargetCount(tgt, "public.orders", 310, time.Minute)
	// the database is removed (WITH FORCE: the background workers of the extensions hold a session in every database): the keeper drops the old role on a later pass
	if _, err := g.Exec(ctx, `DROP DATABASE kr_hold WITH (FORCE)`); err != nil {
		t.Fatal(err)
	}
	end := time.Now().Add(8 * time.Minute)
	for {
		names := rolesOnG()
		if len(names) == 1 && names[0] != old {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("the keeper did not drop the old role %s: roles %v", old, names)
		}
		time.Sleep(3 * time.Second)
	}
	r.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/abandon", id), map[string]any{"removeTargetTables": true})
	r.waitState(id, 3*time.Minute, "abandoned")
}
