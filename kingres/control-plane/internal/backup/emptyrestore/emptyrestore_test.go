// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package emptyrestore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorepoint"
)

var t0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func fixture(t *testing.T, arrived bool, backupAt time.Time) *repo.MemStore {
	t.Helper()
	ctx := context.Background()
	st := repo.NewMemStore()
	if _, err := repo.Adopt(ctx, st, "cluster-1", ""); err != nil {
		t.Fatal(err)
	}
	l := repo.Lineage{GroupID: 1, SystemIdentifier: "7000000000000000001"}
	rec := repo.BackupRecord{Format: repo.FormatVersion, Lineage: l, Label: "20261201T080000Z-F", Kind: repo.KindFull, PGMajor: 18, StartedAt: backupAt.Add(-time.Minute), FinishedAt: backupAt}
	if err := repo.WriteBackupComplete(ctx, st, rec); err != nil {
		t.Fatal(err)
	}
	p := restorepoint.Point{Name: "rp-1", TakenAt: t0, Trigger: "run", State: "taken", Nodes: []restorepoint.Node{{NodeID: 1, GroupID: 1, RestoreLSN: "0/5000000", Timeline: 1, WALArrived: arrived}}}
	if _, err := repo.WriteCatalog(ctx, st, p.TakenAt, "restorepoint", p.Name, p); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestTheInventoryNamesTheGroupsTheBackupsAndThePointsOfTheLostCluster(t *testing.T) {
	st := fixture(t, true, t0.Add(-time.Hour))
	inv, err := Inspect(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	if inv.ClusterID != "cluster-1" || inv.Encrypted || len(inv.Groups) != 1 || len(inv.Groups[0].Backups) != 1 || len(inv.Points) != 1 || !inv.Points[0].AllArrived {
		t.Fatalf("%+v", inv)
	}
	if inv.Points[0].Groups[0] != 1 {
		t.Fatalf("the point names its groups: %+v", inv.Points[0])
	}
}

func TestARootWithNoIdentityFileIsNotARepository(t *testing.T) {
	if _, err := Inspect(context.Background(), repo.NewMemStore()); !errors.Is(err, ErrNotARepository) {
		t.Fatalf("got %v", err)
	}
}

func TestAPointIsReadyOnlyWithAServerAnArrivedWalAnEarlierBackupAndTheIdentityFiles(t *testing.T) {
	st := fixture(t, true, t0.Add(-time.Hour))
	inv, _ := Inspect(context.Background(), st)
	servers := []string{"10.0.0.1"}
	a := Assess(inv, "rp-1", servers, RequiredFiles(servers))
	if !a.Ready || len(a.Starts) != 1 || a.Starts[0].Backup != "20261201T080000Z-F" || len(a.Missing) != 0 {
		t.Fatalf("%+v", a)
	}
	for name, c := range map[string]struct {
		point    string
		servers  []string
		supplied []string
		code     string
	}{
		"unknown point":        {"nope", servers, RequiredFiles(servers), CodePointUnknown},
		"no servers":           {"rp-1", nil, RequiredFiles(nil), CodeNoServers},
		"identity files short": {"rp-1", servers, []string{"pki/ca.crt"}, CodeControlFilesNeeds},
	} {
		got := Assess(inv, c.point, c.servers, c.supplied)
		if got.Ready || !hasCode(got, c.code) {
			t.Fatalf("%s: %+v", name, got)
		}
	}
}

func TestAPointWhoseWalDidNotArriveAndAGroupWithoutAnEarlierBackupAreRefused(t *testing.T) {
	servers := []string{"10.0.0.1"}
	inv, _ := Inspect(context.Background(), fixture(t, false, t0.Add(-time.Hour)))
	if a := Assess(inv, "rp-1", servers, RequiredFiles(servers)); a.Ready || !hasCode(a, CodePointNotArchived) {
		t.Fatalf("%+v", a)
	}
	inv, _ = Inspect(context.Background(), fixture(t, true, t0.Add(time.Hour)))
	if a := Assess(inv, "rp-1", servers, RequiredFiles(servers)); a.Ready || !hasCode(a, CodeNoBackupBefore) || len(a.Starts) != 0 {
		t.Fatalf("a backup that finished after the point must not start the restore: %+v", a)
	}
}

func TestTheNotesNeverPromiseAPrivateKeyInTheRepository(t *testing.T) {
	inv, _ := Inspect(context.Background(), fixture(t, true, t0.Add(-time.Hour)))
	inv.ControlServers = []string{"10.0.0.1"}
	a := Assess(inv, "rp-1", []string{"10.0.0.1"}, nil)
	joined := strings.Join(a.Notes, " ")
	if !strings.Contains(joined, "never a private key") {
		t.Fatalf("notes: %v", a.Notes)
	}
}

func hasCode(a Assessment, code string) bool {
	for _, r := range a.Refusals {
		if r.Code == code {
			return true
		}
	}
	return false
}
