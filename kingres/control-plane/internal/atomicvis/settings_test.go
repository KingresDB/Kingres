// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The defaults are the ones of the design (4.1, 4.3, 9.2, 16) and they are valid together.
func TestDefaultsAreTheDesignsAndValid(t *testing.T) {
	d := Defaults()
	if d.DtxWindow != time.Second || d.Slop != 500*time.Millisecond || d.WaitTimeout != 5*time.Second || d.MaxRounds != 20 || d.YoungWait != 6*time.Second ||
		d.MemberRetention != 60*time.Second || d.MemberMaxRows != 5_000_000 || d.MaxParts != 16 || d.DtxWindowAction != ActionCount || !d.AvoidRepartition || d.Strict {
		t.Fatalf("defaults: %+v", d)
	}
	if got := d.Wt(); got != 3*time.Second {
		t.Fatalf("Wt = %s, the design says 3 s by default", got)
	}
	if p := d.Validate(); len(p) != 0 {
		t.Fatalf("the defaults are not valid: %v", p)
	}
}

// Every bound and every relation is checked, and each problem names the setting of PostgreSQL.
func TestValidateRefusals(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mut     func(s *Settings)
		setting string
	}{
		{"window too small", func(s *Settings) { s.DtxWindow = 10 * time.Millisecond }, "kingres_shard.dtx_window"},
		{"window too large", func(s *Settings) { s.DtxWindow = time.Minute }, "kingres_shard.dtx_window"},
		{"unknown action", func(s *Settings) { s.DtxWindowAction = "ignore" }, "kingres_shard.dtx_window_action"},
		{"slop too small", func(s *Settings) { s.Slop = time.Millisecond }, "kingres_shard.av_slop"},
		{"slop too large", func(s *Settings) { s.Slop = time.Minute }, "kingres_shard.av_slop"},
		{"wait below slop", func(s *Settings) { s.WaitTimeout = s.Slop / 2 }, "kingres_shard.av_wait_timeout"},
		{"wait too long", func(s *Settings) { s.WaitTimeout = time.Hour }, "kingres_shard.av_wait_timeout"},
		{"no rounds", func(s *Settings) { s.MaxRounds = 0 }, "kingres_shard.av_max_rounds"},
		{"too many rounds", func(s *Settings) { s.MaxRounds = 5000 }, "kingres_shard.av_max_rounds"},
		// A node is young for Wt + dtx_window: a statement that waits less fails after every failover.
		{"young wait below Wt + window", func(s *Settings) { s.YoungWait = 3 * time.Second }, "kingres_shard.av_young_wait"},
		{"young wait just below", func(s *Settings) { s.YoungWait = s.Wt() + s.DtxWindow - time.Millisecond }, "kingres_shard.av_young_wait"},
		// Retention below 2 * Wt (4.1, M1).
		{"retention below 2 Wt", func(s *Settings) { s.MemberRetention = 5 * time.Second }, "kingres_shard.dtx_member_retention"},
		{"retention too long", func(s *Settings) { s.MemberRetention = 48 * time.Hour }, "kingres_shard.dtx_member_retention"},
		{"cap too small", func(s *Settings) { s.MemberMaxRows = 10 }, "kingres_shard.dtx_member_max_rows"},
		{"cap too large", func(s *Settings) { s.MemberMaxRows = 5_000_000_000 }, "kingres_shard.dtx_member_max_rows"},
		{"one participant", func(s *Settings) { s.MaxParts = 1 }, "kingres_shard.av_max_parts"},
		{"too many participants for the gid", func(s *Settings) { s.MaxParts = 40 }, "kingres_shard.av_max_parts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := Defaults()
			tc.mut(&s)
			probs := s.Validate()
			found := false
			for _, p := range probs {
				if p.Setting == tc.setting && p.Message != "" {
					found = true
				}
			}
			if !found {
				t.Fatalf("no problem for %s: %v", tc.setting, probs)
			}
		})
	}
}

// Changing the window moves Wt, and the relations follow it: a wider window needs a longer young wait and retention.
func TestRelationsFollowTheWindow(t *testing.T) {
	s := Defaults()
	s.DtxWindow = 3 * time.Second // Wt = 7 s, young wait needs 10 s, retention 14 s
	probs := s.Validate()
	var young bool
	for _, p := range probs {
		young = young || strings.HasSuffix(p.Setting, "av_young_wait")
	}
	if !young {
		t.Fatalf("a window of 3 s with the default young wait must be refused: %v", probs)
	}
	s.YoungWait = 10 * time.Second
	if p := s.Validate(); len(p) != 0 {
		t.Fatalf("a young wait of Wt + window is valid: %v", p)
	}
}

// The settings hash has a fixed text (the extension computes the same); this vector must not change without a new SettingsHashVersion.
func TestSettingsHashVector(t *testing.T) {
	got := SettingsHash("0.11", true, time.Second, 500_000_000, 60_000_000_000, ActionRollback)
	const want = "d627df59eaf0a22807aee10a46838db4" // sha256 of the text of the seams document 2.3, first 32 hex digits
	if got != want {
		t.Fatalf("hash = %s", got)
	}
}

func TestSettingsHashCoversEveryField(t *testing.T) {
	base := SettingsHash("0.11", true, time.Second, 500_000_000, 60_000_000_000, ActionRollback)
	for name, other := range map[string]string{
		"version": SettingsHash("0.12", true, time.Second, 500_000_000, 60_000_000_000, ActionRollback),
		"record":  SettingsHash("0.11", false, time.Second, 500_000_000, 60_000_000_000, ActionRollback),
		"window":  SettingsHash("0.11", true, 2*time.Second, 500_000_000, 60_000_000_000, ActionRollback),
		"action":  SettingsHash("0.11", true, time.Second, 500_000_000, 60_000_000_000, ActionCount),
	} {
		if other == base {
			t.Errorf("the hash does not change with the %s", name)
		}
	}
	if len(base) != 32 {
		t.Errorf("hash length %d", len(base))
	}
}

func TestVersionAtLeast(t *testing.T) {
	for _, tc := range []struct {
		v, min string
		want   bool
	}{
		{"0.11", "0.11", true}, {"0.11.1", "0.11", true}, {"0.12", "0.11", true}, {"1.0", "0.11", true},
		{"0.10", "0.11", false}, {"0.9", "0.11", false}, {"", "0.11", false}, {"x", "0.11", false}, {"0.11", "", false}, {"0.11.", "0.11", false},
	} {
		if got := VersionAtLeast(tc.v, tc.min); got != tc.want {
			t.Errorf("VersionAtLeast(%q, %q) = %t", tc.v, tc.min, got)
		}
	}
}

func TestModes(t *testing.T) {
	want := []Mode{ModeRecord, ModeObserve, ModeEnforce}
	m := ModeOff
	for _, w := range want {
		n, ok := m.Next()
		if !ok || n != w {
			t.Fatalf("next of %s = %s", m, n)
		}
		m = n
	}
	if _, ok := ModeEnforce.Next(); ok {
		t.Fatal("enforce has no next stage")
	}
	if Mode("x").Valid() || Mode("x").Rank() != -1 || ModeOff.Recording() || !ModeRecord.Recording() || !ModeEnforce.Recording() {
		t.Fatal("mode helpers")
	}
	if !ScopeAutocommit.Valid() || !ScopeStatements.Valid() || Scope("x").Valid() || !ActionCount.Valid() || Action("x").Valid() {
		t.Fatal("scope and action helpers")
	}
}

// The codes of the tasks are the strings of the contract and of the problem table.
func TestCodesAreTheProblemCodes(t *testing.T) {
	for code, pc := range map[string]problem.Code{
		CodeVersionUnsupported: problem.AVVersionUnsupported, CodeNodeUnreachable: problem.AVNodeUnreachable, CodeClusterNotReady: problem.AVClusterNotReady,
		CodeSettingsDiffer: problem.AVSettingsDiffer, CodeWindowAction: problem.AVWindowAction, CodeOverrunRecent: problem.AVOverrunRecent,
		CodePreparedTooOld: problem.AVPreparedTooOld, CodeInvalidTransition: problem.AVInvalidTransition, CodeAckTimeout: problem.AVAckTimeout,
	} {
		if code != string(pc) {
			t.Errorf("%s != %s", code, pc)
		}
	}
}
