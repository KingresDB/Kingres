// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

// The commands of backup and restore (phase 22, contract 0.49.0): the overview, the settings, the repositories, the archive, the lineages, the backups, a run and the
// expiry. A change that starts a task (probe, expire, run) answers with the task, and --wait follows it as for every other command. The keys of a bucket and the key
// of the recovery sheet are secrets: they are read from a file, the environment or the standard input and never from an argument, and no command prints them back
// (the one value that is shown once is the recovery sheet that the creation of a shared-key repository answers with).

var repoArg = ArgSpec{Name: "REPOSITORY", Path: "repositoryId"}

// backupSettingGroups are the members of the settings document; each is a flag that takes a JSON object (or @file) with the values to change inside it.
var backupSettingGroups = []string{"archive", "alerts", "backup", "repository", "probe", "verification", "restore", "restorePoints", "summaries", "summarizer", "retention", "barrier"}

func backupSettingFlags() []FlagSpec {
	var out []FlagSpec
	for _, g := range backupSettingGroups {
		out = append(out, FlagSpec{Name: g, Body: g, Kind: "json", Help: "the values of the group " + g + " to change, as a JSON object or @file, for example '{\"timeoutSeconds\":600}'"})
	}
	return out
}

var backupSpecs = []Spec{
	{Name: "backup enable", Short: "switch backup on: stage the archive on every server (starts a task; the restart that archiving needs is offered, not taken)", Op: "enableBackup", Async: true,
		Flags: []FlagSpec{bf("repository", "repositoryId", "int", "the repository (the default repository when left out)"),
			{Name: "restore-points", Body: "restorePointSchedule.mode", Kind: "string", Help: "aroundBackupsOnly (a restore point before and after every run) or interval (also one every --every-minutes)", Required: true},
			bf("every-minutes", "restorePointSchedule.everyMinutes", "int", "with interval: 5, 6, 10, 12, 15, 20 or 30 minutes, or 60, 120, 180, 240, 360, 480, 720 or 1440"),
			{Name: "wal-device", Body: "walDevicePolicy", Kind: "json", Help: "for each server whose WAL is on the shared WAL device, as a JSON array or @file: [{\"serverId\":\"s1\",\"autoAbandonPercent\":80}] or [{\"serverId\":\"s1\",\"acknowledgeSharedDevice\":true}]"},
			{Name: "acknowledge-reload", Body: "acknowledgeReload", Kind: "bool", Help: "confirm that every instance is reloaded (none is restarted)", Required: true}}},
	{Name: "backup disable", Short: "switch backup off: the archive stops and the chain of every lineage is broken (starts a task)", Op: "disableBackup", Async: true,
		Flags: []FlagSpec{{Name: "confirm", Body: "confirm", Kind: "string", Help: "the word disable", Required: true},
			{Name: "acknowledge-chain-break", Body: "acknowledgeChainBreak", Kind: "bool", Help: "confirm that the next backup is a full one", Required: true}}},
	{Name: "backup status", Short: "whether backup is on, whether WAL archiving waits for a restart, whether a backup run can start now, and the repositories with their state", Op: "getBackupOverview", Detail: renderBackupStatus},
	{Name: "backup settings show", Short: "the settings of backup and restore", Op: "getBackupSettings"},
	{Name: "backup settings set", Short: "change settings of backup and restore: name a group and the values to change in it", Op: "updateBackupSettings", Flags: backupSettingFlags()},
	{Name: "backup server-settings show", Short: "the settings that one server has of its own and the values it runs with", Op: "getServerBackupSettings", Args: []ArgSpec{serverArg}},
	{Name: "backup server-settings set", Short: "give one server its own value of a setting (a number sets it, null removes it so that the cluster value applies again)", Op: "setServerBackupSettings", Args: []ArgSpec{serverArg},
		Long: "Four settings can be set for one server: --push-parallelism (1 to 8), --rate-limit (megabytes a second, 0 for none), --scratch-memory (megabytes) and --scratch-reserve (percent).\nGive a number to set one and the word null to remove it; a flag that is left out keeps what the server has. Example: kingres-cli backup server-settings set s2 --rate-limit 20 --push-parallelism null",
		Flags: []FlagSpec{{Name: "push-parallelism", Body: "pushParallelism", Kind: "json", Help: "parts of an upload to a bucket in flight, 1 to 8, or null"},
			{Name: "rate-limit", Body: "rateLimitMegabytesPerSecond", Kind: "json", Help: "the read rate of a backup taken on this server, 0 to 10000 megabytes a second (0: none), or null"},
			{Name: "scratch-memory", Body: "scratchMemoryMegabytes", Kind: "json", Help: "memory of a scratch restore on this server, 128 to 65536 megabytes, or null"},
			{Name: "scratch-reserve", Body: "scratchReservePercent", Kind: "json", Help: "the share of the file system that a restore leaves free on this server, 5 to 50, or null"}}},
	{Name: "backup repository list", Short: "the repositories of backups", Op: "listBackupRepositories", Items: "items", Paged: true,
		Cols: []Col{{Head: "id", Path: "id"}, {Head: "name", Path: "name"}, {Head: "kind", Path: "kind"}, {Head: "state", Path: "state"}, {Head: "directory", Path: "directory"}}},
	{Name: "backup repository show", Short: "one repository: its state, its identity and the steps of its last probe", Op: "getBackupRepository", Args: []ArgSpec{repoArg}},
	{Name: "backup repository delete", Short: "remove a repository from the cluster when nothing needs it", Op: "deleteBackupRepository", Args: []ArgSpec{repoArg}, Explain: repoDeleteExplain,
		Confirm: "remove the repository %s from the cluster: its backup lineages, the rows of its expired or failed backups, its finished runs and its retention policy go with it, and its keys are released from the credential store (the files in the directory or the bucket are not deleted, but sealed files can then be read only with the recovery sheet)",
		Long:    "A repository is refused (409 repository_in_use) while backup is switched on and it is the one the archive goes to, a schedule names it, a backup run is writing into it, a restore is planned or running, a restore point that was taken needs it, or it holds a backup that retention still keeps: the refusal names every reason. Expire the backups first ('backup expire').\nWhat the delete removes: the repository row, its backup lineages, the rows of its expired or failed backups, its finished runs and its retention policy. The files in the directory or the bucket are not touched. The keys of the repository are released from the credential store: for a repository whose key the cluster keeps (encryption shared-key) the sealed files can then be read only with the recovery sheet, so keep it (check it with 'backup repository check-key'). On a terminal the command says so and asks; without a terminal it needs --yes."},
	{Name: "backup repository create", Short: "add a repository of backups in a directory that the administrator has mounted", Op: "createBackupRepository", Args: []ArgSpec{{Name: "NAME", Body: "name"}},
		Fixed: map[string]any{"kind": "directory"},
		Long:  "--encryption shared-key (the cluster keeps the key and the answer shows the recovery sheet once: keep it, then check it with 'backup repository check-key') or public-key (give your public key\nwith --public-key; the private key stays with you and no server can read the repository). The mode cannot be changed afterwards.",
		Flags: append([]FlagSpec{{Name: "directory", Body: "directory", Kind: "string", Help: "the absolute path of the directory", Required: true},
			bf("acknowledge-plain-directory", "acknowledgePlainDirectory", "bool", "confirm that the path is a plain directory and not a mount (a copy beside the original is no protection against the loss of the disk)")}, encryptionFlags()...)},
	{Name: "backup repository create-s3", Short: "add a repository of backups in an S3-compatible bucket (then set its keys with 'backup repository credentials')", Op: "createBackupRepository", Args: []ArgSpec{{Name: "NAME", Body: "name"}},
		Fixed: map[string]any{"kind": "s3"},
		Long:  "The endpoint must be https: the access keys of a bucket are kept only for an https endpoint, so a bucket on a plain one is refused. A CA bundle for a store with a private authority goes in with\n--data, as {\"s3\":{\"caPem\":\"...\"}}. The access keys are not part of this command: 'backup repository credentials' takes them, and they are kept only for an https endpoint (the shared credential store binds them to the endpoint, region and bucket).",
		Flags: append([]FlagSpec{{Name: "endpoint", Body: "s3.endpoint", Kind: "string", Help: "the URL of the S3 API", Required: true}, {Name: "region", Body: "s3.region", Kind: "string", Help: "the region of the bucket", Required: true},
			{Name: "bucket", Body: "s3.bucket", Kind: "string", Help: "the name of the bucket", Required: true}, bf("prefix", "s3.prefix", "string", "a key prefix inside the bucket"),
			bf("path-style", "s3.pathStyle", "bool", "address the bucket in the path and not in the host name")}, encryptionFlags()...)},
	{Name: "backup repository credentials", Short: "set the access keys of a bucket: they are tried, kept in the shared credential store of every server, and a task checks that every server has them (starts a task)", Op: "setBackupRepositoryCredentials", Async: true, Args: []ArgSpec{repoArg},
		Long:   "The secret access key is read from --secret-key-file ('-' is the standard input) or the environment variable KINGRES_S3_SECRET_ACCESS_KEY, never from an argument. A session token\n(temporary keys) goes in with --data @- on the standard input as {\"accessKeyId\":\"...\",\"secretAccessKey\":\"...\",\"sessionToken\":\"...\"}. Nothing of the keys is printed or\nkept by the control plane but in the sealed file of every server.",
		Flags:  []FlagSpec{{Name: "access-key-id", Body: "accessKeyId", Kind: "string", Help: "the access key id"}},
		Secret: &SecretSpec{Flag: "secret-key-file", Env: "KINGRES_S3_SECRET_ACCESS_KEY", Body: "secretAccessKey", What: "secret access key of the bucket", Optional: true}},
	{Name: "backup repository check-key", Short: "check the key on the recovery sheet against the repository (it opens the key canary and one object; nothing of it is kept)", Op: "checkBackupKey", Args: []ArgSpec{repoArg},
		Long:   "The key is read from --key-file ('-' is the standard input) or the environment variable KINGRES_BACKUP_KEY, or asked for on a terminal, as written on the recovery sheet\n(for a public-key repository: the private key). A key that does not open the repository exits with an error and the code key_check_failed.",
		Secret: &SecretSpec{Flag: "key-file", Env: "KINGRES_BACKUP_KEY", Body: "key", What: "key of the recovery sheet"}},
	{Name: "backup repository probe", Short: "prove that every server can use a repository (starts a task)", Op: "probeBackupRepository", Async: true, Args: []ArgSpec{repoArg}},
	{Name: "backup archive status", Short: "what the WAL archive holds, for every lineage", Op: "getBackupArchive", Items: "lineages",
		Cols: []Col{{Head: "lineage", Path: "lineageId"}, {Head: "group", Path: "groupId"}, {Head: "gap", Path: "hasGap"}, {Head: "last archived", Path: "lastArchived"}}},
	{Name: "backup lineage list", Short: "the lineages: one shard group with one system identifier in one repository", Op: "listBackupLineages", Items: "items", Paged: true,
		Cols: []Col{{Head: "id", Path: "id"}, {Head: "repository", Path: "repositoryId"}, {Head: "group", Path: "groupId"}, {Head: "system identifier", Path: "systemIdentifier"}, {Head: "state", Path: "state"}}},
	{Name: "backup list", Short: "the backups, newest first", Op: "listBackups", Items: "items", Paged: true,
		Flags: []FlagSpec{{Name: "lineage", Query: "lineageId", Kind: "int", Help: "only the backups of this lineage"}, {Name: "kind", Query: "kind", Kind: "string", Help: "full or incremental"},
			{Name: "state", Query: "state", Kind: "string", Help: "only backups in this state"}},
		Cols: []Col{{Head: "id", Path: "id"}, {Head: "label", Path: "label"}, {Head: "kind", Path: "kind"}, {Head: "parent", Path: "parentLabel"}, {Head: "state", Path: "state"}, {Head: "size", Path: "sizeBytes"}, {Head: "stored", Path: "storedBytes"}}},
	{Name: "backup show", Short: "one backup", Op: "getBackup", Args: []ArgSpec{{Name: "BACKUP", Path: "backupId"}}},
	{Name: "backup run", Short: "take a full or an incremental backup of every group (starts a task)", Op: "startBackupRun", Async: true,
		Long: "While an instance still waits for the restart that switches archive_mode on, the run is refused (409 backup_archive_waiting, with the instances): restart them first (config restarts, or the restart card of the Backup page), then run again. 'backup status' says beforehand whether a run can start. The answer follows a restart with a delay of up to about a minute (the servers report once a minute): after 'config restart --wait' wait until runReadiness.ready is true ('backup status --json').",
		Flags: []FlagSpec{{Name: "kind", Body: "kind", Kind: "string", Help: "full or incremental", Required: true}, bf("repository", "repositoryId", "int", "the repository (the default repository when left out)"),
			bf("groups", "groups", "intlist", "the shard groups to back up (every group when left out)"), bf("fallback-to-full", "fallbackToFull", "bool", "take a failed incremental backup again as a full one")}},
	{Name: "backup expire", Short: "expire old backups and WAL of a repository by its retention policy (kingres_admin: it deletes for good); --dry-run only says what would go", Op: "expireBackups", Confirm: "expire the backups and WAL of the repository %s by its retention policy: they are deleted for good", Async: true, Args: []ArgSpec{repoArg},
		Flags: []FlagSpec{{Name: "dry-run", Query: "dryRun", Kind: "bool", Help: "only say what would be expired"}}},
	{Name: "backup retention show", Short: "the retention policy of a repository: full backups kept, days, incremental backups per full, WAL and restore points", Op: "getBackupRetention", Args: []ArgSpec{repoArg}},
	{Name: "backup retention set", Short: "replace the retention policy of a repository (give all five numbers; nothing is deleted until the next expiry, and --dry-run of backup expire shows it)", Op: "setBackupRetention", Args: []ArgSpec{repoArg},
		Flags: []FlagSpec{{Name: "full-count", Body: "fullCount", Kind: "int", Help: "how many of the newest chains of full backups are kept (1 or more)", Required: true},
			{Name: "full-days", Body: "fullDays", Kind: "int", Help: "a chain younger than this many days is kept besides (1 or more)", Required: true},
			{Name: "incremental-per-full", Body: "incrementalPerFull", Kind: "int", Help: "the longest chain: the next backup is a full one after this many incremental ones (0: always full)", Required: true},
			{Name: "archive-days", Body: "archiveDays", Kind: "int", Help: "days of WAL kept beyond what the oldest kept backup needs (0: from the oldest kept backup on)", Required: true},
			{Name: "keep-restore-points", Body: "keepRestorePoints", Kind: "int", Help: "restore points kept besides those of the kept backups", Required: true}}},
	{Name: "backup run list", Short: "the backup runs, newest first, with the outcome of every group", Op: "listBackupRuns", Items: "items", Paged: true,
		Cols: []Col{{Head: "id", Path: "id"}, {Head: "kind", Path: "kind"}, {Head: "trigger", Path: "trigger"}, {Head: "state", Path: "state"}, {Head: "started", Path: "startedAt"}, {Head: "finished", Path: "finishedAt"}}},
	{Name: "backup run show", Short: "one run: the groups, the restore points around it, what was swept and the control files", Op: "getBackupRun", Args: []ArgSpec{{Name: "RUN", Path: "runId"}}},
	{Name: "backup restore-point list", Short: "the coordinated restore points, newest first", Op: "listRestorePoints", Items: "items", Paged: true,
		Cols: []Col{{Head: "id", Path: "id"}, {Head: "name", Path: "name"}, {Head: "taken", Path: "takenAt"}, {Head: "trigger", Path: "trigger"}, {Head: "state", Path: "state"}}},
	{Name: "backup restore-point show", Short: "one restore point: the LSN of every primary and whether its WAL has arrived", Op: "getRestorePoint", Args: []ArgSpec{{Name: "POINT", Path: "restorePointId"}}},
	{Name: "backup restore-point create", Short: "take a coordinated restore point (starts a task)", Op: "createRestorePoint", Async: true, SendBody: true,
		Flags: []FlagSpec{bf("repository", "repositoryId", "int", "the repository (the default repository when left out)")}},
	{Name: "backup catalog rebuild", Short: "fill the catalogue again from a repository (starts a task)", Op: "rebuildBackupCatalog", Async: true, SendBody: true,
		Flags: []FlagSpec{bf("repository", "repositoryId", "int", "the repository (the default repository when left out)")}},
	{Name: "backup verify", Short: "verify a backup by a test restore: level repository, restore or full (starts a task)", Op: "verifyBackup", Async: true, Args: []ArgSpec{{Name: "BACKUP", Path: "backupId"}},
		Flags: []FlagSpec{{Name: "level", Body: "level", Kind: "string", Help: "repository (the files and the WAL), restore (and a restore to a scratch place) or full (and pg_verifybackup)", Required: true}}},
	{Name: "backup schedule list", Short: "the schedules of backup runs, expiries and restore points", Op: "listBackupSchedules", Items: "items", Paged: true,
		Cols: []Col{{Head: "id", Path: "id"}, {Head: "name", Path: "name"}, {Head: "kind", Path: "kind"}, {Head: "cron", Path: "cron"}, {Head: "zone", Path: "timezone"}, {Head: "enabled", Path: "enabled"}, {Head: "next", Path: "nextRunAt"}}},
	{Name: "backup schedule show", Short: "one schedule with its next time and the reason of its last skipped time", Op: "getBackupSchedule", Args: []ArgSpec{scheduleArg}},
	{Name: "backup schedule create", Short: "add a schedule: kind full, incremental, restorePoint or expire, a cron expression and its time zone", Op: "createBackupSchedule", Args: []ArgSpec{{Name: "NAME", Body: "name"}},
		Flags: scheduleFlags()},
	{Name: "backup schedule update", Short: "replace a schedule (give all of its values again)", Op: "updateBackupSchedule", Args: []ArgSpec{scheduleArg, {Name: "NAME", Body: "name"}},
		Flags: scheduleFlags()},
	{Name: "backup schedule delete", Short: "remove a schedule", Op: "deleteBackupSchedule", Args: []ArgSpec{scheduleArg}, Confirm: "remove the schedule %s"},
	{Name: "backup restore plan", Short: "plan a restore and print its plan with the digest that starts it (changes nothing)", Op: "planRestore", SendBody: true, Flags: restoreFlags(false)},
	{Name: "backup restore table", Short: "restore one table from a backup under a new name, from a plan (starts a task; nothing is overwritten)", Op: "startRestore", Async: true, Fixed: map[string]any{"kind": "table"},
		Flags: append(restoreFlags(true), FlagSpec{Name: "table", Body: "table", Kind: "string", Help: "schema.table of the table to restore (the schema is public when left out)", Required: true})},
	{Name: "backup restore database", Short: "restore one database from a backup under a new name, from a plan (starts a task; nothing is overwritten)", Op: "startRestore", Async: true, Fixed: map[string]any{"kind": "database"},
		Flags: restoreFlags(true)},
	{Name: "backup restore instance", Short: "restore the instance of a group that lost every copy, to the end of its archive, from a plan (starts a task; what was written after the last archived segment is lost)", Op: "startRestore", Async: true,
		Fixed: map[string]any{"kind": "instance", "target.type": "latest"},
		Flags: []FlagSpec{{Name: "group", Body: "groupId", Kind: "int", Help: "the shard group that is restored (never the map group: that is part of the restore of a cluster)", Required: true},
			bf("repository", "repositoryId", "int", "the repository (the default repository when left out)"),
			{Name: "plan-digest", Body: "planDigest", Kind: "string", Help: "the digest that backup restore plan printed", Required: true},
			{Name: "confirm-word", Body: "confirm.word", Kind: "string", Help: "type the word restore", Required: true},
			{Name: "confirm-group", Body: "confirm.groupId", Kind: "int", Help: "type the number of the group again", Required: true},
			{Name: "last-archived-time", Body: "confirm.lastArchivedTime", Kind: "string", Help: "type the time that the plan gives as the end of what survives (RFC 3339 in UTC)", Required: true},
			{Name: "acknowledge-data-loss", Body: "acknowledgeDataLoss", Kind: "bool", Help: "confirm that the data after the last archived segment is lost and that a distributed transaction that touched this group and another may now be partly there", Required: true}}},
	{Name: "backup restore cluster", Short: "restore every group to a restore point, together, from a plan (starts a task; the cluster is down for the duration and what was written after the point is lost)", Op: "startRestore", Async: true,
		Fixed: map[string]any{"kind": "cluster", "target.type": "restorePoint"},
		Flags: []FlagSpec{bf("restore-point", "target.restorePointId", "int", "the id of the restore point that every group goes back to"),
			bf("repository", "repositoryId", "int", "the repository (the default repository when left out)"),
			{Name: "plan-digest", Body: "planDigest", Kind: "string", Help: "the digest that backup restore plan printed", Required: true},
			{Name: "confirm-word", Body: "confirm.word", Kind: "string", Help: "type the word restore", Required: true},
			{Name: "confirm-cluster", Body: "confirm.clusterName", Kind: "string", Help: "type the name of the cluster", Required: true},
			{Name: "confirm-restore-point", Body: "confirm.restorePoint", Kind: "string", Help: "type the name of the restore point", Required: true},
			{Name: "confirm-upgrade", Body: "confirm.upgrade", Kind: "string", Help: "when the plan names an unfinished upgrade of the cluster (the restore ends it), type its id"},
			{Name: "acknowledge-data-loss", Body: "acknowledgeDataLoss", Kind: "bool", Help: "confirm that everything written after the point is lost on every group", Required: true},
			{Name: "acknowledge-downtime", Body: "acknowledgeDowntime", Kind: "bool", Help: "confirm that every group is stopped for the duration", Required: true},
			{Name: "acknowledge-ledger", Body: "acknowledgeLedger", Kind: "bool", Help: "confirm that the ledger chains go back to the point and the publisher refuses to sign until the restore is accepted", Required: true},
			{Name: "acknowledge-sequences", Body: "acknowledgeSequences", Kind: "bool", Help: "confirm that the sequences are raised above what was issued and a value after the point may be issued again where nothing can be read", Required: true},
			{Name: "acknowledge-standbys", Body: "acknowledgeStandbys", Kind: "bool", Help: "confirm that the standbys are rebuilt", Required: true}}},
	{Name: "backup restore resume", Short: "resume a restore that is paused, from the step that failed", Op: "resumeRestore", Args: []ArgSpec{{Name: "RESTORE", Path: "restoreId"}}, Async: true},
	{Name: "backup restore rollback", Short: "put the old data directories back and start the old instances (valid until the restored instance was promoted)", Op: "rollbackRestore", Args: []ArgSpec{{Name: "RESTORE", Path: "restoreId"}},
		Fixed: map[string]any{"confirm": "rollback"}, Async: true, Confirm: "roll restore %s back"},
	{Name: "backup restore takeover", Short: "continue a paused restore on this server when its executor is lost for good", Op: "takeOverRestore", Args: []ArgSpec{{Name: "RESTORE", Path: "restoreId"}},
		Fixed: map[string]any{"confirm": "takeover"}, Async: true, Confirm: "make this server the executor of restore %s"},
	{Name: "backup restore cleanup", Short: "remove the old data directories that a finished restore kept", Op: "cleanupRestore", Args: []ArgSpec{{Name: "RESTORE", Path: "restoreId"}},
		Fixed: map[string]any{"confirm": "cleanup"}, Async: true, Confirm: "remove the old data directories of restore %s"},
	{Name: "backup restore list", Short: "the restores, newest first", Op: "listRestores", Items: "items", Paged: true,
		Cols: []Col{{Head: "id", Path: "id"}, {Head: "kind", Path: "kind"}, {Head: "state", Path: "state"}, {Head: "requested by", Path: "requestedBy"}, {Head: "started", Path: "startedAt"}, {Head: "finished", Path: "finishedAt"}}},
	{Name: "backup restore drill", Short: "the drill report of a restore: the point asked for, the point restored, the last confirmed transaction, the checks and one status (a verified backup alone is untested)", Op: "getRestoreDrill", Args: []ArgSpec{{Name: "RESTORE", Path: "restoreId"}}},
	{Name: "backup restore drills", Short: "the drill reports of the restores, newest first", Op: "listRestoreDrills", Items: "items", Paged: true,
		Cols: []Col{{Head: "restore", Path: "restoreId"}, {Head: "kind", Path: "kind"}, {Head: "state", Path: "state"}, {Head: "status", Path: "status"}, {Head: "finished", Path: "finishedAt"}}},
	{Name: "backup restore show", Short: "one restore with its plan and, when it ended, its report", Op: "getRestore", Args: []ArgSpec{{Name: "RESTORE", Path: "restoreId"}}, Detail: renderRestore},
}

var scheduleArg = ArgSpec{Name: "SCHEDULE", Path: "scheduleId"}

// restoreFlags are the flags of a request to plan or to start a restore; the kind of a start is fixed by the command, the plan names it (--kind).
func restoreFlags(start bool) []FlagSpec {
	out := []FlagSpec{{Name: "target", Body: "target.type", Kind: "string", Help: "where the restore ends: restorePoint (with --restore-point), time (with --time) or latest", Required: true},
		bf("restore-point", "target.restorePointId", "int", "the id of the restore point"), bf("time", "target.time", "string", "the time with a zone, like 2026-12-01T10:30:00Z"),
		bf("group", "groupId", "int", "the shard group that holds the object (needed when the cluster has several)"),
		{Name: "database", Body: "database", Kind: "string", Help: "the database to restore, or that holds the table"},
		{Name: "new-name", Body: "newName", Kind: "string", Help: "the new database, or the new table (a name or schema.name); never the name of an existing object"},
		bf("repository", "repositoryId", "int", "the repository (the default repository when left out)")}
	if start {
		return append(out, FlagSpec{Name: "plan-digest", Body: "planDigest", Kind: "string", Help: "the digest that backup restore plan printed: the restore starts only from a plan that was read", Required: true})
	}
	return append(out, FlagSpec{Name: "kind", Body: "kind", Kind: "string", Help: "table, database, instance or cluster", Required: true}, FlagSpec{Name: "table", Body: "table", Kind: "string", Help: "schema.table, for kind table"})
}

func scheduleFlags() []FlagSpec {
	return []FlagSpec{{Name: "kind", Body: "kind", Kind: "string", Help: "full, incremental, restorePoint or expire", Required: true},
		{Name: "cron", Body: "cron", Kind: "string", Help: "five fields: minute hour day-of-month month day-of-week", Required: true},
		bf("timezone", "timezone", "string", "the time zone of the expression (default UTC)"), bf("repository", "repositoryId", "int", "the repository of a run or an expiry (the default repository when left out)"),
		bf("enabled", "enabled", "bool", "give --enabled=false to keep the schedule without running it"), bf("fallback-to-full", "options.fallbackToFull", "bool", "an incremental schedule takes a failed incremental backup again as a full one")}
}

func init() { specs = append(specs, backupSpecs...) }

// encryptionFlags are the flags that choose how the objects of a new repository are sealed.
func encryptionFlags() []FlagSpec {
	return []FlagSpec{{Name: "encryption", Body: "encryption", Kind: "string", Help: "none, shared-key (the cluster holds the key; the answer shows the recovery sheet once) or public-key (you hold the private key)"},
		{Name: "public-key", Body: "publicKey", Kind: "string", Help: "with public-key: your public key, as 'backup key generate' prints it"}}
}
