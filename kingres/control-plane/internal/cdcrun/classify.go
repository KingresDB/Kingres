// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcframe"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
)

// Verdict is what a failure that a restart cannot cure does to the mirror: the state it moves to (paused, or broken when nothing was changed and only an administrator can go
// on), the code, and the text. A failure that is not deterministic has no verdict and is retried with a backoff.
type Verdict struct {
	State  cdcmirror.State
	Code   string
	Detail string
}

// The codes of the failures that pause a mirror and that no restart cures (design section 11, rule C11 and the table of failures).
const (
	CodeTargetData      = "target_data_error"      // SQLSTATE class 22 or 23 at the target: a value the target refuses
	CodeTargetStructure = "target_structure_error" // SQLSTATE class 42 at the target: the table or a column is not what the plan expects
	CodePlanError       = "plan_error"             // the plan of a transaction cannot be made (a table without a key, an event of a structure that was not announced)
	CodeRunnerFailing   = "runner_failing"         // the runner failed more often than cdc.runnerMaxRestarts in an hour
	CodePositionLost    = "position_lost"
	CodeSchemaHistory   = "schema_history_failed" // the connector cannot process a DDL statement of the source (a lost schema history that cannot replay it, or a statement its parser cannot read)
)

// runnerPauses are the codes of the runner (cdcframe.Error) that are decided by the setup or by a value and are the same at every start; position_lost and txn_incomplete
// stop the mirror as broken, the others as paused.
var runnerPauses = map[string]bool{
	"unrepresentable_value": true, "conversion_failed": true, "zero_date_in_key": true, CodeRowTooLarge: true, "bad_start": true, "property_rejected": true, "runner_incompatible": true,
	"conversion_selftest_failed": true, "driver_digest_mismatch": true, "peer_refused": true, "signal_refused": true, "unknown_frame": true, "bad_frame": true,
}

var runnerBroken = map[string]bool{CodePositionLost: true, "txn_incomplete": true}

// Classify returns the verdict for a deterministic failure of the run: a code of the runner, an error of the target of SQLSTATE class 22, 23 or 42, or a plan that cannot be
// made. ok is false for everything else (a lost connection, a restart of the runner, a timeout, a serialization failure), which the supervisor retries with a backoff.
func Classify(err error) (Verdict, bool) {
	var fe *cdcframe.Error
	if errors.As(err, &fe) {
		switch {
		case runnerBroken[fe.Code]:
			return Verdict{cdcmirror.Broken, fe.Code, clip(fe.Message)}, true
		case fe.Code == CodeRowTooLarge:
			return Verdict{cdcmirror.Paused, fe.Code, clip(fe.Message + " (raise cdc.frameMaxBytes, at most 64 MiB, and the frame bound of the runner's own unit, or exclude the column from the mirror, then resume)")}, true
		case runnerPauses[fe.Code]:
			return Verdict{cdcmirror.Paused, fe.Code, clip(fe.Message)}, true
		case fe.Code == "engine_failed" && strings.Contains(fe.Message, "ParsingException"):
			// The connector could not replay a DDL statement of the source against the schema history it has. It happens when the history was lost (a pod that moved on Kubernetes) and the
			// source changed a column while the mirror was down (a rename or a drop): the same statement fails at every start, so a restart does not cure it, and the mirror would otherwise
			// stay "streaming" and retry for ever without moving.
			return Verdict{cdcmirror.Paused, CodeSchemaHistory, clip(fe.Message + " (the connector could not process a DDL statement of the source; two causes are possible. If the schema history was lost (on Kubernetes after the pod moved) and a column was renamed or dropped while the mirror was down, the statement cannot be replayed: stop the mirror, drop or rename its target tables (a new mirror refuses a table that exists), and start a new mirror. If the statement is one the connector's parser cannot read, it fails again at every start: change or avoid that statement at the source, then resume the mirror)")}, true
		}
		return Verdict{}, false
	}
	if slotGone(err) {
		return Verdict{cdcmirror.Broken, CodePositionLost, "the replication slot of the source is gone"}, true
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) && !errors.Is(err, applier.ErrFenced) && !errors.Is(err, applier.ErrStale) {
		// the guard of the progress row is a not-null violation on its own column: it says "fenced" or "stale", not a bad value
		if pe.Code == "23502" && (pe.ColumnName == "order" || pe.TableName == "progress") {
			return Verdict{}, false
		}
		switch {
		case strings.HasPrefix(pe.Code, "22"), strings.HasPrefix(pe.Code, "23"):
			return Verdict{cdcmirror.Paused, CodeTargetData, clip(pe.Code + " " + pe.Message)}, true
		case strings.HasPrefix(pe.Code, "42"):
			return Verdict{cdcmirror.Paused, CodeTargetStructure, clip(pe.Code + " " + pe.Message)}, true
		}
		return Verdict{}, false
	}
	if errors.Is(err, cce.ErrNoPosition) {
		return Verdict{cdcmirror.Paused, "anonymous_transaction", "the source committed a transaction with no GTID: set gtid_mode to ON at the source, then resume"}, true
	}
	if errors.Is(err, applier.ErrPlan) {
		return Verdict{cdcmirror.Paused, CodePlanError, clip(err.Error())}, true
	}
	return Verdict{}, false
}

// coded makes the text of the state of a mirror: the code first, then the text. The keeper reads the code from the first word (cdckeeper code).
func coded(code, detail string) string {
	if detail == "" {
		return code
	}
	return code + " " + detail
}

// stop moves the mirror to the state of the verdict. A mirror in a cutover cannot be paused by the system, so it is stopped as broken: the cutover cannot go on over a failure
// that a restart does not cure.
func (r *Runner) stop(ctx context.Context, s *state, v Verdict) error {
	to := v.State
	if to == cdcmirror.Paused {
		s.mu.Lock()
		cur := s.m.State
		s.mu.Unlock()
		if cur == "cutover" {
			to = cdcmirror.Broken
		}
	}
	_, err := r.Store.SystemTransition(ctx, r.MirrorID, to, v.Code, coded(v.Code, v.Detail))
	return err
}
