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
	{"enabled", "enabled", "bool", "switch the live transfer on or off (on needs every server that can lead to open the key of the credential store; off needs no active transfer)"},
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

var connArg = ArgSpec{Name: "CONNECTION-ID", Path: "connectionId"}

var connCols = []Col{{Head: "id", Path: "connectionId"}, {Head: "name", Path: "name"}, {Head: "purpose", Path: "purpose"}, {Head: "host", Path: "host"}, {Head: "port", Path: "port"},
	{Head: "database", Path: "databaseName"}, {Head: "user", Path: "userName"}, {Head: "tls", Path: "sslmode"}, {Head: "last test", Path: "lastTest.code"}}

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
		Spec{Name: "live-transfer enable", Short: "switch the live transfer on (every server that can lead needs a readable key of the credential store)", Op: "updateClusterSettings",
			Fixed: map[string]any{"liveTransfer": map[string]any{"enabled": true}}},
		Spec{Name: "live-transfer disable", Short: "switch the live transfer off (refused while a transfer is active)", Op: "updateClusterSettings",
			Fixed: map[string]any{"liveTransfer": map[string]any{"enabled": false}}},
		Spec{Name: "live-transfer set", Short: "change settings of the live transfer", Op: "updateClusterSettings", Flags: flags},
		Spec{Name: "live-transfer connection list", Short: "the connections to other servers (a source is read, a target is written to)", Op: "listTransferConnections", Items: "items", Cols: connCols},
		Spec{Name: "live-transfer connection show", Short: "one connection to another server and the result of its last test", Op: "getTransferConnection", Args: []ArgSpec{connArg}},
		Spec{Name: "live-transfer connection create", Short: "save the address and the login of another PostgreSQL server", Op: "createTransferConnection",
			Long: "The password is read from the file named by --password-file ('-' is the standard input), from KINGRES_TRANSFER_PASSWORD, or not at all.\n" +
				"A login by client certificate, a root certificate to pin and the other write-only members go in with --data (a JSON document or @file).",
			Args: []ArgSpec{{Name: "NAME", Body: "name"}},
			Flags: []FlagSpec{{Name: "purpose", Body: "purpose", Kind: "string", Help: "source (an incoming transfer reads it) or target (a push writes to it)", Required: true},
				{Name: "host", Body: "host", Kind: "string", Help: "the host name or address of the other server", Required: true},
				{Name: "port", Body: "port", Kind: "int", Help: "its port", Required: true},
				{Name: "database", Body: "databaseName", Kind: "string", Help: "the database to connect to", Required: true},
				{Name: "user", Body: "userName", Kind: "string", Help: "the login role", Required: true},
				{Name: "sslmode", Body: "sslmode", Kind: "string", Help: "verify-full or verify-ca (nothing weaker is offered)", Required: true},
				bf("single-use", "singleUse", "bool", "remove the connection and its secrets when the transfer that uses it ends")},
			Secret: &SecretSpec{Flag: "password-file", Env: "KINGRES_TRANSFER_PASSWORD", Body: "password", What: "password of the other server", Optional: true}},
		Spec{Name: "live-transfer connection update", Short: "change a connection; a new host, port or user needs the password given again", Op: "updateTransferConnection", Args: []ArgSpec{connArg},
			Long: "The password is read only from the file named by --password-file ('-' is the standard input): the environment is never read here, so a variable set for another command cannot rotate this one.",
			Flags: []FlagSpec{bf("host", "host", "string", "a new host (the password must be given again)"), bf("port", "port", "int", "a new port (the password must be given again)"),
				bf("database", "databaseName", "string", "a new database"), bf("user", "userName", "string", "a new user (the password must be given again)"),
				bf("sslmode", "sslmode", "string", "verify-full or verify-ca")},
			Secret: &SecretSpec{Flag: "password-file", Body: "password", What: "password of the other server", Optional: true, FileOnly: true}},
		Spec{Name: "live-transfer connection delete", Short: "delete a connection and its secrets", Op: "deleteTransferConnection", Args: []ArgSpec{connArg}, Confirm: "delete the connection %s"},
		Spec{Name: "live-transfer connection test", Short: "connect to the other server and check TLS, login, version and rights (the answer is a code, never the server's text)", Op: "testTransferConnection", Args: []ArgSpec{connArg},
			SendBody: false, Cols: []Col{{Head: "result", Path: "code"}, {Head: "server version", Path: "serverVersion"}, {Head: "checks", Path: "checks"}}},
	)
}

var transferArg = ArgSpec{Name: "TRANSFER-ID", Path: "transferId"}

var transferCols = []Col{{Head: "id", Path: "transferId"}, {Head: "database", Path: "databaseName"}, {Head: "direction", Path: "direction"}, {Head: "mode", Path: "mode"},
	{Head: "state", Path: "state"}, {Head: "detail", Path: "stateDetail"}, {Head: "connection", Path: "connectionId"}, {Head: "created by", Path: "createdBy"}, {Head: "ends", Path: "expiresAt"}}

func init() {
	specs = append(specs,
		Spec{Name: "live-transfer list", Short: "the live transfers of the cluster, newest first", Op: "listLiveTransfers", Items: "items", Cols: transferCols},
		Spec{Name: "live-transfer show", Short: "one live transfer and its state", Op: "getLiveTransfer", Args: []ArgSpec{transferArg}},
		Spec{Name: "live-transfer start", Short: "start an outgoing push of a database to a saved target connection", Op: "startLiveTransfer",
			Long: "The preflight runs first. Every open acknowledgement has to be named with --acknowledge, and trusted_target is always one of them: the administrators of the target hold\n" +
				"the replication login of this cluster and see the text of the subscriptions. When the login of the connection is not a superuser of the target, target_may_log_password is\n" +
				"asked too, at every start: such a login cannot keep the replication password out of the target's log.\n" +
				"--target-address limits the replication login of the transfer to the addresses (or networks, as 203.0.113.5 or 203.0.113.0/24) that the target connects from: the cluster writes a pg_hba.conf\n" +
				"rule for it on every instance of every server and refuses the login from every other address; the rules are removed when the transfer ends. A network with host bits set is refused\n" +
				"with the network to write; a network wider than /24 (IPv4) or /64 (IPv6) needs the acknowledgement wide_target_network. Without --target-address the login is admitted from every address\n" +
				"that the network rules admit for a password login over TLS, and transfer_role_any_address has to be acknowledged. A refusal lists each blocker and each acknowledgement that is still open.",
			Args:  []ArgSpec{{Name: "DATABASE", Body: "databaseName"}},
			Fixed: map[string]any{"mode": "push"},
			Flags: []FlagSpec{{Name: "connection", Body: "connectionId", Kind: "int", Help: "the id of a connection of purpose target", Required: true},
				{Name: "acknowledge", Body: "acknowledge", Kind: "list", Help: "acknowledgements, comma separated; always trusted_target; target_may_log_password for a login that is not a superuser of the target; transfer_role_any_address without --target-address; wide_target_network for a wide network", Required: true},
				bf("adopt-table", "adoptTables", "list", "tables that exist empty on the target and may be filled, schema.name, comma separated"),
				bf("target-address", "targetAddresses", "list", "the addresses or networks (CIDR) that the target connects from, comma separated, at most 16; the replication login of the transfer is then admitted from them only and refused from every other address. Without it the start has to acknowledge transfer_role_any_address"),
				bf("preflight-digest", "preflightDigest", "string", "the digest of the report that was read; the start fails if the facts changed since")}},
		Spec{Name: "live-transfer abandon", Short: "end a live transfer and remove what it made", Op: "abandonLiveTransfer", Args: []ArgSpec{transferArg},
			Long: "The target is stopped from reconnecting, the slots of the transfer are dropped on every group, the subscriptions on the target are dropped, and then the publications, the role\n" +
				"and the stored secrets are removed. The tables on the target are left unless --remove-target-tables is given, and then only a table that still carries this transfer's marker is dropped.",
			Confirm: "abandon the transfer %s",
			Flags: []FlagSpec{bf("remove-target-tables", "removeTargetTables", "bool", "also drop the tables on the target that carry this transfer's marker"),
				bf("drop-untracked-slots", "dropUntrackedSlots", "list", "slots of the form of a tablesync slot that no record claims, to be dropped, comma separated"),
				bf("target-gone", "targetGone", "bool", "the target will never answer again: it is not contacted and the cluster does not verify that it is gone; its subscriptions and objects are named in the state detail as left, and the transfer ends abandoned; cannot be combined with --remove-target-tables. A target that is still reachable keeps its subscriptions: ALTER SUBSCRIPTION ... DISABLE; ALTER SUBSCRIPTION ... SET (slot_name = NONE); DROP SUBSCRIPTION")}},
		Spec{Name: "live-transfer set-sequences", Short: "set the sequences of the target of a live transfer now", Op: "setLiveTransferSequences", Args: []ArgSpec{transferArg}, Verdict: sequencesVerdict,
			Long: "Logical replication does not carry sequence values. The cluster sets every sequence of the target to the largest value that any group gave plus 1000 (never lower than the target is) every\n" +
				"five minutes by itself; run this after the application is stopped and before it is switched over, and check that every sequence is ok: stop the application, run set-sequences,\n" +
				"check the result, then switch. The result lists each sequence as set, unchanged, skipped or failed. The command exits with status 1 when any sequence failed (the answer is ok: false), so a script stops before the switch."},
		Spec{Name: "live-transfer rotate-secret", Short: "give a live transfer a new replication password now", Op: "rotateLiveTransferSecret", Args: []ArgSpec{transferArg},
			Long: "The role of the next generation is made on every group, every subscription on the target is moved to it, and only then the old role is dropped, so a step that fails leaves\n" +
				"every subscription on a role that still works. The server also does this once by itself when the first copy is over. Only a transfer that is copying or streaming can be rotated; a\n" +
				"target that does not answer refuses it (target_unreachable) and nothing is changed. A 409 conflict that says an older role could not be dropped yet means the rotation is done and the\n" +
				"password is new; the old role has no login, the server drops it at every pass until it is gone, and calling again drops it too. The new password is never shown."},
	)
}

// sequencesVerdict makes set-sequences fail when the server answers ok: false (a sequence that could not be set), so that a script "stop the application, set the
// sequences, switch" does not go on to the switch (fourth review G5).
func sequencesVerdict(obj map[string]any) error {
	if ok, has := obj["ok"].(bool); has && !ok {
		return exitf(ExitFailure, "a sequence could not be set: the target is not ready to take over")
	}
	return nil
}

// incomingFlags are the members of the body of previewIncomingTransfer and startIncomingTransfer (contract 0.55.0).
func incomingFlags(extra ...FlagSpec) []FlagSpec {
	return append([]FlagSpec{{Name: "connection", Body: "connectionId", Kind: "int", Help: "the id of a connection of purpose source", Required: true},
		bf("source-database", "sourceDatabase", "string", "the database of the source, when the connection names another one"),
		bf("tables", "tables", "json", "the choice per table as a JSON array or @file: [{\"schema\":\"public\",\"name\":\"orders\",\"kind\":\"distributed\",\"distribution\":{\"column\":\"id\",\"bucketCount\":128}},{\"schema\":\"public\",\"name\":\"tmp\",\"excluded\":true}]; kind is local, reference or distributed; \"ledger\":\"append_only\" or \"updatable\" makes the table a ledger table at the finish (its history starts there; acknowledge ledger_restart); a table that is not listed is left out; without --tables every table is carried"),
		bf("acknowledge", "acknowledge", "list", "the ids of the open items of the report that you accept, comma separated (for example insert_only:public.log)"),
		bf("source-publication", "sourcePublication", "string", "a publication that the source's administrator made (the transfer then makes none and drops none)")}, extra...)
}

func init() {
	specs = append(specs,
		Spec{Name: "live-transfer preview-incoming", Short: "read another PostgreSQL (15 to 19) and show what an incoming transfer would do, without changing anything", Op: "previewIncomingTransfer",
			Long: "Connects to the source of the saved connection (read only), and prints the report of the preflight (blockers, acknowledgements, notes with their ids and a digest) and every table with the\n" +
				"kind that the distribution assistant proposes. Nothing is recorded and nothing is made on any server. The digest goes to start-incoming as --preflight-digest.",
			Args: []ArgSpec{{Name: "DATABASE", Body: "databaseName"}}, Flags: incomingFlags()},
		Spec{Name: "live-transfer start-incoming", Short: "start an incoming transfer: copy a database of another PostgreSQL into this cluster and follow it until the cutover", Op: "startIncomingTransfer",
			Long: "The preflight runs again. Every open acknowledgement has to be named with --acknowledge; a refusal lists each blocker and each acknowledgement that is still open. The new database is\n" +
				"made under its final name only at the finish; until then the writers of the source go on writing. Watch it with 'live-transfer report'.",
			Args:  []ArgSpec{{Name: "DATABASE", Body: "databaseName"}},
			Flags: incomingFlags(bf("preflight-digest", "preflightDigest", "string", "the digest of the report that was read; the start fails if the facts changed since"))},
		Spec{Name: "live-transfer pause", Short: "pause an incoming transfer: the copy or the stream stops, the slot stays on the source", Op: "pauseLiveTransfer", Args: []ArgSpec{transferArg},
			Long: "The receiver and the applier stop at the next pass of the keeper; what the cluster applied stays exact. The source keeps WAL for the slot while the transfer is paused: the cap\n" +
				"liveTransfer.maxRetainedWalBytes still runs and ends the transfer when it is passed. A table that was being copied is copied again at the resume."},
		Spec{Name: "live-transfer resume", Short: "resume an incoming transfer that you paused", Op: "resumeLiveTransfer", Args: []ArgSpec{transferArg}},
		Spec{Name: "live-transfer report", Short: "the report of an incoming transfer: each table with its state, rows and the path the applier writes it by, the lag, the retained WAL and the verification", Op: "getIncomingTransferReport", Args: []ArgSpec{transferArg}},
		Spec{Name: "live-transfer cutover", Short: "cut an incoming transfer over: catch up, make the foreign keys, verify and finish", Op: "cutoverIncomingTransfer", Args: []ArgSpec{transferArg},
			Long: "Stop the writers of the source first and type that you did with --confirm 'the writers of the source are stopped'. The applier catches up to the point where the source stopped, the foreign keys\n" +
				"are made, the counts of every table are compared (--verification counts, the default) or the rows are checksummed (--verification checksums, which reads the whole database on both sides: that\n" +
				"time is downtime). There is no way to skip the check. The command only asks for the cutover; follow it with 'live-transfer report'.",
			Flags: []FlagSpec{{Name: "confirm", Body: "confirm", Kind: "string", Help: "exactly: the writers of the source are stopped", Required: true},
				bf("verification", "verification", "string", "counts (default) or checksums"),
				bf("acknowledge-ledger-restart", "acknowledgeLedgerRestart", "bool", "the history of the ledger tables starts at the finish (needed when a table was marked as a ledger table)"),
				bf("acknowledge", "acknowledge", "list", "foreign keys that may stay NOT VALID when the copied rows violate them, comma separated: not_valid_constraints:<name>")}},
	)
}
