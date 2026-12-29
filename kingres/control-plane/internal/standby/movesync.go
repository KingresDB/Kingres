// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standby

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// CallMoveSync is the internal call of the move of the WAL of a standby (phase 20, design section 17, T-W5): the server that runs the primary of the group
// takes the standby out of synchronous_standby_names at once, so that the commits of the group do not wait for an instance that is stopped for the copy,
// gives it back afterwards, and reports what it sees of the standby (the retention of its slot, the position of the primary, whether it is named).
const CallMoveSync = "POST /standby/move-sync"

// MaxRelease bounds a release: a release that nobody renews lapses by itself, so a forgotten one never keeps a standby out of the list.
const MaxRelease = 60 * time.Minute

// Release takes the standby out of the list of its primary for ttl. The rule of the agent is not asked: the decision is the one it would make after the
// grace period, made at once. It lapses by itself.
func (a *Agent) Release(id int64, ttl time.Duration) {
	if ttl <= 0 || ttl > MaxRelease {
		ttl = MaxRelease
	}
	a.mu.Lock()
	if a.released == nil {
		a.released = map[int64]time.Duration{}
	}
	a.released[id] = a.Clock.Mono() + ttl
	a.mu.Unlock()
}

// Restore ends the release of a standby.
func (a *Agent) Restore(id int64) {
	a.mu.Lock()
	delete(a.released, id)
	a.mu.Unlock()
}

func (a *Agent) isReleased(id int64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	until, ok := a.released[id]
	if ok && a.Clock.Mono() >= until {
		delete(a.released, id)
		return false
	}
	return ok
}

// parseLSN turns the X/Y form of a WAL position into bytes (0 for a text that is not one).
func parseLSN(s string) int64 {
	hi, lo, ok := strings.Cut(strings.TrimSpace(s), "/")
	if !ok {
		return 0
	}
	h, err1 := strconv.ParseUint(hi, 16, 32)
	l, err2 := strconv.ParseUint(lo, 16, 32)
	if err1 != nil || err2 != nil {
		return 0
	}
	return int64(h<<32 | l)
}

// MoveSync answers one request of the leader about a standby of a group whose primary this server runs.
func (a *Agent) MoveSync(r wire.WalSyncRequest) wire.WalSyncAnswer {
	var out wire.WalSyncAnswer
	var e Entry
	for _, x := range a.local.snapshot().entriesOfGroup(r.Group) {
		if x.Server == r.Server && x.dir() == r.Instance {
			e, out.Found = x, true
			break
		}
	}
	a.mu.Lock()
	ps := a.primaries[r.Group]
	a.mu.Unlock()
	if !out.Found || ps == nil {
		return wire.WalSyncAnswer{}
	}
	out.StandbyID = e.ID
	switch r.Action {
	case wire.WalSyncRelease:
		a.Release(e.ID, time.Duration(r.TTLMs)*time.Millisecond)
		a.nudge() // look at the list now: the point of the call is that it changes at once
	case wire.WalSyncRestore:
		a.Restore(e.ID)
		a.nudge()
	}
	out.Released = a.isReleased(e.ID)
	a.mu.Lock()
	ps = a.primaries[r.Group]
	if ps != nil {
		out.Listed = ListedNames(ps.SynchronousStandbyNames)[strings.ToLower(AppName(e.ID))]
		for _, id := range ps.Streaming {
			if id == e.ID {
				out.Streaming = true
			}
		}
		for _, s := range ps.Slots {
			if s.ID == e.ID {
				out.RetainedBytes = s.RetainedBytes
			}
		}
		out.FlushBytes = parseLSN(ps.FlushLsn)
	}
	a.mu.Unlock()
	out.SlotLimitBytes = a.SlotLimit
	return out
}

func (a *Agent) nudge() {
	select {
	case a.kick <- struct{}{}:
	default:
	}
}

func (a *Agent) handleMoveSync(_ context.Context, body []byte) (any, error) {
	var r wire.WalSyncRequest
	if err := json.Unmarshal(body, &r); err != nil || r.Group < 0 || r.Server == "" || len(r.Server) > 255 || r.Instance <= 0 {
		return nil, &internalapi.CallError{Status: http.StatusBadRequest, Code: "bad_request", Message: "A group, a server and an instance are required."}
	}
	switch r.Action {
	case wire.WalSyncState, wire.WalSyncRelease, wire.WalSyncRestore:
	default:
		return nil, &internalapi.CallError{Status: http.StatusBadRequest, Code: "bad_request", Message: "The action is not known."}
	}
	return a.MoveSync(r), nil
}

// plannedForList says that the standby counts as planned for the list of its primary: its server was not declared gone, and it is not released for the
// move of its WAL. A frozen group keeps its list exactly as it is, so a release does not apply to it (the list of a group whose failover is decided
// is never changed).
func (a *Agent) plannedForList(e Entry, gone map[string]bool, frozen bool) bool {
	return !e.Async && !dropGoneEntry(e, gone, frozen) && !(a.isReleased(e.ID) && !frozen)
}
