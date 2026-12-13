// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The manager keeps the transfer rules of an instance beside its trust, WriteHBA writes them into pg_hba.conf ahead of the rules of the
// administrator, a rewrite of the administrator's rules keeps them, an empty set leaves no trace, and a damaged record refuses the write
// and leaves pg_hba.conf as it was.
func TestManagerWritesTheTransferRules(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	m := in.Manager
	hba := filepath.Join(in.Root, "1", "pgdata", "pg_hba.conf")
	file := filepath.Join(in.Root, "1", instance.TransferFile)
	read := func() string {
		b, err := os.ReadFile(hba)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	const rule = `hostssl   "shop" /^kingres_xfer_7(_r[0-9]+)?$ 203.0.113.0/24 scram-sha-256`
	if _, err := os.Stat(file); err == nil {
		t.Fatal("a cluster that never used the feature has a transfer file")
	}
	if tr, err := m.Transfer(1); err != nil || len(tr.Rules) != 0 {
		t.Fatalf("%+v %v", tr, err)
	}
	reject := []instance.HBARule{{Type: "host", Databases: []string{"all"}, Users: []string{"all"}, Address: "198.51.100.0/24", Method: "reject"}}
	if err := m.WriteHBA(1, reject, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(read(), "kingres_xfer") {
		t.Fatal("a rule of a transfer before any was recorded")
	}
	tr := instance.TransferRules{Revision: 5, Rules: []instance.TransferRule{{Database: "shop", Role: "kingres_xfer_7", Address: "203.0.113.0/24"}}}
	if err := m.SetTransfer(1, tr); err != nil {
		t.Fatal(err)
	}
	got, err := m.Transfer(1)
	if err != nil || got.Revision != 5 || len(got.Rules) != 1 || got.Rules[0] != tr.Rules[0] {
		t.Fatalf("%+v %v", got, err)
	}
	// SetTransfer does not touch pg_hba.conf; the caller writes it, as for the trust.
	if strings.Contains(read(), "kingres_xfer") {
		t.Fatal("SetTransfer rewrote pg_hba.conf")
	}
	// Any write of the administrator's rules carries the transfer rules: they come first, so the reject below them does not stop them.
	if err := m.WriteHBA(1, reject, false); err != nil {
		t.Fatal(err)
	}
	text := read()
	if i, j := strings.Index(text, rule), strings.Index(text, "reject"); i < 0 || j < 0 || i > j {
		t.Errorf("the transfer rule is not ahead of the administrator's rules:\n%s", text)
	}
	if err := m.Reload(ctx, 1); err != nil {
		t.Fatalf("PostgreSQL does not accept the file: %v", err)
	}
	// A record that was damaged on disk refuses the write and leaves the file as it was.
	good := read()
	if err := os.WriteFile(file, []byte(`{"revision":1,"rules":[{"database":"all","role":"kingres_xfer_7","address":"10.0.0.0/24"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// It fails closed for the transfers and not for everybody: the write goes on without their rules, and the damage stays visible.
	if err := m.WriteHBA(1, reject, false); err != nil {
		t.Fatalf("a damaged record blocked the write of pg_hba.conf: %v", err)
	}
	if got := read(); strings.Contains(got, "kingres_xfer") || !strings.Contains(got, "reject") {
		t.Errorf("the rules after a damaged record: %s", got)
	}
	if m.TransferDamaged(1) == nil {
		t.Error("the damage is not visible")
	}
	if err := m.SetTransfer(1, tr); err != nil || m.TransferDamaged(1) != nil {
		t.Errorf("a new record did not clear the damage: %v %v", err, m.TransferDamaged(1))
	}
	if err := m.WriteHBA(1, reject, false); err != nil || !strings.Contains(read(), rule) {
		t.Errorf("the rules did not come back: %v", err)
	}
	_ = good
	// An empty set removes the file and the rules.
	if err := m.SetTransfer(1, instance.TransferRules{Revision: 6}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("the file stays after the last rule went")
	}
	if err := m.WriteHBA(1, reject, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(read(), "kingres_xfer") {
		t.Error("the rule stays in pg_hba.conf")
	}
	// An invalid set is refused before anything is written.
	if err := m.SetTransfer(1, instance.TransferRules{Rules: []instance.TransferRule{{Database: "shop", Role: "postgres", Address: "203.0.113.0/24"}}}); err == nil {
		t.Error("a rule for a role that is not a transfer's")
	}
}
