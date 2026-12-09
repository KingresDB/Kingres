// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package instance_test

import (
	"context"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// A kingresd that is started again in the middle of a cluster restore (the claim step asks every kingresd to exit) finds the restored instance running with the mark of the
// restore: the start of a running instance is not an error, and the start of one that is down is still refused.
func TestStartOfARunningInstanceThatARestoreHasIsNotAnError(t *testing.T) {
	in := pgtest.Start(t, nil)
	m := in.Manager
	ctx := context.Background()
	if err := m.SetRestoring(1, 7); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(ctx, 1); err != nil {
		t.Fatalf("the start of a running instance with the mark of a restore: %v", err)
	}
	if up, err := m.Running(ctx, 1); err != nil || !up {
		t.Fatalf("the instance is not running: %v %v", up, err)
	}
	// a stop by the restore itself is not what is tested; the instance is stopped through pg_ctl by the stop of the manager, which the mark does not fence
	if err := m.Stop(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(ctx, 1); !errors.Is(err, instance.ErrRestoring) {
		t.Fatalf("the start of a stopped instance with the mark: %v", err)
	}
	_ = m.ClearRestoring(1, 7)
}

// A lease loss stops the restored primary after the restore promoted it: the lease that is won again starts the instance, although the mark of the restore is still on it (the
// steps of the restore that follow need the system database, which is this instance). Before the promotion the same start is refused.
func TestAPromotedInstanceThatALeaseLossStoppedIsStartedByTheHAPath(t *testing.T) {
	in := pgtest.Start(t, nil)
	m := in.Manager
	ctx := context.Background()
	if err := m.SetRestoring(1, 7); err != nil {
		t.Fatal(err)
	}
	if err := m.Stop(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(ctx, 1); !errors.Is(err, instance.ErrRestoring) {
		t.Fatalf("the start before the promotion: %v", err)
	}
	if err := m.MarkRestoringPromoted(1, 7); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(ctx, 1); err != nil {
		t.Fatalf("the start of the promoted instance: %v", err)
	}
	if up, err := m.Running(ctx, 1); err != nil || !up {
		t.Fatalf("the instance is not running: %v %v", up, err)
	}
	if _, ok := m.Restoring(1); !ok {
		t.Fatal("the mark is gone before the restore ended")
	}
	_ = m.ClearRestoring(1, 7)
}
