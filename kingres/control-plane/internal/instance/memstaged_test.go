// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"encoding/json"
	"strings"
	"testing"
)

func baseSettings() ManagedSettings {
	return ManagedSettings{Port: 5432, SocketDir: "/s", MemoryMegabytes: 8192,
		Extra: map[string]string{"shared_buffers": "2048MB", "effective_cache_size": "4096MB", "maintenance_work_mem": "512MB", "other": "x"}}
}

// A settings file written before the phase has none of the new members and renders as before; the new members are not written when empty.
func TestOldSettingsFileHasNoNewMembers(t *testing.T) {
	b, err := json.Marshal(baseSettings())
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"MemoryShareMB", "Profile", "Custom", "Staged"} {
		if strings.Contains(string(b), k) {
			t.Fatalf("%s is written for an instance that the phase has not touched: %s", k, b)
		}
	}
	var s ManagedSettings
	if err := json.Unmarshal(b, &s); err != nil || s.MemoryTouched() {
		t.Fatalf("round trip: %v touched=%v", err, s.MemoryTouched())
	}
}

// A share changes what an instance derives and nothing else: balanced without a share is the quota's values byte for byte.
func TestAShareReplacesTheQuotaInTheFormula(t *testing.T) {
	s := ManagedSettings{Port: 5432, SocketDir: "/s", MemoryMegabytes: 8192}
	a, err := RenderManaged(s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(a, "shared_buffers = '2048MB'") {
		t.Fatalf("balanced of the quota: %s", a)
	}
	s.MemoryShareMB = 4096
	b, _ := RenderManaged(s)
	if !strings.Contains(b, "shared_buffers = '1024MB'") || !strings.Contains(b, "effective_cache_size = '2048MB'") {
		t.Fatalf("the share is not the base: %s", b)
	}
	s.Profile = ProfileCache
	c, _ := RenderManaged(s)
	if !strings.Contains(c, "shared_buffers = '1638MB'") {
		t.Fatalf("the profile cache of the share: %s", c)
	}
}

func TestFoldTakesUpTheStagedRecordAndDropsTheSetupLines(t *testing.T) {
	s := baseSettings()
	s.Staged = &StagedMemory{MemoryState: MemoryState{MemoryMegabytes: 16384, MemoryShareMB: 8192, Profile: ProfileCache}, Previous: StateOf(s)}
	if !s.MemoryTouched() {
		t.Fatal("a staged record touches the memory")
	}
	n, ok := s.Fold()
	if !ok || n.Staged != nil || n.MemoryMegabytes != 16384 || n.MemoryShareMB != 8192 || n.Profile != ProfileCache {
		t.Fatalf("fold: %+v", n)
	}
	for _, k := range MemoryKeys {
		if _, ok := n.Extra[k]; ok {
			t.Fatalf("the setup's line %s survives the fold", k)
		}
	}
	if n.Extra["other"] != "x" {
		t.Fatal("a line that is not a memory setting is kept")
	}
	if s.Staged == nil || s.Extra["shared_buffers"] == "" {
		t.Fatal("fold changed its receiver")
	}
	if _, ok := baseSettings().Fold(); ok {
		t.Fatal("nothing staged, nothing folded")
	}
	rolled := s.Unstaged()
	if rolled.Staged != nil || rolled.MemoryMegabytes != 8192 {
		t.Fatalf("unstaged: %+v", rolled)
	}
}

func TestStagedChangesNameWhatChanges(t *testing.T) {
	s := baseSettings()
	if StagedChanges(s) != nil {
		t.Fatal("no record, no change")
	}
	s.Staged = &StagedMemory{MemoryState: MemoryState{MemoryMegabytes: 16384}, Previous: StateOf(s)}
	ch := StagedChanges(s)
	got := map[string]MemoryChange{}
	for _, c := range ch {
		got[c.Setting] = c
	}
	if c := got["shared_buffers"]; c.Current != "2048MB" || c.Staged != "4096MB" {
		t.Fatalf("shared_buffers: %+v", ch)
	}
	if _, ok := got["work_mem"]; ok {
		t.Fatalf("work_mem is not derived by balanced and does not change: %+v", ch)
	}
	// A record that gives the same values lists nothing.
	s.Staged = &StagedMemory{MemoryState: MemoryState{MemoryMegabytes: 8192, Extra: StateOf(s).Extra}, Previous: StateOf(s)}
	if StagedChanges(s) != nil {
		t.Fatalf("the same values are no change: %+v", StagedChanges(s))
	}
}

func TestAnInvalidProfileDoesNotRender(t *testing.T) {
	s := ManagedSettings{Port: 5432, SocketDir: "/s", MemoryMegabytes: 8192, Profile: "huge"}
	if _, err := RenderManaged(s); err == nil {
		t.Fatal("an unknown profile rendered")
	}
}

func TestMemoryOverridesNameTheFourSettings(t *testing.T) {
	got := memoryOverridesIn("# a comment\nwork_mem = '64MB'\nShared_Buffers='8GB'\nmax_connections = 200\n\nwork_mem = 1\n")
	if len(got) != 2 || got[0] != "shared_buffers" || got[1] != "work_mem" {
		t.Fatalf("%v", got)
	}
	if len(memoryOverridesIn("")) != 0 {
		t.Fatal("empty file")
	}
}
