// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// A restore that was resumed on a server is recorded in the log by the first run that claims it, the run of the poll loop, which writes its own detail after that.
func TestALocalResumeIsLoggedByTheRunThatClaimsTheTask(t *testing.T) {
	var out bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	defer slog.SetDefault(old)
	env := task.NewDetachedEnv(task.Task{ID: 9, Input: []byte(`{"restoreId":5}`), Detail: LocalResumeNote + "root: why"}, task.Lease{Holder: "x", Epoch: 1})
	tk := &Tasks{}
	for _, load := range []func() error{
		func() error { _, err := tk.rcLoad(context.Background(), env); return err },
		func() error { _, err := tk.riLoad(context.Background(), env); return err },
	} {
		out.Reset()
		if err := load(); err == nil || !strings.Contains(err.Error(), TakenOver) {
			t.Fatal(err)
		}
		for _, want := range []string{"restore=5", "task=9", "root: why"} {
			if !strings.Contains(out.String(), want) {
				t.Fatalf("%q lacks %q", out.String(), want)
			}
		}
	}
}
