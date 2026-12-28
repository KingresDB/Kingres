// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// storeRules stores network access rules that the backup of the fixture does not have.
func (f *riFixture) storeRules() {
	f.t.Helper()
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO kingres_cp.network_rule (revision, position, rule) VALUES (4, 0, '{"type":"host","databases":["all"],"users":["all"],"address":"10.9.9.0/24","method":"scram-sha-256"}')`,
		`INSERT INTO kingres_cp.network_revision (revision, updated_by) VALUES (4, 'alice')`,
	} {
		if _, err := f.sys.Exec(ctx, q); err != nil {
			f.t.Fatal(err)
		}
	}
}

// wantRulesInForce reads the rules that the restored directory of instance 1 will serve with: those kept behind the hold when it is held.
func (f *riFixture) wantRulesInForce() {
	f.t.Helper()
	data, err := f.in.Manager.DataDir(1)
	if err != nil {
		f.t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(data, "pg_hba.conf.kingres-quiesced"))
	if err != nil {
		if b, err = os.ReadFile(filepath.Join(data, "pg_hba.conf")); err != nil {
			f.t.Fatal(err)
		}
	}
	var backups bool
	for _, line := range strings.Split(string(b), "\n") {
		if fields := strings.Fields(line); len(fields) >= 5 && fields[0] == "host" && fields[1] == "all" && fields[4] == "trust" {
			backups = true
		}
	}
	if backups || !strings.Contains(string(b), "10.9.9.0/24") {
		f.t.Fatalf("the restored instance serves with the rules of its backup, not with those in force:\n%s", b)
	}
}

func TestARestoreOfAClusterAppliesTheNetworkRulesInForce(t *testing.T) {
	f := newRIFixture(t)
	f.fill()
	f.storeRules()
	tk, _ := f.startCluster(&clusterHooks{})
	if tk.State != task.Done {
		t.Fatalf("the restore: %s %+v (%s)", tk.State, tk.Error, tk.Detail)
	}
	f.wantRulesInForce()
}

func TestARestoreOfAnInstanceAppliesTheNetworkRulesInForce(t *testing.T) {
	f := newRIFixture(t)
	f.fill()
	f.storeRules()
	tk, _ := f.start(restoreplan.GroupTarget{Kind: "latest"})
	if tk.State != task.Done {
		t.Fatalf("the restore: %s %+v (%s)", tk.State, tk.Error, tk.Detail)
	}
	f.wantRulesInForce()
}
