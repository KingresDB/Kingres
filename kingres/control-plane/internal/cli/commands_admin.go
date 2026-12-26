// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import "fmt"

// The commands of the administration that had none and was reachable only with 'api call': grants, the partitions of a
// table and their time-partitioning policy, the storage format, the ledger of a table and its keys, anchor targets and
// bundles, the certificates of a server and the escrow of the CA key, the change of a database and approximate
// aggregates. Each command is one operation; a body member that has no flag is given with --data.

var (
	partitionArg = ArgSpec{Name: "PARTITION", Path: "partitionName"}
	fingerprint  = ArgSpec{Name: "FINGERPRINT", Path: "fingerprint"}
	targetArg    = ArgSpec{Name: "TARGET-ID", Path: "targetId"}
)

// grantFlags are the members of a GrantRequest.
// backupReminder is printed by `ledger signing-key create` without --backup-made. A backup is advised, not required: the server cannot check one.
const backupReminder = "Reminder: back up the key directory and the passphrase file off the cluster after this key is made (\"ledger signing\" shows backupAdvised)."

func grantFlags() []FlagSpec {
	return []FlagSpec{
		{Name: "grantee", Body: "grantee", Kind: "string", Help: "the role that receives (or loses) the privileges", Required: true},
		{Name: "level", Body: "level", Kind: "string", Help: "database, schema or table", Required: true},
		{Name: "database", Body: "database", Kind: "string", Help: "the database", Required: true},
		bf("schema", "schema", "string", "the schema, for the levels schema and table"),
		bf("table", "table", "string", "the table, for the level table"),
		{Name: "privileges", Body: "privileges", Kind: "list", Help: "comma separated: connect, create, temporary, usage, select, insert, update, delete, truncate, references, trigger (valid ones depend on the level)", Required: true},
	}
}

// partitionPolicyFlags are the members of a PartitionPolicyRequest.
func partitionPolicyFlags(required bool) []FlagSpec {
	return []FlagSpec{
		{Name: "partition-every", Body: "partitionEvery", Kind: "string", Help: "the size of a partition, an ISO 8601 duration: PT1H, P1D, P7D, P1M, P3M or P1Y", Required: required},
		bf("create-ahead", "createAhead", "string", "how far ahead partitions are made, an ISO 8601 duration (default P7D)"),
		bf("retention", "retention", "string", "how long a partition is kept, an ISO 8601 duration such as P90D; absent keeps them"),
		bf("retention-action", "retentionAction", "string", "drop or detach, at the end of the retention"),
		bf("columnar-after", "columnarAfter", "string", "convert a partition to columnar storage once it is this old, an ISO 8601 duration"),
		bf("columnar-sort-by", "columnarSortBy", "list", "the columns a converted partition is sorted by"),
		bf("compression", "compression", "string", "the compression of the columnar partitions: none, pglz, lz4 or zstd"),
		bf("compression-level", "compressionLevel", "int", "the level of the compression, 1 to 19"),
		bf("run-every", "runEvery", "string", "how often the policy runs, an ISO 8601 duration (default PT1H)"),
		bf("timezone", "timezone", "string", "the time zone of the partition bounds (default UTC)"),
		bf("enabled", "enabled", "bool", "whether the policy runs"),
	}
}

// storageFlags are the members of a TableStorageRequest and a PartitionStorageRequest.
func storageFlags(sortBy bool) []FlagSpec {
	out := []FlagSpec{
		{Name: "access-method", Body: "accessMethod", Kind: "string", Help: "heap or columnar", Required: true},
		bf("compression", "compression", "string", "the compression of columnar storage: none, pglz, lz4 or zstd"),
		bf("compression-level", "compressionLevel", "int", "the level of the compression, 1 to 19"),
		bf("stripe-row-count", "stripeRowCount", "int", "rows per stripe (columnar), 1000 to 10000000"),
		bf("chunk-row-count", "chunkRowCount", "int", "rows per chunk (columnar), 100 to 100000"),
		bf("delete-snapshots", "deleteSnapshots", "bool", "delete the snapshots of the table that the change would make stale"),
		{Name: "dry-run", Query: "dryRun", Kind: "bool", Help: "only say what the change would do (the preview), start nothing"},
	}
	if sortBy {
		out = append(out, bf("sort-by", "sortBy", "list", "the columns the partition is sorted by"))
	}
	return out
}

func init() {
	specs = append(specs,
		// Grants.
		Spec{Name: "grant create", Short: "grant privileges on a database, schema or table, on every shard group", Op: "createGrant", Flags: grantFlags()},
		Spec{Name: "grant revoke", Short: "revoke privileges on a database, schema or table, on every shard group", Op: "revokeGrants", Flags: grantFlags(),
			Confirm: "revoke privileges (the roles that use them lose the access at once)"},
		Spec{Name: "grant apply-template", Short: "apply a grant template (readOnly, readWrite or owner) to a role on a database", Op: "applyGrantTemplate",
			Flags: []FlagSpec{{Name: "template", Body: "template", Kind: "string", Help: "readOnly, readWrite or owner", Required: true},
				{Name: "grantee", Body: "grantee", Kind: "string", Help: "the role", Required: true},
				{Name: "database", Body: "database", Kind: "string", Help: "the database", Required: true}}},

		// The change of a database, approximate aggregates.
		Spec{Name: "database update", Short: "change the settings of a database (general, sharding, ledger, replication); the body is the JSON of DatabaseUpdateRequest", Op: "updateDatabase",
			Args: []ArgSpec{dbArg}, Async: true, SendBody: true, NeedBody: true,
			Long: "Give the members to change with --data, for example --data '{\"general\":{\"connectionLimit\":200}}'. Only the members given change."},
		Spec{Name: "database approximate-aggregates show", Short: "the approximate-aggregates setting of a database and the extension on every server", Op: "getApproximateAggregates", Args: []ArgSpec{dbArg}},
		Spec{Name: "database approximate-aggregates set", Short: "turn approximate aggregates on or off for a database", Op: "configureApproximateAggregates", Args: []ArgSpec{dbArg}, Async: true,
			Flags: []FlagSpec{{Name: "enabled", Body: "enabled", Kind: "bool", Help: "--enabled to switch it on, --enabled=false to switch it off", Required: true},
				bf("count-distinct", "countDistinct", "string", "exact or approximate: how count(DISTINCT) is computed"), bf("error-rate", "errorRate", "float", "the stated error of the estimates, 0.0005 to 0.1")}},

		// Partitions of a table and the time-partitioning policy.
		Spec{Name: "table partition create", Short: "create a user partition of a distributed partitioned table", Op: "createTablePartition", Args: []ArgSpec{tableArg}, Async: true,
			Flags: []FlagSpec{{Name: "name", Body: "name", Kind: "string", Help: "the name of the partition", Required: true},
				{Name: "bound", Body: "bound", Kind: "string", Help: "the text after FOR VALUES, such as FROM ('2026-01-01') TO ('2026-02-01'), IN (1, 2) or WITH (MODULUS 4, REMAINDER 0), or DEFAULT", Required: true},
				bf("if-not-exists", "ifNotExists", "bool", "succeed when the partition exists"), bf("delete-snapshots", "deleteSnapshots", "bool", "delete the snapshots of the table that the change makes stale")}},
		Spec{Name: "table partition attach", Short: "attach a distributed table as a user partition", Op: "attachTablePartition", Args: []ArgSpec{tableArg}, Async: true,
			Flags: []FlagSpec{{Name: "from-schema", Body: "table.schema", Kind: "string", Help: "the schema of the table to attach", Required: true},
				{Name: "from-table", Body: "table.table", Kind: "string", Help: "the table to attach", Required: true},
				{Name: "bound", Body: "bound", Kind: "string", Help: "the text after FOR VALUES, or DEFAULT", Required: true},
				bf("delete-snapshots", "deleteSnapshots", "bool", "delete the snapshots that the change makes stale")}},
		Spec{Name: "table partition detach", Short: "detach a user partition as a table of its own", Op: "detachTablePartition", Args: []ArgSpec{tableArg, partitionArg}, Async: true, SendBody: true,
			Flags:   []FlagSpec{bf("delete-snapshots", "deleteSnapshots", "bool", "delete the snapshots that the change makes stale")},
			Confirm: "detach a partition of the table %s (its rows leave the table)"},
		Spec{Name: "table partition drop", Short: "drop a user partition and its rows", Op: "dropTablePartition", Args: []ArgSpec{tableArg, partitionArg}, Async: true,
			Flags:   []FlagSpec{{Name: "delete-snapshots", Query: "deleteSnapshots", Kind: "bool", Help: "delete the snapshots that the drop makes stale"}},
			Confirm: "DROP a partition of the table %s and all its rows"},
		Spec{Name: "table partition storage", Short: "change the storage format of one partition (heap or columnar)", Op: "setPartitionStorage", Args: []ArgSpec{tableArg, partitionArg}, Async: true,
			Flags: storageFlags(true)},
		Spec{Name: "table storage", Short: "change the storage format of a table (heap or columnar)", Op: "setTableStorage", Args: []ArgSpec{tableArg}, Async: true, Flags: storageFlags(false)},
		Spec{Name: "table preview-change", Short: "what a distribute, undistribute, alter or partition change of a table would do; the body is the JSON of TableChangeRequest", Op: "previewTableChange",
			Args: []ArgSpec{tableArg}, Flags: []FlagSpec{{Name: "kind", Body: "kind", Kind: "string", Help: "distribute, undistribute, alter, createPartition, attachPartition, detachPartition or dropPartition", Required: true}},
			Long: "The member of the kind (distribute, alter, partition ...) is given with --data."},
		Spec{Name: "table partition-policy show", Short: "the time-partitioning policy of a table", Op: "getPartitionPolicy", Args: []ArgSpec{tableArg}},
		Spec{Name: "table partition-policy set", Short: "set the time-partitioning policy of a table", Op: "putPartitionPolicy", Args: []ArgSpec{tableArg}, Flags: partitionPolicyFlags(true),
			Long: "This replaces the whole policy (PUT): a member you leave out goes back to its default (create-ahead P7D, run-every PT1H, timezone UTC, enabled true) and an optional member that has no default (retention, columnar-after, columnar-sort-by, compression, compression-level) is cleared.\nUse \"table partition-policy show\" first and give every member you want to keep."},
		Spec{Name: "table partition-policy remove", Short: "remove the time-partitioning policy of a table (the partitions stay)", Op: "deletePartitionPolicy", Args: []ArgSpec{tableArg},
			Confirm: "remove the time-partitioning policy of the table %s"},
		Spec{Name: "table partition-policy plan", Short: "what the policy would do now (or at --as-of), without doing it", Op: "planPartitionPolicy", Args: []ArgSpec{tableArg}, SendBody: true,
			Flags: []FlagSpec{bf("as-of", "asOf", "string", "the time to plan for, RFC 3339"),
				bf("policy", "policy", "json", "a policy to plan instead of the stored one, as JSON or @file")}},
		Spec{Name: "table partition-policy run", Short: "run the time-partitioning policy of a table now", Op: "runPartitionPolicy", Args: []ArgSpec{tableArg}, Async: true, SendBody: true,
			Flags: []FlagSpec{bf("as-of", "asOf", "string", "the time to run for, RFC 3339")}},
		Spec{Name: "table partition-policy runs", Short: "the runs of the time-partitioning policy of a table", Op: "listPartitionPolicyRuns", Args: []ArgSpec{tableArg}, Paged: true,
			Flags: []FlagSpec{qs("state", "state", "only the runs in this state")}},
		Spec{Name: "table partition-policy run-show", Short: "one run of the time-partitioning policy of a table", Op: "getPartitionPolicyRun", Args: []ArgSpec{tableArg, {Name: "RUN-ID", Path: "runId"}}},

		// The ledger of a table.
		Spec{Name: "table ledger enable", Short: "put a table under ledger control", Op: "enableTableLedger", Args: []ArgSpec{tableArg},
			Flags:   []FlagSpec{{Name: "mode", Body: "mode", Kind: "string", Help: "the ledger mode of the table (appendOnly or updatable)", Required: true}},
			Confirm: "put the table %s under ledger control (it cannot be taken out again)"},
		Spec{Name: "table ledger repair-restored", Short: "put a table of a restored database under a new ledger chain", Op: "repairRestoredTableLedger", Args: []ArgSpec{tableArg},
			Long: "After a pg_dump restore the ledger triggers of a ledger table have no registration: every write is refused and `table ledger enable` answers 409. This drops those triggers, keeps (rename, the default) or drops (drop) the restored history table, and puts the table under the NEW chain of this database. The copy is not the original ledger.",
			Flags: []FlagSpec{{Name: "mode", Body: "mode", Kind: "string", Help: "the ledger mode of the table (appendOnly or updatable)", Required: true},
				{Name: "history", Body: "history", Kind: "string", Help: "what happens to the restored history table: rename (the default, kept as <table>_history_old) or drop"}},
			Fixed:   map[string]any{"acknowledgeLedgerRestart": true},
			Confirm: "put the restored table %s under a new ledger chain (it is not the original ledger, and it cannot be taken out again; with --history drop the restored history rows of the old chain are deleted for good)"},
		Spec{Name: "table signature-policy", Short: "require client signatures for the rows of a ledger table", Op: "setTableSignaturePolicy", Args: []ArgSpec{tableArg},
			Fixed: map[string]any{"policy": "required"}, Confirm: "require a client signature on every new row of the table %s (this cannot be turned off again)"},

		// Ledger administration: signing keys, client keys, anchor targets, bundles, settings.
		Spec{Name: "ledger signing-key create", Short: "create the first signing key of the ledger, or rotate to a new one", Op: "createLedgerSigningKey", SendBody: true, Async: true,
			Flags: []FlagSpec{bf("public-key", "publicKey", "text", "the public key of an external signer (text, @file or @-), instead of a key made by the cluster"),
				bf("overlap-days", "overlapDays", "int", "how long the old key stays valid next to the new one, 1 to 365 days"),
				bf("backup-made", "backupMade", "bool", "state that the key directory and the passphrase file are backed up off the cluster; only clears the reminder, never required")},
			Prepare: func(c *Ctx, _ []string, req *Request) error {
				if m, ok := req.Body.(map[string]any); ok && m["backupMade"] != true {
					fmt.Fprintln(c.App.Stderr, backupReminder)
				}
				return nil
			},
			Confirm: "create a ledger signing key: the first one, or a rotation after which the new key signs every new digest"},
		Spec{Name: "ledger signing-key retire", Short: "retire a signing key now (it no longer signs; it still verifies)", Op: "retireLedgerSigningKey", Args: []ArgSpec{fingerprint}, SendBody: true, Async: true,
			Confirm: "retire the signing key %s"},
		Spec{Name: "ledger signing-key revoke", Short: "revoke a signing key that was compromised", Op: "revokeLedgerSigningKey", Args: []ArgSpec{{Name: "FINGERPRINT", Path: "fingerprint", AlsoBody: "confirm"}}, Async: true,
			Flags: []FlagSpec{{Name: "compromised-since", Body: "compromisedSince", Kind: "string", Help: "since when the key is not trusted, RFC 3339", Required: true},
				{Name: "reason", Body: "reason", Kind: "string", Help: "why, for the audit log and the published revocation", Required: true}},
			Confirm: "REVOKE the signing key %s (signatures made with it after the time given are no longer trusted)"},
		Spec{Name: "ledger client-key register", Short: "register the public key of a client that signs its ledger rows", Op: "registerLedgerClientKey", Args: []ArgSpec{dbArg},
			Flags: []FlagSpec{{Name: "public-key", Body: "publicKey", Kind: "text", Help: "the public key (text, @file or @-)", Required: true},
				{Name: "label", Body: "label", Kind: "string", Help: "a name for the key", Required: true},
				bf("role", "roleName", "string", "the role that signs with it")}},
		Spec{Name: "ledger client-key revoke", Short: "revoke a client key", Op: "revokeLedgerClientKey", Args: []ArgSpec{dbArg, {Name: "KEY-ID", Path: "keyId"}},
			Flags:   []FlagSpec{{Name: "reason", Body: "reason", Kind: "string", Help: "why", Required: true}},
			Confirm: "revoke a client key of the database %s"},
		Spec{Name: "ledger anchor-target show", Short: "one anchor target", Op: "getLedgerAnchorTarget", Args: []ArgSpec{targetArg}},
		Spec{Name: "ledger anchor-target create", Short: "add an anchor target; the configuration is the JSON of its kind", Op: "createLedgerAnchorTarget",
			Flags: []FlagSpec{{Name: "kind", Body: "kind", Kind: "string", Help: "worm, tsa or ots", Required: true},
				{Name: "name", Body: "name", Kind: "string", Help: "the name of the target", Required: true},
				{Name: "target-config", Body: "config", Kind: "json", Help: "the configuration of the kind, as JSON or @file", Required: true},
				bf("credentials-file", "credentials", "jsonfile", "a JSON file with the credentials of the target (- is the standard input)"),
				bf("enabled", "enabled", "bool", "whether the target is used")}},
		Spec{Name: "ledger anchor-target update", Short: "change an anchor target (only the flags given change)", Op: "updateLedgerAnchorTarget", Args: []ArgSpec{targetArg},
			Flags: []FlagSpec{bf("name", "name", "string", "the name"), bf("target-config", "config", "json", "the configuration, as JSON or @file"),
				bf("credentials-file", "credentials", "jsonfile", "a JSON file with the new credentials (- is the standard input)"), bf("enabled", "enabled", "bool", "whether the target is used")}},
		Spec{Name: "ledger anchor-target delete", Short: "delete an anchor target", Op: "deleteLedgerAnchorTarget", Args: []ArgSpec{targetArg}, Confirm: "delete the anchor target %s"},
		Spec{Name: "ledger bundle create", Short: "make a bundle of a database for offline verification", Op: "createLedgerBundle", Args: []ArgSpec{dbArg}, Async: true, SendBody: true,
			Prepare: func(_ *Ctx, _ []string, req *Request) error {
				// the contract requires the member: say no when the flag is not given
				if m, ok := req.Body.(map[string]any); ok {
					if _, has := m["includeAnchors"]; !has {
						m["includeAnchors"] = false
					}
				}
				return nil
			},
			Flags: []FlagSpec{bf("include-anchors", "includeAnchors", "bool", "add the anchor evidence (default: not added)"),
				bf("logs", "logs", "list", "the logs to include"), bf("proofs", "proofs", "json", "the inclusion proofs to include, a JSON array or @file"),
				bf("since-size", "sinceSize", "int", "only what was added after this size of the log")}},
		Spec{Name: "ledger aggregate", Short: "an aggregate checkpoint of a database (the newest, or the one of --size)", Op: "getLedgerAggregate", Args: []ArgSpec{dbArg},
			Flags: []FlagSpec{qi("size", "size", "the size of the aggregate log")}},
		Spec{Name: "ledger settings-set", Short: "change the cluster settings of ledger publication and anchoring; the body is the JSON of LedgerSettingsUpdate", Op: "updateLedgerSettings",
			Flags: []FlagSpec{bf("publication", "publication", "json", "the publication settings, as JSON or @file"), bf("anchor", "anchor", "json", "the anchoring settings, as JSON or @file")}, NeedBody: true},
		Spec{Name: "ledger upgrade-extension", Short: "upgrade the kingres_ledger extension of a database to the version of the package", Op: "upgradeLedgerExtension", Args: []ArgSpec{dbArg}, SendBody: true, Async: true,
			Confirm: "upgrade the ledger extension of the database %s"},
		Spec{Name: "ledger acknowledge-divergence", Short: "acknowledge a diverged chain of a shard group and start a new epoch", Op: "acknowledgeLedgerDivergence", Async: true,
			Args: []ArgSpec{{Name: "DATABASE", Kind: ArgDatabase, AlsoBody: "confirm"}, {Name: "SHARD-GROUP", Path: "shardGroupId"}},
			Flags: []FlagSpec{{Name: "kind", Body: "kind", Kind: "string", Help: "restore, failoverLoss or other", Required: true},
				{Name: "reason", Body: "reason", Kind: "string", Help: "why, for the audit log", Required: true}},
			Confirm: "acknowledge that the ledger chain of a group of the database %s diverged and start a new epoch"},

		// Certificates of a server and the escrow of the CA key.
		Spec{Name: "server certificates renew", Short: "renew the certificates of a server now", Op: "renewServerCertificates", Args: []ArgSpec{serverArg}, Async: true},
		Spec{Name: "server certificates revoke", Short: "revoke the certificates of a server (it can no longer speak to the others)", Op: "revokeServerCertificates", Args: []ArgSpec{serverArg}, Async: true,
			Confirm: "REVOKE the certificates of the server %s"},
		Spec{Name: "ca-escrow show", Short: "the escrow of the key of the certificate authority", Op: "getCaEscrow"},
		Spec{Name: "ca-escrow set", Short: "switch the escrow of the key of the certificate authority on or off", Op: "setCaEscrow",
			Flags: []FlagSpec{{Name: "enabled", Body: "enabled", Kind: "bool", Help: "--enabled to switch it on, --enabled=false to switch it off", Required: true}}, Confirm: "change the escrow of the key of the certificate authority"},
		Spec{Name: "ca-escrow rotate", Short: "rotate the escrow keys and seal the copies of the CA key again", Op: "rotateCaEscrow", Confirm: "rotate the escrow keys of the certificate authority"},
	)
}
