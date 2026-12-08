// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
)

// The plan counts the scratch memory and the reserve of each server: the override of a server is laid over the cluster's value for that server alone.
func TestRestoreServersTakeTheirOwnScratchMemoryAndReserve(t *testing.T) {
	s := &Service{ServerID: "a"}
	st := settings.Defaults()
	mem, rsv := 4096, 30
	over := map[string]settings.ServerOverride{"b": {ScratchMemoryMegabytes: &mem, ScratchReservePercent: &rsv}, "a": {ScratchMemoryMegabytes: &mem}}
	primaries := map[int]string{1: "a", 2: "b", 3: "c"}

	got := s.restoreServers(restoreplan.Request{Kind: restoreplan.KindInstance}, []int{1, 2, 3}, primaries, st, over)
	by := map[string]restoreplan.Server{}
	for _, x := range got {
		by[x.ID] = x
	}
	if by["a"].ReservePercent != st.Restore.ScratchReservePercent || by["b"].ReservePercent != 30 || by["c"].ReservePercent != st.Restore.ScratchReservePercent {
		t.Fatalf("the reserves: %+v", got)
	}
	// a scratch restore runs on this server and takes its memory
	got = s.restoreServers(restoreplan.Request{Kind: restoreplan.KindTable}, []int{1}, primaries, st, over)
	if len(got) != 1 || got[0].ID != "a" || got[0].MemoryMegabytes != 4096 || got[0].ReservePercent != st.Restore.ScratchReservePercent {
		t.Fatalf("this server's scratch: %+v", got)
	}
	got = s.restoreServers(restoreplan.Request{Kind: restoreplan.KindTable}, []int{1}, primaries, st, nil)
	if got[0].MemoryMegabytes != st.Restore.ScratchMemoryMegabytes {
		t.Fatalf("no override: %+v", got)
	}
}
