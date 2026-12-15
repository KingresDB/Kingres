// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
)

// Review of 0.5.1 (second review, finding 1): the handler of the migration watch tells the watch when the alert could not be written, so that the watch repeats the
// report (raise or clear) on a later pass, and tells it nothing when it was written.
func TestReportSystemMigrationReturnsTheWriteError(t *testing.T) {
	fail := true
	sys := alertSys(func(context.Context, func(*pgx.Conn) error) error {
		if fail {
			return errSystemStandby
		}
		return nil
	})
	h := reportSystemMigration(sys, "s1", slog.New(slog.DiscardHandler))
	for _, r := range []cluster.MigrateReport{{Stuck: true, Since: time.Now(), Err: errors.New("x")}, {Since: time.Now()}} {
		if err := h(context.Background(), r); !errors.Is(err, errSystemStandby) {
			t.Fatalf("stuck=%v: got %v, want the write error", r.Stuck, err)
		}
	}
	fail = false
	for _, r := range []cluster.MigrateReport{{Stuck: true, Since: time.Now()}, {Since: time.Now()}} {
		if err := h(context.Background(), r); err != nil {
			t.Fatalf("stuck=%v: %v", r.Stuck, err)
		}
	}
}
