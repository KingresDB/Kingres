// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

func boolp(b bool) *bool { return &b }
func intp(i int) *int    { return &i }

// The settings of clone and snapshot on a real system database: the defaults with every part off, a partial change that keeps what it does not name, a refused change
// that stores nothing and names every wrong field, and two changes at once that both stay.
func TestIntegrationCloneSnapshotSettings(t *testing.T) {
	o, in := pgOps(t)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE "+sysdb.Database); err != nil {
		t.Fatal(err)
	}
	if _, err := sysdb.Migrate(ctx, in.Connect(t, sysdb.Database)); err != nil {
		t.Fatal(err)
	}

	got, err := o.CloneSnapshotSettings(ctx)
	if err != nil || got != clonesnap.Default() || got.Clone.Enabled || got.DatabaseSnapshots.Enabled || got.TableSnapshots.Enabled {
		t.Fatalf("no document must give the defaults with every part off: %+v %v", got, err)
	}

	before, after, err := o.UpdateCloneSnapshotSettings(ctx, clonesnap.Update{Clone: &clonesnap.CloneUpdate{Enabled: boolp(true), QuietSeconds: intp(90)}})
	if err != nil || before != clonesnap.Default() || !after.Clone.Enabled || after.Clone.QuietSeconds != 90 || after.Clone.MaxClosedSeconds != 1800 || after.DatabaseSnapshots.Enabled {
		t.Fatalf("a partial change: before %+v after %+v %v", before, after, err)
	}
	if got, _ = o.CloneSnapshotSettings(ctx); got != after {
		t.Fatalf("the stored settings %+v are not the answer %+v", got, after)
	}

	// A refused change reports every wrong field and stores nothing, also the right fields of the same request.
	_, _, err = o.UpdateCloneSnapshotSettings(ctx, clonesnap.Update{
		Clone:          &clonesnap.CloneUpdate{Enabled: boolp(false), FreeSpacePercent: intp(2)},
		TableSnapshots: &clonesnap.TableSnapshotsUpdate{MaxPerTable: intp(99)},
	})
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.ValidationFailed || len(p.Errors) != 2 {
		t.Fatalf("a refused change: %v", err)
	}
	if got, _ = o.CloneSnapshotSettings(ctx); got != after {
		t.Fatalf("a refused change stored something: %+v", got)
	}

	// Two changes at once: neither is lost (the lock of the document).
	var wg sync.WaitGroup
	for _, u := range []clonesnap.Update{
		{DatabaseSnapshots: &clonesnap.DatabaseSnapshotsUpdate{MaxPerDatabase: intp(11)}},
		{TableSnapshots: &clonesnap.TableSnapshotsUpdate{MaxPerTable: intp(12)}},
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := o.UpdateCloneSnapshotSettings(ctx, u); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got, _ = o.CloneSnapshotSettings(ctx); got.DatabaseSnapshots.MaxPerDatabase != 11 || got.TableSnapshots.MaxPerTable != 12 || !got.Clone.Enabled {
		t.Fatalf("a change was lost: %+v", got)
	}
}
