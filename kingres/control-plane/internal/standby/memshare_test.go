// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standby

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sort"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

type fakeSrc struct {
	m          map[int]instance.ManagedSettings
	unfinished map[int]bool
}

func (f fakeSrc) IDs() []int {
	var ids []int
	for id := range f.m {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	return ids
}
func (f fakeSrc) CopyUnfinished(id int) bool { return f.unfinished[id] }
func (f fakeSrc) Settings(id int) (instance.ManagedSettings, error) {
	s, ok := f.m[id]
	if !ok {
		return instance.ManagedSettings{}, errors.New("no such instance")
	}
	return s, nil
}

func memAgent(phys int64) *Agent {
	return &Agent{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), PhysicalMB: func() (int64, bool) { return phys, true }}
}

// A standby made on a plain server is made as in 0.2.0: no share is computed and nothing is read from the system database.
func TestANewStandbyOnAPlainServerGetsNoShare(t *testing.T) {
	a := memAgent(64 << 10)
	a.MemoryBounds = func(context.Context) (instance.CalcParams, error) {
		t.Error("the bounds were read for a plain server")
		return instance.CalcParams{}, nil
	}
	src := fakeSrc{m: map[int]instance.ManagedSettings{1: {MemoryMegabytes: 32768}}}
	if got := a.shareOfNew(context.Background(), 100, nil, src, 1); got != 0 {
		t.Errorf("share %d on a plain server", got)
	}
}

// A standby made on a server set up with the profile cache gets a computed share, never the quota, and a bound that cannot be read does not refuse it.
func TestANewStandbyOnAProfileServerGetsAComputedShare(t *testing.T) {
	a := memAgent(64 << 10)
	src := fakeSrc{m: map[int]instance.ManagedSettings{1: {MemoryMegabytes: 32768, Profile: instance.ProfileCache}}}
	got := a.shareOfNew(context.Background(), 100, nil, src, 1)
	if got <= 0 || got >= 32768 || got+32768 > (64<<10)*90/100 {
		t.Errorf("share %d", got)
	}
	a.MemoryBounds = func(context.Context) (instance.CalcParams, error) {
		return instance.CalcParams{}, errors.New("system database unreachable")
	}
	if again := a.shareOfNew(context.Background(), 100, nil, src, 1); again != got {
		t.Errorf("an unreadable bound changed the share: %d, want the one of the defaults, %d", again, got)
	}
	// the bounds of the system database decide when they are read
	a.MemoryBounds = func(context.Context) (instance.CalcParams, error) {
		p := instance.DefaultCalcParams()
		p.CeilingPercent = 20
		return p, nil
	}
	if lower := a.shareOfNew(context.Background(), 100, nil, src, 1); lower >= got {
		t.Errorf("a ceiling of 20 percent gave %d, not below %d", lower, got)
	}
	// an unfinished copy of another standby is not an instance of the server yet
	src.m[101] = instance.ManagedSettings{MemoryMegabytes: 32768, MemoryShareMB: 100}
	src.unfinished = map[int]bool{101: true}
	a.MemoryBounds = nil
	if again := a.shareOfNew(context.Background(), 100, nil, src, 1); again != got {
		t.Errorf("an unfinished copy counted: %d", again)
	}
}

// An instance that is made again in place keeps its own memory (design 13.3): no share is computed for it.
func TestAnInstanceMadeAgainKeepsItsOwnMemory(t *testing.T) {
	a := memAgent(64 << 10)
	src := fakeSrc{m: map[int]instance.ManagedSettings{1: {MemoryMegabytes: 32768, Profile: instance.ProfileCache}}}
	old := instance.ManagedSettings{MemoryShareMB: 5000}
	if got := a.shareOfNew(context.Background(), 100, &old, src, 1); got != 0 {
		t.Errorf("a share was computed for an instance that keeps its own: %d", got)
	}
}
