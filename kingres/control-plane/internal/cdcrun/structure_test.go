// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

type structStore struct {
	Store
	digest  string
	blocked []string
	events  []string
}

func (s *structStore) RecordStructure(_ context.Context, _ int64, _, _, digest string, _ json.RawMessage) (bool, string, error) {
	if s.digest == "" {
		s.digest = digest
		return false, "", nil
	}
	return s.digest != digest, s.digest, nil
}
func (s *structStore) BlockTable(_ context.Context, _ int64, schema, table, code string, _ []byte) error {
	s.blocked = append(s.blocked, schema+"."+table+" "+code)
	return nil
}
func (s *structStore) AppendEvent(_ context.Context, _ int64, code, _ string, _ any) error {
	s.events = append(s.events, code)
	return nil
}

func structOf(cols ...string) *cce.Structure {
	st := &cce.Structure{ID: 1, Table: cce.TableName{Schema: "app", Name: "t"}}
	for i, c := range cols {
		st.Columns = append(st.Columns, cce.Column{Name: c, Ordinal: i + 1, SourceType: "int", KeyOrdinal: map[bool]int{true: 1}[i == 0]})
	}
	return st
}

// Review rev25mir H4 (rule C8): an added or a dropped column of the source blocks the table with structure_changed and pauses the mirror, or skips it under onBlockedTable = skip.
func TestAStructureChangeBlocksTheTableAndPausesOrSkips(t *testing.T) {
	mk := func(blocked cdcmirror.OnBlocked) (*Runner, *state, *structStore) {
		fs := &structStore{}
		st := &state{m: cdcstore.Mirror{OnBlockedTable: string(blocked), State: "streaming"}, tables: map[string]*entry{"app.t": {rec: cdcstore.TableRecord{SourceSchema: "app", SourceTable: "t", State: "mirrored"}}}}
		return &Runner{Store: fs, MirrorID: 5}, st, fs
	}
	r, st, fs := mk(cdcmirror.BlockedPause)
	if skip, err := r.checkStructure(context.Background(), st, "app.t", structOf("id", "a")); skip || err != nil {
		t.Fatalf("the first structure is recorded: %v %v", skip, err)
	}
	if skip, err := r.checkStructure(context.Background(), st, "app.t", structOf("id", "a")); skip || err != nil {
		t.Fatalf("the same structure is no change: %v %v", skip, err)
	}
	_, err := r.checkStructure(context.Background(), st, "app.t", structOf("id", "a", "b"))
	if p, ok := IsPause(err); !ok || p.Code != "structure_changed" || p.Table != "app.t" {
		t.Fatalf("an added column pauses the mirror: %v", err)
	}
	if len(fs.blocked) != 1 || fs.blocked[0] != "app.t structure_changed" || fs.events[0] != "structure_changed" || st.tables["app.t"].rec.State != "blocked" {
		t.Fatalf("%v %v", fs.blocked, fs.events)
	}
	r, st, fs = mk(cdcmirror.BlockedSkip)
	_, _ = r.checkStructure(context.Background(), st, "app.t", structOf("id", "a"))
	if skip, err := r.checkStructure(context.Background(), st, "app.t", structOf("id")); !skip || err != nil {
		t.Fatalf("a dropped column under skip: the other tables go on: %v %v", skip, err)
	}
	// a mirror in a cutover does not pause: the table is blocked and the readiness check finds it
	r, st, _ = mk(cdcmirror.BlockedPause)
	st.m.State = "cutover"
	_, _ = r.checkStructure(context.Background(), st, "app.t", structOf("id", "a"))
	if skip, err := r.checkStructure(context.Background(), st, "app.t", structOf("id", "b")); !skip || err != nil {
		t.Fatalf("%v %v", skip, err)
	}
}

// Review rev25mir M2: a table that has no row copied is emptied by the run that starts its copy, never by a task under a running applier.
func TestFreshCopiesAreTheTablesWithNoRowCopied(t *testing.T) {
	st := &state{tables: map[string]*entry{
		"app.a": {rec: cdcstore.TableRecord{RowsCopied: 0}},
		"app.b": {rec: cdcstore.TableRecord{RowsCopied: 40}},
		"app.c": {rec: cdcstore.TableRecord{RowsCopied: 0}},
	}}
	got := freshCopies(st, []string{"app.c", "app.a", "app.b", "app.gone"})
	if len(got) != 2 || got[0] != "app.a" || got[1] != "app.c" {
		t.Fatalf("%v", got)
	}
}

// Review rev25mir L3: a truncate of a half-copied table of a runner kind blocks it and pauses, instead of leaving it snapshotting for ever.
func TestTruncateOfASnapshottingTableOfARunnerKindBlocksIt(t *testing.T) {
	fs := &structStore{}
	st := &state{tables: map[string]*entry{"app.t": {rec: cdcstore.TableRecord{SourceSchema: "app", SourceTable: "t", State: "snapshotting"}}}}
	e := &effects{r: &Runner{Store: fs, MirrorID: 3, Open: func(context.Context, OpenArgs) (*Opened, error) { return nil, nil }}, s: st}
	err := e.RestartSnapshot(context.Background(), "app.t")
	if p, ok := IsPause(err); !ok || p.Code != "truncate_seen" || len(fs.blocked) != 1 || st.tables["app.t"].rec.State != "blocked" {
		t.Fatalf("%v %v", err, fs.blocked)
	}
}

func TestThePollLooksOnlyAtTablesThatCanStillChange(t *testing.T) {
	st := &state{tables: map[string]*entry{
		"app.a": {rec: cdcstore.TableRecord{State: "mirrored"}},
		"app.b": {rec: cdcstore.TableRecord{State: "excluded"}},
		"app.c": {rec: cdcstore.TableRecord{State: "blocked", BlockedCode: "structure_changed"}},
		"app.d": {rec: cdcstore.TableRecord{State: "blocked", BlockedCode: "truncate_seen"}},
		"app.e": {rec: cdcstore.TableRecord{State: "snapshotting"}},
		"app.f": {rec: cdcstore.TableRecord{State: "released"}},
	}}
	got := pollTables(st)
	if len(got) != 3 || got[0] != "app.a" || got[1] != "app.d" || got[2] != "app.e" {
		t.Fatalf("got %v", got)
	}
}
