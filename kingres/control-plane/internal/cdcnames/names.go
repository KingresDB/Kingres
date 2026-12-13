// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package cdcnames holds the closed lists of phase 25 that other parts must agree on (design sections 21 and 22): the alert kinds, the audit actions, the system events of
// the keeper, the metric names, the roles, and the rows of the shared exclusion matrix in which a mirror record refuses another operation. The contract, the console, the
// command line and the tests all iterate these lists, so a name cannot exist in one place and not in another.
package cdcnames

import (
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdccutover"
)

// AlertKinds are the new members of the closed enum of alert kinds, with the subject and the highest level they are raised at (section 21).
var AlertKinds = []struct {
	Kind    string
	Subject string
	Level   string
}{
	{"cdcBehind", "mirror", "critical"},
	{"cdcRetentionRisk", "mirror", "critical"},
	{"cdcRetentionLost", "mirror", "critical"},
	{"cdcBroken", "mirror", "critical"},
	{"cdcStructureChanged", "mirror and table", "warning"},
	{"cdcTableBlocked", "mirror and table", "warning"},
	{"cdcCutoverBlocked", "mirror", "warning"},
	{"mirrorGuardBroken", "mirror and table", "critical"},
	{"mirrorDiverged", "mirror and table", "critical"},
	{"cdcRunnerFailing", "mirror", "warning"},
	{"cdcPackageMissing", "server", "warning"},
	{"cdcDriverMissing", "server and kind", "warning"},
	{"cdcDriverDiffers", "server and kind", "warning"},
	{"cdcSlotBehind", "mirror", "critical"},
	{"cdcSourceLag", "mirror", "warning"},
	{"cdcSecretUnsealed", "server", "warning"},
	{"cdcConnectionHint", "mirror", "info"},
	{"cdcReferenceWritable", "mirror and table", "warning"},
}

// AuditActions are the new actions of the closed audit enum (section 21). Each is recorded with the mirror id and the codes, never a secret or a value.
var AuditActions = []string{
	"createCdcSource", "updateCdcSource", "deleteCdcSource", "testCdcSource",
	"createCdcMirror", "updateCdcMirror", "deleteCdcMirror", "preflightCdcMirror", "startCdcMirror", "pauseCdcMirror", "resumeCdcMirror", "stopCdcMirror",
	"resnapshotCdcMirror", "retryCdcTable", "excludeCdcTable", "repairCdcMirrorGuard", "resumeCdcMirrorAfterRestore", "releaseCdcMirrorTables", "confirmCdcDriver",
	"updateCdcSettings", "updateCdcMirrorSettings", "applyCdcTruncate",
	"planCdcCutover", "cutoverCdcMirror", "finishCdcMirror", "cancelCdcCutover",
}

// SystemEvents are the events of the keeper that are audited as system events.
var SystemEvents = []string{
	"cdc.broken", "cdc.positionLost", "cdc.tableBlocked", "cdc.truncateApplied", "cdc.guardBroken", "cdc.cutoverLevel", "cdc.cutoverVerified", "cdc.finished",
}

// Metrics are the Prometheus names of the feature; they are registered only while the feature is on (rule C1). Labels are numeric ids, never a host or a table name.
var Metrics = []string{
	"kingres_cdc_mirrors", "kingres_cdc_lag_seconds", "kingres_cdc_lag_bytes", "kingres_cdc_applied_transactions_total", "kingres_cdc_applied_events_total",
	"kingres_cdc_skipped_events_total", "kingres_cdc_snapshot_rows_total", "kingres_cdc_snapshot_progress", "kingres_cdc_runner_restarts_total", "kingres_cdc_runner_rss_bytes",
	"kingres_cdc_retention_headroom_seconds", "kingres_cdc_source_lag_seconds", "kingres_cdc_errors_total", "kingres_cdc_truncates_applied_total", "kingres_cdc_cutover_phase",
	"kingres_cdc_verify_rows_total", "kingres_cdc_verify_seconds",
}

// Roles that may use the feature (section 21): no fifth role.
const (
	RoleAdmin    = "kingres_admin"
	RoleOps      = "kingres_ops"
	RoleReadOnly = "kingres_readonly"
)

// Access is what a role may do with the feature.
type Access int

// The levels of access.
const (
	None Access = iota
	// Read lists and reads, with no secret.
	Read
	// Full is every action and the settings.
	Full
)

// RoleAccess returns the access of a cluster role to the tag.
func RoleAccess(role string) Access {
	switch role {
	case RoleAdmin:
		return Full
	case RoleOps:
		return Read
	}
	return None
}

// The placeholder codes of the exclusion rows; the real codes are taken at the merge from the next free in the block (section 22).
const (
	CodeA = "KX-P25-A"
	CodeB = "KX-P25-B"
	CodeC = "KX-P25-C"
)

// Operations named by the rows.
var (
	opsRowA = []string{"database.drop", "database.update", "database.clone", "database.snapshot.create", "database.snapshot.revert", "database.snapshot.delete", "table.snapshot.create",
		"table.snapshot.revert", "table.snapshot.delete", "database.reopen", "backup.restore.database", "backup.restore.table"}
	opsRowAAll = []string{"backup.restore.cluster", "backup.restore.instance"}
	opsRowB    = []string{"table.distribute", "table.alter", "table.undistribute", "table.distribute.online", "table.alter.online", "table.undistribute.online", "partition.maintain"}
	opsRowC    = []string{"bucket.move", "bucket.split", "rebalance", "server.drain", "schema.move", "table.distribute", "table.alter", "table.undistribute"}
	// never excluded, in either direction (rule C14)
	opsFailover = []string{"server.failover", "replication.restorePreferredPrimaries"}
)

func has(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Refusal is the answer of the exclusion matrix to an operation.
type Refusal struct {
	Code   string
	Reason string // always mirror_active
}

// Refuses decides whether a mirror record refuses an operation (section 22). mirrorState is the state of the mirror of the database the operation touches; touchesMirroredTable
// is true when the operation touches a mirrored table of it (rows B and C); withEndMirrors is the restore's endMirrors flag. A failover is never refused.
func Refuses(mirrorState cdccutover.State, op string, touchesMirroredTable bool, withEndMirrors bool) (Refusal, bool) {
	if has(opsFailover, op) || !mirrorState.Active() {
		return Refusal{}, false
	}
	if has(opsRowA, op) {
		return Refusal{CodeA, "mirror_active"}, true
	}
	if has(opsRowAAll, op) && !withEndMirrors {
		return Refusal{CodeA, "mirror_active"}, true
	}
	if has(opsRowB, op) && touchesMirroredTable {
		return Refusal{CodeB, "mirror_active"}, true
	}
	if (mirrorState == cdccutover.Cutover || mirrorState == cdccutover.Finishing) && has(opsRowC, op) && touchesMirroredTable {
		return Refusal{CodeC, "mirror_active"}, true
	}
	return Refusal{}, false
}

// Operations returns every operation kind that any row names, for the test that iterates the matrix.
func Operations() []string {
	var out []string
	seen := map[string]bool{}
	for _, l := range [][]string{opsRowA, opsRowAAll, opsRowB, opsRowC, opsFailover} {
		for _, o := range l {
			if !seen[o] {
				seen[o] = true
				out = append(out, o)
			}
		}
	}
	return out
}
