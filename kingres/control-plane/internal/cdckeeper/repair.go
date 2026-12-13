// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdckeeper

import (
	"context"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

// The pause between two repairs of one mirror: after a repair that was started and did not clear the findings, and, growing to the longest, after one that could not be started.
const (
	repairAfterStart = 5 * time.Minute
	repairBackoff    = 15 * time.Second
	repairBackoffMax = 10 * time.Minute
)

// repairTry is what the keeper remembers of the repairs of one mirror while its findings last.
type repairTry struct {
	next     time.Time
	failures int
}

// auditCache is the last audit of a mirror, kept for cdc.guardAuditSeconds.
type auditCache struct {
	at       time.Time
	findings []cdcguard.Finding
	ok       bool
}

func (k *Keeper) now() time.Time {
	if k.Now != nil {
		return k.Now()
	}
	return time.Now()
}

// auditCached reads the guard of the mirror, or returns the last reading when it is younger than cdc.guardAuditSeconds. fresh says that the guard was read in this pass.
func (k *Keeper) auditCached(ctx context.Context, m cdcstore.Mirror, tables []GuardTable) (fs []cdcguard.Finding, ok, fresh bool) {
	var every time.Duration
	if k.AuditEvery != nil {
		every = k.AuditEvery(ctx)
	}
	k.mu.Lock()
	c := k.audits[m.ID]
	k.mu.Unlock()
	if c != nil && c.ok && every > 0 && k.now().Sub(c.at) < every {
		return c.findings, true, false
	}
	fs, ok = k.audit(ctx, m, tables)
	k.mu.Lock()
	if k.audits == nil {
		k.audits = map[int64]*auditCache{}
	}
	k.audits[m.ID] = &auditCache{at: k.now(), findings: fs, ok: ok}
	k.mu.Unlock()
	return fs, ok, true
}

// maybeRepair starts the repair of a mirror whose findings include a repairable one, when cdc.guardRepair is on. A repair that could not be started is tried again with a growing
// pause, and one that was started and did not clear the findings after a while, so a transient failure of a node does not leave a guard missing with only an alert (review M3).
func (k *Keeper) maybeRepair(ctx context.Context, m cdcstore.Mirror, fs []cdcguard.Finding, res *PassResult) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(fs) == 0 {
		delete(k.repairs, m.ID) // the findings are gone: a set that comes back is a new one
		return
	}
	if k.Repair == nil || k.AutoRepair == nil || !k.AutoRepair(ctx) {
		return
	}
	repairable := false
	for _, f := range fs {
		if Repairable(f) {
			repairable = true
		}
	}
	if !repairable {
		return
	}
	if k.repairs == nil {
		k.repairs = map[int64]*repairTry{}
	}
	t := k.repairs[m.ID]
	if t == nil {
		t = &repairTry{}
		k.repairs[m.ID] = t
	}
	if k.now().Before(t.next) {
		return
	}
	k.mu.Unlock()
	err := k.Repair(ctx, m.ID)
	k.mu.Lock()
	if err != nil {
		t.failures++
		d := repairBackoff << min(t.failures-1, 6)
		t.next = k.now().Add(min(d, repairBackoffMax))
		return
	}
	t.failures = 0
	t.next = k.now().Add(repairAfterStart)
	res.Repaired = append(res.Repaired, m.ID)
}
