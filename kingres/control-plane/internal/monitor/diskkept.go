// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package monitor

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// KeptReading is a snapshot of a database, or a state kept before a going back, that holds disk space on this server (phase 23, 12.4): the alert diskSpaceLow names them,
// largest first, as the things to delete.
type KeptReading struct {
	Database string
	ID       int64
	Label    string
	// BeforeGoBack says that the row is a state kept before a going back and not a snapshot an administrator took.
	BeforeGoBack bool
	Bytes        int64
}

// keptLimit is how many entries the text of the alert names; the rest is counted.
const keptLimit = 5

// keptSentence is the sentence that diskSpaceLow adds when snapshots or kept states are on the server. It is empty when there are none.
func keptSentence(kept []KeptReading) string {
	if len(kept) == 0 {
		return ""
	}
	sorted := append([]KeptReading(nil), kept...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Bytes > sorted[j].Bytes })
	var parts []string
	var total int64
	for i, k := range sorted {
		total += k.Bytes
		if i >= keptLimit {
			continue
		}
		what := "snapshot"
		if k.BeforeGoBack {
			what = "state kept before a going back"
		}
		parts = append(parts, fmt.Sprintf("%s %d of database %s (%s, %d bytes)", what, k.ID, k.Database, labelOrNone(k.Label), k.Bytes))
	}
	more := ""
	if len(sorted) > keptLimit {
		more = fmt.Sprintf(" and %d more", len(sorted)-keptLimit)
	}
	return fmt.Sprintf(" Snapshots and kept states hold %d bytes on this server, largest first: %s%s. Deleting one frees its space at once; a delete is never held up by other work.", total, strings.Join(parts, "; "), more)
}

func labelOrNone(l string) string {
	if l == "" {
		return "no label"
	}
	return "label " + strconv.Quote(l)
}

// ReadKept reads the snapshots whose copy on this server is recorded in the sizes of the row (the server that took the copy of a group), for diskSpaceLow. A standby that
// holds the same copy is not named: the row records the server of the primary at the copy.
func ReadKept(ctx context.Context, sys *pgx.Conn, host string) ([]KeptReading, error) {
	rows, err := sys.Query(ctx, `SELECT id, database_name, label, kind, sizes FROM kingres_cp.db_snapshot WHERE state IN ('ready', 'incomplete') ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KeptReading
	for rows.Next() {
		var k KeptReading
		var kind string
		var raw []byte
		if err := rows.Scan(&k.ID, &k.Database, &k.Label, &kind, &raw); err != nil {
			return nil, err
		}
		var sizes map[string]struct {
			Server string `json:"server"`
			Bytes  int64  `json:"bytes"`
		}
		_ = json.Unmarshal(raw, &sizes)
		for _, s := range sizes {
			if s.Server == host {
				k.Bytes += s.Bytes
			}
		}
		if k.Bytes == 0 {
			continue
		}
		k.BeforeGoBack = kind == "beforeGoBack"
		out = append(out, k)
	}
	return out, rows.Err()
}
