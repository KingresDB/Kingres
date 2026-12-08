// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clonesnap

import (
	"strings"
	"testing"
)

func TestStampRoundTripAndRefusals(t *testing.T) {
	s := Stamp{Task: 42, Nonce: "0123456789ab", OrigLimit: -1}
	c := FormatStamp(s)
	if c != "kingres-closure:42:0123456789ab:-1" {
		t.Fatalf("the stamp: %q", c)
	}
	if got, ok := ParseStamp(c); !ok || got != s {
		t.Fatalf("round trip: %+v %v", got, ok)
	}
	// Anything that is not exactly a stamp is no stamp: an administrator's own comment, and a limit that was closed by hand, are never touched (9.2).
	for _, bad := range []string{"", "a comment", "kingres-closure:", "kingres-closure:1:0123456789ab", "kingres-closure:0:0123456789ab:5", "kingres-closure:01:0123456789ab:5",
		"kingres-closure:1:0123456789AB:5", "kingres-closure:1:0123456789a:5", "kingres-closure:1:0123456789ab:-2", "kingres-closure:1:0123456789ab:05", "kingres-closure:x:0123456789ab:5",
		"kingres-closure:1:0123456789ab:5:6", " kingres-closure:1:0123456789ab:5"} {
		if _, ok := ParseStamp(bad); ok {
			t.Errorf("%q must not be a stamp", bad)
		}
	}
}

func TestOnlyReadsNeedNoFence(t *testing.T) {
	for _, k := range StepKinds {
		want := k == StepInspect || k == StepStamps || k == StepListPrivate || k == StepCatalog
		if ReadOnlyStep(k) != want {
			t.Errorf("kind %s: read only %v, want %v", k, ReadOnlyStep(k), want)
		}
		if !KnownStep(k) {
			t.Errorf("%s is not known", k)
		}
	}
	if ReadOnlyStep("drop") || KnownStep("drop") {
		t.Error("an unknown kind is neither known nor read only")
	}
}

// Rule 3: the copy starts only when one round finds every group with no session of any role (the service role's own included), no worker and no prepared transaction.
func TestCopyMayStartNeedsEveryGroupQuietInOneRound(t *testing.T) {
	quiet := StepResult{Exists: true, Prepared: []Prepared{}}
	cases := []struct {
		name  string
		round map[int32]StepResult
		ok    bool
		bad   []int32
	}{
		{"every group quiet", map[int32]StepResult{1: quiet, 2: quiet}, true, nil},
		{"no group read", map[int32]StepResult{}, false, []int32{0}},
		{"a session", map[int32]StepResult{1: quiet, 2: {Exists: true, Sessions: 1}}, false, []int32{2}},
		{"a session of the service role", map[int32]StepResult{1: {Exists: true, ServiceSessions: 1}, 2: quiet}, false, []int32{1}},
		{"a worker", map[int32]StepResult{1: {Exists: true, Workers: 1}, 2: quiet}, false, []int32{1}},
		{"a prepared transaction", map[int32]StepResult{1: quiet, 2: {Exists: true, Prepared: []Prepared{{GID: "kingres_1_x", Ours: true}}}}, false, []int32{2}},
		{"the database is missing on one group", map[int32]StepResult{1: quiet, 2: {}}, false, []int32{2}},
		{"every group busy", map[int32]StepResult{1: {Exists: true, Sessions: 2}, 2: {Exists: true, Workers: 1}}, false, []int32{1, 2}},
	}
	for _, c := range cases {
		ok, notQuiet := CopyMayStart(c.round)
		if ok != c.ok || len(notQuiet) != len(c.bad) {
			t.Errorf("%s: ok %v notQuiet %v", c.name, ok, notQuiet)
			continue
		}
		for _, g := range c.bad {
			if len(notQuiet[g]) == 0 {
				t.Errorf("%s: group %d must say why", c.name, g)
			}
		}
	}
}

func TestForeignPreparedAreNeverTheExtensions(t *testing.T) {
	r := StepResult{Prepared: []Prepared{{GID: "kingres_3_7", Ours: true}, {GID: "mine", Owner: "app"}}}
	f := r.ForeignPrepared()
	if len(f) != 1 || f[0].GID != "mine" {
		t.Fatalf("foreign: %+v", f)
	}
}

func baseFP() Fingerprint {
	return Fingerprint{Term: 3, MapVersion: 10,
		Nodes:     []FPNode{{1, "a", 5432, "primary", true}, {2, "b", 5432, "primary", true}, {1, "b", 5433, "standby", true}},
		Primaries: []FPPrimary{{1, "a", 1}, {2, "b", 1}},
		Servers:   []string{"b", "a"}}
}

func TestFingerprintDifferences(t *testing.T) {
	base := baseFP()
	if d := base.Diff(baseFP(), true); len(d) != 0 {
		t.Fatalf("the same topology differs: %v", d)
	}
	// The order of the lists does not matter.
	re := baseFP()
	re.Nodes[0], re.Nodes[2] = re.Nodes[2], re.Nodes[0]
	re.Servers = []string{"a", "b"}
	if d := base.Diff(re, true); len(d) != 0 {
		t.Fatalf("the order of the lists changes the answer: %v", d)
	}
	mut := func(f func(*Fingerprint)) Fingerprint { x := baseFP(); f(&x); return x }
	cases := []struct {
		name   string
		now    Fingerprint
		strict bool
		want   string
	}{
		{"term", mut(func(x *Fingerprint) { x.Term = 4 }), true, "catalog term changed from 3 to 4"},
		{"map version, strict", mut(func(x *Fingerprint) { x.MapVersion = 11 }), true, "map version changed from 10 to 11"},
		{"node added", mut(func(x *Fingerprint) { x.Nodes = append(x.Nodes, FPNode{3, "c", 5432, "standby", true}) }), true, "node c:5432 was added"},
		{"node removed", mut(func(x *Fingerprint) { x.Nodes = x.Nodes[:2] }), true, "node b:5433 was removed"},
		{"node became inactive", mut(func(x *Fingerprint) { x.Nodes[0].Active = false }), true, "node a:5432 changed"},
		{"failover", mut(func(x *Fingerprint) { x.Primaries[1] = FPPrimary{2, "a", 2} }), true, "primary of group 2 moved"},
		{"a group lost its primary", mut(func(x *Fingerprint) { x.Primaries = x.Primaries[:1] }), true, "group 2 has no primary"},
		{"a server joined", mut(func(x *Fingerprint) { x.Servers = []string{"a", "b", "c"} }), true, "the active servers changed"},
	}
	for _, c := range cases {
		d := base.Diff(c.now, c.strict)
		if len(d) == 0 || !strings.Contains(strings.Join(d, "|"), c.want) {
			t.Errorf("%s: %v, want %q", c.name, d, c.want)
		}
	}
}

// 8.3: the stored fingerprint of a snapshot leaves the map version out, so a snapshot stays usable across create_distributed_table and a rebalance; the strict one of a
// closure does not.
func TestStoredFingerprintOmitsTheMapVersion(t *testing.T) {
	a, b := baseFP(), baseFP()
	b.MapVersion = 99
	if d := a.Diff(b, true); len(d) != 1 {
		t.Fatalf("strict: %v", d)
	}
	if d := a.Stored().Diff(b.Stored(), true); len(d) != 0 {
		t.Fatalf("stored: %v", d)
	}
	if a.Stored().MapVersion != 0 {
		t.Fatal("the stored fingerprint keeps the map version")
	}
	b.Term = 4
	if d := a.Stored().Diff(b.Stored(), true); len(d) != 1 {
		t.Fatalf("the term still counts: %v", d)
	}
}

func TestPlanRefusesAMixedClusterAndAClosedDatabase(t *testing.T) {
	p := BuildPlan(PlanInput{Mode: ModeData, Source: "shop", Settings: Default().Clone, Reports: []InstanceStorage{{ServerID: "a", InstanceID: 1, GroupID: 1, Role: RolePrimary, DeviceID: "d1", WalDeviceID: "d1", DataDirTotalBytes: 1000 * GiB, DataDirFreeBytes: 800 * GiB, WalDirFreeBytes: 800 * GiB, DatabaseBytes: GiB, FileCopyMethodHasClone: true, FileCopyMethodEffective: "copy", BlocksShare: ShareYes, CopyBytesPerSecond: 200 * MiB}}, Mixed: []string{"c", "b"}, ClosedByTask: 12})
	var codes []string
	for _, r := range p.Refusals {
		codes = append(codes, r.Code+":"+r.ServerID)
	}
	got := strings.Join(codes, ",")
	if got != "database_closed:,servers_mixed_versions:b,servers_mixed_versions:c" {
		t.Fatalf("refusals: %s", got)
	}
}
