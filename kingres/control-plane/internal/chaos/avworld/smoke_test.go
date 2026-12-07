// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos"
)

// the commands of the smoke are checked by a world that cannot form a system
func TestSmokeNeedsTheBenchDirAndStopsWhenAFormingFails(t *testing.T) {
	w := &World{}
	var out bytes.Buffer
	if err := w.SmokeSystems(context.Background(), chaos.WorldSpec{Root: t.TempDir()}, &out); err == nil {
		t.Fatal("no bench directory")
	}
	w.Smoke.BenchDir = "/bench"
	w.Smoke.Run = func(context.Context, string, ...string) (string, int, error) {
		t.Fatal("no system was formed: the script must not run")
		return "", 0, nil
	}
	t.Setenv("KINGRES_PG_BIN", "")
	t.Setenv("KINGRESD_BIN", "")
	err := w.SmokeSystems(context.Background(), chaos.WorldSpec{Root: t.TempDir()}, &out)
	if err == nil || !strings.HasPrefix(err.Error(), "s1b: forming the system") {
		t.Fatalf("the first system fails to form and the smoke stops there: %v", err)
	}
}

var _ chaos.World = (*World)(nil)
