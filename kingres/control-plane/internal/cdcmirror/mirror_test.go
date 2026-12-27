// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcmirror

import (
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdccutover"
)

func codeOf(err error) string { return cdccutover.CodeOf(err) }

func TestApplyTable(t *testing.T) {
	ok := map[[2]string]State{
		{"draft", "preflightCdcMirror"}: Preflight, {"ready", "preflightCdcMirror"}: Preflight, {"failed", "preflightCdcMirror"}: Preflight,
		{"ready", "startCdcMirror"}:     Preparing,
		{"streaming", "pauseCdcMirror"}: Paused, {"snapshotting", "pauseCdcMirror"}: Paused, {"degraded", "pauseCdcMirror"}: Paused,
		{"paused", "resumeCdcMirror"}:  Streaming,
		{"streaming", "stopCdcMirror"}: Stopping, {"paused", "stopCdcMirror"}: Stopping, {"broken", "stopCdcMirror"}: Stopping, {"degraded", "stopCdcMirror"}: Stopping,
		{"snapshotting", "stopCdcMirror"}: Stopping, {"preparing", "stopCdcMirror"}: Stopping,
		{"streaming", "resnapshotCdcMirror"}: Snapshotting, {"broken", "resnapshotCdcMirror"}: Snapshotting, {"paused", "resnapshotCdcMirror"}: Snapshotting,
		{"draft", "updateCdcMirror"}: Draft, {"ready", "updateCdcMirror"}: Ready, {"paused", "updateCdcMirror"}: Paused,
		{"stopped", "deleteCdcMirror"}: Stopped, {"finished", "deleteCdcMirror"}: Finished, {"draft", "deleteCdcMirror"}: Draft, {"ready", "deleteCdcMirror"}: Ready, {"degraded", "resnapshotCdcMirror"}: Snapshotting, {"failed", "deleteCdcMirror"}: Failed,
	}
	reqs := []Request{ReqPreflight, ReqStart, ReqPause, ReqResume, ReqStop, ReqResnapshot, ReqUpdate, ReqDelete}
	for _, s := range cdccutover.AllStates {
		for _, r := range reqs {
			got, err := Apply(s, r)
			want, allowed := ok[[2]string{string(s), string(r)}]
			// the cutover's rules come first
			if s == Cutover && (r == ReqPause || r == ReqStop || r == ReqResnapshot || r == ReqUpdate || r == ReqDelete) {
				if codeOf(err) != cdccutover.CodeCutoverOpen {
					t.Errorf("%s %s: %v, want cutover_open", s, r, err)
				}
				continue
			}
			if s == Finishing {
				if codeOf(err) != cdccutover.CodeFinishCommit {
					t.Errorf("%s %s: %v, want finish_committed", s, r, err)
				}
				continue
			}
			switch {
			case allowed && (err != nil || got != want):
				t.Errorf("%s %s: %s %v, want %s", s, r, got, err, want)
			case !allowed && err == nil:
				t.Errorf("%s %s accepted (-> %s)", s, r, got)
			case !allowed && (r == ReqUpdate || r == ReqDelete) && codeOf(err) != CodeMirrorActive:
				t.Errorf("%s %s: code %q, want mirror_active", s, r, codeOf(err))
			case !allowed && r != ReqUpdate && r != ReqDelete && codeOf(err) != CodeInvalidState:
				t.Errorf("%s %s: code %q", s, r, codeOf(err))
			}
		}
	}
	// a mirror left snapshotting by a copy again that was refused (releases up to 0.5.6): pause then resume leads back, and it can be stopped
	if p, err := Apply(Snapshotting, ReqPause); err != nil || p != Paused {
		t.Errorf("%v %v", p, err)
	}
	if p, err := Apply(Paused, ReqResume); err != nil || p != Streaming {
		t.Errorf("%v %v", p, err)
	}
	if p, err := Apply(Snapshotting, ReqStop); err != nil || p != Stopping {
		t.Errorf("%v %v", p, err)
	}
	// a stopped or finished or failed mirror cannot be paused, and a finished one is deleted at once
	if _, err := Apply(Stopped, ReqPause); err == nil {
		t.Error("pause of a stopped mirror")
	}
}

func TestSettingsApplicable(t *testing.T) {
	for _, s := range cdccutover.AllStates {
		_, err := Apply(s, ReqSettings)
		want := s == Snapshotting || s == Streaming || s == Degraded || s == Paused || s == Cutover
		if s == Finishing {
			if codeOf(err) != cdccutover.CodeFinishCommit {
				t.Errorf("finishing: %v", err)
			}
			continue
		}
		if (err == nil) != want {
			t.Errorf("%s: settings applicable %v, got err %v", s, want, err)
		}
		if err != nil && codeOf(err) != CodeSettingsNotApplic {
			t.Errorf("%s: code %q", s, codeOf(err))
		}
	}
	for _, s := range []State{Draft, Ready, Paused} {
		if !OtherSettingsApplicable(s) {
			t.Errorf("%s", s)
		}
	}
	if OtherSettingsApplicable(Streaming) || OtherSettingsApplicable(Stopped) {
		t.Error("onBlockedTable and the others change only while draft, ready or paused")
	}
}

func TestEffectiveOnTruncate(t *testing.T) {
	cases := []struct{ mirror, table, want OnTruncate }{
		{TruncBlock, TruncInherit, TruncBlock}, {TruncApply, TruncInherit, TruncApply}, {TruncBlock, TruncApply, TruncApply}, {TruncApply, TruncBlock, TruncBlock},
		{"", TruncInherit, TruncBlock}, // the default of decision P25-6 is block
	}
	for _, c := range cases {
		if got := EffectiveOnTruncate(c.mirror, c.table); got != c.want {
			t.Errorf("%q/%q: %q", c.mirror, c.table, got)
		}
	}
}

func TestTruncateDecisions(t *testing.T) {
	mirrored := Table{Name: "t", State: TableMirrored}
	// the default: block, and the whole mirror pauses (P25-6 and P25-11)
	d := OnTruncateEvent(TruncBlock, BlockedPause, mirrored)
	if d.Action != ActPauseMirror || !d.Block || d.Code != "truncate_seen" || d.MirrorState != Paused {
		t.Fatalf("block+pause: %+v", d)
	}
	// apply: the truncate is applied, the table is not blocked
	d = OnTruncateEvent(TruncApply, BlockedPause, mirrored)
	if d.Action != ActApplyTruncate || d.Block {
		t.Fatalf("apply: %+v", d)
	}
	// a per-table override beats the mirror
	d = OnTruncateEvent(TruncBlock, BlockedPause, Table{Name: "t", State: TableMirrored, OnTruncate: TruncApply})
	if d.Action != ActApplyTruncate {
		t.Fatalf("override: %+v", d)
	}
	// block with skip: the one case of a partial application; the mirror is degraded and the table is blocked
	d = OnTruncateEvent(TruncBlock, BlockedSkip, mirrored)
	if d.Action != ActSkipEvents || !d.Block || d.MirrorState != Degraded {
		t.Fatalf("block+skip: %+v", d)
	}
	// a table that is already blocked and approved: the approval is used once
	d = OnTruncateEvent(TruncBlock, BlockedPause, Table{Name: "t", State: TableBlocked, ApprovedTruncateAt: true})
	if d.Action != ActApplyTruncate || !d.Consumed {
		t.Fatalf("approved: %+v", d)
	}
	// a change of the setting does not release a table that is already blocked
	d = OnTruncateEvent(TruncApply, BlockedPause, Table{Name: "t", State: TableBlocked})
	if d.Action != ActPauseMirror || d.Block {
		t.Fatalf("a blocked table stays blocked after the setting changed: %+v", d)
	}
	// a truncate for a table that is snapshotting restarts its snapshot
	if d := OnTruncateEvent(TruncBlock, BlockedPause, Table{State: TableSnapshotting}); d.Action != ActRestartSnapshot {
		t.Fatalf("snapshotting: %+v", d)
	}
	if d := OnTruncateEvent(TruncBlock, BlockedPause, Table{State: TableExcluded}); d.Action != ActSkipEvents {
		t.Fatalf("excluded: %+v", d)
	}
}

func TestDataEventsAndAnomalies(t *testing.T) {
	if d := OnDataEvent(BlockedPause, Table{State: TableBlocked}); d.Action != ActPauseMirror {
		t.Fatalf("pause: %+v", d)
	}
	if d := OnDataEvent(BlockedSkip, Table{State: TableBlocked}); d.Action != ActSkipEvents {
		t.Fatalf("skip: %+v", d)
	}
	if d := OnDataEvent(BlockedPause, Table{State: TableMirrored}); d.Action != ActApply {
		t.Fatalf("mirrored: %+v", d)
	}
	if d := OnDataEvent(BlockedPause, Table{State: TableExcluded}); d.Action != ActSkipEvents {
		t.Fatalf("excluded: %+v", d)
	}
	d := OnBlockingAnomaly(BlockedPause, "structure_changed")
	if !d.Block || d.Code != "structure_changed" || d.MirrorState != Paused || d.Action != ActPauseMirror {
		t.Fatalf("anomaly: %+v", d)
	}
	if d := OnBlockingAnomaly(BlockedSkip, "row_missing"); d.MirrorState != Degraded {
		t.Fatalf("anomaly skip: %+v", d)
	}
	if !SkippedCounts(Table{State: TableBlocked}) || SkippedCounts(Table{State: TableExcluded}) {
		t.Error("only blocked tables count skips")
	}
}

func TestResumeAndRetry(t *testing.T) {
	blocked := []Table{{Name: "a", State: TableMirrored}, {Name: "b", State: TableBlocked}}
	if _, err := ResumeCheck(BlockedPause, blocked); codeOf(err) != CodeTableBlocked || err.(*Error).Detail != "b" {
		t.Fatalf("a plain resume of a mirror paused with a blocked table must answer table_blocked naming it: %v", err)
	}
	if s, err := ResumeCheck(BlockedSkip, blocked); err != nil || s != Degraded {
		t.Fatalf("skip: %v %v", s, err)
	}
	if s, _ := ResumeCheck(BlockedPause, []Table{{State: TableMirrored}, {State: TableSnapshotting}}); s != Snapshotting {
		t.Fatalf("snapshotting: %v", s)
	}
	if s, _ := ResumeCheck(BlockedPause, []Table{{State: TableMirrored}, {State: TableExcluded}}); s != Streaming {
		t.Fatalf("streaming: %v", s)
	}
	if RetryCheck(Table{State: TableFailed}) != nil || RetryCheck(Table{State: TableBlocked}) != nil {
		t.Error("retry of a failed or blocked table with no skipped events")
	}
	if err := RetryCheck(Table{Name: "x", State: TableBlocked, SkippedEvents: 4}); codeOf(err) != CodeResnapshotRequired {
		t.Errorf("a table that skipped events is never resumed without a re-snapshot: %v", err)
	}
	if err := RetryCheck(Table{State: TableMirrored}); err == nil {
		t.Error("retry of a mirrored table")
	}
	if ApplyTruncateCheck(Table{State: TableBlocked}, "truncate_seen") != nil {
		t.Error("apply a blocked truncate")
	}
	if err := ApplyTruncateCheck(Table{State: TableBlocked, SkippedEvents: 1}, "truncate_seen"); codeOf(err) != CodeResnapshotRequired {
		t.Errorf("apply-truncate after skipped events: %v", err)
	}
	if err := ApplyTruncateCheck(Table{State: TableBlocked}, "structure_changed"); codeOf(err) != CodeNothingToApply {
		t.Errorf("apply-truncate of another block: %v", err)
	}
	if err := ApplyTruncateCheck(Table{State: TableMirrored}, ""); err == nil {
		t.Error("apply-truncate of a mirrored table")
	}
}

func TestResnapshotAndMirrored(t *testing.T) {
	if ResnapshotTableState(Table{State: TableBlocked}) != TableSnapshotting || ResnapshotTableState(Table{State: TableExcluded}) != TableExcluded {
		t.Error("ResnapshotTableState")
	}
	if AckTableUnavailable("s.t") != "table_unavailable:s.t" {
		t.Error("ack")
	}
	if MayBecomeMirrored(Table{State: TableSnapshotting}, true, false) || MayBecomeMirrored(Table{State: TableSnapshotting}, false, true) || !MayBecomeMirrored(Table{State: TableSnapshotting}, true, true) || MayBecomeMirrored(Table{State: TableBlocked}, true, true) {
		t.Error("a table goes back to strict mode only after the snapshot completed and the position passed its mark")
	}
	tbls := func(ss ...TableState) []Table {
		var out []Table
		for _, s := range ss {
			out = append(out, Table{State: s})
		}
		return out
	}
	cases := []struct {
		ob   OnBlocked
		ts   []Table
		want State
	}{
		{BlockedPause, tbls(TableMirrored, TablePending), Snapshotting},
		{BlockedPause, tbls(TableMirrored, TableBlocked), Streaming},
		{BlockedSkip, tbls(TableMirrored, TableBlocked), Degraded},
		{BlockedSkip, tbls(TableMirrored, TableFailed), Degraded},
		{BlockedSkip, tbls(TableMirrored, TableExcluded), Streaming},
	}
	for i, c := range cases {
		if got := MirrorStateAfterTables(c.ob, c.ts); got != c.want {
			t.Errorf("case %d: %s, want %s", i, got, c.want)
		}
	}
}

func TestDrift(t *testing.T) {
	if (DriftRound{CoveredAtStart: true}).Accept() != Compare {
		t.Error("quiet range")
	}
	for _, r := range []DriftRound{{CoveredAtStart: false}, {CoveredAtStart: true, TouchedRange: true}, {CoveredAtStart: true, SourceMovedPastCommitted: true}} {
		if r.Accept() != Inconclusive {
			t.Errorf("%+v must be skipped", r)
		}
	}
	// a transaction that did not touch the range is harmless
	if (DriftRound{CoveredAtStart: true, AppliedBetween: true}).Accept() != Compare {
		t.Error("an unrelated transaction")
	}
	var c SkipCounter
	logged := 0
	for i := 0; i < 7; i++ {
		if c.Record(Inconclusive) {
			logged++
		}
	}
	if logged != 2 {
		t.Errorf("three skips in a row are logged: %d", logged)
	}
	c.Record(Compare)
	if c.Record(Inconclusive) {
		t.Error("the counter restarts after a compared round")
	}
	_ = errors.New
}
