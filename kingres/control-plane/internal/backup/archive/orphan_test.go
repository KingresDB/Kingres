// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package archive

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// An operator who sets an object aside and leaves its sidecar behind does not block the name: the directory store takes an old sidecar without an object for residue.
func TestPushReplacesASidecarWithoutItsObject(t *testing.T) {
	r := newRig(t, StateActive)
	ctx := context.Background()
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", r.src(seg1, 1)}); code != 0 {
		t.Fatal(code, r.stderr.String())
	}
	w, _ := repo.ParseWALName(seg1)
	obj := filepath.Join(r.repoDir, filepath.FromSlash(repo.ArchiveKey(lin, w, ".gz")))
	if err := os.Remove(obj); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(obj+repo.MetaSuffix, old, old); err != nil {
		t.Fatal(err)
	}
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", r.src(seg1, 2)}); code != 0 {
		t.Fatalf("exit %d: %s", code, r.stderr.String())
	}
}

// check-archive names a sidecar that was left behind.
func TestCheckArchiveNamesASidecarWithoutItsObject(t *testing.T) {
	r := newRig(t, StateActive)
	ctx := context.Background()
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", r.src(seg1, 1)}); code != 0 {
		t.Fatal(code, r.stderr.String())
	}
	w, _ := repo.ParseWALName(seg1)
	key := repo.ArchiveKey(lin, w, ".gz")
	if err := os.Remove(filepath.Join(r.repoDir, filepath.FromSlash(key))); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	r.h.Stdout = &out
	if code := r.h.Main(ctx, []string{"check-archive", "--instance", "1"}); code != 0 || !strings.Contains(out.String(), "sidecar  "+key+repo.MetaSuffix) {
		t.Fatalf("exit %d: %s%s", code, out.String(), r.stderr.String())
	}
}
