// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package instance_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// 0.3.1: the started hook runs after every start that this manager made and that passed the gate (so after a restart), once, and not for an
// instance found running or for a start the gate refused.
func TestTheStartedHookRunsAfterAStartAndARestartButNotAfterARefusal(t *testing.T) {
	root, bin := t.TempDir(), t.TempDir()
	script := `#!/bin/sh
cmd=$1; shift
D=""
while [ $# -gt 0 ]; do if [ "$1" = "-D" ]; then D=$2; fi; shift; done
pid="$D/postmaster.pid"
case "$cmd" in
status) [ -f "$pid" ] && exit 0; exit 3 ;;
start) echo 1 > "$pid"; exit 0 ;;
stop) rm -f "$pid"; exit 0 ;;
esac
exit 0
`
	for _, p := range []string{"pg_ctl", "initdb"} {
		if err := os.WriteFile(filepath.Join(bin, p), []byte(script), 0o755); err != nil { //nolint:gosec // a test script
			t.Fatal(err)
		}
	}
	m, err := instance.New(instance.Options{Root: root, BinDir: bin, StopTimeout: 10 * time.Second, StartTimeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := m.Dir(1)
	data, _ := m.DataDir(1)
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	mk, _ := json.Marshal(instance.Marker{NodeID: 1, Port: 5432, CreatedAt: time.Now(), Magic: "kingresd-instance-v1"})
	if err := os.WriteFile(filepath.Join(dir, instance.MarkerName), mk, 0o600); err != nil {
		t.Fatal(err)
	}
	var started atomic.Int32
	var refuse atomic.Bool
	m.SetStartedHook(func(id int) {
		if id != 1 {
			t.Errorf("hook for instance %d", id)
		}
		started.Add(1)
	})
	m.SetStartGate(func(int) error {
		if refuse.Load() {
			return instance.ErrLeaseRequired
		}
		return nil
	})
	ctx := context.Background()
	if err := m.Start(ctx, 1); err != nil || started.Load() != 1 {
		t.Fatalf("Start = %v, hook calls %d, want nil and 1", err, started.Load())
	}
	if err := m.Start(ctx, 1); err != nil || started.Load() != 1 {
		t.Fatalf("Start of a running instance: %v, hook calls %d, want nil and 1 (found running: no call)", err, started.Load())
	}
	if err := m.Restart(ctx, 1); err != nil || started.Load() != 2 {
		t.Fatalf("Restart = %v, hook calls %d, want nil and 2", err, started.Load())
	}
	if err := m.Stop(ctx, 1); err != nil {
		t.Fatal(err)
	}
	refuse.Store(true)
	if err := m.Start(ctx, 1); err == nil || started.Load() != 2 {
		t.Fatalf("a refused Start = %v, hook calls %d, want an error and 2", err, started.Load())
	}
}
