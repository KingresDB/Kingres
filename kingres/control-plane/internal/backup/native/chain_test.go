// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// L1 of the review: the directories that the record of a backup lists are made below the directory of the backup, never outside it.
func TestFetchChainRefusesADirectoryThatLeavesTheBackup(t *testing.T) {
	root := t.TempDir()
	repoDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(repoDir, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := repo.NewDirStore(repoDir, repo.DirOptions{})
	if err != nil {
		t.Fatal(err)
	}
	l := repo.Lineage{GroupID: 0, SystemIdentifier: "7000000000000000001"}
	ctx := context.Background()
	for _, bad := range []string{"../escaped", "/abs", "a/../../escaped"} {
		rec := repo.BackupRecord{Format: 1, Lineage: l, Label: "20261202T100000Z-F", Kind: repo.KindFull, Dirs: []string{"base", bad}, StartedAt: time.Now(), FinishedAt: time.Now()}
		if err := repo.WriteBackupComplete(ctx, st, rec); err != nil {
			t.Fatal(err)
		}
		e := New(Options{DataDir: root})
		dest := filepath.Join(root, "dest")
		_, err := e.FetchChain(ctx, engine.Lineage{Repository: engine.Repository{Kind: "directory", Directory: repoDir, Base: root}, GroupID: 0, SystemIdentifier: l.SystemIdentifier}, rec.Label, dest)
		if err == nil || !strings.Contains(err.Error(), "names the directory") {
			t.Fatalf("%q: %v", bad, err)
		}
		if _, serr := os.Stat(filepath.Join(root, "escaped")); serr == nil {
			t.Fatalf("%q: a directory was made outside the backup", bad)
		}
		_ = os.RemoveAll(dest)
	}
}
