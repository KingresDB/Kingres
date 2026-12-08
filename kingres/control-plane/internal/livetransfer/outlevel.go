// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// "Level at the cut" (rule R6, design section 12): the target holds everything up to the cut when the confirmed position of every
// group's slot has reached the cut position of that group, and every table of every subscription is in state r (ready). A position
// alone can pass the cut while a table is still being copied, so the position is never the proof.

// LSN is a position in the WAL.
type LSN uint64

// ErrLSN is returned for text that is not a position.
var ErrLSN = errors.New("livetransfer: not a WAL position")

// ParseLSN reads the form PostgreSQL prints, two hex numbers separated by a slash.
func ParseLSN(s string) (LSN, error) {
	hi, lo, ok := strings.Cut(s, "/")
	if !ok || hi == "" || lo == "" || len(hi) > 8 || len(lo) > 8 {
		return 0, fmt.Errorf("%w", ErrLSN)
	}
	h, err1 := strconv.ParseUint(hi, 16, 32)
	l, err2 := strconv.ParseUint(lo, 16, 32)
	if err1 != nil || err2 != nil {
		return 0, fmt.Errorf("%w", ErrLSN)
	}
	return LSN(h<<32 | l), nil
}

// String prints the position in PostgreSQL's form.
func (l LSN) String() string { return fmt.Sprintf("%X/%X", uint64(l)>>32, uint64(l)&0xFFFFFFFF) }

// SlotState is what the keeper read of one group's main slot.
type SlotState struct {
	Group     int
	Confirmed LSN  // confirmed_flush_lsn
	Present   bool // the slot exists
}

// TableState is one row of pg_subscription_rel on the target, joined to its subscription's group. State is the letter: i initialize,
// d data is being copied, f finished copy, s synchronized, r ready.
type TableState struct {
	Group        int
	Schema, Name string
	State        byte
}

// LevelResult says whether the target is level at the cut and, if not, why; the reasons are codes and subjects, never a text of a server.
type LevelResult struct {
	Level   bool
	Reasons []string
}

// LevelAtCut evaluates R6. cuts maps a group to its cut position; every group that has a cut must have a present slot at or past it, and
// every table that was published (expected, "schema.name" for each group) must have been seen in state r. A table that is not on the
// target's list at all is not ready.
func LevelAtCut(cuts map[int]LSN, slots []SlotState, expected map[int][]string, tables []TableState) LevelResult {
	var reasons []string
	bySlot := map[int]SlotState{}
	for _, s := range slots {
		bySlot[s.Group] = s
	}
	groups := make([]int, 0, len(cuts))
	for g := range cuts {
		groups = append(groups, g)
	}
	sort.Ints(groups)
	for _, g := range groups {
		s, ok := bySlot[g]
		switch {
		case !ok || !s.Present:
			reasons = append(reasons, fmt.Sprintf("slot_missing:group %d", g))
		case s.Confirmed < cuts[g]:
			reasons = append(reasons, fmt.Sprintf("behind:group %d", g))
		}
	}
	ready := map[string]bool{}
	for _, t := range tables {
		if t.State == 'r' {
			ready[fmt.Sprintf("%d:%s.%s", t.Group, t.Schema, t.Name)] = true
		}
	}
	egroups := make([]int, 0, len(expected))
	for g := range expected {
		egroups = append(egroups, g)
	}
	sort.Ints(egroups)
	for _, g := range egroups {
		names := append([]string(nil), expected[g]...)
		sort.Strings(names)
		for _, n := range names {
			if !ready[fmt.Sprintf("%d:%s", g, n)] {
				reasons = append(reasons, fmt.Sprintf("table_not_ready:group %d:%s", g, n))
			}
		}
	}
	return LevelResult{Level: len(cuts) > 0 && len(reasons) == 0, Reasons: reasons}
}

// RetainedWAL is how much WAL a slot holds back, from the current position and the slot's restart position; a restart position ahead of
// the current one (a reading taken in the wrong order) is zero, not a wrapped number.
func RetainedWAL(current, restart LSN) int64 {
	if restart >= current {
		return 0
	}
	d := uint64(current - restart)
	if d > 1<<62 {
		return 1 << 62
	}
	return int64(d)
}

// Cap is the verdict of R8 for one slot.
type Cap string

const (
	CapOK   Cap = "ok"
	CapWarn Cap = "warn" // at half of the cap: the alert liveTransferSlotBehind
	CapStop Cap = "stop" // at the cap: the slot is dropped and the transfer is broken
)

// CheckRetention applies R8 to the WAL that one slot holds: a warning at half of maxRetainedWalBytes, a stop at the whole.
func CheckRetention(retained, maxRetained int64) Cap {
	switch {
	case maxRetained <= 0:
		return CapStop
	case retained >= maxRetained:
		return CapStop
	case retained >= maxRetained/2:
		return CapWarn
	}
	return CapOK
}
