// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native

import (
	"context"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// A history file of the same name is compared by content, not skipped by name (review of 0.5.0, L7): the same bytes are left alone, other bytes are a conflict.
func TestPushHistoryComparesContentNotName(t *testing.T) {
	ctx := context.Background()
	st := repo.NewMemStore()
	l := repo.Lineage{GroupID: 0, SystemIdentifier: "7000000000000000001"}
	files := []historyFile{{name: "00000002.history", body: []byte("1\t0/3000000\tno recovery target specified\n")}}
	pushed, err := pushHistoryFiles(ctx, files, l, st, t.TempDir())
	if err != nil || len(pushed) != 1 {
		t.Fatalf("first push: %v %v", pushed, err)
	}
	pushed, err = pushHistoryFiles(ctx, files, l, st, t.TempDir())
	if err != nil || len(pushed) != 0 {
		t.Fatalf("the same content must be left alone: %v %v", pushed, err)
	}
	other := []historyFile{{name: "00000002.history", body: []byte("1\t0/9000000\tanother system\n")}}
	if _, err = pushHistoryFiles(ctx, other, l, st, t.TempDir()); !errors.Is(err, repo.ErrConflict) {
		t.Fatalf("other content under the same name must be a conflict: %v", err)
	}
}
