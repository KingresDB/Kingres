// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"fmt"
	"strings"
)

// The commands of change data capture (phase 25, contract 0.56.0, tag Cdc): the settings, the sources, the mirrors, their tables, the journal, the cutover and the
// finish. A password of a source is never an argument: it comes from --password-file (or KINGRES_CDC_PASSWORD on a create), the keys and certificates from files.
// A confirmation text that the server asks for is sent by the command that needs it, after the question (or --yes).

// cdcFlag is one setting of the block cdc as a flag of `cdc set`.
type cdcFlag struct {
	name, body, kind, help string
}

// cdcSettingFlags lists the settings with their flags, in the order of the table of the server (TestCdcFlagsAreTheSettings compares them).
var cdcSettingFlags = []cdcFlag{
	{"enabled", "enabled", "bool", "switch change data capture on or off (on needs every server that can lead to open the key of the credential store; off needs no active mirror; the package kingres-cdc is needed only by a mirror of a MySQL, MariaDB, SQL Server, Oracle or Db2 source)"},
	{"paused", "paused", "bool", "stop the appliers and the runners at a transaction boundary (positions stay)"},
	{"max-mirrors", "maxMirrors", "int", "mirrors in an active state at once, 1 to 16"},
	{"give-way", "giveWay", "bool", "the applier gives way to the cluster's own operations"},
	{"apply-group-tx", "applyGroupTx", "int", "source transactions joined into one cluster transaction, 1 to 1000"},
	{"apply-batch-rows", "applyBatchRows", "int", "rows of one statement of the applier, 1 to 10000"},
	{"apply-max-tps", "applyMaxTps", "int", "limit of source transactions a second, 0 is no limit"},
	{"heartbeat-seconds", "heartbeatSeconds", "int", "interval of the heartbeat of the runner, 10 to 3600"},
	{"frame-max-bytes", "frameMaxBytes", "int", "largest frame between the runner and the applier, 1 MiB to 64 MiB"},
	{"inflight-bytes", "inflightBytes", "int", "bytes in flight between the runner and the applier, 4 MiB to 1 GiB"},
	{"max-transaction-bytes", "maxTransactionBytes", "int", "largest source transaction that the applier accepts, 64 MiB to 64 GiB"},
	{"pause-disconnect-minutes", "pauseDisconnectMinutes", "int", "how long a lost source is waited for before the mirror is paused, 1 to 1440"},
	{"runner-max-restarts", "runnerMaxRestarts", "int", "restarts of a runner before the mirror is paused, 1 to 100"},
	{"snapshot-incremental-min-bytes", "snapshot.incrementalMinBytes", "int", "table size from which the incremental snapshot is chosen, 1 GiB to 10 TiB"},
	{"snapshot-chunk-rows", "snapshot.chunkRows", "int", "rows of one chunk of the copy, 100 to 1000000"},
	{"snapshot-max-mbps", "snapshot.maxMBps", "int", "speed limit of the copy in MB a second, 0 is no limit"},
	{"snapshot-workers", "snapshot.workers", "int", "tables copied at once, 1 to 8"},
	{"cutover-wait-minutes", "cutoverWaitMinutes", "int", "how long a cutover waits for the stream to be level, 1 to 1440"},
	{"cutover-ready-max-minutes", "cutover.readyMaxMinutes", "int", "how long a cutover that is ready is kept, 1 to 1440"},
	{"cutover-quiet-seconds", "cutover.quietSeconds", "int", "how long the source must show no write before the proof, 5 to 600"},
	{"cutover-sequence-margin", "cutover.sequenceMargin", "int", "margin added to the sequences at the cutover, 0 to 1000000000"},
	{"cutover-verify-workers", "cutover.verifyWorkers", "int", "tables verified at once, 1 to 8"},
	{"cutover-max-mbps", "cutover.maxMBps", "int", "speed limit of the verification in MB a second, 0 is no limit"},
	{"retention-pass-seconds", "retentionPassSeconds", "int", "interval of the check of the retention of the source log, 30 to 3600"},
	{"retention-min-seconds", "retentionMinSeconds", "int", "least time that the source log must still hold the position, 3600 to 2592000"},
	{"structure-poll-seconds", "structurePollSeconds", "int", "interval of the check of the structure of the source tables, 10 to 3600"},
	{"guard-audit-seconds", "guardAuditSeconds", "int", "interval of the audit of the guard of the target tables, 10 to 3600"},
	{"guard-repair", "guardRepair", "bool", "remake a missing guard by itself"},
	{"require-no-other-superusers", "requireNoOtherSuperusers", "bool", "refuse a start while another superuser exists in the target database"},
	{"drift-mode", "drift.mode", "string", "off or sample"},
	{"position-full-every", "positionFullEvery", "int", "every this many transactions the position is stored in full, 10 to 100000"},
	{"drift-interval-minutes", "drift.intervalMinutes", "int", "interval of the drift check, 10 to 10080"},
	{"drift-range-rows", "drift.rangeRows", "int", "rows of one range of the drift check, 100 to 1000000"},
	{"max-retained-wal-bytes", "maxRetainedWalBytes", "int", "WAL that the slot of a PostgreSQL source may hold back, 1 GiB to 1 TiB"},
	{"lag-warn-seconds", "lagWarnSeconds", "int", "lag above which the alert cdcBehind is raised, 10 to 86400"},
	{"connect-timeout-seconds", "connectTimeoutSeconds", "int", "timeout of a connection to a source, 2 to 120"},
	{"retention-days", "retentionDays", "int", "how long the record of an ended mirror is kept, 1 to 365"},
}

var (
	cdcSourceArg = ArgSpec{Name: "SOURCE-ID", Path: "sourceId"}
	cdcMirrorArg = ArgSpec{Name: "MIRROR-ID", Path: "mirrorId"}
	cdcSchemaArg = ArgSpec{Name: "SCHEMA", Path: "schemaName"}
	cdcTableArg  = ArgSpec{Name: "TABLE", Path: "tableName"}
)

var cdcSourceCols = []Col{{Head: "id", Path: "sourceId"}, {Head: "name", Path: "name"}, {Head: "kind", Path: "kind"}, {Head: "host", Path: "host"}, {Head: "port", Path: "port"},
	{Head: "database", Path: "databaseName"}, {Head: "user", Path: "userName"}, {Head: "tls", Path: "sslmode"}, {Head: "password", Path: "hasPassword"}, {Head: "last test", Path: "lastTest.code"}}

var cdcMirrorCols = []Col{{Head: "id", Path: "mirrorId"}, {Head: "name", Path: "name"}, {Head: "source", Path: "sourceId"}, {Head: "database", Path: "databaseName"},
	{Head: "state", Path: "state"}, {Head: "detail", Path: "stateDetail"}, {Head: "lag s", Path: "lagSeconds"}, {Head: "position", Path: "position"}, {Head: "tables", Path: "tables.total"}}

var cdcTableCols = []Col{{Head: "source", Path: "sourceSchema"}, {Head: "table", Path: "sourceTable"}, {Head: "target schema", Path: "targetSchema"}, {Head: "target table", Path: "targetTable"},
	{Head: "kind", Path: "kind"}, {Head: "state", Path: "state"}, {Head: "code", Path: "blockedCode"}, {Head: "skipped", Path: "skippedEvents"}, {Head: "truncate", Path: "onTruncate"},
	{Head: "copied", Path: "rowsCopied"}, {Head: "applied", Path: "rowsApplied"}}

// cdcSourceFlags are the members that describe a source (a create and an update); the secrets are files, never values.
func cdcSourceFlags(required bool) []FlagSpec {
	return []FlagSpec{
		{Name: "kind", Body: "kind", Kind: "string", Help: "postgres, mysql, mariadb, sqlserver, oracle or db2", Required: required},
		{Name: "host", Body: "host", Kind: "string", Help: "the host name or address of the source", Required: required},
		{Name: "port", Body: "port", Kind: "int", Help: "its port", Required: required},
		{Name: "database", Body: "databaseName", Kind: "string", Help: "the database (the service name for Oracle and Db2)", Required: required},
		{Name: "user", Body: "userName", Kind: "string", Help: "the login role", Required: required},
		{Name: "sslmode", Body: "sslmode", Kind: "string", Help: "verify-full or verify-ca (nothing weaker is offered)", Required: required},
		bf("container", "container", "string", "the Oracle pluggable database"),
		bf("instance", "instance", "string", "the SQL Server instance name"),
		bf("client-key-file", "clientKey", "file", "file with the PEM client key, not encrypted with a passphrase ('-' is the standard input); given with the certificate"),
		bf("client-certificate-file", "clientCertificate", "file", "file with the PEM client certificate ('-' is the standard input); given with the key"),
		bf("root-certificate-file", "rootCertificate", "file", "file with the PEM root certificates that the certificate of the source must chain to ('-' is the standard input)"),
	}
}

func init() {
	flags := make([]FlagSpec, 0, len(cdcSettingFlags))
	var settingsCols []Col
	for _, f := range cdcSettingFlags {
		flags = append(flags, FlagSpec{Name: f.name, Body: "cdc." + f.body, Kind: f.kind, Help: f.help})
		settingsCols = append(settingsCols, Col{Head: strings.ReplaceAll(f.name, "-", " "), Path: "cdc." + f.body})
	}
	specs = append(specs,
		Spec{Name: "cdc settings", Short: "the settings of change data capture (off until switched on)", Op: "getClusterSettings", Cols: settingsCols},
		Spec{Name: "cdc enable", Short: "switch change data capture on (every server that can lead needs a readable key of the credential store)", Op: "updateClusterSettings",
			Fixed: map[string]any{"cdc": map[string]any{"enabled": true}}},
		Spec{Name: "cdc disable", Short: "switch change data capture off (refused while a mirror is active)", Op: "updateClusterSettings",
			Fixed: map[string]any{"cdc": map[string]any{"enabled": false}}},
		Spec{Name: "cdc set", Short: "change settings of change data capture", Op: "updateClusterSettings", Flags: flags},

		Spec{Name: "cdc source list", Short: "the sources that a mirror can copy", Op: "listCdcSources", Items: "items", Cols: cdcSourceCols},
		Spec{Name: "cdc source show", Short: "one source and the result of its last test (no secret is shown)", Op: "getCdcSource", Args: []ArgSpec{cdcSourceArg}},
		Spec{Name: "cdc source create", Short: "save the address and the login of another database that a mirror copies", Op: "createCdcSource",
			Long: "The password is read from the file named by --password-file ('-' is the standard input), from KINGRES_CDC_PASSWORD, or not at all. A client key, a client certificate and a root\n" +
				"certificate to pin are read from files (--client-key-file, --client-certificate-file, --root-certificate-file). Nothing secret is an argument, and the server never returns it.",
			Args:   []ArgSpec{{Name: "NAME", Body: "name"}},
			Flags:  cdcSourceFlags(true),
			Secret: &SecretSpec{Flag: "password-file", Env: "KINGRES_CDC_PASSWORD", Body: "password", What: "password of the source", Optional: true}},
		Spec{Name: "cdc source update", Short: "change a source; a new kind, host, port, user, database, container or instance needs the secret given again", Op: "updateCdcSource", Args: []ArgSpec{cdcSourceArg},
			Long:   "The password is read only from the file named by --password-file ('-' is the standard input): the environment is never read here, so a variable set for another command cannot rotate this one.",
			Flags:  cdcSourceFlags(false),
			Secret: &SecretSpec{Flag: "password-file", Body: "password", What: "password of the source", Optional: true, FileOnly: true}},
		Spec{Name: "cdc source delete", Short: "delete a source and its secrets (refused while a mirror uses it)", Op: "deleteCdcSource", Args: []ArgSpec{cdcSourceArg}, Confirm: "delete the source %s"},
		Spec{Name: "cdc source test", Short: "connect to the source and check TLS, login, version, privileges, settings, driver and runner (the answer is a code, never the source's text)", Op: "testCdcSource",
			Args: []ArgSpec{cdcSourceArg}, Cols: []Col{{Head: "result", Path: "code"}, {Head: "source version", Path: "serverVersion"}, {Head: "checks", Path: "checks"}}},

		Spec{Name: "cdc mirror list", Short: "the mirrors with their state, lag and position", Op: "listCdcMirrors", Items: "items", Cols: cdcMirrorCols},
		Spec{Name: "cdc mirror show", Short: "one mirror: state and reason, settings, lag, position, the summary of its tables and the report of the last preflight (field preflight: blockers, acknowledgements, notes, digest)", Op: "getCdcMirror", Args: []ArgSpec{cdcMirrorArg}},
		Spec{Name: "cdc mirror create", Short: "record a mirror as a draft (nothing is connected or made)", Op: "createCdcMirror", Args: []ArgSpec{{Name: "NAME", Body: "name"}},
			Flags: []FlagSpec{{Name: "source", Body: "sourceId", Kind: "int", Help: "the id of the source", Required: true},
				{Name: "database", Body: "databaseName", Kind: "string", Help: "the target database of this cluster", Required: true},
				bf("name-case", "nameCase", "string", "lower (default) or exact"),
				bf("on-truncate", "onTruncate", "string", "block (default) or apply: what a truncate of a source table does"),
				bf("on-blocked-table", "onBlockedTable", "string", "pause (default) or skip"),
				bf("snapshot-mode", "snapshotMode", "string", "auto (default), initial or incremental"),
				bf("options", "options", "json", "options of the mirror, a JSON document or @file"),
				bf("tables", "tables", "json", "the tables and their targets, a JSON list or @file (sourceSchema, sourceTable, targetSchema, targetTable, kind, distribution, insertOnly, onTruncate)")}},
		Spec{Name: "cdc mirror update", Short: "change a mirror that is a draft, ready or paused", Op: "updateCdcMirror", Args: []ArgSpec{cdcMirrorArg},
			Flags: []FlagSpec{bf("name-case", "nameCase", "string", "lower or exact"), bf("on-blocked-table", "onBlockedTable", "string", "pause or skip"),
				bf("snapshot-mode", "snapshotMode", "string", "auto, initial or incremental"), bf("options", "options", "json", "options of the mirror, a JSON document or @file"),
				bf("tables", "tables", "json", "the complete list of tables, a JSON list or @file")}},
		Spec{Name: "cdc mirror delete", Short: "delete a mirror (draft, ready, failed or stopped) and what it made", Op: "deleteCdcMirror", Async: true, Args: []ArgSpec{cdcMirrorArg}, Confirm: "delete the mirror %s"},
		Spec{Name: "cdc mirror preflight", Short: "run the preflight of a mirror: blockers, acknowledgements, notes, the statements for the administrator of the source and a digest", Op: "preflightCdcMirror", Async: true, Args: []ArgSpec{cdcMirrorArg}},
		Spec{Name: "cdc mirror start", Short: "start a mirror after the preflight", Op: "startCdcMirror", Async: true, Args: []ArgSpec{cdcMirrorArg},
			Long: "Give the digest of the preflight report that was read; the start fails if the facts changed since. Every acknowledgement that the preflight lists is named with --acknowledge.",
			Flags: []FlagSpec{{Name: "preflight-digest", Body: "preflightDigest", Kind: "string", Help: "the digest of the report that was read", Required: true},
				bf("acknowledge", "acknowledge", "list", "acknowledgement codes, comma separated")}},
		Spec{Name: "cdc mirror pause", Short: "pause a mirror at the next transaction boundary (the position is kept)", Op: "pauseCdcMirror", Args: []ArgSpec{cdcMirrorArg}},
		Spec{Name: "cdc mirror resume", Short: "resume a paused mirror from its committed position", Op: "resumeCdcMirror", Args: []ArgSpec{cdcMirrorArg}},
		Spec{Name: "cdc mirror stop", Short: "stop a mirror and keep or drop its tables", Op: "stopCdcMirror", Async: true, Args: []ArgSpec{cdcMirrorArg},
			Long:    "--tables keep removes the guard and gives the tables to the requesting role; --tables drop drops them. A PostgreSQL source loses its slot and publication.",
			Flags:   []FlagSpec{{Name: "tables", Body: "tables", Kind: "string", Help: "keep or drop", Required: true}},
			Fixed:   map[string]any{"confirm": "stop the mirror"},
			Confirm: "stop the mirror %s"},
		Spec{Name: "cdc mirror resnapshot", Short: "copy tables of a mirror again (all tables when none is named)", Op: "resnapshotCdcMirror", Async: true, Args: []ArgSpec{cdcMirrorArg},
			Long: "Each table is empty and then partial for readers while it is copied: name table_unavailable:SCHEMA.TABLE with --acknowledge for each of them.",
			Flags: []FlagSpec{bf("table", "tables", "list", "source tables, SCHEMA.TABLE, comma separated"),
				bf("acknowledge", "acknowledge", "list", "acknowledgement codes, comma separated")},
			Fixed:   map[string]any{"confirm": "copy the tables again"},
			Confirm: "copy the tables of the mirror %s again"},
		Spec{Name: "cdc mirror repair-guard", Short: "remake a missing guard function, trigger or privilege of a mirror", Op: "repairCdcMirrorGuard", Async: true, Args: []ArgSpec{cdcMirrorArg},
			Fixed: map[string]any{"confirm": "repair the guard"}, Confirm: "repair the guard of the mirror %s"},
		Spec{Name: "cdc mirror resume-after-restore", Short: "continue a mirror of a kind whose log holds the position after a restore (not PostgreSQL)", Op: "resumeCdcMirrorAfterRestore", Async: true, Args: []ArgSpec{cdcMirrorArg}},
		Spec{Name: "cdc mirror release", Short: "remove the guard of tables whose mirror no longer exists", Op: "releaseCdcMirrorTables", Async: true, Args: []ArgSpec{{Name: "DATABASE", Body: "databaseName"}},
			Flags:   []FlagSpec{{Name: "table", Body: "tables", Kind: "list", Help: "tables, SCHEMA.TABLE, comma separated", Required: true}},
			Fixed:   map[string]any{"confirm": "release the tables"},
			Confirm: "release the tables of the database %s"},
		Spec{Name: "cdc mirror settings get", Short: "the truncate setting of a mirror (the settings per table are in 'cdc table list')", Op: "getCdcMirror", Args: []ArgSpec{cdcMirrorArg},
			Cols: []Col{{Head: "id", Path: "mirrorId"}, {Head: "name", Path: "name"}, {Head: "state", Path: "state"}, {Head: "on truncate", Path: "onTruncate"}}},
		Spec{Name: "cdc mirror settings set", Short: "change what a mirror does on a truncate of the source, also while it runs (audited)", Op: "updateCdcMirrorSettings", Args: []ArgSpec{cdcMirrorArg},
			Flags: []FlagSpec{bf("on-truncate", "onTruncate", "string", "block or apply"),
				bf("table", "tables", "truncatemap", "the setting of one table, SCHEMA.TABLE=inherit|block|apply (repeat the flag)")}},

		Spec{Name: "cdc table list", Short: "the tables of a mirror with state, code, skipped events and progress", Op: "listCdcMirrorTables", Items: "items", Args: []ArgSpec{cdcMirrorArg}, Cols: cdcTableCols},
		Spec{Name: "cdc table retry", Short: "put a blocked table back to work (a table that skipped events needs a new copy)", Op: "retryCdcTable", Args: []ArgSpec{cdcMirrorArg, cdcSchemaArg, cdcTableArg}},
		Spec{Name: "cdc table exclude", Short: "leave a table out of a mirror (its events are skipped from now on; its guard stays until the mirror stops)", Op: "excludeCdcTable",
			Args: []ArgSpec{cdcMirrorArg, cdcSchemaArg, cdcTableArg}, Confirm: "stop mirroring a table of the mirror %s"},
		Spec{Name: "cdc table apply-truncate", Short: "apply a truncate of the source to a table that it blocked, and resume the mirror", Op: "applyCdcTruncate",
			Args: []ArgSpec{cdcMirrorArg, cdcSchemaArg, cdcTableArg}, Confirm: "truncate a table of the mirror %s on the target, as the source did"},

		Spec{Name: "cdc events", Short: "the journal of a mirror, newest first", Op: "listCdcMirrorEvents", Items: "items", Paged: true, Args: []ArgSpec{cdcMirrorArg},
			Cols: []Col{{Head: "id", Path: "eventId"}, {Head: "at", Path: "at"}, {Head: "code", Path: "code"}, {Head: "table", Path: "table"}, {Head: "detail", Path: "detail"}}},
		Spec{Name: "cdc servers", Short: "what each server can run: package, runtime, drivers, runners and free memory", Op: "listCdcServers", Items: "items",
			Cols: []Col{{Head: "server", Path: "serverId"}, {Head: "package", Path: "packageVersion"}, {Head: "runtime", Path: "runtime.version"}, {Head: "drivers", Path: "drivers", Fmt: "count"},
				{Head: "socket", Path: "socket"}, {Head: "runners", Path: "runners", Fmt: "count"}, {Head: "free memory", Path: "freeMemoryBytes", Fmt: "bytes"}}},
		Spec{Name: "cdc driver confirm", Short: "acknowledge a driver whose digest changed (driver_changed)", Op: "confirmCdcDriver", Args: []ArgSpec{cdcMirrorArg},
			Flags: []FlagSpec{{Name: "kind", Body: "kind", Kind: "string", Help: "postgres, mysql, mariadb, sqlserver, oracle or db2", Required: true},
				{Name: "digest", Body: "digest", Kind: "string", Help: "the digest of the driver that is acknowledged (from 'cdc servers')", Required: true}}},

		Spec{Name: "cdc cutover plan", Short: "plan the cutover of a mirror (read only on the source and the target); read the plan with 'cdc cutover show'", Op: "planCdcCutover", Async: true, Args: []ArgSpec{cdcMirrorArg}},
		Spec{Name: "cdc cutover run", Short: "cut over a mirror: wait for the stream to be level, verify, set the sequences and the foreign keys", Op: "cutoverCdcMirror", Async: true, Args: []ArgSpec{cdcMirrorArg},
			Long: "Stop the writers of the source first: the command asks you to confirm that they are stopped. The mirror ends in the state cutover with its report ready, and 'cdc finish' is the point\n" +
				"of no return.",
			Flags: []FlagSpec{{Name: "plan-digest", Body: "planDigest", Kind: "string", Help: "the digest of the plan that was read", Required: true},
				{Name: "verification", Body: "verification", Kind: "string", Help: "counts, keys or checksums", Required: true},
				{Name: "owner", Body: "owner", Kind: "string", Help: "the role that will own the tables", Required: true},
				bf("table-verification", "tableVerification", "json", "per-table levels, a JSON object SCHEMA.TABLE to counts|keys|checksums, or @file"),
				bf("sequence-margin", "sequenceMargin", "int", "margin added to the sequences, 0 to 1000000000"),
				bf("acknowledge", "acknowledge", "list", "acknowledgement codes, comma separated")},
			Fixed:   map[string]any{"confirm": "the writers of the source are stopped"},
			Confirm: "cut over the mirror %s (the writers of the source are stopped)"},
		Spec{Name: "cdc cutover cancel", Short: "cancel a cutover before the finish is committed: the mirror goes back to streaming", Op: "cancelCdcCutover", Async: true, Args: []ArgSpec{cdcMirrorArg}, Confirm: "cancel the cutover of the mirror %s"},
		Spec{Name: "cdc cutover show", Short: "the cutover record of a mirror: phase, level, verification per table and codes", Op: "getCdcCutover", Args: []ArgSpec{cdcMirrorArg}},
		Spec{Name: "cdc finish", Short: "finish a mirror: the point of no return, this cannot be undone", Op: "finishCdcMirror", Async: true, Args: []ArgSpec{cdcMirrorArg},
			Flags:   []FlagSpec{{Name: "owner", Body: "owner", Kind: "string", Help: "the role that will own the tables", Required: true}},
			Fixed:   map[string]any{"confirm": "finish the mirror: this cannot be undone"},
			Confirm: "finish the mirror %s: this cannot be undone"},
	)
}

// cdcInactive are the states in which a mirror holds no connection and no guard that needs stopping (design section 6; rule C1's list of inactive states).
var cdcInactive = map[string]bool{"draft": true, "preflight": true, "ready": true, "stopped": true, "finished": true, "failed": true}

// cdcStopAllCommand is the emergency path of rule C1: it stops every active mirror and keeps the tables, after one confirmation, with one stopCdcMirror for each. It stops at
// no mirror's failure: each is tried, the failures are listed and the exit code says that something failed.
func cdcStopAllCommand() *Command {
	return &Command{
		Name:  "cdc mirror stop-all",
		Short: "stop every active mirror and keep the tables (the emergency stop)",
		Ops:   []string{"listCdcMirrors", "stopCdcMirror"},
		Long:  "One confirmation for all; each mirror is stopped with its own task and its tables are kept (the guard is removed and the tables go to the requesting role). Use --yes in a script.",
		Run: func(c *Ctx, args []string) error {
			if len(args) > 0 {
				return usagef("cdc mirror stop-all takes no arguments")
			}
			resp, err := c.Call("listCdcMirrors", Request{})
			if err != nil {
				return c.problem(err)
			}
			v, err := decode(resp.Body)
			if err != nil {
				return exitf(ExitFailure, "the list of mirrors is not JSON")
			}
			var ids []string
			items, _ := lookup(v, "items").([]any)
			for _, it := range items {
				if !cdcInactive[cell(lookup(it, "state"), "")] {
					ids = append(ids, cell(lookup(it, "mirrorId"), ""))
				}
			}
			if len(ids) == 0 {
				fmt.Fprintln(c.Out(), "no active mirror")
				return nil
			}
			if err := c.confirm(fmt.Sprintf("stop %d active mirror(s) and keep their tables", len(ids))); err != nil {
				return err
			}
			var failed []string
			for _, id := range ids {
				if _, err := c.startAndWait("stopCdcMirror", Request{Path: map[string]string{"mirrorId": id}, Body: map[string]any{"tables": "keep", "confirm": "stop the mirror"}}); err != nil {
					failed = append(failed, id+": "+err.Error())
					continue
				}
				fmt.Fprintf(c.Out(), "mirror %s stopped\n", id)
			}
			if len(failed) > 0 {
				return exitf(ExitFailure, "%d of %d mirrors could not be stopped: %s", len(failed), len(ids), strings.Join(failed, "; "))
			}
			return nil
		},
	}
}
