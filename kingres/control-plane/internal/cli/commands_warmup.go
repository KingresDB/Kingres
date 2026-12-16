// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

// The commands of Warm-up (phase 20, contract 0.41.0). Everything is off until an administrator switches it on with
// "warmup settings-set --enabled=true" and the switch of the part; a command whose part is off answers 409 warmup_disabled.

var runArg = ArgSpec{Name: "RUN-ID", Path: "runId"}

func jf(name, body, help string) FlagSpec {
	return FlagSpec{Name: name, Body: body, Kind: "json", Help: help}
}

var warmupSpecs = []Spec{
	{Name: "warmup show", Short: "the state of Warm-up: the switches and the unfinished operations (works while it is off)", Op: "getWarmup"},
	{Name: "warmup settings", Short: "the settings of Warm-up with the overrides of the servers (works while it is off)", Op: "getWarmupSettings"},
	{Name: "warmup settings-set", Short: "change the settings of Warm-up; a flag that is left out keeps its value (this is the only way to switch the feature or a part on)", Op: "updateWarmupSettings", SendBody: true,
		Flags: []FlagSpec{bf("enabled", "enabled", "bool", "the master switch"), bf("manual", "manual.enabled", "bool", "the part of the manual runs and the size report"),
			bf("auto-prewarm", "autoPrewarm.enabled", "bool", "the part of the automatic prewarm"), bf("keeper", "keeper.enabled", "bool", "the part of the warm tables and the keeper"),
			bf("advice", "advice.enabled", "bool", "the part of the memory advice"), bf("profiles", "profiles.enabled", "bool", "the part of the memory profiles"),
			bf("wal-move", "walMove.enabled", "bool", "the part of the move of the WAL (a move needs the master switch too)"),
			bf("generation", "generation", "int", "the generation that was read; the change is refused when it is not the stored one"),
			jf("limits", "limits", "the members of limits as a JSON object or @file"), jf("budget", "budget", "the members of budget as a JSON object or @file"),
			jf("keeper-settings", "keeper", "the members of keeper as a JSON object or @file")}},
	{Name: "warmup pause-all", Short: "stop all warming for a number of minutes (0 ends the pause); nothing else changes", Op: "pauseAllWarming",
		Flags: []FlagSpec{{Name: "minutes", Body: "minutes", Kind: "int", Help: "how long, at most limits.maxPauseMinutes; 0 ends the pause", Required: true}}},
	{Name: "warmup server-set", Short: "set or remove the budget, the read rate and the memory ceiling of one server (a flag that is left out removes the override)", Op: "setServerWarmupSettings", Args: []ArgSpec{serverArg}, SendBody: true,
		Flags: []FlagSpec{bf("budget-percent", "budgetPercent", "int", "5 to 90"), bf("read-limit", "readLimitMegabytesPerSecond", "int", "megabytes per second, 1 to 1024"), bf("memory-ceiling-percent", "memoryCeilingPercent", "int", "10 to 60")}},
	{Name: "warmup report", Short: "the last size and memory report (a GET never reads a server)", Op: "getWarmupReport"},
	{Name: "warmup report-refresh", Short: "read the servers now and make a new report", Op: "refreshWarmupReport", SendBody: true,
		Flags: []FlagSpec{bf("exact", "exact", "bool", "an exact reading of the buffers (longer)"), bf("timeout-seconds", "timeoutSeconds", "int", "1 to 120 (30 when left out)")}},
	{Name: "warmup databases", Short: "the databases with their Warm-up switch and what it installed", Op: "listWarmupDatabases", Paged: true, Items: "items",
		Cols: []Col{{Head: "database", Path: "database"}, {Head: "enabled", Path: "enabled"}, {Head: "state", Path: "state"}, {Head: "reason", Path: "reason"}, {Head: "changed by", Path: "changedBy"}}},
	{Name: "warmup database-set", Short: "switch Warm-up on (installs pg_prewarm and pg_buffercache everywhere) or off for a database (nothing is removed)", Op: "setWarmupDatabase", Async: true, Args: []ArgSpec{dbArg},
		Flags: []FlagSpec{{Name: "enabled", Body: "enabled", Kind: "bool", Help: "true or false", Required: true}, bf("revoke-public", "revokePublic", "bool", "with --enabled=true: take EXECUTE from PUBLIC on the functions of an existing, trusted installation of pg_prewarm")}},
	{Name: "warmup tables", Short: "the warm tables with their state", Op: "listWarmTables", Paged: true, Items: "items",
		Flags: []FlagSpec{qs("database", "database", "only this database"), qs("state", "state", "only policies in this state"), qs("binding", "binding", "ok, tableMissing or tableChanged")},
		Cols:  []Col{{Head: "id", Path: "id"}, {Head: "database", Path: "database"}, {Head: "schema", Path: "schema"}, {Head: "table", Path: "table"}, {Head: "state", Path: "state"}, {Head: "binding", Path: "binding.state"}, {Head: "priority", Path: "options.priority"}}},
	{Name: "warmup policy show", Short: "the warm policy of a table", Op: "getWarmPolicy", Args: []ArgSpec{tableArg}},
	{Name: "warmup policy set", Short: "mark a table warm, or change its options: an option that is left out keeps its stored value, the default for a new policy (nothing is created in the database of the table)", Op: "putWarmPolicy", Args: []ArgSpec{tableArg}, SendBody: true,
		Flags: []FlagSpec{bf("enabled", "options.enabled", "bool", "false keeps the policy and warms nothing"), bf("indexes", "options.indexes", "bool", "warm the indexes"), bf("toast", "options.toast", "bool", "warm the TOAST tables"),
			bf("newest-partitions", "options.newestPartitions", "int", "only the newest N partitions"), bf("priority", "options.priority", "int", "1 to 1000, a higher number is warmed first"),
			bf("target-percent", "options.targetPercent", "int", "50 to 100"), bf("standbys", "options.standbys", "bool", "warm the standbys too"), bf("revision", "revision", "int", "the revision that was read, for a change")}},
	{Name: "warmup policy delete", Short: "remove the warm policy of a table (nothing is evicted)", Op: "deleteWarmPolicy", Args: []ArgSpec{tableArg}, Confirm: "remove the warm policy of the table %s"},
	{Name: "warmup policy preview", Short: "what a policy would cost per instance, an option that is left out as stored or by default (writes nothing)", Op: "previewWarmPolicy", Args: []ArgSpec{tableArg}, SendBody: true,
		Flags: []FlagSpec{bf("indexes", "options.indexes", "bool", "warm the indexes"), bf("toast", "options.toast", "bool", "warm the TOAST tables"), bf("newest-partitions", "options.newestPartitions", "int", "only the newest N partitions")}},
	{Name: "warmup policy adopt", Short: "bind a policy whose table was dropped and made again to the table now at the name", Op: "adoptWarmPolicy", Args: []ArgSpec{tableArg},
		Flags: []FlagSpec{{Name: "table-oid", Body: "expectedTableOid", Kind: "int", Help: "the oid of the table that the console showed", Required: true}, {Name: "database-oid", Body: "expectedDatabaseOid", Kind: "int", Help: "the oid of the database that the console showed", Required: true}}},
	{Name: "warmup run", Short: "warm tables now (a task); without a flag every enabled policy", Op: "startWarmupRun", Async: true, SendBody: true,
		Flags: []FlagSpec{{Name: "policy", Body: "policyIds", Kind: "intlist", Help: "policy ids (comma separated)"}, bf("server", "serverIds", "list", "only these servers"), bf("force", "force", "bool", "skip the hours window and the hysteresis")}},
	{Name: "warmup runs", Short: "the warm-up runs, newest first", Op: "listWarmupRuns", Paged: true, Items: "items", Flags: []FlagSpec{qs("state", "state", "pending, running, paused, succeeded, partial, failed or canceled")},
		Cols: []Col{{Head: "id", Path: "id"}, {Head: "state", Path: "state"}, {Head: "paused", Path: "paused"}, {Head: "started by", Path: "startedBy"}, {Head: "started", Path: "startedAt"}, {Head: "blocks read", Path: "totals.blocksRead"}}},
	{Name: "warmup run-show", Short: "one run with its instances and its first relations", Op: "getWarmupRun", Args: []ArgSpec{runArg}},
	{Name: "warmup run-pause", Short: "pause a run (it ends canceled after limits.maxPauseMinutes)", Op: "pauseWarmupRun", Args: []ArgSpec{runArg}},
	{Name: "warmup run-resume", Short: "resume a paused run", Op: "resumeWarmupRun", Args: []ArgSpec{runArg}},
	{Name: "warmup advice", Short: "compute the memory advice for the servers (a read: nothing changes)", Op: "computeMemoryAdvice", SendBody: true,
		Flags: []FlagSpec{bf("memory-profile", "profile", "string", "balanced, cache, analytic or custom"), bf("budget-percent", "budgetPercent", "int", "5 to 90"), bf("server", "servers", "list", "only these servers"), bf("reset", "reset", "bool", "propose the removal of the instance shares")}},
	{Name: "warmup memory-calculate", Short: "the memory of the servers against their ceiling, from the figures already collected", Op: "calculateMemory", SendBody: true,
		Flags: []FlagSpec{bf("fresh", "fresh", "bool", "read the servers first (needs the manual part)"), bf("server", "servers", "list", "only these servers"), bf("quota-megabytes", "changes.quotaMegabytes", "int", "calculate with this quota"), bf("memory-profile", "changes.profile", "string", "calculate with this profile")}},
	{Name: "warmup advice-apply", Short: "stage the memory advice (nothing changes in a running instance; the values are taken up at the next restart you start)", Op: "applyMemoryAdvice", Async: true,
		Flags: []FlagSpec{{Name: "advice-id", Body: "adviceId", Kind: "string", Help: "the id of the advice", Required: true}, bf("server", "servers", "list", "only these servers"), bf("acknowledge-lowering", "acknowledgeLowering", "bool", "accept that the shared buffers of an instance become smaller")}},
	{Name: "warmup memory-revert", Short: "take back the staged memory settings (works while Warm-up is off)", Op: "revertStagedMemory", Async: true, SendBody: true, Flags: []FlagSpec{bf("server", "servers", "list", "only these servers")}},
	{Name: "warmup autoprewarm", Short: "the automatic prewarm: the library, the worker slots, the settings and what loads now", Op: "getAutoPrewarm"},
	{Name: "warmup autoprewarm-stop", Short: "stop the automatic prewarm of the instances while it loads (it starts again at the next start of an instance)", Op: "stopAutoPrewarm",
		Flags: []FlagSpec{{Name: "reason", Body: "reason", Kind: "string", Help: "why (1 to 500 characters)", Required: true}, {Name: "confirm", Body: "confirm", Kind: "bool", Help: "must be true", Required: true}, jf("instances", "instances", "the instances as a JSON list of {serverId, instanceId}; all when left out")}, Confirm: "stop the automatic prewarm"},
	{Name: "this-server settings", Short: "the settings of the server the command is sent to (--url names it): quota, memory profile in force, the memory change that waits for a restart", Op: "getThisServerSettings"},
	{Name: "this-server memory-set", Short: "set the memory quota and profile of the server the command is sent to; it is staged for every instance, checked by the memory calculator, and taken up by the next restart you start (the profile needs the profiles switch of Warm-up; balanced, cache, analytic and custom, all but balanced provisional until measured)", Op: "updateThisServerSettings", SendBody: true,
		Flags: []FlagSpec{{Name: "quota-megabytes", Body: "memoryQuota.totalMegabytes", Kind: "int", Help: "the memory quota of the server in MiB (512 to 16777216); the quota in force when you only change the profile", Required: true},
			bf("memory-profile", "memoryQuota.profile", "string", "balanced, cache, analytic or custom"), jf("custom", "memoryQuota.custom", "the ratios of the profile custom as a JSON object or @file: sharedBuffers, effectiveCacheSize, maintenanceWorkMem, maintenanceWorkMemMaxMB, workMemMB")}},
	{Name: "warmup hosts", Short: "the huge pages and the memory settings of the hosts (the stored report)", Op: "getHostReport"},
	{Name: "warmup hosts-refresh", Short: "read the hosts now", Op: "refreshHostReport"},
	{Name: "server wal-directory", Short: "the WAL directory of a server", Op: "getWalDirectory", Args: []ArgSpec{serverArg}},
	{Name: "server wal-move", Short: "move the WAL of the instances of a server to /var/lib/kingres/wal (a task; the instances are stopped one at a time)", Op: "moveWalDirectory", Async: true, Args: []ArgSpec{serverArg},
		Flags: []FlagSpec{{Name: "directory", Body: "directory", Kind: "string", Help: "/var/lib/kingres/wal, the one accepted directory", Required: true}, {Name: "acknowledge-downtime", Body: "acknowledgeDowntime", Kind: "bool", Help: "accept that every instance of the server stops for a time", Required: true},
			bf("acknowledge-primary-outage", "acknowledgePrimaryOutage", "bool", "accept the outage of a primary that has no ready standby")}, Confirm: "move the WAL of the server %s"},
}

func init() { specs = append(specs, warmupSpecs...) }
