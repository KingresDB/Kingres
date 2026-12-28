// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package pgconfig

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walmove"
)

// A restart of an instance whose WAL is being moved is skipped and said so: nothing is stopped or started (the guard of the manager would refuse it, and
// the task would report a failed restart), and a staged memory change stays staged. An instance whose move has ended is restarted as before.
func TestARestartSkipsAnInstanceUnderAMoveOfItsWal(t *testing.T) {
	root, bin := t.TempDir(), t.TempDir()
	log := filepath.Join(root, "pgctl.log")
	script := `#!/bin/sh
cmd=$1; shift
D=""
while [ $# -gt 0 ]; do if [ "$1" = "-D" ]; then D=$2; fi; shift; done
pid="$D/postmaster.pid"
echo "$cmd" >> "` + log + `"
case "$cmd" in
status) [ -f "$pid" ] && exit 0; exit 3 ;;
start) echo 1 > "$pid"; exit 0 ;;
stop) rm -f "$pid"; exit 0 ;;
esac
exit 0
`
	for _, p := range []string{"pg_ctl", "initdb", "pg_basebackup", "pg_rewind", "postgres"} {
		if err := os.WriteFile(filepath.Join(bin, p), []byte(script), 0o755); err != nil { //nolint:gosec // a test script
			t.Fatal(err)
		}
	}
	svc, err := cluster.New(cluster.Config{DataDir: root, BinDir: bin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	const id = 101
	m := svc.Manager()
	dir, _ := m.Dir(id)
	data, _ := m.DataDir(id)
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	mk, _ := json.Marshal(instance.Marker{NodeID: id, Port: 5433, CreatedAt: time.Now(), Magic: "kingresd-instance-v1"})
	if err := os.WriteFile(filepath.Join(dir, instance.MarkerName), mk, 0o600); err != nil {
		t.Fatal(err)
	}
	// instance 101 is a standby: without standby.signal its start is refused (issue 120)
	if err := os.WriteFile(filepath.Join(data, "standby.signal"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	a := &Agent{Svc: svc, Self: "s1", needed: func(context.Context, int) bool { return true }}
	p, _ := m.MovePaths(id)
	if err := walmove.Save(p, walmove.State{Task: 5, Instance: id, Phase: walmove.Stopped}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := a.RestartInstance(ctx, id, false); !errors.Is(err, ErrSkippedForMove) {
		t.Fatalf("a restart of an instance under a move: %v", err)
	}
	if b, _ := os.ReadFile(log); strings.Contains(string(b), "stop") || strings.Contains(string(b), "start") {
		t.Fatalf("the instance was stopped or started: %q", b)
	}
	// The call answers with the skip, not with a failure.
	res, err := a.HandleCall(ctx, CallRestart, []byte(`{"instance":101}`))
	if err != nil || res.(RestartResponse).Skipped != "wal_move_in_progress" {
		t.Fatalf("answer %+v, error %v", res, err)
	}
	// The move has ended: the instance is restarted again.
	st, _, _ := walmove.Load(p)
	st.Ended = string(walmove.RolledBack)
	if err := walmove.Save(p, st); err != nil {
		t.Fatal(err)
	}
	_ = a.RestartInstance(ctx, id, false)
	if b, _ := os.ReadFile(log); !strings.Contains(string(b), "start") {
		t.Fatalf("an instance whose move has ended was not restarted: %q", b)
	}
}
