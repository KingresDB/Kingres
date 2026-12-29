// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The data directory that a restore puts into a copy gets the rule that lets kingresd in, behind a hold and in it, and keeps it when the hold ends. An original is left
// alone, and a directory without its files is an error.
func TestEnsureCopyAccessOfARestoredDirectory(t *testing.T) {
	m := accessRig(t, 1, 101)
	ctx := context.Background()
	const rules = "local   all  kingresd  scram-sha-256\nhost all all 10.0.0.0/8 scram-sha-256\n"
	peer := "peer map=" + StandbyIdentMap
	read := func(id int, name string) string {
		data, _ := m.DataDir(id)
		b, err := os.ReadFile(filepath.Join(data, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	write := func(id int, name, text string) {
		data, _ := m.DataDir(id)
		if err := os.WriteFile(filepath.Join(data, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []int{1, 101} {
		write(id, "pg_hba.conf", rules)
	}
	if err := m.WriteRole(1, Role{Group: 0, Role: RolePrimary, Origin: OriginOwn}); err != nil {
		t.Fatal(err)
	}
	if changed, err := m.EnsureCopyAccess(ctx, 1, "kingres"); err != nil || changed || read(1, "pg_hba.conf") != rules {
		t.Fatalf("an original was changed: %v %v", changed, err)
	}

	if err := m.WriteRole(101, Role{Group: 1, Role: RolePrimary, Origin: OriginCopy}); err != nil {
		t.Fatal(err)
	}
	if err := m.Quiesce(ctx, 101); err != nil {
		t.Fatal(err)
	}
	if changed, err := m.EnsureCopyAccess(ctx, 101, "kingres"); err != nil || !changed {
		t.Fatal(changed, err)
	}
	if got := read(101, "pg_hba.conf"); !strings.Contains(got, peer) || strings.Contains(got, "10.0.0.0/8") || !m.Quiesced(101) {
		t.Fatalf("the held rules: %q", got)
	}
	if got := read(101, "pg_ident.conf"); !strings.Contains(got, StandbyIdentMap+" ") {
		t.Fatalf("the map: %q", got)
	}
	if changed, err := m.EnsureCopyAccess(ctx, 101, "kingres"); err != nil || changed {
		t.Fatalf("a second call: %v %v", changed, err)
	}
	if err := m.Unquiesce(ctx, 101); err != nil {
		t.Fatal(err)
	}
	if got := read(101, "pg_hba.conf"); !strings.Contains(got, peer) || !strings.Contains(got, "10.0.0.0/8") {
		t.Fatalf("after the hold: %q", got)
	}

	data, _ := m.DataDir(101)
	for _, name := range []string{"pg_ident.conf", "pg_hba.conf"} {
		text := read(101, name)
		if err := os.Remove(filepath.Join(data, name)); err != nil {
			t.Fatal(err)
		}
		if _, err := m.EnsureCopyAccess(ctx, 101, "kingres"); err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("without %s: %v", name, err)
		}
		write(101, name, text)
	}
}
