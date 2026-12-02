// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgstore

import (
	"context"
	"testing"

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
			('liveTransfer.copyWorkers', '99'), ('liveTransfer.giveWay', 'false'), ('liveTransfer.maxRetainedWalBytes', '2147483648')`,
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
}
