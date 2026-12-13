// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

func TestInRecordRequestKeepsTheEffectiveChoices(t *testing.T) {
	r := liveInRecord{ID: 3, Database: "landed", ConnectionID: 9, Options: liveInOptions{Acknowledge: []string{"insert_only:public.nk"}, SourcePublication: "mypub",
		Tables: []livetransfer.InTableReport{
			{Schema: "public", Name: "a", Kind: "distributed", Proposal: &livetransfer.InTableChoice{Schema: "public", Name: "a", Kind: "distributed", Distribution: &livetransfer.InDistribution{Column: "id"}, Ledger: livetransfer.LedgerAppendOnly}},
			{Schema: "public", Name: "gone", Kind: "local", State: "excluded"},
			{Schema: "public", Name: "b", Kind: "local"},
		}}}
	req := r.request()
	if req.Database != "landed" || req.ConnectionID != 9 || req.SourcePublication != "mypub" || len(req.Acknowledge) != 1 {
		t.Fatalf("%+v", req)
	}
	if len(req.Tables) != 2 || req.Tables[0].Distribution == nil || req.Tables[0].Distribution.Column != "id" || req.Tables[1].Name != "b" {
		t.Errorf("the excluded table must not be in the request: %+v", req.Tables)
	}
	if req.Tables[0].Ledger != livetransfer.LedgerAppendOnly {
		t.Errorf("the ledger mode is lost: the recheck would give another digest than the start: %+v", req.Tables[0])
	}
}

func TestInCodesNeverCarryText(t *testing.T) {
	if codeOf(&applier.ErrRowMissing{Table: "t"}) != "row_missing" || codeOf(errStructureChanged) != "structure_changed" || codeOf(applier.ErrFenced) != "fenced" {
		t.Error("codes")
	}
	if codeOf(errors.New("password=secret")) != "stream_interrupted" {
		t.Error("an unknown error must be a generic code")
	}
}

func TestSplitQualifiedName(t *testing.T) {
	if s, n := splitQualifiedName("public.a.b"); s != "public" || n != "a.b" {
		t.Error(s, n)
	}
}

func TestPublicationNamesOfAnIncomingTransfer(t *testing.T) {
	keyed := livetransfer.InTableReport{Schema: "public", Name: "a", HasKey: true}
	keyless := livetransfer.InTableReport{Schema: "public", Name: "b"}
	gone := livetransfer.InTableReport{Schema: "public", Name: "c", State: "excluded"}
	cases := []struct {
		name string
		r    liveInRecord
		want string
	}{
		{"own, keyed only", liveInRecord{ID: 7, Options: liveInOptions{Tables: []livetransfer.InTableReport{keyed, gone}}}, "kingres_xfer_7"},
		{"own, both", liveInRecord{ID: 7, Options: liveInOptions{Tables: []livetransfer.InTableReport{keyed, keyless}}}, "kingres_xfer_7,kingres_xfer_7_i"},
		{"own, keyless only: no publication that does not exist", liveInRecord{ID: 7, Options: liveInOptions{Tables: []livetransfer.InTableReport{keyless}}}, "kingres_xfer_7_i"},
		{"the administrator's publication is the one that is read (review H3)", liveInRecord{ID: 7, Options: liveInOptions{SourcePublication: "mypub", Tables: []livetransfer.InTableReport{keyed, keyless}}}, "mypub"},
	}
	for _, c := range cases {
		if got := strings.Join(c.r.publicationNames(), ","); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
		cmd, err := livetransfer.StartReplicationCommand(c.r.ID, 0x10, c.r.publicationNames()...)
		if err != nil || !strings.Contains(cmd, "publication_names '"+c.want+"'") {
			t.Errorf("%s: %s %v", c.name, cmd, err)
		}
	}
}

// A change that the plan cannot carry is the same on every try: the transfer pauses with change_not_carried; a fence ends the run and touches nothing; only an error that a
// new try can mend opens the stream again (review, the low items on the plan errors).
func TestPlanErrorsPauseTheTransferWithChangeNotCarried(t *testing.T) {
	wrap := func(e error) error { return fmt.Errorf("the stream: %w", e) }
	for name, err := range map[string]error{
		"no key":     wrap(applier.ErrNoKey),
		"duplicate":  wrap(fmt.Errorf("%w: unexpected_duplicate: key inserted twice", applier.ErrPlan)),
		"type":       wrap(fmt.Errorf("%w: column 2 has a type that cannot be written", applier.ErrPlan)),
		"plan error": applier.ErrPlan,
	} {
		v := classifyStreamError(err)
		if v.state != livetransfer.StatePaused || v.code != "change_not_carried" || v.endRun {
			t.Errorf("%s: %+v", name, v)
		}
		if codeOf(err) != "change_not_carried" {
			t.Errorf("%s: the detail is %q", name, codeOf(err))
		}
		rec := &fakeKeepRecords{sums: map[int64]livetransfer.Summary{5: {State: livetransfer.StateStreaming}}}
		keepRuntime(rec, &fakeKeepSteps{}).failStream(context.Background(), liveInRecord{ID: 5, State: livetransfer.StateStreaming}, err)
		if len(rec.moves) != 1 || rec.moves[0] != "streaming>paused:change_not_carried" {
			t.Errorf("%s: moves %v", name, rec.moves)
		}
	}
	if v := classifyStreamError(wrap(applier.ErrFenced)); !v.endRun || v.state != "" {
		t.Errorf("a fence ends the run and moves nothing: %+v", v)
	}
	if v := classifyStreamError(errors.New("connection reset")); v.state != "" || v.endRun {
		t.Errorf("a transient error is tried again: %+v", v)
	}
	if v := classifyStreamError(&applier.ErrRowMissing{}); v.state != livetransfer.StateBroken {
		t.Errorf("row_missing breaks the transfer: %+v", v)
	}
}

func TestRecoveredC0TakesTheConfirmedPositionOnlyWhenNoneWasRecorded(t *testing.T) {
	if c, ok := recoveredC0("", "0/1A2B3C"); !ok || c != "0/1A2B3C" {
		t.Errorf("a slot found without a recorded point gives its confirmed position: %q %v", c, ok)
	}
	if _, ok := recoveredC0("0/10", "0/1A2B3C"); ok {
		t.Error("a recorded point is never replaced")
	}
	for _, bad := range []string{"", "nonsense"} {
		if _, ok := recoveredC0("", bad); ok {
			t.Errorf("%q is not a position", bad)
		}
	}
}

// The postcopy is asked for a bounded number of times: a task that is accepted counts, a task that is still running (busy) does not; then the transfer pauses with the
// code that the step of the indexes recorded, and an administrator can resume it.
func TestPostcopyGivesUpAfterBoundedTriesWithTheCode(t *testing.T) {
	d := "indexes_failed:42501"
	rec := &fakeKeepRecords{sums: map[int64]livetransfer.Summary{9: {State: livetransfer.StateCopying, Detail: &d}}}
	rt := keepRuntime(rec, &fakeKeepSteps{})
	calls, busy := 0, false
	rt.submit = func(_ context.Context, kind string, id int64, _ livetransfer.TaskInput, _ string) error {
		calls++
		if busy {
			return livetransfer.ErrBusy
		}
		return nil
	}
	r := liveInRecord{ID: 9, State: livetransfer.StateCopying}
	busy = true
	for i := 0; i < 20; i++ {
		if err := rt.postcopyAttempt(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	if len(rec.moves) != 0 {
		t.Fatalf("a task that is running is not a failed try: %v", rec.moves)
	}
	busy = false
	for i := 0; i < maxPostcopyTries; i++ {
		if err := rt.postcopyAttempt(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	if len(rec.moves) != 0 {
		t.Fatalf("it gave up too early: %v", rec.moves)
	}
	before := calls
	if err := rt.postcopyAttempt(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if calls != before || len(rec.moves) != 1 || rec.moves[0] != "copying>paused:postcopy_failed:42501" {
		t.Fatalf("after %d tries the transfer pauses with the code and asks no more: calls %d>%d moves %v", maxPostcopyTries, before, calls, rec.moves)
	}
	if got := postcopyDetail(nil); got != "postcopy_failed:unknown" {
		t.Errorf("no recorded code: %q", got)
	}
}
