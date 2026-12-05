// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
)

// The map group is one of the instances that a cluster restore stops, and the system database is in it: after the stop the repository and the servers of the primaries
// come from the journal, and nothing is asked of the system database (found by the first cluster test of the restore of a cluster, which failed at the step after the stop
// with "connection refused" on the system database).
func TestAClusterRestoreReadsTheRepositoryAndThePrimariesFromItsJournalAfterTheStop(t *testing.T) {
	spec := RepoSpec{ID: 7, Name: "bk", Kind: "directory", Directory: "/x/repo"}
	b, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	tk := &Tasks{Sys: func(context.Context, func(*pgx.Conn) error) error { asked++; return errors.New("connection refused") }}
	r := &rcRun{t: tk, in: RestoreClusterInput{RepositoryID: 7}, groups: []restoreplan.GroupPlan{{GroupID: 0}, {GroupID: 1}},
		j: restorestate.Journal{Repo: b, Primaries: map[int]string{0: "10.0.0.1", 1: "10.0.0.2"}}}
	got, err := r.spec(context.Background())
	if err != nil || got.Directory != "/x/repo" {
		t.Fatalf("the repository was not taken from the journal: %v %v", got, err)
	}
	prim, err := r.servers(context.Background())
	if err != nil || prim[1] != "10.0.0.2" {
		t.Fatalf("the primaries were not taken from the journal: %v %v", prim, err)
	}
	if asked != 0 {
		t.Fatalf("the system database was asked %d times after the stop", asked)
	}
	// a journal of another repository is not used
	r.in.RepositoryID = 8
	if _, err := r.spec(context.Background()); err == nil || asked == 0 {
		t.Fatalf("the journal of repository 7 was used for repository 8 (asked %d, err %v)", asked, err)
	}
}
