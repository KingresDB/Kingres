// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import "sort"

var (
	serverArg   = ArgSpec{Name: "SERVER-ID", Path: "serverId"}
	dbArg       = ArgSpec{Name: "DATABASE", Kind: ArgDatabase}
	tableArg    = ArgSpec{Name: "DB/SCHEMA.TABLE", Kind: ArgTable}
	schemaArg   = ArgSpec{Name: "DB/SCHEMA", Kind: ArgSchema}
	taskArg     = ArgSpec{Name: "TASK-ID", Path: "taskId"}
	snapshotArg = ArgSpec{Name: "SNAPSHOT-ID", Path: "snapshotId"}
)

func qs(name, query, help string) FlagSpec {
	return FlagSpec{Name: name, Query: query, Kind: "string", Help: help}
}

// qb is a query flag whose value is true or false (written --name true).
func qb(name, query, help string) FlagSpec {
	return FlagSpec{Name: name, Query: query, Kind: "booltext", Help: help}
}

// qi is a query flag whose value is an integer.
func qi(name, query, help string) FlagSpec {
	return FlagSpec{Name: name, Query: query, Kind: "int", Help: help}
}

func bf(name, body, kind, help string) FlagSpec {
	return FlagSpec{Name: name, Body: body, Kind: kind, Help: help}
}

var serverCols = []Col{
	{Head: "id", Path: "id"}, {Head: "address", Path: "address"}, {Head: "status", Path: "status"},
	{Head: "version", Path: "version"}, {Head: "group", Path: "serverGroup"}, {Head: "instances", Path: "instances", Fmt: "count"},
	{Head: "leader", Path: "isManagerLeader"}, {Head: "shards", Path: "shouldHaveShards"}, {Head: "size", Path: "sizeBytes", Fmt: "bytes"},
}

// specs are the commands that are data: one operation, the arguments and flags
// that fill its request, and the columns that show its answer.
var specs = []Spec{
	// Health, cluster, topology.
	{Name: "health live", Short: "liveness of the server (no sign-in needed)", Op: "getHealth"},
	{Name: "health ready", Short: "readiness of the server and its checks (no sign-in needed)", Op: "getReadiness", Items: "checks",
		Cols: []Col{{Head: "check", Path: "name"}, {Head: "ok", Path: "ok"}, {Head: "detail", Path: "detail"}}},
	{Name: "whoami", Short: "the signed-in role, its cluster roles and the cluster", Op: "getSession",
		Cols: []Col{{Head: "user", Path: "username"}, {Head: "cluster roles", Path: "clusterRoles"}, {Head: "cluster", Path: "clusterName"}, {Head: "server", Path: "serverId"}, {Head: "expires", Path: "expiresAt"}}},
	{Name: "cluster status", Short: "health, servers, rebalance, failover and open alerts of the cluster", Op: "getCluster",
		Long: "Open alerts are counted per severity over all servers. When a server did not answer (or runs a version before 0.53.0) the line says partial and names it: the numbers may then be too low. Use --json for the members partial and missingServers; use \"alert list --state open\" to see the alerts.",
		Cols: []Col{{Head: "name", Path: "name"}, {Head: "health", Path: "health"}, {Head: "version", Path: "version"}, {Head: "databases", Path: "databaseCount"},
			{Head: "open alerts", Path: "openAlerts", Fmt: "alerts"}, {Head: "manager leader", Path: "managerLeader.serverId"}, {Head: "map group available", Path: "mapGroupAvailable"},
			{Head: "servers", Path: "servers", Fmt: "counts"}, {Head: "rebalance needed", Path: "rebalance.needed"}, {Head: "rebalance running", Path: "rebalance.running"}, {Head: "updated", Path: "updatedAt"}}},
	{Name: "cluster summary", Short: "the short form of the cluster status (works with the kingres_stats role)", Op: "getClusterSummary"},
	{Name: "cluster topology", Short: "shard groups, their primaries and standbys, and the replication lag", Op: "getReplicationTopology", Items: "groups",
		Cols: []Col{{Head: "group", Path: "id"}, {Head: "map", Path: "isMapGroup"}, {Head: "primary", Path: "primary.serverId"}, {Head: "standbys", Path: "standbys", Fmt: "count"}, {Head: "health", Path: "health"}, {Head: "lease enforced", Path: "lease.enforced"}, {Head: "enforced by", Path: "lease.enforcedBy"}, {Head: "preferred primary", Path: "preferredPrimaryServerId"}}},
	{Name: "cluster settings", Short: "cluster-wide settings (replica count, automatic failover ...)", Op: "getClusterSettings", Detail: renderClusterSettings},
	{Name: "settings clone-snapshot show", Short: "the settings of clone and snapshot: the three switches (off until turned on) and every limit", Op: "getCloneSnapshotSettings"},
	{Name: "settings clone-snapshot set", Short: "change the settings of clone and snapshot (a change applies to the next task)", Op: "updateCloneSnapshotSettings", SendBody: true,
		Long: "Only the flags that are given are sent; the others stay as they are. A value outside its range is refused with every wrong field named.\n" +
			"The three parts are off until switched on: --clone, --database-snapshots and --table-snapshots (use --clone=false to switch one off again).",
		Flags: []FlagSpec{bf("clone", "clone.enabled", "bool", "switch the clone of a database on or off"), bf("clone-strategy", "clone.strategy", "string", "auto, fileCopy or walLog"),
			bf("clone-file-copy-method", "clone.fileCopyMethod", "string", "auto, clone or copy"), bf("clone-wal-log-below-bytes", "clone.walLogBelowBytes", "int", "with auto, an instance that cannot share blocks uses WAL_LOG below this size (0 to 1 TiB)"),
			bf("clone-require-shared-blocks", "clone.requireSharedBlocks", "bool", "refuse a clone or snapshot that would copy rather than share blocks"),
			bf("clone-max-closed-seconds", "clone.maxClosedSeconds", "int", "the longest the source stays closed, 30 to 86400"), bf("clone-quiet-seconds", "clone.quietSeconds", "int", "how long the closure waits for the last sessions, 5 to 600"),
			bf("clone-free-space-percent", "clone.freeSpacePercent", "int", "free space that must remain after the worst-case copy, 5 to 50"),
			bf("clone-max-standby-replay-seconds", "clone.maxStandbyReplaySeconds", "int", "the longest a standby may replay a copy, 5 to 3600"), bf("clone-template-max-bytes", "clone.templateMaxBytes", "int", "the largest source of a structure-only clone, 0 refuses all"),
			bf("database-snapshots", "databaseSnapshots.enabled", "bool", "switch the snapshots of a database on or off"), bf("database-snapshots-max-per-database", "databaseSnapshots.maxPerDatabase", "int", "1 to 50"),
			bf("database-snapshots-max-bytes-percent", "databaseSnapshots.maxBytesPercent", "int", "share of the fullest data disk that snapshots may hold, 5 to 80"), bf("database-snapshots-expire-after-days", "databaseSnapshots.expireAfterDays", "int", "expiry of a manual snapshot, 0 is never"),
			bf("table-snapshots", "tableSnapshots.enabled", "bool", "switch the snapshots of a table on or off"), bf("table-snapshots-max-per-table", "tableSnapshots.maxPerTable", "int", "1 to 20"), bf("table-snapshots-max-bytes", "tableSnapshots.maxBytes", "int", "the largest table that may be snapshotted, 1 MiB to 100 TiB"),
			bf("table-snapshots-lock-wait-seconds", "tableSnapshots.lockWaitSeconds", "int", "how long a snapshot or going back retries for its locks, 1 to 600"), bf("table-snapshots-max-lock-hold-seconds", "tableSnapshots.maxLockHoldSeconds", "int", "the longest a going back holds the table locked, 5 to 7200"),
			bf("table-snapshots-max-copy-seconds", "tableSnapshots.maxCopySeconds", "int", "the longest the read session of a snapshot stays open, 30 to 86400")}},
	// Servers.
	{Name: "server list", Short: "the servers of the cluster", Op: "listServers", Cols: serverCols,
		Flags: []FlagSpec{qs("status", "status", "only servers in this state (live, suspect, draining, dead ...)"), qs("group", "serverGroup", "only servers of this server group")}},
	{Name: "server show", Short: "one server with its resources, instances and buckets", Op: "getServer", Args: []ArgSpec{serverArg}},
	{Name: "server add", Short: "add a server (its setup token is read from a file or KINGRES_SETUP_TOKEN, never from an argument)", Op: "addServer", Async: true,
		Secret: &SecretSpec{Flag: "setup-token-file", Env: "KINGRES_SETUP_TOKEN", Body: "setupToken", What: "setup token of the new server"},
		Long: "Give the address of the new server (host:8091), pin its bootstrap certificate with --fingerprint (the server logs it at start)\n" +
			"or accept trust on first use with --allow-unpinned. The setup token of the new server is read from --setup-token-file\n" +
			"('-' is the standard input) or the environment variable KINGRES_SETUP_TOKEN.",
		Args: []ArgSpec{{Name: "ADDRESS", Body: "address"}},
		Flags: []FlagSpec{bf("fingerprint", "expectedFingerprint", "string", "SHA-256 fingerprint the bootstrap certificate must have"),
			bf("allow-unpinned", "allowUnpinned", "bool", "trust whatever certificate answers (trust on first use)")}},
	{Name: "server update", Short: "change the server group, the weight or the bucket placement of a server", Op: "updateServer", Args: []ArgSpec{serverArg},
		Flags: []FlagSpec{bf("group", "serverGroup", "string", "server group name"), bf("weight", "weight", "float", "placement weight"), bf("should-have-shards", "shouldHaveShards", "bool", "false excludes the server from the next rebalance")}},
	{Name: "server drain-preview", Short: "what draining a server would move, and what stops it", Op: "previewServerDrain", Args: []ArgSpec{serverArg}, Cols: nil},
	{Name: "server drain", Short: "move everything off a server (optionally remove it afterwards)", Op: "drainServer", Confirm: "move everything off the server %s (with --remove-when-done it then leaves the cluster)", Async: true, SendBody: true, Args: []ArgSpec{serverArg},
		Flags: []FlagSpec{bf("remove-when-done", "removeWhenDone", "bool", "remove the server from the cluster when it is empty"), bf("accept-fewer-replicas", "acceptFewerReplicas", "bool", "go on although a group keeps fewer replicas"),
			bf("acknowledge-local-data", "acknowledgeLocalData", "bool", "accept that data that is only local on the server is lost"), bf("max-concurrent-moves", "maxConcurrentMoves", "int", "moves at the same time")}},
	{Name: "server remove", Short: "remove an empty server from the cluster", Op: "removeServer", Async: true, Args: []ArgSpec{serverArg}, Confirm: "remove the server %s from the cluster"},
	{Name: "server failover", Short: "fail over the groups a server leads: graceful is a switchover, hard is for a dead server", Op: "failoverServer", Confirm: "fail over the groups the server %s leads (a hard failover can lose the last commits)", Async: true, Args: []ArgSpec{serverArg},
		Long: "--mode graceful hands the leadership to a standby with no loss (a switchover); --mode hard promotes a standby of a server\n" +
			"that is down and may lose the last commits that no standby has: it is refused unless you accept that with --allow-data-loss. --dry-run shows the plan and changes nothing.",
		Flags: []FlagSpec{{Name: "mode", Body: "mode", Kind: "string", Help: "graceful or hard", Required: true}, bf("dry-run", "dryRun", "bool", "only show the plan"),
			bf("allow-data-loss", "allowDataLoss", "bool", "accept the loss of commits that no standby has"), bf("groups", "shardGroupIds", "intlist", "only these shard groups (numbers, comma separated)"), bf("targets", "targets", "json", `the standby to promote per group: [{"shardGroupId":1,"serverId":"s2"}] or @file (default the standby that holds the most WAL)`), bf("comment", "comment", "string", "note for the report and the audit log")}},
	{Name: "server-group list", Short: "server groups (racks or zones)", Op: "listServerGroups", Cols: []Col{{Head: "name", Path: "name"}, {Head: "servers", Path: "serverIds"}, {Head: "description", Path: "description"}}},
	{Name: "server-group create", Short: "create a server group", Op: "createServerGroup", Args: []ArgSpec{{Name: "NAME", Body: "name"}}, Flags: []FlagSpec{bf("description", "description", "string", "free text")}},
	{Name: "server-group delete", Short: "delete an empty server group", Op: "deleteServerGroup", Args: []ArgSpec{{Name: "NAME", Path: "serverGroupName"}}, Confirm: "delete the server group %s"},

	// Databases, schemas and tables.
	{Name: "database list", Short: "databases with their status and sharding", Op: "listDatabases",
		Cols: []Col{{Head: "name", Path: "name"}, {Head: "status", Path: "status"}, {Head: "sharded", Path: "sharding.enabled"}, {Head: "buckets", Path: "sharding.bucketCount"},
			{Head: "durability", Path: "replication.durability"}, {Head: "ledger", Path: "ledger.mode"}, {Head: "size", Path: "stats.sizeBytes", Fmt: "bytes"}, {Head: "created", Path: "createdAt"}}},
	// Atomic visibility of distributed transactions (phase 8; contract 0.51.0).
	{Name: "atomic-visibility status", Short: "atomic visibility of a database: stage, readiness per node, what blocks, the next stage", Op: "getAtomicVisibility", Args: []ArgSpec{dbArg}},
	{Name: "atomic-visibility set", Short: "change the stage of atomic visibility of a database, one stage up at a time", Op: "setAtomicVisibility", Async: true, Args: []ArgSpec{dbArg},
		Long: "The stages are off, record, observe and enforce. Going up is one stage at a time; going down may skip. A refusal lists every reason.\n" +
			"--scope statements (the read-only part of explicit transactions too) is for enforce only.",
		Flags: []FlagSpec{{Name: "mode", Body: "mode", Kind: "string", Help: "off, record, observe or enforce", Required: true}, bf("scope", "scope", "string", "autocommit (default) or statements")}},
	{Name: "atomic-visibility kill", Short: "switch atomic visibility off on every node at once; recording goes on", Op: "killAtomicVisibility"},
	{Name: "atomic-visibility unkill", Short: "take the kill switch of atomic visibility off", Op: "unkillAtomicVisibility"},
	{Name: "database show", Short: "one database with its settings, health and statistics", Op: "getDatabase", Args: []ArgSpec{dbArg}},
	{Name: "database clone plan", Short: "what a clone of a database would do: strategy, space, closed time, refusals (the probe writes and removes a few files on every server)", Op: "getDatabaseClonePlan", Args: []ArgSpec{dbArg},
		Long:  "A GET with a side effect: each server probes the file system below the data directory of each instance. The plan of one database can be asked once in ten seconds.\nA plan with a refusal cannot be started.",
		Flags: []FlagSpec{qs("mode", "mode", "data (default) or structure"), qs("from", "from", "the id of a snapshot to clone from"), qs("strategy", "strategy", "auto (default), fileCopy or walLog"), qs("for", "for", "clone (default) or snapshot")}},
	{Name: "database clone", Short: "clone a database with its data (the source is closed to every client while its files are copied)", Op: "cloneDatabase", Async: true, Args: []ArgSpec{dbArg, {Name: "NEW_NAME", Body: "name"}},
		Long: "The source database is closed to every client on every server while the files are copied; ask for the plan first (database clone plan) and give its estimate of the closed time.\nThe command needs --acknowledge-closure and --expected-closed-seconds (the closure.estimatedSeconds of the plan, rounded up).",
		Flags: []FlagSpec{bf("acknowledge-closure", "acknowledgeClosure", "bool", "confirm that the source is closed while it is copied"), bf("expected-closed-seconds", "expectedClosedSecondsMax", "int", "the estimated closed time of the plan, in seconds"),
			bf("mode", "mode", "string", "data (default), or structure: a copy that is emptied, with the structure and no rows"), bf("owner", "owner", "string", "owner of the clone (default: you)"), bf("copy-grants", "copyGrants", "bool", "copy the grants on the database (default true)"), bf("copy-settings", "copySettings", "bool", "copy the settings of the database and of its roles (default true)"),
			bf("connection-limit", "connectionLimit", "int", "connection limit of the clone (default: the source's)"), bf("strategy", "strategy", "string", "auto (default), fileCopy or walLog")}},
	{Name: "database reopen", Short: "reopen a database that a clone or a snapshot left closed (always allowed)", Op: "reopenDatabase", Async: true, Args: []ArgSpec{dbArg},
		Long: "Puts back the connection limit and the comment that were recorded before the closure, on every group, and reads them back. Allowed with clone and snapshot switched off.\nIt answers not_found for a database that is not closed, and closure_task_running while the task that closed it is alive (cancel that task first)."},
	{Name: "database snapshot list", Short: "the snapshots of a database (a snapshot is kept on the same servers: it is not a backup)", Op: "listDatabaseSnapshots", Args: []ArgSpec{dbArg}, Items: "items",
		Cols: []Col{{Head: "id", Path: "id"}, {Head: "label", Path: "label"}, {Head: "kind", Path: "kind"}, {Head: "state", Path: "state"}, {Head: "size", Path: "totalBytes", Fmt: "bytes"}, {Head: "taken", Path: "takenAt"}, {Head: "expires", Path: "expiresAt"}, {Head: "can go back", Path: "canGoBack"}}},
	{Name: "database snapshot orphans", Short: "the snapshots of databases that no longer exist (they can only be deleted: database snapshot delete)", Op: "listOrphanDatabaseSnapshots", Items: "items",
		Cols: []Col{{Head: "id", Path: "id"}, {Head: "database", Path: "databaseName"}, {Head: "label", Path: "label"}, {Head: "kind", Path: "kind"}, {Head: "state", Path: "state"}, {Head: "size", Path: "totalBytes", Fmt: "bytes"}, {Head: "taken", Path: "takenAt"}}},
	{Name: "database snapshot show", Short: "one snapshot of a database with its sizes, topology and extensions", Op: "getDatabaseSnapshot", Args: []ArgSpec{dbArg, snapshotArg}},
	{Name: "database snapshot create", Short: "take a snapshot of a database (the database is closed to every client while its files are copied)", Op: "createDatabaseSnapshot", Async: true, Args: []ArgSpec{dbArg},
		Long: "The database is closed to every client on every server while the files are copied; ask for the plan first (database clone plan DATABASE --for snapshot) and give its estimate of the closed time.\nThe command needs --acknowledge-closure and --expected-closed-seconds. A snapshot is kept on the same servers and costs up to the size of the database on each of them and on every standby: it is not a backup.\nNothing expires unless --expires-in-days (or the setting databaseSnapshots.expireAfterDays) gives it a date.",
		Flags: []FlagSpec{bf("acknowledge-closure", "acknowledgeClosure", "bool", "confirm that the database is closed while it is copied"), bf("expected-closed-seconds", "expectedClosedSecondsMax", "int", "the estimated closed time of the plan, in seconds"),
			bf("label", "label", "string", "a short name (at most 80 characters)"), bf("note", "note", "string", "a note (at most 500 characters)"), bf("expires-in-days", "expireAfterDays", "int", "delete the snapshot after this many days; 0 is never"), bf("strategy", "strategy", "string", "auto (default), fileCopy or walLog")}},
	{Name: "database snapshot update", Short: "change the label, the note or the expiry of a snapshot", Op: "updateDatabaseSnapshot", Args: []ArgSpec{dbArg, snapshotArg},
		Flags: []FlagSpec{bf("label", "label", "string", "a short name"), bf("note", "note", "string", "a note"), bf("expires-at", "expiresAt", "nstring", "an RFC 3339 time at which the snapshot is deleted, or none to keep it until it is deleted")}},
	{Name: "database snapshot delete", Short: "delete a snapshot of a database on every server", Op: "deleteDatabaseSnapshot", Async: true, Args: []ArgSpec{dbArg, {Name: "SNAPSHOT-ID", Path: "snapshotId", AlsoQuery: "confirm"}},
		Confirm: "delete a snapshot of the database %s and the copies of it on every server",
		Long:    "Allowed with the snapshots switched off, and never held up by a layout task, a failover or a closure. It is refused only while a going back or a clone from the snapshot is running."},
	{Name: "database snapshot clone", Short: "clone a database from a snapshot of it (nothing is closed: the live database is not touched)", Op: "cloneDatabaseFromSnapshot", Async: true, Args: []ArgSpec{dbArg, snapshotArg, {Name: "NEW_NAME", Body: "name"}},
		Long: "The new database is made from the snapshot, as it was when the snapshot was taken, and no confirmation of a closure is needed. It is refused when the cluster is not as it was at the snapshot (topology_changed) or when the snapshot has the ledger extension.\nWith --mode structure it is also the way to make a structure-only clone of a database that is above the size limit of a direct structure-only clone.",
		Flags: []FlagSpec{bf("mode", "mode", "string", "data (default), or structure: a copy that is emptied, with the structure and no rows"), bf("owner", "owner", "string", "owner of the clone (default: you)"), bf("copy-grants", "copyGrants", "bool", "copy the grants on the live database (default true)"), bf("copy-settings", "copySettings", "bool", "copy the settings of the live database and of its roles (default true)"),
			bf("connection-limit", "connectionLimit", "int", "connection limit of the clone (default: the live database's)"), bf("strategy", "strategy", "string", "auto (default), fileCopy or walLog")}},
	{Name: "database snapshot go-back plan", Short: "what going back to a snapshot would do: the checks, what is lost, and the three methods side by side with their cost", Op: "getDatabaseSnapshotGoBackPlan", Args: []ArgSpec{dbArg, snapshotArg}},
	{Name: "database snapshot go-back", Short: "replace the database by a snapshot of it; the state before is kept as a snapshot that never expires by itself", Op: "revertDatabaseToSnapshot", Async: true,
		Args:    []ArgSpec{{Name: "DATABASE", Kind: ArgDatabase, AlsoBody: "confirm"}, snapshotArg},
		Long:    "Ask for the plan first (database snapshot go-back plan DATABASE ID): it shows the three methods side by side with what each costs on this cluster, and what is lost.\n--method is required and has no default: swap (the snapshot itself becomes the database and is consumed), copy (a copy of the snapshot is made while the database is closed; the snapshot stays) or copy-open (the copy is made while the database stays in use, then a closure of seconds; refused when any database uses syncApply). The name of the database that is typed is the confirmation.\nEvery write since the snapshot is dropped; the state before is kept as a snapshot on every server and standby until you delete it.",
		Flags:   []FlagSpec{{Name: "method", Body: "method", Kind: "gobackmethod", Help: "swap, copy or copy-open (required, no default)", Required: true}, bf("ack", "acknowledge", "list", "acknowledgements: logicalSlotsLeft")},
		Confirm: "go back the database %s to the snapshot: every write since it is dropped (the state before is kept as a snapshot that does not expire by itself)", Explain: goBackExplain},
	{Name: "database create-options", Short: "the locales a new database can be made with", Op: "getDatabaseCreateOptions", Items: "collations",
		Long: "Lists the locales that this cluster can use for --lc-collate and --lc-ctype of 'database create' (the default is marked true; it is C unless the cluster was made with another locale). The list is what the server you ask can use: every server of the cluster needs the locale you choose. The container image has C, C.utf8, POSIX and en_US.UTF-8; a Debian or Ubuntu host needs 'locale-gen en_US.UTF-8' and an RPM host needs glibc-langpack-en.",
		Cols: []Col{{Head: "locale", Path: "name"}, {Head: "default", Path: "isDefault"}}},
	{Name: "database create", Short: "create a database", Op: "createDatabase", Async: true, Args: []ArgSpec{{Name: "NAME", Body: "name"}},
		Long: "The locale (--lc-collate and --lc-ctype) decides how text sorts and which letters upper() and lower() change: C, the default, sorts by byte value (A, B, a, b) and changes only ASCII letters; en_US.UTF-8 (listed by \"database create-options\" as en_US.utf8; both spellings work) sorts by language (a, A, b, B) and also changes accented and non-Latin letters. Ask for it here: it cannot be changed afterwards. Every server of the cluster needs the locale (see \"database create-options\"); a server that does not have it cannot make the database.",
		Flags: []FlagSpec{bf("owner", "general.owner", "string", "owning role"), bf("encoding", "general.encoding", "string", "encoding (default UTF8)"), bf("lc-collate", "general.lcCollate", "string", "locale of the sort order, for example C, C.utf8 or en_US.UTF-8 (default C; every server needs it; fixed after creation)"), bf("lc-ctype", "general.lcCtype", "string", "locale of the letter classes (upper, lower), same choice as --lc-collate (default C)"), bf("connection-limit", "general.connectionLimit", "int", "connection limit, -1 for none"),
			bf("sharded", "sharding.enabled", "bool", "shard the tables of the database"), bf("buckets", "sharding.bucketCount", "int", "bucket count of the database (1 to 4096, default 128)"),
			bf("sharding-mode", "sharding.mode", "string", "row, schema or both"), bf("distribute-new-schemas", "sharding.distributeNewSchemas", "bool", "distribute every new schema"),
			bf("durability", "replication.durability", "string", "async, sync or syncApply"), bf("ledger-mode", "ledger.mode", "string", "off, optIn, appendOnly or updatable"), bf("ledger-digest-seconds", "ledger.digestIntervalSeconds", "int", "seconds between ledger digests")}},
	{Name: "database drop", Short: "drop a database and all its data", Op: "dropDatabase", Async: true, Args: []ArgSpec{{Name: "DATABASE", Kind: ArgDatabase, AlsoQuery: "confirm"}}, Confirm: "DROP the database %s and all its data",
		Flags: nil},
	{Name: "schema list", Short: "schemas of a database and whether they are distributed", Op: "listSchemas", Args: []ArgSpec{dbArg}, Paged: true,
		Flags: []FlagSpec{qb("distributed", "distributed", "true or false"), qi("shard-group", "shardGroupId", "only schemas that live in this shard group"), qs("state", "state", "only distributed schemas in this state: active or moving")}},
	{Name: "schema show", Short: "one schema", Op: "getSchema", Args: []ArgSpec{schemaArg}},
	{Name: "schema distribute", Short: "make a schema live in one shard group, spread over the cluster by schema", Op: "distributeSchema", Async: true, SendBody: true, Args: []ArgSpec{schemaArg},
		Flags: []FlagSpec{bf("shard-group", "shardGroupId", "int", "shard group to place it in"), bf("set-replica-identity-full", "setReplicaIdentityFull", "bool", "set REPLICA IDENTITY FULL on the tables that have no key, so that the schema can be moved later")}},
	{Name: "schema undistribute", Short: "make a distributed schema local again", Op: "undistributeSchema", Confirm: "undistribute the schema %s", Async: true, Args: []ArgSpec{schemaArg}, Flags: []FlagSpec{qi("shard-group", "shardGroupId", "shard group to bring it back to")}},
	{Name: "schema move", Short: "move a distributed schema to another shard group", Op: "moveSchema", Async: true, Args: []ArgSpec{schemaArg},
		Flags: []FlagSpec{{Name: "to-group", Body: "targetShardGroupId", Kind: "int", Help: "target shard group", Required: true}, bf("replica-identity-full", "setReplicaIdentityFull", "bool", "set REPLICA IDENTITY FULL on tables without a key")}},
	{Name: "table list", Short: "tables of a database with their distribution", Op: "listTables", Args: []ArgSpec{dbArg}, Paged: true,
		Cols: []Col{{Head: "schema", Path: "schema"}, {Head: "table", Path: "name"}, {Head: "distribution", Path: "distribution.method"}, {Head: "column", Path: "distribution.column"},
			{Head: "rows", Path: "estimatedRows"}, {Head: "size", Path: "sizeBytes", Fmt: "bytes"}, {Head: "storage", Path: "storage", Fmt: "storage"}},
		Flags: []FlagSpec{qs("schema", "schema", "only this schema"), qs("class", "class", "only this table class"), qs("storage", "storage", "only this storage (heap or columnar)")}},
	{Name: "table show", Short: "one table with its distribution, colocation and operation", Op: "getTable", Args: []ArgSpec{tableArg}},
	{Name: "table snapshot list", Short: "the snapshots of a table (a snapshot is a copy of its rows in the same database: it is not a backup)", Op: "listTableSnapshots", Args: []ArgSpec{tableArg}, Items: "items",
		Cols: []Col{{Head: "id", Path: "id"}, {Head: "label", Path: "label"}, {Head: "state", Path: "state"}, {Head: "class", Path: "tableClass"}, {Head: "rows", Path: "rows"}, {Head: "size", Path: "bytes", Fmt: "bytes"}, {Head: "taken", Path: "takenAt"}, {Head: "expires", Path: "expiresAt"}}},
	{Name: "table snapshot plan", Short: "what a snapshot of a table would do: its class, rows and size, the cut, the limits and the refusals", Op: "getTableSnapshotPlan", Args: []ArgSpec{tableArg}},
	{Name: "table snapshot show", Short: "one snapshot of a table", Op: "getTableSnapshot", Args: []ArgSpec{tableArg, snapshotArg}},
	{Name: "table snapshot create", Short: "take a snapshot of a table (its writers do not wait)", Op: "createTableSnapshot", Async: true, Args: []ArgSpec{tableArg},
		Long:  "The rows are copied into a table of the schema kingres_snapshot of the same database, in one statement; the writers of the table do not wait. A snapshot costs the size of the rows once and stays until it is deleted: it is not a backup.\nAn ordinary table (also a columnar one, whose copy is columnar, and one you partitioned, whose copy is one plain table), a reference table and a hash-distributed table are supported; ask for the plan first (table snapshot plan).\nNothing expires unless --expires-in-days gives it a date.",
		Flags: []FlagSpec{bf("label", "label", "string", "a short name (at most 80 characters)"), bf("note", "note", "string", "a note (at most 500 characters)"), bf("expires-in-days", "expireAfterDays", "int", "delete the snapshot after this many days; 0 is never")}},
	{Name: "table snapshot update", Short: "change the label, the note or the expiry of a snapshot of a table", Op: "updateTableSnapshot", Args: []ArgSpec{tableArg, snapshotArg},
		Flags: []FlagSpec{bf("label", "label", "string", "a short name"), bf("note", "note", "string", "a note"), bf("expires-at", "expiresAt", "nstring", "an RFC 3339 time at which the snapshot is deleted, or none to keep it until it is deleted")}},
	{Name: "table snapshot delete", Short: "delete a snapshot of a table", Op: "deleteTableSnapshot", Async: true, Args: []ArgSpec{tableArg, {Name: "SNAPSHOT-ID", Path: "snapshotId", AlsoQuery: "confirm"}},
		Confirm: "delete a snapshot of the table %s",
		Long:    "Allowed with the snapshots of tables switched off. A snapshot whose table is gone or changed can only be deleted."},
	{Name: "table snapshot go-back plan", Short: "what going back a table to a snapshot would do: the lock and its estimate, the kept state, what is lost and the refusals", Op: "getTableSnapshotGoBackPlan", Args: []ArgSpec{tableArg, snapshotArg},
		Flags: []FlagSpec{{Name: "no-keep-before", Query: "keepBefore", Kind: "negbool", Help: "plan without keeping the state before as a snapshot"}}},
	{Name: "table snapshot go-back", Short: "empty a table and fill it again from a snapshot of it (the table is locked against every reader and writer meanwhile)", Op: "revertTableToSnapshot", Async: true,
		Args:    []ArgSpec{{Name: "DB/SCHEMA.TABLE", Kind: ArgTable, AlsoBody: "confirm"}, snapshotArg},
		Long:    "Ask for the plan first (table snapshot go-back plan): it shows the lock, how long it is estimated to last, what is lost and what refuses the going back.\nThe table is emptied and refilled in one transaction: every change made to it since the snapshot is gone. Readers and writers wait from the lock to the commit. The state before is kept as a snapshot of the table that never expires by itself, unless --no-keep-before is given; then nothing can bring the replaced rows back. The name of the table that is typed (schema.table) is the confirmation.\nA table that is the target of a foreign key, that has a trigger or a rule, or whose columns changed since the snapshot is refused. A table that was dropped and made again needs --ack tableReplaced.",
		Flags:   []FlagSpec{{Name: "no-keep-before", Body: "keepBefore", Kind: "negbool", Help: "do not keep the state before as a snapshot"}, bf("ack", "acknowledge", "list", "acknowledgements: tableReplaced")},
		Confirm: "go back the table %s to the snapshot: every change made to it since is gone, and the table is locked while it is reloaded", Explain: tableGoBackExplain},
	{Name: "table related", Short: "tables linked by foreign keys that a distribution would include", Op: "listRelatedTables", Args: []ArgSpec{tableArg}, Flags: []FlagSpec{qs("column", "distributionColumn", "the distribution column that is meant")}},
	{Name: "table distribute", Short: "distribute a table by hash of a column", Op: "distributeTable", Async: true, Args: []ArgSpec{tableArg}, Fixed: map[string]any{"method": "hash"},
		Flags: []FlagSpec{{Name: "column", Body: "distributionColumn", Kind: "string", Help: "column to hash", Required: true}, bf("buckets", "bucketCount", "int", "bucket count of a new colocation group"),
			bf("mode", "mode", "string", "auto, online or blocking"), bf("dependent-views", "dependentViews", "string", "refuse or recreate"), bf("colocate-with", "colocateWith", "json", `a table to join: {"schema":"s","table":"t"} or @file`),
			bf("related-tables", "relatedTables", "json", `the tables to distribute with it, as 'table related' lists them: [{"schema":"s","table":"t","distributionColumn":"c"}] or @file`), bf("delete-snapshots", "deleteSnapshots", "bool", "delete the snapshots of the table first (without it a table with snapshots is refused)")}},
	{Name: "table reference", Short: "make a table a reference table (a full copy on every server)", Op: "distributeTable", Async: true, Args: []ArgSpec{tableArg}, Fixed: map[string]any{"method": "reference"},
		Flags: []FlagSpec{bf("mode", "mode", "string", "auto, online or blocking"), bf("dependent-views", "dependentViews", "string", "refuse or recreate"), bf("delete-snapshots", "deleteSnapshots", "bool", "delete the snapshots of the table first (without it a table with snapshots is refused)")}},
	{Name: "table undistribute", Short: "make a distributed or reference table a plain table again", Op: "undistributeTable", Async: true, Args: []ArgSpec{tableArg}, Confirm: "undistribute the table %s",
		Flags: []FlagSpec{qs("mode", "mode", "auto, online or blocking"), qs("dependent-views", "dependentViews", "refuse or recreate"), qb("cascade-foreign-keys", "cascadeViaForeignKeys", "true: also the tables linked by foreign keys"), qb("delete-snapshots", "deleteSnapshots", "true: delete the snapshots of the table first (without it a table with snapshots is refused)"), qi("target-group-id", "targetGroupId", "shard group whose primary receives the table (default 0, the map group)")}},

	// Rebalance and buckets.
	{Name: "rebalance status", Short: "whether a rebalance is needed or running", Op: "getRebalanceStatus",
		Cols: []Col{{Head: "state", Path: "state"}, {Head: "needed", Path: "needed"}, {Head: "task", Path: "taskId"}, {Head: "strategy", Path: "strategy"}, {Head: "in flight moves", Path: "inFlightMoves"}, {Head: "reasons", Path: "reasons"}, {Head: "paused", Path: "pausedReason"}}},
	{Name: "rebalance plan", Short: "the moves a rebalance would make (changes nothing)", Op: "previewRebalancePlan", SendBody: true,
		Flags: []FlagSpec{bf("strategy", "strategy", "string", "byBucketCount or byDiskSize"), bf("threshold", "threshold", "float", "imbalance that starts moves"), bf("database", "databases", "list", "only these databases, comma separated"),
			bf("max-concurrent-moves", "maxConcurrentMoves", "int", "moves at the same time"), bf("max-moves-per-server", "maxMovesPerServer", "int", "moves at the same time on one server"),
			bf("cleanup-delay-seconds", "cleanupDelaySeconds", "int", "wait before the old copies are removed"), bf("drain-only", "drainOnly", "bool", "only move buckets off draining servers"), bf("force", "force", "bool", "plan although a group is degraded (a standby behind its primary by more than maxStandbyLagBytes); it lifts only the group_degraded refusal"),
			bf("acknowledge-failures", "acknowledgeFailures", "bool", "plan although the last run had failures"), bf("move-limit", "moveLimit", "int", "list at most this many moves, 1 to 5000 (default 200; the totals cover the whole plan)"), bf("exclude-servers", "excludeServerIds", "list", "plan as if these servers held no bucket (the preview of a drain), comma separated")}},
	{Name: "rebalance start", Short: "start a rebalance, or resume a stopped one", Op: "startRebalance", Async: true, SendBody: true,
		Flags: []FlagSpec{bf("strategy", "strategy", "string", "byBucketCount or byDiskSize"), bf("threshold", "threshold", "float", "imbalance that starts moves"), bf("database", "databases", "list", "only these databases, comma separated"),
			bf("max-concurrent-moves", "maxConcurrentMoves", "int", "moves at the same time"), bf("max-moves-per-server", "maxMovesPerServer", "int", "moves at the same time on one server"),
			bf("cleanup-delay-seconds", "cleanupDelaySeconds", "int", "wait before the old copies are removed"), bf("drain-only", "drainOnly", "bool", "only move buckets off draining servers"), bf("force", "force", "bool", "start although a group is degraded (a standby behind its primary by more than maxStandbyLagBytes); it lifts only the group_degraded refusal"),
			bf("acknowledge-failures", "acknowledgeFailures", "bool", "start although the last run had failures")}},
	{Name: "rebalance stop", Short: "stop the running rebalance after the moves in flight", Op: "stopRebalance"},
	{Name: "rebalance reports", Short: "reports of earlier rebalances", Op: "listRebalanceReports", Paged: true},
	{Name: "rebalance report", Short: "one rebalance report", Op: "getRebalanceReport", Args: []ArgSpec{{Name: "REPORT-ID", Path: "reportId"}}},
	{Name: "bucket list", Short: "buckets of a colocation group and where they live", Op: "listBuckets", Paged: true,
		Args:  []ArgSpec{dbArg, {Name: "COLOCATION-ID", Path: "colocationId"}},
		Flags: []FlagSpec{qs("server", "serverId", "only buckets on this server"), qi("shard-group", "shardGroupId", "only buckets of this shard group"), qs("state", "state", "only buckets in this state")}},
	{Name: "bucket distribution", Short: "how many buckets each server holds", Op: "getBucketDistribution", Args: []ArgSpec{dbArg}, Flags: []FlagSpec{qi("colocation", "colocationId", "only this colocation group")}},

	// Standbys, failover, switchover.
	{Name: "failover status", Short: "a running or paused failover and the last report", Op: "getFailoverStatus"},
	{Name: "failover reports", Short: "reports of earlier failovers and switchovers", Op: "listFailoverReports", Paged: true},
	{Name: "failover report", Short: "one failover report", Op: "getFailoverReport", Args: []ArgSpec{{Name: "REPORT-ID", Path: "reportId"}}},
	{Name: "failover recovery", Short: "the recovery of each group of a failover: service, redundancy and what clients observed, apart", Op: "getFailoverRecoveryReport", Args: []ArgSpec{{Name: "REPORT-ID", Path: "reportId"}}},
	{Name: "replication redundancy", Short: "the periods in which a group had fewer standbys streaming than requested", Op: "listRedundancyEpisodes", Items: "items", Paged: true,
		Flags: []FlagSpec{qi("group", "group", "only this shard group"), qb("open", "open", "only the episodes that have not ended (true)")},
		Cols:  []Col{{Head: "id", Path: "id"}, {Head: "group", Path: "shardGroupId"}, {Head: "started", Path: "startedAt"}, {Head: "ended", Path: "endedAt"}, {Head: "requested", Path: "requested"}, {Head: "lowest", Path: "minStreaming"}, {Head: "seconds", Path: "degradedSeconds"}}},
	{Name: "recovery observe", Short: "record what a client observed in a recovery drill (the first read or write that worked, the last confirmed transaction, a data or application check); it only adds a note", Op: "recordRecoveryObservation", SendBody: true,
		Flags: []FlagSpec{{Name: "subject", Body: "subjectType", Kind: "string", Help: "failoverReport or restore", Required: true}, {Name: "id", Body: "subjectId", Kind: "string", Help: "the failover report id or the restore id", Required: true},
			{Name: "kind", Body: "kind", Kind: "string", Help: "clientRead, clientWrite, dataCheck, applicationCheck or lastConfirmedTransaction", Required: true},
			{Name: "observed-at", Body: "observedAt", Kind: "string", Help: "when it was observed (RFC 3339, at most five minutes ahead)", Required: true},
			bf("group", "shardGroupId", "int", "the shard group of the failover (required for a client read or write)"), bf("name", "name", "string", "the name of the check"), bf("result", "result", "string", "pass or fail (needed for a client read, a client write and a check)"),
			bf("detail", "detail", "string", "free text, at most 500 characters, never a secret")}},
	{Name: "failover restore-primaries", Short: "hand the leadership back to the preferred primaries (a switchover per group)", Op: "restorePreferredPrimaries", Confirm: "hand the leadership back to the preferred primaries (a switchover per group)", Async: true, SendBody: true,
		Flags: []FlagSpec{bf("dry-run", "dryRun", "bool", "only show what would move"), bf("groups", "shardGroupIds", "intlist", "only these shard groups")}},
	{Name: "failover abandon", Short: "give up a failover of the map group that cannot finish (the reason goes to the audit log)", Op: "abandonMapGroupBootstrap",
		Flags: []FlagSpec{{Name: "reason", Body: "reason", Kind: "string", Help: "why the bootstrap is given up", Required: true}, bf("lost-server", "lostServerId", "string", "the server that is lost for good")}, Confirm: "abandon the failover of the map group"},
	{Name: "failover reset-counter", Short: "reset the counter that limits automatic failovers", Op: "resetAutoFailoverCounter"},

	// Tasks.
	{Name: "task list", Short: "tasks, newest first", Op: "listTasks", Paged: true, Cols: taskListCols,
		Flags: []FlagSpec{qs("state", "state", "pending, running, paused, failed or done"), qs("kind", "kind", "task kind, for example database.create")}},
	{Name: "task show", Short: "one task with its progress and error", Op: "getTask", Args: []ArgSpec{taskArg}, Cols: taskCols},
	{Name: "task cancel", Short: "ask a task to stop", Op: "cancelTask", Args: []ArgSpec{taskArg}, Cols: taskCols},
	{Name: "task resume", Short: "resume a paused change of the preload list or a paused move of the WAL (it goes on from the step where it paused)", Op: "resumeTask", Args: []ArgSpec{taskArg}, Cols: taskCols, Long: "A move of the WAL that paused with startedWithWarning is past its point of no return. Resuming accepts the warning and removes the old WAL directory of the instance. Cancelling does not keep it either: nothing is rolled back, the instance stays on the new directory, and the server removes the old directory after walMove.orphanMinutes (10 by default) or when kingresd starts again. Check the cause first."},

	// Alerts and audit.
	{Name: "alert list", Short: "alerts of the cluster", Op: "listAlerts", Paged: true,
		Cols:  []Col{{Head: "id", Path: "id"}, {Head: "severity", Path: "severity"}, {Head: "state", Path: "state"}, {Head: "title", Path: "title"}, {Head: "server", Path: "serverId"}, {Head: "database", Path: "databaseName"}, {Head: "raised", Path: "raisedAt"}},
		Flags: []FlagSpec{qs("severity", "severity", "info, warning or critical"), qs("state", "state", "open, acknowledged or resolved")}},
	{Name: "alert ack", Short: "acknowledge an alert", Op: "acknowledgeAlert", Args: []ArgSpec{{Name: "ALERT-ID", Path: "alertId"}}},
	{Name: "audit list", Short: "the audit log of sign-ins and administrative actions", Op: "listAuditEvents", Paged: true,
		Cols:  []Col{{Head: "time", Path: "timestamp"}, {Head: "actor", Path: "actor"}, {Head: "action", Path: "action"}, {Head: "outcome", Path: "outcome"}, {Head: "resource", Path: "resourceId"}, {Head: "task", Path: "taskId"}},
		Flags: []FlagSpec{qs("actor", "actor", "only this role"), qs("action", "action", "only this action (an operation id such as createDatabase)"), qs("outcome", "outcome", "success or failure"), qs("from", "from", "from this time (RFC 3339)"), qs("to", "to", "until this time (RFC 3339)")}},

	// Configuration.
	{Name: "config summary", Short: "settings that differ or wait for a restart", Op: "getConfigSummary"},
	{Name: "config params", Short: "PostgreSQL parameters with their values per level", Op: "listConfigParameters", Paged: true,
		Cols: []Col{{Head: "name", Path: "name"}, {Head: "category", Path: "category"}, {Head: "type", Path: "type"}, {Head: "default", Path: "defaultValue"}, {Head: "restart", Path: "restartRequired"}, {Head: "differs", Path: "differs"}},
		Flags: []FlagSpec{qs("q", "q", "search text"), qs("category", "category", "only this category"), qb("changed", "changed", "true: only parameters that were changed"), qb("pending-restart", "pendingRestart", "true: only parameters that wait for a restart"),
			qb("differing", "differing", "true: only parameters whose effective value differs between servers"), qs("kind", "kind", "only this kind: settable, managed or refused"),
			qs("state", "state", "only parameters in this state on at least one server: applied, pendingRestart, failed, waiting or unknown")}},
	{Name: "config param", Short: "one parameter with its values on every server", Op: "getConfigParameter", Args: []ArgSpec{{Name: "NAME", Path: "name"}}},
	{Name: "config changes", Short: "the history of configuration changes", Op: "listConfigChanges", Paged: true,
		Cols:  []Col{{Head: "change", Path: "changeId"}, {Head: "time", Path: "changedAt"}, {Head: "by", Path: "changedBy"}, {Head: "level", Path: "level"}, {Head: "scope", Path: "scopeId"}, {Head: "name", Path: "name"}, {Head: "old", Path: "oldValue"}, {Head: "new", Path: "newValue"}, {Head: "task", Path: "taskState"}},
		Flags: []FlagSpec{qs("name", "name", "only this parameter"), qs("level", "level", "cluster, serverGroup, server or database"), qs("scope-id", "scopeId", "only changes of this server group, server or database")}},
	{Name: "config revert", Short: "undo a configuration change", Op: "revertConfigChange", Async: true, Args: []ArgSpec{{Name: "CHANGE-ID", Path: "changeId"}}},
	{Name: "config restart", Short: "restart the instances that wait for a restart, one server at a time", Op: "restartPendingInstances", Async: true, SendBody: true, Confirm: "restart the instances that wait for a restart",
		Flags: []FlagSpec{{Name: "acknowledge-downtime", Body: "acknowledgeDowntime", Kind: "bool", Help: "accept that a primary that restarts is downtime for its shard group", Required: true}, bf("servers", "serverIds", "list", "restart only the instances of these servers, comma separated (default every server that waits)")}},

	// Ledger.
	{Name: "ledger status", Short: "ledger state of a database", Op: "getLedgerStatus", Args: []ArgSpec{dbArg}},
	{Name: "ledger overview", Short: "ledger state of every database", Op: "listLedgerStatus",
		Cols: []Col{{Head: "database", Path: "databaseName"}, {Head: "mode", Path: "mode"}, {Head: "tables", Path: "ledgerTableCount"}, {Head: "verification", Path: "verificationState"}, {Head: "last verified", Path: "lastVerifiedAt"}}},
	{Name: "ledger digests", Short: "the digests of a database", Op: "listLedgerDigests", Args: []ArgSpec{dbArg}, Paged: true,
		Cols: []Col{{Head: "id", Path: "id"}, {Head: "generated", Path: "generatedAt"}, {Head: "by", Path: "generatedBy"}, {Head: "aggregate size", Path: "aggregateSize"}, {Head: "aggregate hash", Path: "aggregateHash"}, {Head: "complete", Path: "complete"}}},
	{Name: "ledger digest", Short: "make a new digest now", Op: "generateLedgerDigest", Args: []ArgSpec{dbArg}},
	{Name: "ledger checkpoints", Short: "the aggregate checkpoints of the ledger of a database", Op: "listLedgerAggregates", Args: []ArgSpec{dbArg}, Paged: true},
	{Name: "ledger blocks", Short: "ledger blocks", Op: "listLedgerBlocks", Args: []ArgSpec{dbArg}, Paged: true, Flags: []FlagSpec{qi("shard-group", "shardGroupId", "only this shard group")}},
	{Name: "ledger verify", Short: "start a verification of the ledger", Op: "startLedgerVerification", Async: true, Args: []ArgSpec{dbArg}, SendBody: true,
		Flags: []FlagSpec{bf("scope", "scope", "string", "full or sinceLastVerified"), bf("digest-id", "digestId", "int", "also check the chain against this recorded digest (an id from ledger digests); a digest kept outside the database is checked with kingres-verify"),
			bf("checks", "checks", "list", "checks to run, comma separated: chain, publication, anchors (anchors verifies the anchors on the server and stores a report)")}},
	{Name: "ledger check-reports", Short: "stored results of the ledger checks (anchors, publication audit)", Op: "listLedgerCheckReports", Args: []ArgSpec{dbArg}, Paged: true,
		Cols:  []Col{{Head: "id", Path: "id"}, {Head: "kind", Path: "kind"}, {Head: "source", Path: "source"}, {Head: "result", Path: "result"}, {Head: "task", Path: "taskId"}, {Head: "finished", Path: "finishedAt"}, {Head: "summary", Path: "summary"}},
		Flags: []FlagSpec{qs("kind", "kind", "only this check: anchors or publication"), qi("task", "taskId", "only the report of this verification task")}},
	{Name: "ledger check-report", Short: "one ledger check report with its evidence", Op: "getLedgerCheckReport", Args: []ArgSpec{dbArg, {Name: "REPORT-ID", Path: "reportId"}}},
	{Name: "ledger audit", Short: "the scheduled audit of the ledger publication: settings and state of every database", Op: "getLedgerPublicationAudit"},
	{Name: "ledger audit-set", Short: "change the settings of the scheduled audit of the publication", Op: "updateLedgerPublicationAudit", SendBody: true,
		Flags: []FlagSpec{bf("enabled", "enabled", "bool", "switch the audit on or off"), bf("interval-seconds", "intervalSeconds", "int", "interval of the audit, 300 to 604800")}},
	{Name: "ledger audit-now", Short: "audit the ledger publication now", Op: "runLedgerPublicationAudit", SendBody: true},
	{Name: "ledger audit-ack", Short: "accept the published ledger of a database as it is now, after an altered finding of the audit (the finding and its critical alert stay until then)", Op: "acknowledgeLedgerPublicationAlteration", Args: []ArgSpec{dbArg}, SendBody: true,
		Confirm: "accept the publication of %s as it is now as the new baseline of the audit",
		Flags:   []FlagSpec{{Name: "reason", Body: "reason", Kind: "string", Help: "why the finding is accepted (1 to 200 characters)", Required: true}, bf("shard-group", "shardGroupId", "int", "only the chain log of this shard group")}},
	// The witnesses and the epoch of the aggregate ledger log (multi-node ledger, phase 8, layer 1). A witness key is the public verifier key of the
	// witness, not a secret; --vkey takes the text, @FILE or @- (standard input) so that it can be piped from the witness operator's file.
	{Name: "ledger witness list", Short: "the witnesses of the ledger, the settings of their policy and what they add up to (--json shows the settings and the summary)", Op: "listLedgerWitnesses", Items: "items",
		Cols: []Col{{Head: "id", Path: "id"}, {Head: "name", Path: "name"}, {Head: "status", Path: "status"}, {Head: "enabled", Path: "enabled"}, {Head: "independent", Path: "independentOfLogOperator"},
			{Head: "cosigned", Path: "lastCosignedSize"}, {Head: "lag", Path: "lagSize"}, {Head: "operator", Path: "operator"}}},
	{Name: "ledger witness add", Short: "add a witness (it is asked for cosignatures only when it is enabled)", Op: "addLedgerWitness",
		Long: "NAME is a unique label. --vkey is the verifier key of the witness as its operator gave it (<name>+<hex id>+<base64>); it is public, and\n@FILE or @- reads it from a file or the standard input. --independent is your statement that a party other than the operator of the log runs the witness.",
		Args: []ArgSpec{{Name: "NAME", Body: "name"}},
		Flags: []FlagSpec{{Name: "submission-url", Body: "submissionUrl", Kind: "string", Help: "the prefix of the add-checkpoint call of the witness (https, or http for a loopback address)", Required: true},
			{Name: "vkey", Body: "vkey", Kind: "text", Help: "the verifier key of the witness: the text, @FILE or @-", Required: true},
			bf("monitor-url", "monitorUrl", "string", "the prefix of the monitoring call, when it is not the submission prefix"), bf("operator", "operator", "string", "who runs the witness"),
			bf("independent", "independentOfLogOperator", "bool", "state that the witness is run by a party other than the operator of the log"), bf("enabled", "enabled", "bool", "ask the witness for cosignatures")}},
	{Name: "ledger witness update", Short: "change a witness (its key cannot change; remove it and add another)", Op: "updateLedgerWitness", Args: []ArgSpec{{Name: "WITNESS-ID", Path: "witnessId"}},
		Flags: []FlagSpec{bf("name", "name", "string", "the new label"), bf("submission-url", "submissionUrl", "string", "the new submission prefix"), bf("monitor-url", "monitorUrl", "string", "the new monitoring prefix; an empty value removes it"),
			bf("operator", "operator", "string", "who runs the witness"), bf("independent", "independentOfLogOperator", "bool", "state that the witness is run by a party other than the operator of the log"), bf("enabled", "enabled", "bool", "ask the witness for cosignatures")}},
	{Name: "ledger witness remove", Short: "remove a witness from the list", Op: "removeLedgerWitness", Args: []ArgSpec{{Name: "WITNESS-ID", Path: "witnessId"}}, Confirm: "remove the witness %s from the ledger"},
	{Name: "ledger witness settings", Short: "change the witness policy: how many cosignatures a checkpoint needs and how old they may be (0 for the threshold means no policy)", Op: "updateLedgerWitnessSettings", SendBody: true,
		Flags: []FlagSpec{bf("threshold", "threshold", "int", "k, the number of cosignatures a checkpoint needs (0 to 28; 0 means no policy)"), bf("max-age-seconds", "maxCosignatureAgeSeconds", "int", "the oldest cosignature an auditor counts, 60 to 31622400"),
			bf("max-skew-seconds", "maxCosignatureSkewSeconds", "int", "how far apart the counted cosignatures may be before the verifier warns, 1 to 86400"), bf("assumed-colluding", "assumedColluding", "int", "f, the number of colluding witnesses the policy assumes (0 to 28)")}},
	{Name: "ledger witness policy", Short: "the witness policy as the member of a trust file for kingres-verify", Op: "getLedgerWitnessPolicy"},
	{Name: "ledger notary status", Short: "the notary of the ledger: the node, the process kingresd supervises, and every aggregate log with its phase at the notary", Op: "getLedgerNotary"},
	{Name: "ledger notary on", Short: "let the manager leader submit the aggregate checkpoints to the notary", Op: "updateLedgerNotarySettings", Fixed: map[string]any{"enabled": true}, SendBody: true},
	{Name: "ledger notary off", Short: "stop submitting the aggregate checkpoints to the notary", Op: "updateLedgerNotarySettings", Fixed: map[string]any{"enabled": false}, SendBody: true},
	{Name: "ledger epoch show", Short: "the origin of the aggregate log of a database now and in its next epoch, and whether a start froze it", Op: "getLedgerAggregateEpoch", Args: []ArgSpec{dbArg},
		Cols: []Col{{Head: "epoch", Path: "epoch"}, {Head: "origin", Path: "origin"}, {Head: "next epoch", Path: "nextEpoch"}, {Head: "next origin", Path: "nextOrigin"}, {Head: "witnessed", Path: "witnessed"},
			{Head: "waiting", Path: "waiting"}, {Head: "frozen", Path: "frozen"}, {Head: "frozen head", Path: "frozenHead"}}},
	{Name: "ledger epoch start", Short: "start a new epoch of the aggregate log, after a restore of the system database that you accepted", Op: "startLedgerAggregateEpoch",
		Long: "The database name is also sent as the confirmation. With a witness policy that has no threshold, --confirm-head (size:root) names the head you expect to close.",
		Args: []ArgSpec{{Name: "DATABASE", Kind: ArgDatabase, AlsoBody: "confirm"}}, Confirm: "start a new epoch of the aggregate ledger log of %s and close the old one",
		Flags: []FlagSpec{{Name: "kind", Body: "kind", Kind: "string", Help: "restore or other", Required: true}, {Name: "reason", Body: "reason", Kind: "string", Help: "why (1 to 200 characters)", Required: true},
			bf("confirm-head", "confirmHead", "string", "the head you expect to close, as size:root with the root in 64 hex characters")}},
	{Name: "ledger epoch resend", Short: "send the closing statement of a started epoch to the witnesses again", Op: "resendLedgerAggregateEpochClosing", Args: []ArgSpec{dbArg}, SendBody: false},
	{Name: "ledger epoch abandon", Short: "give up a start of a new epoch that froze the aggregate log (refused when a witness recorded the closing statement)", Op: "abandonLedgerAggregateEpochStart",
		Args: []ArgSpec{{Name: "DATABASE", Kind: ArgDatabase, AlsoBody: "confirm"}}, Confirm: "give up the start of a new epoch of the aggregate ledger log of %s",
		Flags: []FlagSpec{{Name: "reason", Body: "reason", Kind: "string", Help: "why the start is given up (1 to 200 characters)", Required: true}}},
	{Name: "ledger verifications", Short: "earlier verifications", Op: "listLedgerVerifications", Args: []ArgSpec{dbArg}, Paged: true},
	{Name: "ledger anchors", Short: "anchoring status: where digests were published", Op: "listLedgerAnchors", Args: []ArgSpec{dbArg}, Paged: true,
		Cols:  []Col{{Head: "id", Path: "id"}, {Head: "target", Path: "targetName"}, {Head: "kind", Path: "kind"}, {Head: "state", Path: "state"}, {Head: "size", Path: "aggregateSize"}, {Head: "anchored", Path: "anchoredAt"}, {Head: "attempts", Path: "attempts"}, {Head: "error", Path: "lastError"}},
		Flags: []FlagSpec{qs("state", "state", "only anchors in this state"), qi("target", "targetId", "only this anchor target")}},
	{Name: "ledger anchor-now", Short: "anchor the newest digest now", Op: "anchorLedgerNow", Args: []ArgSpec{dbArg}, SendBody: true},
	{Name: "ledger anchor-targets", Short: "where digests are anchored", Op: "listLedgerAnchorTargets",
		Cols: []Col{{Head: "id", Path: "id"}, {Head: "name", Path: "name"}, {Head: "kind", Path: "kind"}, {Head: "enabled", Path: "enabled"}, {Head: "state", Path: "state"}, {Head: "newest anchored", Path: "newestAnchoredAt"}}},
	{Name: "ledger publication", Short: "the public key and the publication state of the ledger", Op: "getLedgerPublication"},

	{Name: "ledger verification show", Short: "one ledger verification", Op: "getLedgerVerification", Args: []ArgSpec{dbArg, {Name: "VERIFICATION-ID", Path: "verificationId"}}},
	{Name: "ledger client-keys", Short: "client keys registered for signed ledger entries", Op: "listLedgerClientKeys", Args: []ArgSpec{dbArg}},
	{Name: "ledger settings", Short: "cluster-wide ledger settings", Op: "getLedgerSettings"},
	{Name: "ledger signing", Short: "the signing keys of the ledger and their state", Op: "getLedgerSigning"},
	{Name: "ledger trust-file", Short: "the trust file of the signing keys (what kingres-verify needs to check signatures)", Op: "getLedgerTrustFile",
		Flags: []FlagSpec{{Name: "with-witness-policy", Query: "witnessPolicy", Kind: "bool", Help: "add the member witness_policy of the witnesses of this cluster to the file"},
			{Name: "with-notary-policy", Query: "notaryPolicy", Kind: "bool", Help: "add the member notary_policy (the validator set the notary of this cluster names; the operator's statement, not a first trust) to the file"}}},
	{Name: "ledger anchor-retry", Short: "try an anchor again", Op: "retryLedgerAnchor", Args: []ArgSpec{dbArg, {Name: "ANCHOR-ID", Path: "anchorId"}}, SendBody: true},
	{Name: "ledger anchor-target-test", Short: "test an anchor target", Op: "testLedgerAnchorTarget", Args: []ArgSpec{{Name: "TARGET-ID", Path: "targetId"}}, SendBody: true},

	// Colocation, partitions, local instances, time.
	{Name: "colocation list", Short: "colocation groups of a database", Op: "listColocationGroups", Args: []ArgSpec{dbArg}, Flags: []FlagSpec{qs("kind", "kind", "only this kind")}},
	{Name: "bucket split-preview", Short: "what splitting a bucket would do", Op: "previewBucketSplit", Args: []ArgSpec{dbArg, {Name: "COLOCATION-ID", Path: "colocationId"}, {Name: "BUCKET", Path: "bucket"}}, SendBody: true,
		Flags: []FlagSpec{bf("parts", "parts", "int", "into how many buckets: 2, 4, 8 or 16 (default 2)"), bf("verify", "verify", "string", "how the copy is checked before the switch: count (default) or none")}},
	{Name: "bucket split", Short: "split a bucket", Op: "splitBucket", Async: true, Args: []ArgSpec{dbArg, {Name: "COLOCATION-ID", Path: "colocationId"}, {Name: "BUCKET", Path: "bucket"}}, SendBody: true,
		Flags: []FlagSpec{bf("parts", "parts", "int", "into how many buckets: 2, 4, 8 or 16 (default 2)"), bf("verify", "verify", "string", "how the copy is checked before the switch: count (default) or none")}},
	{Name: "table partitions", Short: "partitions of a table", Op: "listTablePartitions", Args: []ArgSpec{tableArg}, Paged: true},
	{Name: "table alter", Short: "change the distribution column, the bucket count or the colocation of a table", Op: "alterTableDistribution", Async: true, Args: []ArgSpec{tableArg},
		Flags: []FlagSpec{bf("column", "distributionColumn", "string", "new distribution column"), bf("buckets", "bucketCount", "int", "new bucket count"), bf("colocate-with", "colocateWith", "json", `a table {"schema":"s","table":"t"}, "default" or "none"`),
			bf("cascade-colocated", "cascadeToColocated", "bool", "change the colocated tables together (blocking mode)"), bf("mode", "mode", "string", "auto, online or blocking"), bf("dependent-views", "dependentViews", "string", "refuse or recreate"), bf("delete-snapshots", "deleteSnapshots", "bool", "delete the snapshots of the table first (without it a table with snapshots is refused)")}},
	{Name: "instance list", Short: "PostgreSQL instances of the server the CLI talks to", Op: "listThisServerInstances"},
	{Name: "instance show", Short: "one instance of this server", Op: "getThisServerInstance", Args: []ArgSpec{{Name: "INSTANCE-ID", Path: "instanceId"}}},
	{Name: "instance start", Short: "start a stopped instance of this server", Op: "startThisServerInstance", Async: true, Args: []ArgSpec{{Name: "INSTANCE-ID", Path: "instanceId"}}},
	{Name: "instance stop", Short: "stop an instance of this server", Op: "stopThisServerInstance", Async: true, SendBody: true, Args: []ArgSpec{{Name: "INSTANCE-ID", Path: "instanceId"}}, Confirm: "stop the instance %s of this server",
		Flags: []FlagSpec{bf("force", "force", "bool", "stop although no standby can take over")}},
	{Name: "instance restart", Short: "restart an instance of this server", Op: "restartThisServerInstance", Async: true, SendBody: true, Args: []ArgSpec{{Name: "INSTANCE-ID", Path: "instanceId"}}, Confirm: "restart the instance %s of this server",
		Flags: []FlagSpec{bf("force", "force", "bool", "restart although no standby can take over")}},
	{Name: "node state", Short: "the state of a node (uninitialized, standalone, clustered); no sign-in needed", Op: "getNodeState"},
	{Name: "config servers", Short: "the servers and their configuration state", Op: "listConfigServers"},
	{Name: "config time", Short: "the clocks of the servers", Op: "getClusterTime"},
	{Name: "config time-zones", Short: "the time zones the servers know", Op: "listTimeZones"},

	// Export and import: the file transfers are in transfer.go.
	{Name: "export list", Short: "export files kept on the server", Op: "listDataExports", Paged: true,
		Cols: []Col{{Head: "id", Path: "exportId"}, {Head: "kind", Path: "kind"}, {Head: "state", Path: "state"}, {Head: "database", Path: "database"}, {Head: "table", Path: "table"}, {Head: "size", Path: "sizeBytes", Fmt: "bytes"}, {Head: "expires", Path: "expiresAt"}}},
	{Name: "export show", Short: "one export file", Op: "getDataExport", Args: []ArgSpec{{Name: "EXPORT-ID", Path: "exportId"}}},
	{Name: "export delete", Short: "delete an export file from the server", Op: "deleteDataExport", Confirm: "delete the export %s from the server", Args: []ArgSpec{{Name: "EXPORT-ID", Path: "exportId"}}},
	{Name: "upload show", Short: "an upload and, for an archive, its validation report", Op: "getDataUpload", Args: []ArgSpec{{Name: "UPLOAD-ID", Path: "uploadId"}}},
	{Name: "upload delete", Short: "delete an upload from the server", Op: "deleteDataUpload", Confirm: "delete the upload %s from the server", Args: []ArgSpec{{Name: "UPLOAD-ID", Path: "uploadId"}}},

	// Users and roles.
	{Name: "role list", Short: "PostgreSQL roles with their cluster roles", Op: "listRoles", Paged: true,
		Cols:  []Col{{Head: "name", Path: "name"}, {Head: "login", Path: "canLogin"}, {Head: "superuser", Path: "isSuperuser"}, {Head: "createdb", Path: "canCreateDatabase"}, {Head: "createrole", Path: "canCreateRole"}, {Head: "external", Path: "externalAuth"}, {Head: "cluster roles", Path: "clusterRoles"}, {Head: "member of", Path: "memberOf"}},
		Flags: []FlagSpec{qs("search", "search", "part of the name"), qb("can-login", "canLogin", "true or false")}},
	{Name: "role show", Short: "one role", Op: "getRole", Args: []ArgSpec{{Name: "NAME", Path: "roleName"}}},
	{Name: "role create", Short: "create a role (a password comes from --password-file or KINGRES_ROLE_PASSWORD, never from an argument; a ready SCRAM-SHA-256 verifier from --password-verifier-file)", Op: "createRole", Args: []ArgSpec{{Name: "NAME", Body: "name"}},
		Secret: &SecretSpec{Flag: "password-file", Env: "KINGRES_ROLE_PASSWORD", Body: "password", What: "password of the new role", Optional: true,
			Alt: &SecretSpec{Flag: "password-verifier-file", Body: "passwordVerifier", What: "SCRAM-SHA-256 verifier of the role (copied from another PostgreSQL)"}},
		Flags: []FlagSpec{bf("login", "canLogin", "bool", "LOGIN attribute (default true)"), bf("external-auth", "externalAuth", "bool", "a role that logs in with gss, ldap or pam: no password is accepted or stored, and it cannot sign in to the console"), bf("createdb", "canCreateDatabase", "bool", "CREATEDB attribute"), bf("createrole", "canCreateRole", "bool", "CREATEROLE attribute"),
			bf("connection-limit", "connectionLimit", "int", "connection limit, -1 for none"), bf("cluster-roles", "clusterRoles", "list", "cluster roles, comma separated"), bf("member-of", "memberOf", "list", "roles to be a member of, comma separated"), bf("valid-until", "validUntil", "string", "password expiry (RFC 3339)")}},
	{Name: "role update", Short: "change a role; the control plane copies the role to every server, so this also brings a role that was made with SQL on one server to the others (a new password comes from --password-file or KINGRES_ROLE_PASSWORD, a ready SCRAM-SHA-256 verifier from --password-verifier-file)", Op: "updateRole", Args: []ArgSpec{{Name: "NAME", Path: "roleName"}},
		Secret: &SecretSpec{Flag: "password-file", Env: "KINGRES_ROLE_PASSWORD", Body: "password", What: "new password of the role", Optional: true,
			Alt: &SecretSpec{Flag: "password-verifier-file", Body: "passwordVerifier", What: "SCRAM-SHA-256 verifier of the role (copied from another PostgreSQL)"}},
		Flags: []FlagSpec{bf("login", "canLogin", "bool", "LOGIN attribute"), bf("createdb", "canCreateDatabase", "bool", "CREATEDB attribute"), bf("createrole", "canCreateRole", "bool", "CREATEROLE attribute"),
			bf("connection-limit", "connectionLimit", "int", "connection limit, -1 for none"), bf("valid-until", "validUntil", "string", "password expiry (RFC 3339)")}},
	{Name: "role delete", Short: "drop a role", Op: "deleteRole", Args: []ArgSpec{{Name: "NAME", Path: "roleName"}}, Confirm: "drop the role %s"},
	{Name: "role set-cluster-roles", Short: "replace the cluster roles of a role (kingres_admin, kingres_ops, kingres_readonly, kingres_stats)", Op: "setRoleClusterRoles", Args: []ArgSpec{{Name: "NAME", Path: "roleName"}},
		Flags: []FlagSpec{{Name: "roles", Body: "clusterRoles", Kind: "list", Help: "cluster roles, comma separated; empty for none", Required: true}}},
	{Name: "role set-members", Short: "replace the roles this role is a member of", Op: "setRoleMemberships", Args: []ArgSpec{{Name: "NAME", Path: "roleName"}},
		Flags: []FlagSpec{{Name: "member-of", Body: "memberOf", Kind: "list", Help: "role names, comma separated", Required: true}}},
	{Name: "network show", Short: "the client network rules (pg_hba style) of the cluster", Op: "getNetworkAccess"},
	{Name: "network set", Short: "replace the client network rules: --rules is the complete list as JSON or @file (the methods scram-sha-256, cert, reject, gss, ldap and pam; the options of gss and ldap are in 'options' of a rule); --revision is the revision that 'network show' answered",
		Op: "replaceNetworkAccess", Async: true,
		Flags: []FlagSpec{qb("dry-run", "dryRun", "true: only check the request, change nothing"), {Name: "revision", Body: "revision", Kind: "int", Help: "the revision the change is based on", Required: true}, bf("tls-required", "tlsRequired", "bool", "accept only hostssl, hostgssenc and cert rules; left out, the setting that the cluster has now is kept (--tls-required=false turns it off)"),
			{Name: "rules", Body: "rules", Kind: "json", Help: "the complete ordered list of rules, as a JSON document or @file", Required: true}}, Confirm: "replace the network access rules of the cluster", Prepare: keepTLSRequired},
	// Held out of 0.3.0 (owner decision of 2026-12-04, ADR 0062) and available from 0.3.1 (a reference in pg_hba.conf and the library kingres_ldap_password).
	// The stored LDAP bind password of search and bind (phase 16, increment 9b). The password is read from a file ('-' is the standard input; a file must have the mode
	// 0600) or from the environment, never from an argument. It is sealed in the store of every server and the access file carries only a reference: --acknowledge-clear-password says that the
	// administrator has read what remains exposed (code that runs as the server user can read it).
	{Name: "ldap-secret list", Short: "the stored LDAP bind passwords (metadata only: the generations, the tuple and the state on every server)", Op: "listLdapBindSecrets", Items: "items",
		Cols: []Col{{Head: "reference", Path: "secretId"}, {Head: "active", Path: "activeGeneration"}, {Head: "staged", Path: "stagedGeneration"}, {Head: "rules", Path: "referencedBy"}, {Head: "set by", Path: "setBy"}, {Head: "set at", Path: "setAt"}}},
	{Name: "ldap-secret show", Short: "one stored LDAP bind password: the generations, the tuple and what every server holds (never the password)", Op: "getLdapBindSecretStatus", Args: []ArgSpec{{Name: "REFERENCE", Path: "secretId"}}},
	{Name: "ldap-secret set", Short: "store a new generation of a bind password (it is staged: nothing changes until 'ldap-secret activate'). The password comes from --password-file (mode 0600; '-' is the standard input) or KINGRES_LDAP_BIND_PASSWORD, never from an argument. The password is sealed in the store of every server and pg_hba.conf carries only a reference to it; code that runs as the service user can still read it: --acknowledge-clear-password says that you have read this.",
		Op: "setLdapBindSecret", Async: true, Args: []ArgSpec{{Name: "REFERENCE", Path: "secretId"}},
		Secret: &SecretSpec{Flag: "password-file", Env: "KINGRES_LDAP_BIND_PASSWORD", Body: "password", What: "bind password of the service account", Strict: true},
		Flags: []FlagSpec{{Name: "servers", Body: "servers", Kind: "list", Help: "the directory servers, comma separated", Required: true}, bf("scheme", "scheme", "string", "ldap (with --start-tls) or ldaps (the default)"), bf("port", "port", "int", "the port (the default of the scheme)"),
			bf("start-tls", "startTls", "bool", "upgrade the connection with STARTTLS"), {Name: "bind-dn", Body: "bindDn", Kind: "string", Help: "the DN of the service account", Required: true}, bf("base-dn", "baseDn", "string", "the base of the search"),
			{Name: "acknowledge-clear-password", Body: "acknowledgeClearPassword", Kind: "bool", Help: "I have read that the password is sealed in the store of every server (the access file carries only a reference) and that code that runs as the server user can read it", Required: true}}},
	{Name: "ldap-secret activate", Short: "make the staged generation the active one on every server (change the password in the directory first, or use the two-account route of the guide)", Op: "activateLdapBindSecret", Async: true,
		Args: []ArgSpec{{Name: "REFERENCE", Path: "secretId"}}, Flags: []FlagSpec{{Name: "generation", Body: "generation", Kind: "int", Help: "the staged generation that the directory was changed for (see 'ldap-secret show')", Required: true}}},
	{Name: "ldap-secret delete", Short: "delete a stored bind password (refused while a rule names it); a reminder stays until 'ldap-secret confirm-changed'", Op: "deleteLdapBindSecret", Async: true,
		Args: []ArgSpec{{Name: "REFERENCE", Path: "secretId"}}, Confirm: "delete the stored bind password %s"},
	{Name: "ldap-secret confirm-changed", Short: "say that the password of the service account was changed in the directory (clears the reminders of the reference)", Op: "confirmLdapBindPasswordChanged",
		Args: []ArgSpec{{Name: "REFERENCE", Path: "secretId"}}, Flags: []FlagSpec{bf("server", "serverId", "string", "only the reminder of this server")}},
	// The shared credential store (0.4.0, ADR 0067). No command prints or accepts a secret: the state of the store, the discard of a staged generation, the
	// confirmation of a rotation and the new root key of a server. The write calls belong to the owner of each kind (a backup repository, a transfer connection).
	{Name: "secret list", Short: "the secrets that KingresDB keeps for other systems (metadata only: the kind, the owner, the generations and the state on every server; never a value)", Op: "listSecrets", Items: "items",
		Cols: []Col{{Head: "id", Path: "secretId"}, {Head: "kind", Path: "kind"}, {Head: "owner", Path: "owner.id"}, {Head: "audience", Path: "audience"}, {Head: "active", Path: "activeGeneration"}, {Head: "staged", Path: "stagedGeneration"}, {Head: "updated by", Path: "updatedBy"}, {Head: "updated at", Path: "updatedAt"}}},
	{Name: "secret show", Short: "one secret: the generations and what every server of its audience holds (ok, behind, missing, unreadable, bindingMismatch, staged or unreachable); never a value", Op: "getSecret", Args: []ArgSpec{{Name: "SECRET-ID", Path: "secretId"}}},
	{Name: "secret discard", Short: "drop a staged generation that was not activated, on every server of its audience (the active generation is not touched)", Op: "discardStagedSecret", Args: []ArgSpec{{Name: "SECRET-ID", Path: "secretId"}},
		Flags: []FlagSpec{{Name: "generation", Query: "generation", Kind: "int", Help: "the staged generation to discard (default: the staged one, whichever it is)"}}, Confirm: "discard the staged generation of the secret %s"},
	{Name: "secret confirm-rotated", Short: "say that a secret was changed at the external system after a server that held it was removed (clears the reminder of that secret, for one server or for all)", Op: "confirmSecretRotated",
		Args: []ArgSpec{{Name: "SECRET-ID", Path: "secretId"}}, Flags: []FlagSpec{bf("server", "serverId", "string", "only the reminder of this server")}},
	{Name: "secret rekey", Short: "move the secrets of one server to a new root key (a task); every server has its own key and no secret travels", Op: "rekeyServerStore", Async: true, Args: []ArgSpec{serverArg}},
	{Name: "grant list", Short: "privileges on databases, schemas and tables", Op: "listGrants", Paged: true,
		Flags: []FlagSpec{qs("grantee", "grantee", "only this role"), qs("database", "database", "only this database"), qs("schema", "schema", "only this schema"), qs("table", "table", "only this table"), qs("level", "level", "database, schema or table")}},
	{Name: "cluster-roles", Short: "the built-in cluster roles and what they allow", Op: "listClusterRoles"},
	{Name: "server packages", Short: "the build options, the optional packages and the state of the keytab, the PAM service file and the LDAP TLS check of every server (phase 16)", Op: "getServerPackages", Items: "items",
		Cols: []Col{{Head: "server", Path: "serverId"}, {Head: "gssapi", Path: "buildOptions.gssapi"}, {Head: "ldap", Path: "buildOptions.ldap"}, {Head: "pam", Path: "buildOptions.pam"}, {Head: "jit", Path: "buildOptions.jit"},
			{Head: "packages", Path: "packages"}, {Head: "keytab", Path: "keytab.state"}, {Head: "pam file", Path: "pamService.state"}, {Head: "ldap tls verified", Path: "ldapTls.verified"}}},
}

// Commands returns every command of the CLI.
func Commands() []*Command {
	var out []*Command
	for _, s := range specs {
		out = append(out, s.Command())
	}
	out = append(out, loginCommand(), logoutCommand(), versionCommand(), apiListCommand(), apiCallCommand(), taskWaitCommand())
	out = append(out, transferCommands()...)
	out = append(out, cdcStopAllCommand())
	out = append(out, trustedOwnersCommands()...)
	out = append(out, upgradeUploadCommand())
	out = append(out, configCommands()...)
	out = append(out, ledgerProofCommand(), queryCommand(), openapiCommand())
	out = append(out, backupLocalCommands()...)
	out = append(out, mcpCommands()...)
	withLocalStatus(out)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
