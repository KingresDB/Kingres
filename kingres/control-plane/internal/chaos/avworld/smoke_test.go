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

func TestSmokeCommandPutsThePostgreSQLBinFirst(t *testing.T) {
	c := smokeCommand("/b/rig/systems.sh", "/pg/bin", "/usr/bin:/bin", []string{"a", "b"}, "s3", "host=x", "/r", "/r/smoke", 30)
	if c[0] != "env" || c[1] != "PATH=/pg/bin:/usr/bin:/bin" || c[2] != "KINGRES_BENCH_STAT_CONNSTRS=a\nb" || c[3] != "bash" || c[4] != "/b/rig/systems.sh" || c[len(c)-1] != "30" {
		t.Fatalf("%v", c)
	}
	if c := smokeCommand("/b/rig/systems.sh", "", "/usr/bin", nil, "s3", "host=x", "/r", "/r/smoke", 30); c[0] != "bash" {
		t.Fatalf("without an installation the command is the script alone: %v", c)
	}
}
