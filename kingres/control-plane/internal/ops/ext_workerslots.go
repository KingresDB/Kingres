// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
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
	msg := fmt.Sprintf("the list needs max_worker_processes of at least %d (8 for kingres_shard and kingres_ledger plus the worker slots of the libraries), server %s will run %d (a value staged on the Configuration page, a restart parameter, counts when the same restart applies it; otherwise raise it there and add the library with the same restart; the 8 is the floor of the page, not a count of what the product uses, so a server can still be short)", need, server, have)
	if adds {
		return extErr(problem.PreloadWorkerSlots, "%s", msg), ""
	}
	return nil, msg
}

// workerSlotsSQL reads the value of max_worker_processes that the next start of the instance uses: the last entry of the configuration files that a restart applies,
// and, when the files have none, the value that runs. An entry counts when it has no error, or when its parameter waits for a restart (pg_settings.pending_restart:
// PostgreSQL gives such an entry an error text, "setting could not be applied", which is not a fault of the value, so a value staged with config apply and waiting
// for a restart counts: issue 77). The text of the error is not read (it is not a documented interface and not translated today), so the rule does not depend on it. A
// value that is not a number or lies outside the range of the parameter is never taken. The first column is the value of the next start.
const workerSlotsSQL = `SELECT COALESCE((SELECT CASE WHEN s.setting ~ '^[0-9]{1,9}$' THEN s.setting::pg_catalog.int8 END
	FROM pg_catalog.pg_file_settings s JOIN pg_catalog.pg_settings p ON p.name = s.name
	WHERE s.name = 'max_worker_processes' AND (s.error IS NULL OR p.pending_restart)
	AND CASE WHEN s.setting ~ '^[0-9]{1,9}$' THEN s.setting::pg_catalog.int8 BETWEEN p.min_val::pg_catalog.int8 AND p.max_val::pg_catalog.int8 ELSE false END
	ORDER BY s.seqno DESC LIMIT 1),
	pg_catalog.current_setting('max_worker_processes')::pg_catalog.int8)::pg_catalog.int4`

// maxWorkerProcesses reads the value of max_worker_processes that the local instance will run after its next start (a test replaces it). It is the running
// value when nothing is staged, and the staged value when a restart parameter waits for the restart that the same change makes.
func (o *Ops) maxWorkerProcesses(ctx context.Context) (int, error) {
	if o.maxWorkerProcessesOverride != nil {
		return o.maxWorkerProcessesOverride(ctx)
	}
	var n int
	err := o.asService(ctx, "postgres", func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, workerSlotsSQL).Scan(&n); err == nil {
			return nil
		}
		// The role cannot read the file settings: the running value, as before 0.5.0.
		return tx.QueryRow(ctx, `SELECT current_setting('max_worker_processes')::int`).Scan(&n)
	})
	return n, err
}

// workerSlotsOf is maxWorkerProcesses of any server of the cluster.
func (o *Ops) workerSlotsOf(ctx context.Context, server string) (int, error) {
	if server == o.ServerHost || o.maxWorkerProcessesOverride != nil {
		return o.maxWorkerProcesses(ctx)
	}
	if o.Remote == nil {
		return 0, errors.New("this server cannot read other servers")
	}
	rows, err := o.Remote.Query(ctx, server, "postgres", workerSlotsSQL)
	if err != nil {
		return 0, err
	}
	if len(rows) != 1 || len(rows[0]) != 1 {
		return 0, errors.New("the value of max_worker_processes was not returned")
	}
	switch v := rows[0][0].(type) {
	case int64:
		return int(v), nil
	case int32:
		return int(v), nil
	case float64:
		return int(v), nil
	case string:
		return strconv.Atoi(v)
	}
	return 0, errors.New("the value of max_worker_processes has an unexpected type")
}

// workerSlotBlockers is the rule of the check as blockers of the plan: one for every server that cannot start with the list. Only a change that adds pg_prewarm
// has them (for another library the rule is a warning of the task). A server that cannot be read has none: the task checks it.
func (o *Ops) workerSlotBlockers(ctx context.Context, effective []string, adds bool) []api.SwitchBlocker {
	var out []api.SwitchBlocker
	if !adds || len(effective) == 0 {
		return out
	}
	for _, s := range o.preloadServers(ctx) {
		sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		have, err := o.workerSlotsOf(sctx, s)
		cancel()
		if err != nil {
			continue
		}
		if refusal, _ := checkWorkerSlots(o.registry(), effective, true, have, s); refusal != nil {
			var xe *extError
			msg := refusal.Error()
			if errors.As(refusal, &xe) {
				msg = xe.msg
			}
			out = append(out, mkBlocker(blkWorkerSlots, msg, "Stage max_worker_processes on the Configuration page (a restart parameter) and add the library with the same restart: one restart applies both.", "", "servers", s))
		}
	}
	return out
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
