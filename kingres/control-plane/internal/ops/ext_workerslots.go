// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The worker-slot rule of phase 20 (design section 14, "Adding the library to the cluster", decision M19). PostgreSQL does not stop a server
// that cannot register a background worker, so a scratch start cannot catch a library that has too few slots. The registry records
// workerSlots; the floor of max_worker_processes on the Configuration page is 8 (the slots of kingres_shard and kingres_ledger), so a list needs
// 8 plus the slots of its libraries. The rule is a REFUSAL (409 preload_worker_slots) only when the change adds pg_prewarm; for every other
// library it is a warning (a line of the log of kingresd), so the check answers for a cluster that does not use Warm-up exactly as in 0.2.0.

// workerSlotFloor is the floor of max_worker_processes (Floor in internal/pgconfig).
const workerSlotFloor = 8

// slotLibrary is the library whose addition the rule refuses.
const slotLibrary = "pg_prewarm"

// workerSlotsNeeded is the value of max_worker_processes that the list needs.
func workerSlotsNeeded(reg *extregistry.Registry, effective []string) int {
	need := workerSlotFloor
	for _, l := range effective {
		if e, ok := reg.PreloadEntry(l); ok {
			need += e.WorkerSlots
		}
	}
	return need
}

// addsPrewarm says whether the change adds pg_prewarm to the extra list.
func addsPrewarm(previous, extra []string) bool {
	return slices.Contains(extra, slotLibrary) && !slices.Contains(previous, slotLibrary)
}

// checkWorkerSlots applies the rule on this server with the value of max_worker_processes that its primary instance runs (have).
// It returns the refusal, or nil, and a warning text for the log ("" when there is nothing to say).
func checkWorkerSlots(reg *extregistry.Registry, effective []string, adds bool, have int, server string) (error, string) {
	need := workerSlotsNeeded(reg, effective)
	if have >= need {
		return nil, ""
	}
	msg := fmt.Sprintf("the list needs max_worker_processes of at least %d (8 for kingres_shard and kingres_ledger plus the worker slots of the libraries), server %s has %d; raise it on the Configuration page, a restart parameter, and add the library with the same restart (the 8 is the floor of the page, not a count of what the product uses, so a server can still be short)", need, server, have)
	if adds {
		return extErr(problem.PreloadWorkerSlots, "%s", msg), ""
	}
	return nil, msg
}

// maxWorkerProcesses reads the value that the local instance runs (a test replaces it).
func (o *Ops) maxWorkerProcesses(ctx context.Context) (int, error) {
	if o.maxWorkerProcessesOverride != nil {
		return o.maxWorkerProcessesOverride(ctx)
	}
	var n int
	err := o.asService(ctx, "postgres", func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT current_setting('max_worker_processes')::int`).Scan(&n)
	})
	return n, err
}

// preloadSlotRule runs the rule for a check on this server.
func (o *Ops) preloadSlotRule(ctx context.Context, p preloadOp) error {
	if len(p.Effective) == 0 {
		return nil
	}
	have, err := o.maxWorkerProcesses(ctx)
	if err != nil {
		// The value cannot be read (no instance of the tests, a stopped instance): the rule is a protection and the scratch start still runs.
		return nil
	}
	refusal, warn := checkWorkerSlots(o.registry(), p.Effective, p.AddsPrewarm, have, o.ServerHost)
	if warn != "" && o.Log != nil {
		o.Log.Warn("preload list: not enough worker slots", "server", o.ServerHost, "detail", warn)
	}
	return refusal
}
