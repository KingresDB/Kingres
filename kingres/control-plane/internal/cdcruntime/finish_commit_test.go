// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcrun"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

// fakeCutRecs answers only what finishCommit reads and writes of the cutover record.
type fakeCutRecs struct {
	CutRecords
	cut     cdcstore.Cutover
	updates []cdcstore.CutoverUpdate
}

func (f *fakeCutRecs) OpenCutover(context.Context, int64) (cdcstore.Cutover, error) {
	return f.cut, nil
}
func (f *fakeCutRecs) UpdateCutover(_ context.Context, _ int64, u cdcstore.CutoverUpdate) error {
	f.updates = append(f.updates, u)
	return nil
}

func TestFinishCommitNeedsAViewThatWatchedSinceTheProof(t *testing.T) {
	proofAt := time.Now().Add(-time.Minute)
	p := cce.Position{Kind: cce.KindSQLServer, Order: []byte{0, 0, 0, 9}}
	run := func(a *cdcrun.Activity) (error, *runRecs, *fakeCutRecs) {
		d, rr, _ := nativeDriver("cutover")
		fc := &fakeCutRecs{cut: cdcstore.Cutover{Phase: "ready", ProofAt: &proofAt, LevelTarget: posJSON(p)}}
		d.Cut = fc
		d.Target = func(context.Context, string) (*pgx.Conn, error) { return nil, nil }
		d.Stream = func(int64) *cdcrun.Activity { return a }
		return d.finishCommit(context.Background(), TaskInput{MirrorID: 4}), rr, fc
	}
	// a view that began after the proof (a restart or another leader) and saw no writer: it cannot vouch, so the point of no return is not passed
	err, rr, fc := run(cdcrun.NewActivity(time.Now()))
	if err == nil || !strings.Contains(err.Error(), "did not watch") {
		t.Fatalf("an unwatched view passed: %v", err)
	}
	for _, u := range fc.updates {
		if u.Phase == "finishing" {
			t.Fatal("the phase moved to finishing")
		}
	}
	if len(rr.changes) != 0 {
		t.Fatalf("the mirror moved: %v", rr.changes)
	}
	// a view that watched since before the proof and saw a writer above the level
	w := cdcrun.NewActivity(proofAt.Add(-time.Hour))
	w.Beat(time.Now())
	w.Data(time.Now(), []byte{0, 0, 0, 10})
	if err, _, _ = run(w); err == nil || !strings.Contains(err.Error(), "arrived after the proof") {
		t.Fatalf("a writer passed: %v", err)
	}
	// a view that watched and saw nothing above the level goes on
	q := cdcrun.NewActivity(proofAt.Add(-time.Hour))
	q.Beat(time.Now())
	err, rr, _ = run(q)
	if err != nil || len(rr.changes) != 1 || !strings.Contains(rr.changes[0], "finishing") {
		t.Fatalf("a quiet watched view: %v %v", err, rr.changes)
	}
}
