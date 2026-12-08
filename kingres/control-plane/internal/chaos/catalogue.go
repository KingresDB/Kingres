// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package chaos holds the parts of the chaos harness of phase 17 that need no
// run: the fault catalogue, the schedule generator, the live budget class and
// the scheduler that applies a schedule through a Nemesis interface. It
// injects nothing itself; the real nemeses are written later behind the
// interface, and every test here uses fakes. See
// docs/design/benchmark-chaos-phase17.md, section 12.
package chaos

import (
	"fmt"
	"sort"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/bench"
)

// Mechanism is what responds to a fault (design 12.3).
type Mechanism string

const (
	MechLocal  Mechanism = "L" // local restart or none
	MechLease  Mechanism = "F" // lease expiry and fencing
	MechAuto   Mechanism = "A" // automatic failover
	MechManual Mechanism = "M" // an administrator's switchover or failover
	MechNone   Mechanism = "none"
)

// NemesisID names a fault of the catalogue (design 12.4).
type NemesisID string

const (
	N1  NemesisID = "N1"  // kill a PostgreSQL instance
	N2  NemesisID = "N2"  // kill kingresd
	N3  NemesisID = "N3"  // power off a server
	N4  NemesisID = "N4"  // network partition
	N5  NemesisID = "N5"  // delay, jitter and loss on a link
	N6  NemesisID = "N6"  // a slow or erroring disk
	N7  NemesisID = "N7"  // a full disk
	N8  NemesisID = "N8"  // a small stepped clock
	N8b NemesisID = "N8b" // a large backward step: a TLS outage, not a lease test
	N9  NemesisID = "N9"  // a paused process
	N10 NemesisID = "N10" // a suspended machine
	N11 NemesisID = "N11" // the watchdog stopped
)

// Selector says what a fault acts on. It is resolved at the moment of the
// event from the observed topology, never fixed in the schedule file.
type Selector string

const (
	SelPrimaryOfGroup       Selector = "primary_of_group"
	SelSyncStandbyOfGroup   Selector = "streaming_sync_standby_of_group"
	SelMapGroupPrimary      Selector = "map_group_primary"
	SelManagerLeader        Selector = "manager_leader"
	SelServerOfGroupPrimary Selector = "server_of_group_primary"
	SelLink                 Selector = "link"
)

// Tier0Form says how a fault runs on the developer machine (design 12.4).
type Tier0Form string

const (
	Tier0No      Tier0Form = ""        // does not run on Tier 0
	Tier0Process Tier0Form = "process" // a process the harness started
	Tier0Hook    Tier0Form = "hook"    // the fault hook of kingresd
	Tier0TinyFS  Tier0Form = "tiny_fs" // the 128 MB file system of rule 9
)

// Spec is one fault of the catalogue.
type Spec struct {
	ID         NemesisID
	Name       string
	Mechanisms []Mechanism
	Selectors  []Selector
	// RealRig is the command on the real rig, from the design; it is data,
	// run only by the real nemesis on a Tier 1 host, and marked to be
	// verified on the rig image.
	RealRig string
	Tier0   Tier0Form
	// MinHealMs and MaxHealMs bound the time a fault is kept before it is healed.
	MinHealMs, MaxHealMs int64
	// CanReachAuto is true when the fault can lead to an automatic failover
	// decision (a server silent for the effective timeout).
	CanReachAuto bool
	// NeedsWatchdog is true when the expected outcome depends on the lease
	// watchdog being present (design 5.3 rule 11).
	NeedsWatchdog bool
	// HostWide is true for faults that are fatal on the developer machine.
	HostWide bool
	// Weight is the base weight in the generator.
	Weight int
	// NotALeaseTest marks N8b: listed apart, never counted as a lease test.
	NotALeaseTest bool
}

// Catalogue is the fault list of design 12.4.
var Catalogue = []Spec{
	{ID: N1, Name: "Kill a PostgreSQL instance", Mechanisms: []Mechanism{MechLocal},
		Selectors: []Selector{SelPrimaryOfGroup, SelSyncStandbyOfGroup, SelMapGroupPrimary},
		RealRig:   "kill -KILL <postmaster pid> from postmaster.pid of the instance chosen at the event",
		Tier0:     Tier0Process, MinHealMs: 1000, MaxHealMs: 30000, Weight: 10},
	{ID: N2, Name: "Kill kingresd", Mechanisms: []Mechanism{MechLease, MechAuto},
		Selectors: []Selector{SelManagerLeader, SelServerOfGroupPrimary},
		RealRig:   "systemctl kill --kill-whom=main -s KILL kingres",
		Tier0:     Tier0Process, MinHealMs: 5000, MaxHealMs: 60000, CanReachAuto: true, NeedsWatchdog: true, Weight: 8},
	{ID: N3, Name: "Power off a server", Mechanisms: []Mechanism{MechAuto},
		Selectors: []Selector{SelServerOfGroupPrimary},
		RealRig:   "echo b > /proc/sysrq-trigger (or echo o), or the provider's hard stop",
		MinHealMs: 40000, MaxHealMs: 180000, CanReachAuto: true, HostWide: true, Weight: 6},
	{ID: N4, Name: "Network partition", Mechanisms: []Mechanism{MechLease, MechAuto},
		Selectors: []Selector{SelServerOfGroupPrimary, SelMapGroupPrimary, SelLink},
		RealRig:   "iptables -I INPUT -s <peer> -j DROP -m comment --comment kingres-chaos, and the same on OUTPUT -d, all ports",
		Tier0:     Tier0Hook, MinHealMs: 5000, MaxHealMs: 120000, CanReachAuto: true, HostWide: true, Weight: 10},
	{ID: N5, Name: "Delay, jitter and loss on a link", Mechanisms: []Mechanism{MechLease},
		Selectors: []Selector{SelLink},
		RealRig:   "tc qdisc add dev <if> root netem delay 100ms 30ms loss 2%, per destination with a prio and a u32 filter",
		MinHealMs: 10000, MaxHealMs: 120000, HostWide: true, Weight: 4},
	{ID: N6, Name: "A slow or erroring disk", Mechanisms: []Mechanism{MechLocal, MechLease},
		Selectors: []Selector{SelPrimaryOfGroup, SelSyncStandbyOfGroup},
		RealRig:   "dmsetup reload of /dev/mapper/kdata to delay (5, 50, 200 ms), flakey or error, then resume",
		MinHealMs: 5000, MaxHealMs: 60000, HostWide: true, Weight: 4},
	{ID: N7, Name: "A full disk", Mechanisms: []Mechanism{MechLocal},
		Selectors: []Selector{SelPrimaryOfGroup, SelSyncStandbyOfGroup},
		RealRig:   "fallocate -l <free bytes> <dir>/chaos-ballast; heal removes it",
		Tier0:     Tier0TinyFS, MinHealMs: 5000, MaxHealMs: 60000, Weight: 3},
	{ID: N8, Name: "A small stepped clock", Mechanisms: []Mechanism{MechLease},
		Selectors: []Selector{SelServerOfGroupPrimary, SelManagerLeader},
		RealRig:   "timedatectl set-ntp false; date -s '+<n> seconds'; heal steps back and re-enables synchronisation",
		Tier0:     Tier0Hook, MinHealMs: 5000, MaxHealMs: 60000, HostWide: true, Weight: 5},
	{ID: N8b, Name: "A large backward clock step", Mechanisms: []Mechanism{MechNone},
		Selectors: []Selector{SelServerOfGroupPrimary},
		RealRig:   "as N8, 600 s; a cluster-wide TLS outage and a test of recovery after it",
		MinHealMs: 30000, MaxHealMs: 120000, HostWide: true, NotALeaseTest: true, Weight: 1},
	{ID: N9, Name: "A paused process", Mechanisms: []Mechanism{MechLease, MechLocal},
		Selectors: []Selector{SelServerOfGroupPrimary, SelManagerLeader, SelPrimaryOfGroup},
		RealRig:   "kill -STOP, then kill -CONT of kingresd, the postmaster, or both",
		Tier0:     Tier0Process, MinHealMs: 3000, MaxHealMs: 40000, NeedsWatchdog: true, Weight: 8},
	{ID: N10, Name: "A suspended machine", Mechanisms: []Mechanism{MechAuto},
		Selectors: []Selector{SelServerOfGroupPrimary},
		RealRig:   "the hypervisor's suspend and resume, or kill -STOP of every process of the host",
		MinHealMs: 40000, MaxHealMs: 120000, CanReachAuto: true, HostWide: true, Weight: 2},
	{ID: N11, Name: "The watchdog stopped", Mechanisms: []Mechanism{MechLease},
		Selectors: []Selector{SelServerOfGroupPrimary},
		RealRig:   "kill -STOP of kingres-watchdog together with N2 or N9",
		MinHealMs: 10000, MaxHealMs: 60000, HostWide: true, Weight: 2},
}

// Find returns the spec of a nemesis.
func Find(id NemesisID) (Spec, bool) {
	for _, s := range Catalogue {
		if s.ID == id {
			return s, true
		}
	}
	return Spec{}, false
}

// AllowedOn reports whether the fault may run on the tier. On Tier 0 only the
// faults with a Tier 0 form run, and never a host-wide fault in its real-rig
// form (design 5.3 rules 7 and 8).
func (s Spec) AllowedOn(t bench.Tier) bool {
	if t == bench.Tier1Rig {
		return true
	}
	return s.Tier0 != Tier0No
}

// ForTier lists the nemeses allowed on the tier, in catalogue order.
func ForTier(t bench.Tier) []Spec {
	var out []Spec
	for _, s := range Catalogue {
		if s.AllowedOn(t) {
			out = append(out, s)
		}
	}
	return out
}

// CheckCatalogue verifies the invariants of the catalogue itself; the test
// calls it so that an entry added later cannot break them.
func CheckCatalogue() error {
	seen := map[NemesisID]bool{}
	for _, s := range Catalogue {
		if seen[s.ID] {
			return fmt.Errorf("duplicate nemesis %s", s.ID)
		}
		seen[s.ID] = true
		if s.Name == "" || s.RealRig == "" || len(s.Mechanisms) == 0 || len(s.Selectors) == 0 {
			return fmt.Errorf("%s: name, real-rig command, mechanisms and selectors are required", s.ID)
		}
		if s.MinHealMs <= 0 || s.MaxHealMs < s.MinHealMs {
			return fmt.Errorf("%s: heal bounds %d..%d", s.ID, s.MinHealMs, s.MaxHealMs)
		}
		if s.Weight <= 0 {
			return fmt.Errorf("%s: weight", s.ID)
		}
		if s.HostWide && s.Tier0 == Tier0Process {
			return fmt.Errorf("%s: a host-wide fault cannot have a process form on Tier 0", s.ID)
		}
	}
	return nil
}

// MechanismsCovered returns the mechanisms that at least one nemesis allowed
// on the tier can exercise, sorted.
func MechanismsCovered(t bench.Tier) []Mechanism {
	set := map[Mechanism]bool{}
	for _, s := range ForTier(t) {
		for _, m := range s.Mechanisms {
			set[m] = true
		}
	}
	var out []Mechanism
	for m := range set {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
