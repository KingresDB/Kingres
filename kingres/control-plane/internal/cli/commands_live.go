// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import "strings"

// The commands of the live transfer of a database (phase 24), in the order of the increments that add them. The settings come first:
// `live-transfer settings` shows the block of the cluster settings, `enable` and `disable` move the switch, and `set` changes the others.

// liveFlag is one setting of the block liveTransfer as a flag of `live-transfer set`.
type liveFlag struct {
	name, body, kind, help string
}

// liveSettingFlags lists the settings with their flags. A test compares it with the settings of the server (TestLiveFlagsAreTheSettings).
var liveSettingFlags = []liveFlag{
	{"enabled", "enabled", "bool", "switch the live transfer on or off (on needs a passphrase file on every server; off needs no active transfer)"},
	{"paused", "paused", "bool", "stop the receiver, the applier and the copiers at a transaction boundary (slots stay)"},
	{"max-active", "maxActive", "int", "transfers in an active state at once, 1 to 8"},
	{"copy-workers", "copyWorkers", "int", "tables copied at once, 1 to 16"},
	{"copy-max-mbps", "copyMaxMBps", "int", "speed limit of a copy in MB a second, 0 is no limit"},
	{"apply-max-tps", "applyMaxTps", "int", "limit of source transactions a second written by the applier, 0 is no limit"},
	{"apply-batch-rows", "applyBatchRows", "int", "rows of one statement of the applier, 1 to 10000"},
	{"give-way", "giveWay", "bool", "the applier gives way to the cluster's own operations"},
	{"max-retained-wal-bytes", "maxRetainedWalBytes", "int", "WAL that one slot may hold back, 1 GiB to 1 TiB"},
	{"max-idle-slot-minutes", "maxIdleSlotMinutes", "int", "how long a slot without a reader is kept, 5 to 10080"},
	{"max-transaction-bytes", "maxTransactionBytes", "int", "largest source transaction that the applier accepts, 64 MiB to 64 GiB"},
	{"spool-quota-bytes", "spoolQuotaBytes", "int", "quota of the spool of large transactions, 256 MiB to 1 TiB"},
	{"lag-warn-seconds", "lagWarnSeconds", "int", "lag above which the alert liveTransferBehind is raised, 10 to 86400"},
	{"connect-timeout-seconds", "connectTimeoutSeconds", "int", "timeout of a connection to another server, 2 to 120"},
	{"retention-days", "retentionDays", "int", "how long the record of an ended transfer is kept, 1 to 365"},
	{"copy-chunk-bytes", "copyChunkBytes", "int", "size of a chunk of the copy, 16 MiB to 2 GiB"},
	{"slot-wait-seconds", "slotWaitSeconds", "int", "how long a temporary slot may wait for the running transactions, 30 to 3600"},
	{"spool-mem-bytes", "spoolMemBytes", "int", "size above which a source transaction goes to the spool, 1 MiB to 4 GiB"},
	{"apply-group-tx", "applyGroupTx", "int", "source transactions joined into one cluster transaction, 1 to 1000"},
	{"cutover-wait-minutes", "cutoverWaitMinutes", "int", "how long a cutover waits for the stream to be level, 1 to 1440"},
	{"max-out-days", "maxOutDays", "int", "life of the role of an outgoing transfer and the hard end of the transfer, 1 to 90"},
	{"wal-free-min-percent", "walFreeMinPercent", "int", "free fraction of the WAL device below which slots of transfers are dropped, 5 to 50"},
	{"slot-grace-seconds", "slotGraceSeconds", "int", "time after a failover during which a missing slot is a warning, 0 to 3600"},
	{"observer-timeout-seconds", "observerTimeoutSeconds", "int", "hard deadline of every call to a target, 2 to 120"},
	{"barrier-wait-seconds", "barrierWaitSeconds", "int", "how long a cutover waits for the commit barrier of the restore point, 5 to 600"},
}

func init() {
	flags := make([]FlagSpec, 0, len(liveSettingFlags))
	for _, f := range liveSettingFlags {
		flags = append(flags, FlagSpec{Name: f.name, Body: "liveTransfer." + f.body, Kind: f.kind, Help: f.help})
	}
	var settingsCols []Col
	for _, f := range liveSettingFlags {
		settingsCols = append(settingsCols, Col{Head: strings.ReplaceAll(f.name, "-", " "), Path: "liveTransfer." + f.body})
	}
	specs = append(specs,
		Spec{Name: "live-transfer settings", Short: "the settings of the live transfer of a database (off until switched on)", Op: "getClusterSettings", Cols: settingsCols},
		Spec{Name: "live-transfer enable", Short: "switch the live transfer on (every server needs a passphrase file)", Op: "updateClusterSettings",
			Fixed: map[string]any{"liveTransfer": map[string]any{"enabled": true}}},
		Spec{Name: "live-transfer disable", Short: "switch the live transfer off (refused while a transfer is active)", Op: "updateClusterSettings",
			Fixed: map[string]any{"liveTransfer": map[string]any{"enabled": false}}},
		Spec{Name: "live-transfer set", Short: "change settings of the live transfer", Op: "updateClusterSettings", Flags: flags},
	)
}
