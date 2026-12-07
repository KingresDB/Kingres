// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"reflect"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/abandon"
)

func TestSplitBackupExit(t *testing.T) {
	rest, x, err := splitBackupExit([]string{"-data-dir", "/d", "-abandon-archive", "3", "-confirm=3 abandon", "-reason", "disk full", "-pg-bin-dir=/b"})
	if err != nil || x.kind != abandon.KindArchive || x.instance != 3 || x.confirm != "3 abandon" || x.reason != "disk full" {
		t.Fatalf("%+v %v", x, err)
	}
	if !reflect.DeepEqual(rest, []string{"-data-dir", "/d", "-pg-bin-dir=/b"}) {
		t.Fatalf("the settings of the server were not left alone: %v", rest)
	}
	if _, x, err := splitBackupExit([]string{"--summaries-off=7"}); err != nil || x.kind != abandon.KindSummaries || x.instance != 7 {
		t.Fatalf("%+v %v", x, err)
	}
	for _, bad := range [][]string{{"-abandon-archive", "x"}, {"-abandon-archive"}, {"-abandon-archive", "1", "-summaries-off", "1"}, {"-confirm", "1 abandon"}, {"-abandon-archive", "-1"}} {
		if _, _, err := splitBackupExit(bad); err == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
	if rest, x, err := splitBackupExit([]string{"-data-dir", "/d"}); err != nil || x.kind != "" || len(rest) != 2 {
		t.Fatalf("%v %+v %v", rest, x, err)
	}
}

func TestSplitBackupExitTakesTheRestoreRollback(t *testing.T) {
	rest, x, err := splitBackupExit([]string{"-data-dir", "/d", "-rollback-restore", "12", "-confirm", "12 rollback", "-reason=the replay failed"})
	if err != nil || x.kind != kindRestoreRollback || x.instance != 12 || x.confirm != "12 rollback" || x.reason != "the replay failed" || len(rest) != 2 {
		t.Fatalf("%v %+v %v", rest, x, err)
	}
	for _, bad := range [][]string{{"-rollback-restore", "x"}, {"-rollback-restore"}, {"-rollback-restore", "1", "-abandon-archive", "1"}, {"-summaries-off", "1", "-rollback-restore", "1"}} {
		if _, _, err := splitBackupExit(bad); err == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
}
