// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package kingres will hold the REST client of kingresd. This increment has
// only its closed table (design 16.6, rule K1): the operations the operator
// may call. Everything else is refused before a request is made.
package kingres

// An Op is one operation of the REST contract that the operator may call.
type Op struct {
	// ID is the operationId in kingres/api/openapi.yaml.
	ID string
	// Role is the lowest role that may call it ("none" for a setup or probe call).
	Role string
	// Use says what the operator calls it for.
	Use string
}

// Allowed is the closed table of operations (design 16.6). A test compares it
// with the contract: each id must exist there, and none may be on the
// forbidden list below.
var Allowed = []Op{
	{"getHealth", "none", "the pods' state before sign-in"},
	{"getReadiness", "none", "the pods' state before sign-in"},
	{"getNodeState", "none", "the pods' state and the pin (channel B)"},
	{"initCluster", "setup token", "formation, once"},
	{"login", "none", "its own sessions"},
	{"getSession", "kingres_readonly", "its own sessions"},
	{"createRole", "kingres_admin", "its own account, once"},
	{"setRoleClusterRoles", "kingres_admin", "its own account, once"},
	{"updateRole", "kingres_admin", "rotation of its own password"},
	{"getThisServer", "kingres_readonly", "observation"},
	{"listServers", "kingres_readonly", "observation"},
	{"getServer", "kingres_readonly", "observation"},
	{"getCluster", "kingres_readonly", "observation"},
	{"getClusterSummary", "kingres_readonly", "observation"},
	{"getReplicationTopology", "kingres_readonly", "observation"},
	{"getFailoverStatus", "kingres_readonly", "observation"},
	{"getRebalanceStatus", "kingres_readonly", "observation"},
	{"listAlerts", "kingres_stats", "observation"},
	{"getClusterSettings", "kingres_readonly", "observation"},
	{"getTask", "kingres_readonly", "observation"},
	{"listTasks", "kingres_readonly", "observation"},
	{"addServer", "kingres_admin", "formation, scale up, re-adding a server"},
	{"previewServerDrain", "kingres_ops", "scale down"},
	{"drainServer", "kingres_ops", "scale down (the drain of a server that is to be removed)"},
	{"removeServer", "kingres_ops", "scale down"},
	{"replaceNetworkAccess", "kingres_admin", "the initial network rules, once"},
	{"updateClusterSettings", "kingres_admin", "the initial settings, once"},
	{"getCaEscrow", "kingres_admin", "the state of the CA key escrow"},
	{"setCaEscrow", "kingres_admin", "switch the escrow on at the formation, once"},
	{"getUpgradeStatus", "kingres_readonly", "the image run of an upgrade: what it awaits, whether it is offered"},
	{"getUpgradePreflight", "kingres_admin", "the preflight of the operator's start (driver operator)"},
	{"listUpgradeReleases", "kingres_readonly", "whether the release of the target is in the store"},
	{"getUpgradeSettings", "kingres_readonly", "whether the cluster may fetch a release by itself (the operator never changes it)"},
	{"fetchUpgradeRelease", "kingres_admin", "the signed files of the target, only when the administrator allowed a fetch"},
	{"startUpgrade", "kingres_admin", "the start of the image run, after a person approved it (driver operator)"},
	{"getThisServerSettings", "kingres_readonly", "the memory quota after a scale-up"},
	{"updateThisServerSettings", "kingres_admin", "the memory quota derived from the container limit, nothing else"},
	{"listCdcServers", "kingres_ops", "change data capture: what the runner sidecar of each server reports (status only; the operator runs no mirror)"},
	{"listCdcMirrors", "kingres_ops", "change data capture: how many mirrors are active, so that a change that removes the sidecar is not carried out under a running mirror"},
}

// Forbidden lists operations that the operator must never call (design 16.6,
// "Not on the list, so refused"): everything that promotes, fences, restarts an
// instance, starts a rebalance or changes a setting of PostgreSQL. The table
// above never holds them; the test also checks that each id exists in the
// contract, so that a rename of an operation cannot silently empty this list.
var Forbidden = []string{
	"failoverServer",
	"restorePreferredPrimaries",
	"abandonMapGroupBootstrap",
	"resetAutoFailoverCounter",
	"restartThisServerInstance",
	"startThisServerInstance",
	"stopThisServerInstance",
	"restartPendingInstances",
	"startRebalance",
	"stopRebalance",
	"applyConfigChange",
	"revertConfigChange",
	"updateServer",
	"leaveCluster",
	"renewServerCertificates",
	"revokeServerCertificates",
	"rotateCaEscrow",
	"pauseUpgrade",
	"resumeUpgrade",
	"cancelUpgrade",
	"declareUpgradeConsistent",
	"restoreUpgradePrimaries",
	"addUpgradeKey",
	"retireUpgradeKey",
	"updateUpgradeSettings",
	"checkUpgrade",
}

// IsAllowed reports whether the operator may call the operation.
func IsAllowed(id string) bool {
	for _, o := range Allowed {
		if o.ID == id {
			return true
		}
	}
	return false
}
