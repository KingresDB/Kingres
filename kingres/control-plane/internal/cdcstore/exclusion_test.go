// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcstore_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdccutover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnames"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

// sqlState of each placeholder code of the migration 0062 (taken at the merge).
var exclusionState = map[string]string{cdcnames.CodeA: "KX031", cdcnames.CodeB: "KX032", cdcnames.CodeC: "KX033"}

// TestExclusionRowsMatchTheGoRules runs the trigger of migration 0062 and cdcnames.Refuses on the same cases: every operation that a row names, in every state of a
// mirror, against a mirrored table and an unrelated one, with and without endMirrors. A change of one is a change of the other (the same rule as phase 23's test).
func TestExclusionRowsMatchTheGoRules(t *testing.T) {
	r, db := newRecords(t)
	ctx := context.Background()
	s, _ := r.CreateSource(ctx, src(), who)
	m, err := r.CreateMirror(ctx, cdcstore.MirrorInput{Name: "m1", SourceID: s.ID, Database: "target"}, who)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.AddTables(ctx, m.ID, []cdcstore.TableInput{{SourceSchema: "app", SourceTable: "orders", TargetSchema: "app", TargetTable: "orders", Kind: "distributed", StructureDigest: "d"}}); err != nil {
		t.Fatal(err)
	}
	states := []string{"draft", "preflight", "ready", "preparing", "snapshotting", "streaming", "degraded", "paused", "stopping", "stopped", "cutover", "finishing", "finished", "broken", "failed"}
	ops := append(cdcnames.Operations(), "database.create", "table.export", "cdc.stop", "cdc.cutover")
	n := 0
	for _, st := range states {
		if _, err := db.Exec(ctx, `UPDATE kingres_cp.cdc_mirror SET state = $1`, st); err != nil {
			t.Fatal(err)
		}
		for _, op := range ops {
			for _, c := range []struct {
				mirrored, endMirrors bool
			}{{true, false}, {false, false}, {true, true}} {
				subjType, subjID, input := "cluster", fmt.Sprintf("c%d", n), `{}`
				switch {
				case len(op) > 6 && (op[:6] == "table." || op == "partition.maintain"):
					subjType, subjID = "table", "target/app.orders"
					if !c.mirrored {
						subjID = "target/app.other"
					}
				case op == "schema.move":
					input = `{"database":"target"}`
				case len(op) > 9 && op[:9] == "database.":
					subjType, subjID, input = "database", "target", `{"database":"target"}`
				case len(op) > 7 && op[:7] == "backup.":
					input = `{"database":"target"}`
					if c.endMirrors {
						input = `{"database":"target","endMirrors":"true"}`
					}
				}
				n++
				_, err := db.Exec(ctx, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, input, created_by) VALUES ($1, 'pending', $2, $3, $4::jsonb, 'test')`,
					op, subjType, subjID, input)
				ref, want := cdcnames.Refuses(cdccutover.State(st), op, c.mirrored || isClusterWide(op), c.endMirrors)
				var pe *pgconn.PgError
				got := ""
				if errors.As(err, &pe) {
					got = pe.Code
				} else if err != nil {
					t.Fatalf("%s/%s: %v", st, op, err)
				}
				if !want {
					if got != "" {
						t.Errorf("state %s, %s mirrored=%v end=%v: refused with %s, the Go rules allow it", st, op, c.mirrored, c.endMirrors, got)
					}
				} else if got != exclusionState[ref.Code] {
					t.Errorf("state %s, %s mirrored=%v end=%v: SQLSTATE %q, the Go rules say %s", st, op, c.mirrored, c.endMirrors, got, ref.Code)
				}
				if err == nil {
					if _, err := db.Exec(ctx, `UPDATE kingres_cp.task SET state = 'done' WHERE subject_id = $1 AND kind = $2`, subjID, op); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
	}
}

// isClusterWide: the operations that touch every mirrored table whatever they name.
func isClusterWide(op string) bool {
	switch op {
	case "rebalance", "server.drain", "bucket.move", "bucket.split", "schema.move":
		return true
	}
	return false
}
