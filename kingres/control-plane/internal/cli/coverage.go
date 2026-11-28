// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import "sort"

// CoveredBy returns, for every operation that a command calls, the names of
// the commands.
func CoveredBy() map[string][]string {
	out := map[string][]string{}
	for _, c := range Commands() {
		for _, op := range c.Ops {
			out[op] = append(out[op], c.Name)
		}
	}
	for _, v := range out {
		sort.Strings(v)
	}
	return out
}

// Reasons an operation has no command of its own. Every one of them is still
// reachable with 'kingres-cli api call OPERATION', so the CLI misses nothing of the
// API; the commands exist for what an operator does every day.
const (
	// reasonSetup: the operation belongs to the first-run wizard of a node that is not
	// part of a cluster yet; it is served on the node's local address with the setup
	// token, and it is done once per node (console wizard, or 'api call' with --secret-header X-Setup-Token=FILE).
	reasonSetup = "first-run setup of a node: done once in the setup wizard, authenticated by the setup token, not by a sign-in"
	// reasonLocal: a node-local page of the console (this server only).
	reasonLocal = "node-local page of the console (this server only); the CLI works on the cluster"
	// reasonRare: administration that is rare or needs a structured body; use 'api call' with --data.
	reasonRare = "rare or structured administration; reachable with 'api call' and --data"
	// reasonConsole: interactive or visual in the console (charts, log search, workbench helpers).
	reasonConsole = "interactive in the console (charts, log search, helpers of the workbench); reachable with 'api call'"
	// reasonLedgerAdmin: ledger key, anchor-target and client-key administration.
	reasonLedgerAdmin = "ledger key, anchor-target and client-key administration: rare, structured, done with 'api call' and --data until a command is wanted"
	// reasonTable: table partitions, storage and policies.
	reasonTableAdmin = "partition, storage and policy administration of a table: structured bodies; reachable with 'api call'"
	// reasonExtensions: the extension management of phase 15 (contract 0.35.0).
	reasonExtensions = "extension management (phase 15): structured bodies and a plan before every change; reachable with 'api call' until a command is wanted"
)

// notCovered lists the operations of the contract that no command calls, with
// the reason. The test TestEveryOperationIsCoveredOrListed fails for an
// operation that is in neither place, and for a listed operation that a command
// covers (so the list never grows stale).
var notCovered = map[string]string{
	// First-run setup.
	"checkSetupToken": reasonSetup, "initCluster": reasonSetup, "joinCluster": reasonSetup,
	// Node-local pages.
	"getThisServer": reasonLocal, "getThisServerResources": reasonLocal, "getThisServerSettings": reasonLocal, "updateThisServerSettings": reasonLocal,
	"listThisServerLogs": reasonLocal, "leaveCluster": reasonLocal + " (a server leaves the cluster with its own wizard or is removed with 'server remove')",
	// Interactive or visual.
	"listLogs": reasonConsole, "queryMetrics": reasonConsole, "cancelStatement": reasonConsole, "getDatabaseCreateOptions": reasonConsole,
	// Rare or structured administration.
	"updateDatabase": reasonRare, "getApproximateAggregates": reasonRare, "configureApproximateAggregates": reasonRare,
	"createGrant": reasonRare, "revokeGrants": reasonRare, "applyGrantTemplate": reasonRare, "updateRole": reasonRare,
	"replaceNetworkAccess": reasonRare, "updateClusterSettings": reasonRare,
	"getCaEscrow": reasonRare, "setCaEscrow": reasonRare, "rotateCaEscrow": reasonRare, "renewServerCertificates": reasonRare, "revokeServerCertificates": reasonRare,
	// Ledger administration.
	"acknowledgeLedgerDivergence": reasonLedgerAdmin, "createLedgerAnchorTarget": reasonLedgerAdmin, "updateLedgerAnchorTarget": reasonLedgerAdmin, "deleteLedgerAnchorTarget": reasonLedgerAdmin,
	"getLedgerAnchorTarget": reasonLedgerAdmin, "createLedgerBundle": reasonLedgerAdmin, "getLedgerBundle": reasonLedgerAdmin, "createLedgerSigningKey": reasonLedgerAdmin,
	"retireLedgerSigningKey": reasonLedgerAdmin, "revokeLedgerSigningKey": reasonLedgerAdmin, "registerLedgerClientKey": reasonLedgerAdmin, "revokeLedgerClientKey": reasonLedgerAdmin,
	"setTableSignaturePolicy": reasonLedgerAdmin, "updateLedgerSettings": reasonLedgerAdmin, "upgradeLedgerExtension": reasonLedgerAdmin, "getLedgerAggregate": reasonLedgerAdmin,
	"downloadLedgerAnchor": "streams a file (the anchor evidence); save it with 'api call downloadLedgerAnchor --out FILE'",
	// Table administration.
	"attachTablePartition": reasonTableAdmin, "createTablePartition": reasonTableAdmin, "detachTablePartition": reasonTableAdmin, "dropTablePartition": reasonTableAdmin,
	"deletePartitionPolicy": reasonTableAdmin, "getPartitionPolicy": reasonTableAdmin, "putPartitionPolicy": reasonTableAdmin, "getPartitionPolicyRun": reasonTableAdmin,
	"listPartitionPolicyRuns": reasonTableAdmin, "planPartitionPolicy": reasonTableAdmin, "runPartitionPolicy": reasonTableAdmin,
	// Extension management (phase 15).
	"listExtensionCatalog": reasonExtensions, "getExtensionCatalogEntry": reasonExtensions, "getExtensionPackages": reasonExtensions, "listDatabaseExtensions": reasonExtensions,
	"installDatabaseExtension": reasonExtensions, "updateDatabaseExtension": reasonExtensions, "removeDatabaseExtension": reasonExtensions,
	"getDatabaseExtensionCatalogue": reasonExtensions, "planDatabaseExtensionSwitch": reasonExtensions, "getDatabaseFeatureSet": reasonExtensions,
	"getPreloadLibraries": reasonExtensions, "setPreloadLibraries": reasonExtensions, "checkPreloadLibraries": reasonExtensions, "planPreloadLibraries": reasonExtensions,
	"setPartitionStorage": reasonTableAdmin, "setTableStorage": reasonTableAdmin, "previewTableChange": reasonTableAdmin, "enableTableLedger": reasonTableAdmin,
}

// NotCovered returns a copy of the list of operations without a command.
func NotCovered() map[string]string {
	out := make(map[string]string, len(notCovered))
	for k, v := range notCovered {
		out[k] = v
	}
	return out
}
