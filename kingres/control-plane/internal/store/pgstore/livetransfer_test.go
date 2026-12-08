// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgstore

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The live transfer settings come from the rows of kingres_cp.cluster_setting: defaults while there is none, the stored value where
// there is one, and a damaged row (a value outside its range) changes nothing.
func TestIntegrationLiveTransferSettings(t *testing.T) {
	s := newTestStore(t)
	st, err := s.ClusterSettings(ctx(t))
	if err != nil || st.LiveTransfer == nil || st.LiveTransfer.Enabled || st.LiveTransfer.MaxActive != 2 || !st.LiveTransfer.GiveWay {
		t.Fatalf("defaults: %+v, %v", st.LiveTransfer, err)
	}
	// The fixture is a catalog without the table of the settings: make it, and remove it again.
	c := pgtest.FixtureConnect(t, "kingres_cp")
	for _, q := range []string{
		`CREATE TABLE kingres_cp.cluster_setting (key text PRIMARY KEY, value jsonb NOT NULL, updated_at timestamptz NOT NULL DEFAULT now())`,
		`GRANT SELECT ON kingres_cp.cluster_setting TO cp_service`,
		`INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ('liveTransfer.enabled', 'true'), ('liveTransfer.maxActive', '5'),
			('liveTransfer.copyWorkers', '99'), ('liveTransfer.giveWay', 'false'), ('liveTransfer.maxRetainedWalBytes', '2147483648'), ('liveTransfer.applyMaxTps', 'null'), ('liveTransfer.fromTheFuture', '1')`,
	} {
		if _, err := c.Exec(ctx(t), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	t.Cleanup(func() { _, _ = c.Exec(context.Background(), `DROP TABLE kingres_cp.cluster_setting`) })
	st, err = s.ClusterSettings(ctx(t))
	if err != nil || st.LiveTransfer == nil {
		t.Fatalf("%+v, %v", st.LiveTransfer, err)
	}
	l := st.LiveTransfer
	if !l.Enabled || l.MaxActive != 5 || l.GiveWay || l.MaxRetainedWalBytes != 2<<30 {
		t.Errorf("stored values: %+v", l)
	}
	if l.CopyWorkers != 4 {
		t.Errorf("a value outside its range (99, the range is 1 to 16) must leave the default: %d", l.CopyWorkers)
	}
	// A damaged row is logged once for each read, naming the setting and not the value.
	var buf bytes.Buffer
	dsn, err := setupFixture(t)
	if err != nil {
		t.Fatal(err)
	}
	logged, err := New(Options{DSN: dsn, Logger: slog.New(slog.NewTextHandler(&buf, nil)), PanelPort: "8091", Version: "test", Started: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(logged.Close)
	if _, err := logged.ClusterSettings(ctx(t)); err != nil {
		t.Fatal(err)
	}
	// Read again: a row that stays as it is is not logged again, and what the log says is said once.
	if _, err := logged.ClusterSettings(ctx(t)); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if strings.Count(out, "is not a setting of the live transfer") != 1 || strings.Contains(out, "fromTheFuture is damaged") {
		t.Errorf("an unknown row is called unknown, once: %s", out)
	}
	if strings.Count(out, "is damaged and is ignored") != 2 || !strings.Contains(out, "liveTransfer.copyWorkers") || !strings.Contains(out, "liveTransfer.applyMaxTps") ||
		strings.Contains(out, "liveTransfer.maxActive") || strings.Contains(out, "99") {
		t.Errorf("the log of damaged rows: %s", out)
	}
}
