// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package instance_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// While the orderly stop of the service runs (its mark stands), no start by any part of kingresd brings an instance up: not Start, not the start of a restart.
func TestNoInstanceIsStartedWhileTheServiceIsBeingStopped(t *testing.T) {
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
	ctx := context.Background()
	stopping := true
	m.SetServiceStopCheck(func() bool { return stopping })
	running := func() bool { up, _ := m.Running(ctx, 1); return up }

	if err := m.Start(ctx, 1); !errors.Is(err, instance.ErrServiceStopping) || running() {
		t.Fatalf("Start while the service stops = %v, running %v: want ErrServiceStopping and no instance", err, running())
	}
	// A running instance that a restart stops is not started again.
	if err := os.WriteFile(filepath.Join(data, "postmaster.pid"), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.Restart(ctx, 1); !errors.Is(err, instance.ErrServiceStopping) || running() {
		t.Fatalf("Restart while the service stops = %v, running %v: want ErrServiceStopping and the instance down", err, running())
	}
	// The next start of the service removes the mark: the same calls start the instance.
	stopping = false
	if err := m.Start(ctx, 1); err != nil || !running() {
		t.Fatalf("Start after the mark is gone = %v, running %v", err, running())
	}
}
