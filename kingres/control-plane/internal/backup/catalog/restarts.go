// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restartcard"
)

// KeyRestarts is the cluster setting that holds the last reading of what the instances of every server wait for (design 9.3). It is a reading, not a setting: each server's
// monitor writes it through the leader, and every server reads it from its copy of the system database to make the card of the overview.
const KeyRestarts = "backup.restarts"

// ReadingStale is how old a reading may be and still be shown: a server that has not reported for this long is not described by what it said last.
const ReadingStale = 15 * time.Minute

// ReadingRefresh is how often an unchanged reading is written again, so that its time stays fresh without a write at every pass of every server.
const ReadingRefresh = 5 * time.Minute

// Reading is what one server said about its instances.
type Reading struct {
	At    time.Time          `json:"at"`
	Items []restartcard.Item `json:"items"`
}

// SaveReading records the reading of one server. An unchanged reading is written again only when the one in the table is older than ReadingRefresh (every server reports
// every minute, and every write is replicated to every server).
func SaveReading(ctx context.Context, db DB, server string, at time.Time, items []restartcard.Item) error {
	if items == nil {
		items = []restartcard.Item{}
	}
	cur, err := LoadReadings(ctx, db)
	if err != nil {
		return err
	}
	if old, ok := cur[server]; ok && at.Sub(old.At) < ReadingRefresh && sameItems(old.Items, items) {
		return nil
	}
	b, err := json.Marshal(Reading{At: at.UTC(), Items: items})
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ($1, jsonb_build_object($2::text, $3::jsonb))
		ON CONFLICT (key) DO UPDATE SET value = jsonb_set(CASE WHEN jsonb_typeof(kingres_cp.cluster_setting.value) = 'object' THEN kingres_cp.cluster_setting.value ELSE '{}'::jsonb END,
			ARRAY[$2::text], $3::jsonb), updated_at = now()`, KeyRestarts, server, string(b))
	return err
}

func sameItems(a, b []restartcard.Item) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// LoadReadings reads the readings of every server, by server.
func LoadReadings(ctx context.Context, db DB) (map[string]Reading, error) {
	var raw []byte
	err := db.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = $1`, KeyRestarts).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return map[string]Reading{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]Reading{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// CurrentItems returns the items of the readings that are not stale at now, for restartcard.Build. Servers are read in no particular order: Build sorts.
func CurrentItems(readings map[string]Reading, now time.Time) []restartcard.Item {
	var out []restartcard.Item
	for _, r := range readings {
		if now.Sub(r.At) > ReadingStale {
			continue
		}
		out = append(out, r.Items...)
	}
	return out
}
