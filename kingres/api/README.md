<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# KingresDB management REST API

`openapi.yaml` (OpenAPI 3.1, version 0.62.0) is the contract between the Go backend (`kingresd`) and the
Vue/TypeScript panel and `kingres-cli` (`kingres/control-plane/cmd/kingres-cli`). A running server serves the document of its own build at `GET /api/v1/openapi.yaml` and `/api/v1/openapi.json` (signed in, any role; the release page of a version carries the same file, and `kingres-cli openapi` fetches it). `go generate ./internal/contract` (in `kingres/control-plane`) also writes the compressed copy that `kingresd` embeds, so a change of this file is followed by that command. Lint it and run the mechanical rule check with:

```
npx --yes @redocly/cli@latest lint kingres/api/openapi.yaml     # from the repository root

cd kingres/api && npm install                                  # once: installs the `yaml` parser
node scripts/check-contract.mjs                                  # or: npm run check
```

`scripts/check-contract.mjs` exits 0 when every uniform rule holds and 1 otherwise (each violation is printed). It
enforces: every operation has `operationId`, `summary`, `description`, `tags` and a valid `x-required-role`; every
authenticated operation lists 401, 403, 422 and 503; every operation with a request body or query parameters lists
400; every unauthenticated or setup-token operation lists 429; every operation lists 405; every error response is
`application/problem+json` with `Problem`; every 202 has a `Location` header and a `Task` body; no schema reachable
from a request body has a `readOnly` property that is `required`; every `$ref` resolves; server ids are strings
(`ServerId`); `AuditAction` consists of operation ids plus the closed list of non-operation events and covers every
mutating operation; the default bucket count is 128 (1 to 4096); the durability levels map to
`synchronous_commit` `local`, `on`, `remote_apply`; and the 0.4.0 rules listed in the script (409 on the stop, start,
leave, remove, update-server, server-group and inclusion-proof operations, the new problem codes, the required and
nullable `Server` properties, the members of `InclusionProof` and of the digest document, the required
`NodeStateInfo.setupTask`, the closed update requests). Run it after every change to the contract and in CI.

## Conventions

- **Base path** `/api/v1`. Plural nouns, kebab-case path segments, camelCase JSON properties. Enum values are
  camelCase (`syncApply`, `pendingRebalance`), except PostgreSQL-derived names (`kingres_admin`,
  `scram-sha-256`) and dotted task kinds (`database.create`).
- **Identifiers.** They map to the catalog table `kingres.node` (one row per PostgreSQL instance with `node_id`,
  `group_id`, `host`, `port`, `role`) without arithmetic:

  | Thing | Id | Type | Source |
  |---|---|---|---|
  | Instance | `id` / `instanceId` | integer | `node_id` |
  | Shard group | `id` / `shardGroupId` | integer | `group_id`; **the map group is group 0** (`isMapGroup: true`) |
  | Server | `id` / `serverId` | **string** (`ServerId`) | the distinct `host` value of its instances |
  | Colocation group, task, report, verification, alert | integer | | their own tables |

  A server is a machine, defined as one distinct `host` in `kingres.node`; the catalog has no other notion of a
  server. Its id is that host string exactly as stored (a DNS name or an IP address, IPv6 without brackets). The id
  is opaque: clients compare it for equality and never parse or sort it numerically; it is percent-encoded in URL
  paths. It is a string so that the backend can later register server ids without changing the contract.
  Databases, roles, schemas, tables and server groups are addressed by name. Tables are
  `/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}`.
- **Vocabulary.** *server* = a machine (one host); *instance* = one PostgreSQL instance on it (`kingres.node` row);
  *shard group* = one primary plus its standbys (the map group is the shard group with `group_id` 0 and
  `isMapGroup: true`); *server group* = rack or zone; *bucket* = one hash bucket of a colocation group.
- **Lists** are always an object with `items`. Large lists (tasks, audit, alerts, logs, buckets, tables, roles,
  grants, ledger blocks/digests/verifications, rebalance reports) take `limit` (1 to 500, default 50) and `cursor`
  and return `nextCursor` (null on the last page). The cursor is opaque. Small lists (servers, databases, server
  groups, colocation groups, instances) return everything.
- **Timestamps** are RFC 3339 UTC (`date-time`). Sizes are bytes (`int64`). Hashes are 64 lower-case hex characters.
  Absent optional data is returned as `null` when the property is listed in `required`.
- **`null` means "not available".** Where the backend may legitimately not know a value yet (resource usage,
  uptime, join time, bucket and table sizes, per-database settings and statistics, ledger digest and verification
  details), the response property is nullable and `null` means "not available". The server never invents a zero
  for an unknown value; clients render `null` as "n/a" and never as 0. The changelog lists the nullable
  properties.
- **Requests and responses use separate schemas** wherever a field exists in only one direction (see the
  `...CreateSettings` schemas). A request schema never contains a response-only field, so generated request types
  need nothing the client cannot know.
- **Updates**: `PATCH` is a partial update with `application/json`; nested objects are merged. `PUT` on a
  sub-resource replaces it (`memberships`, `cluster-roles`, `network-access`).
- **Snake-case exception.** `InclusionProof` and `LedgerDigest.chains[].document` are the JSON documents of the
  `kingres_ledger` extension and keep its snake_case member names, so that they can be handed to `kingres-verify`
  unchanged. They are the only such exceptions.
- **Request id.** Servers return `X-Request-Id`; it is copied into `Problem.requestId` and into audit events.

## Errors

All errors are RFC 9457 `application/problem+json` (`Problem`): `type`, `title`, `status`, `detail`, `instance`
plus the machine-readable `code` (enum `ProblemCode`). Clients must branch on `code`. Extensions: `errors[]`
(field-level, for `validation_failed`), `sqlState`/`sqlPosition` (for `sql_error`), `requestId`.

| Status | Meaning | Typical codes |
|---|---|---|
| 400 | Malformed request or schema violation | `bad_request`, `validation_failed` |
| 401 | Not signed in, bad credentials, bad setup token | `unauthenticated`, `invalid_credentials`, `session_expired`, `setup_token_invalid` |
| 403 | Missing cluster role, bad CSRF token, setup call from a non-permitted address | `forbidden`, `csrf_token_invalid` |
| 404 | Unknown resource | `not_found` |
| 405 | Known path, wrong method (transport level, `Allow` header) | `method_not_allowed` |
| 409 | State conflict | `already_exists`, `immutable_field`, `rebalance_in_progress`, `operation_in_progress`, `task_not_cancellable`, `last_admin`, `role_in_use`, `optimistic_lock_failed`, `no_replica_available`, `instance_already_running`, `instance_already_stopped`, `server_owns_buckets`, `server_hosts_map_group`, `last_server`, `server_group_not_empty`, `ledger_entry_pending` |
| 422 | Well-formed but cannot be done | `unprocessable`, `sql_error`, `unsupported_operation`, `node_state_invalid` |
| 429 | Rate limit on unauthenticated endpoints | `rate_limited` |
| 503 | Cannot serve now | `node_uninitialized`, `map_group_unavailable`, `leader_unavailable`, `quorum_unavailable`, `service_unavailable`, `system_database_stopped` |

Unexpected failures return 500 with `code: internal_error` (not listed per operation).

### Shared responses (uniform rule)

Every operation carries the same set of shared responses, so that no client or server has to guess which operation
can answer what. The rule is enforced by `scripts/check-contract.mjs`.

| Response | Carried by | Meaning |
|---|---|---|
| 401 `Unauthorized` | every authenticated operation | not signed in, session expired, bad setup token |
| 403 `Forbidden` | every authenticated operation | missing cluster role (`x-required-role`) or CSRF token; for setup-token operations: caller address not permitted while `localhostOnly` |
| 422 `UnprocessableEntity` | every authenticated operation | semantic problem, `node_state_invalid`, `sql_error`, and **`unsupported_operation`: this server version does not support the operation yet** |
| 503 `ServiceUnavailable` | every operation | node `uninitialized` (all operations except health, `/setup/*`), map group failing over, leader or quorum unavailable, shutting down |
| 400 `BadRequest` | every operation that has a request body or query parameters | invalid JSON, wrong type, unknown or out-of-range parameter |
| 429 `TooManyRequests` | every unauthenticated or setup-token operation | rate limit (`getHealth`, `getReadiness`, `getNodeState`, `login`, `checkSetupToken`, `initCluster`, `joinCluster`) |
| 405 `MethodNotAllowed` | every operation | see "Transport-level responses" |

"Authenticated" means the operation's effective security is not `security: []`. The only exceptions to the
authenticated rule are the four operations with `security: []`: `getHealth`, `getReadiness`, `login` and
`getNodeState`. They list 429 and 503 instead of 401/403/422 (`login` additionally lists its own 401 for bad
credentials and 403 for a role without a cluster role). The setup-token operations (`checkSetupToken`,
`initCluster`, `joinCluster`) are authenticated by the setup token: they list 401, 403, 422, 429 and 503.
Operation-specific responses (404, 409, and so on) are listed where they can occur.

`unsupported_operation` is answered after authentication, CSRF and role checks have passed. A server that does not
implement an operation yet answers 422 with this code for every authenticated operation; clients treat it as
"not available in this version" and not as a user error.

### Transport-level responses

Some responses are produced by the HTTP layer before any operation runs and apply to every path:

- **405 Method Not Allowed**: the path exists but not for this method (for example `DELETE /servers`). The response
  has an `Allow` header listing the supported methods and an `application/problem+json` body with
  `code: method_not_allowed`. It is defined once (`components/responses/MethodNotAllowed`); each operation
  references it only so that generated clients know about it. It is answered before authentication.
- **404** for an unknown path (`code: not_found`) and **500** (`code: internal_error`) are likewise not specific to
  an operation.

## Long-running operations and tasks

Operations that cannot finish within a request (create/drop database, distribute table, add/remove server,
failover, rebalance start, restore preferred primaries, ledger verify, instance start/stop/restart, leave cluster,
init/join cluster, apply network access) return `202 Accepted`, a `Task` body and
`Location: /api/v1/tasks/{taskId}`. Poll `GET /tasks/{taskId}`: `state` is `pending`, `running`, `paused`, `failed`
or `done`; `progress.percent` and `progress.steps[]` give detail; `error` is set when failed; `subject` names the
resource. Tasks are durable and idempotent; a conflicting second request gets 409 `operation_in_progress`.
`POST /tasks/{taskId}/cancel` requests cancellation. A stopped rebalance is `paused` and is resumed by
`POST /rebalance`. The exception is the setup operations, which are followed through `GET /setup/state` (see "Setup
flow").

### Task kinds and subjects

Each task kind has exactly one `subject.type`; `subject.id` is always a string.

| `kind` | `subject.type` | `subject.id` |
|---|---|---|
| `cluster.init`, `cluster.join` | `cluster` | `cluster` |
| `server.add`, `server.remove`, `server.failover`, `server.leave` | `server` | the `ServerId` (for `server.add` and `server.remove` the id the server registers under, which is the host of its address; for `server.leave` this server) |
| `server.failover` (0.10.0 text) | `server` | the `ServerId` that is failed over; the report id is the task id. Steps: `Check that the failover can start`, then per group (`TaskStep.shardGroupId`) `Group <n>: Freeze the group`, `Stop the old primary`, `Wait for the old lease`, `Choose the standby`, `Hand the lease to the new server`, `Promote the standby`, `Make the catalog follow`, `Check the catalog`, `Point the other standbys at the new primary`, `Update the standby records`, `Check synchronous_standby_names`, `Resolve prepared transactions`, `Check that clients arrive`, `Lift the freeze`, then `Write the report`. A task that waits for an operator is `paused` and a repeat of the request resumes it; `Task.cancellable` is false once a standby has been promoted (the point of no return) |
| `certificate.renew`, `certificate.revoke` (0.5.0) | `server` | the `ServerId` whose certificates are renewed or revoked |
| `instance.start`, `instance.stop`, `instance.restart` | `instance` | the instance id (`node_id`) as a decimal string |
| `database.create`, `database.update`, `database.drop` | `database` | the database name |
| `database.approximateAggregates` (0.17.0) | `database` | the database name (the subject of `database.update`; a second `database.*` task on the database is 409 `operation_in_progress`). Steps: `Check the servers`, `Install the extension on server <id>` (one per server), `Verify versions and hashes`, `Apply the database settings`, `Record the settings` |
| `table.setStorage` (0.17.0) | `table` | `database/schema.table`; for one partition (`setPartitionStorage`) `database/schema.partition`. Steps of a table: `Check the table`, `Convert the storage` (the detail says that `ALTER TABLE ... SET ACCESS METHOD` takes an `ACCESS EXCLUSIVE` lock), `Analyze the table`; of a partition: `Check the partition`, `Convert the partition`, `Analyze the partition` |
| `partition.maintain` (0.17.0) | `table` | `database/schema.table`: one run of the time-partitioning policy of the table. Steps: `Begin the run`, `Create partitions`, `Convert partitions`, `Retire partitions`, `Finish the run`. The task's `createdBy` is `system` for a scheduled run and the role for `runPartitionPolicy` |
| `table.distribute`, `table.undistribute`, `table.alter`, `table.partition` | `table` | `database/schema.table` (0.14.0: the table the request named; one table task per colocation group) |
| `database.export` (0.29.0) | `database` | The database name: one unfinished database task per database, and a table task of the database is refused while it runs (and the reverse). Steps: `Check the request`, `Take the structure`, `Normalise the schema`, `Write the data`, `Check the archive`, `Seal`; its `detail` is `transfer <id>` when done. Failing codes of its own: `schema_changed`, `schema_unrecognised` |
| `database.adopt` (0.46.0) | `database` | The name of the database that is adopted: one unfinished database task per database, and (by migration 0051) no task of the same database beside it. Steps: `Check the database again`, `Change the owner` (and `... on server <id>`, only when the request names an owner), `Install the ledger` (and `... on server <id>`, only when the request asks for `optIn` and the extension is absent), `Set the durability` (and `... on server <id>`, only when the request names one), `Register the database`. It creates no database on any server and moves no data; the registry rows are written by the last step |
| `database.snapshot.create` (0.50.0) | `database` | the database name: one unfinished database task per database. Steps: `Check the request`, `Plan the copy`, `Record the closure`, `Close the door`, `Wait for quiet`, `Copy the database`, `Open the source`, `Record the snapshot`; a failure removes the copies by their marker on every group and leaves the snapshot `failed` (`incomplete` when a copy could not be removed) |
| `database.snapshot.delete` (0.50.0) | `snapshot` | `db:<snapshot id>`. Steps: `Check the snapshot`, `Drop the copies` (on every group; a server that has left the cluster is skipped and named in the detail), `Remove the record`; allowed with the part off |
| `database.snapshot.revert` (0.50.0) | `database` | the database name: one unfinished database task per database. Steps: `Check the request`, `Copy the snapshot while the database is open` (method `copyOpen`), `Check the open copy`, `Record the closure`, `Close the door`, `Wait for quiet`, `Copy the database` (method `copy` copies the snapshot here, under the closure), `Check the copy`, `Verify`, `Swap the names`, `Carry the properties`, `End the sessions on the standbys`, `Check the catalog`, `Open the database`, `Finish`. The commit mark `goback-committed:<id>` is the point of no return: before it a cancel or a failure reverts the swap, removes the copy and reopens the database; after it a failure pauses the task as committed and `Resume` goes forward |
| `table.snapshot.create` (0.50.0) | `table` | `<database>/<schema>.<table>`: one unfinished table task per table. Steps: `Check the request`, `Make the snapshot table`, `Copy the rows`, `Check the copy`, `Record the snapshot`; a failure drops the snapshot table and removes the record (the state `failed` is kept for the console to show why, deletable). The source is never changed and its writers do not wait |
| `table.snapshot.revert` (0.50.0) | `table` | `<database>/<schema>.<table>`: one unfinished table task per table. Steps: `Check the request`, `Make the table for the state before` (with `keepBefore`), `Reload the table`, `Check the table`, `Record the going back`. The reload is one transaction: the lock first (`LOCK TABLE`, or `kingres.lock_table_everywhere` on every node), the kept copy, `TRUNCATE`, the colocated `INSERT ... SELECT`, the check of the row count against the snapshot, a marker in the comment of the snapshot table, `COMMIT`; the marker is how a step that lost its leader knows the transaction committed. The mark `reload-committed:<id>` is the point of no return: before it a cancel or a failure leaves the table as it was and drops the kept copy, after it a failure pauses the task as committed and `Resume` goes forward |
| `table.snapshot.delete` (0.50.0) | `snapshot` | `table:<snapshot id>`. Steps: `Check the snapshot`, `Drop the snapshot table`, `Remove the record`; allowed with the part off |
| `database.reopen` (0.50.0) | `database` | the database name: one unfinished database task per database. Step: `Reopen the database` (on every group the recorded connection limit and comment go back and are read back; idempotent; the row of a group is removed when its database is open, the closure row with the last one) |
| `database.clone` (0.50.0) | `database` | the name of the NEW database (the work is done in `kingres_clone_<task id>_<nonce>`): one unfinished database task per database; the source is protected by the exclusion rules, not by the subject. Steps: `Check the request`, `Plan the copy`, `Copy the snapshot` (only a clone from a snapshot, input field `snapshot`: the copy is made while nothing is closed, and the five steps of the closure then do nothing), `Record the closure`, `Close the door`, `Wait for quiet`, `Copy the database`, `Open the source`, `Check the copies`, `Make the copy new`, `Take the final name and check again`, `Open the database`, `Finish`. The commit mark `clone-committed:<private name>` is written at `Open the database`; from then on the task only goes forward and a failure pauses it. Failing codes of its own: `closure_deadline`, `layout_changed`, `in_doubt_transactions`, `ledger_in_use` |
| `database.import` (0.30.0) | `database` | The name of the new database (the final name; the work is done in `kingres_import_<task id>`): one unfinished database task per database. Steps: `Check the archive`, `Create the private database` (and `Create the private database on server <id>` for each other server), `Install the extensions`, `Check the functions`, `Create the tables`, `Distribute the tables`, `Create the views`, `Load the data`, `Create the indexes and constraints`, `Set the sequences`, `Enable the ledger and the policies`, `Verify`, `Take the final name`; its `detail` when done lists the disabled time-partition policies and the ledger chains that started again. Failing codes of its own: `archive_statement_refused`, `foreign_key_violation` |
| `atomicVisibility.setMode` (0.51.0, phase 8) | `database` | The database name: one unfinished task per database, and not while another `database.*` task runs on it. Steps depend on the stage: `Check every node and the stage`, `Mark the cluster not ready and wait for every node to acknowledge` (to and from `off`), `Set the mode <mode> at every shard group`, `Set dtx_window_action to <action> on every node`, `Push the expected settings to every node and wait for the acknowledgements`, `Wait until recording is continuous, then mark the groups and the cluster ready` (`off` to `record`), `Wait for a window without a prepare overrun` and `Check again and set the mode enforce` (`observe` to `enforce`), `Record the change`. Failures carry the `av_*` problem codes |
| `archive.validate` (0.29.0) | `upload` | `<upload id>`. Steps: `Check the upload`, `Read the archive`, `Check the plan`, `Store the report`; the report is stored with the upload and read with `getDataUpload` |
| `table.export`, `table.import` (0.19.0) | `table` | `database/schema.table`: one unfinished task per table. `table.export` steps: `Check the request`, `Read the table class`, `Write the file`, `Seal`; its `detail` is `transfer <id>` when done. `table.import` steps: `Check the upload`, `Check the table`, `Load rows` (load and commit), `Confirm the commit`, `Clean up`; `Task.cancellable` is false once the commit was sent |
| `rebalance` | `cluster` | `cluster` (0.9.0; one rebalance at a time, cluster-wide; the task id is the report id): steps `Check that the cluster can rebalance`, `Compute the plan`, `Move buckets`, `Write the report`; a stopped run is `paused` |
| `schema.distribute`, `schema.move`, `schema.undistribute` (0.15.0) | `schema` | `database/schema`: steps `Check the schema`, `Set REPLICA IDENTITY FULL`, `Make the schema distributed`, `Verify on every server`; `Check the move`, `Copy the data`, `Switch`, `Clean up the old copy`; `Check the schema`, `Move first`, `Make the schema local`, `Verify on every server`; one schema task at a time per schema |
| `bucket.split` (0.15.0) | `bucket` | `database/colocationId/bucket`: steps `Check that the split can start`, `Split the bucket`, `Check the new buckets`; one split per colocation group at a time |
| `replication.restorePreferredPrimaries` | `replication` | `preferred-primaries` (0.10.0: answers `unsupported_operation` until the switchover is built) |
| `ledger.verify` | `ledgerVerification` | the **database name**: the verification id exists only after the run (see `LedgerVerification.taskId`) |
| `ledger.key.create`, `ledger.key.rotate`, `ledger.key.retire`, `ledger.key.revoke`, `ledger.key.distribute` (0.11.0) | `ledgerKey` | `signing`: the signing keys of the ledger; one key task at a time, cluster-wide. `ledger.key.create` makes the first key (generate, store, distribute, event, activate); `ledger.key.rotate` adds the next key and starts the overlap; `ledger.key.retire` and `ledger.key.revoke` end a key; `ledger.key.distribute` brings the holders of the key up to date (started by `kingresd` when the holders change). No private key, seed or passphrase is ever in a step, a detail, a result or an error |
| `ledger.bundle.create`, `ledger.epoch.start`, `ledger.upgrade` (0.11.0; answer `unsupported_operation` until built) | `database` | the database name |
| `replicate.apply` | `replication` | `apply:<operation>:<role or database names>:<unix nanoseconds>`: the task that brings the servers that could not be reached up to date after a role or grant change (one step per server, `TaskStep.detail` names the server it waits for) |
| `networkAccess.apply` | `networkAccess` | `network-access` |
| `secret.rekey` (0.43.0) | `secretStore` | the `ServerId` whose store is moved to a new root key: one rekey per server at a time. |
| `ldapSecret.stage`, `ldapSecret.activate`, `ldapSecret.delete` (0.40.0) | `ldapSecret` | the reference name of the stored LDAP bind password: one unfinished task per reference (a second is 409 `operation_in_progress`). `ldapSecret.stage` steps: `Check the servers`, `Store the staged generation on server <id>` for each server; `ldapSecret.activate`: `Check the servers`, `Promote the staged generation on server <id>` for each server, `Record the activated generation`, `Write pg_hba.conf and reload on server <id>` for each server; `ldapSecret.delete`: `Check the rules`, `Delete on server <id>`, `Leave the reminders`. The password is never in the input or in a step. |
| `extension.install`, `extension.update`, `extension.remove` (0.35.0) | `extension` | `database/name`: one extension task at a time per database (a second is 409 `operation_in_progress`). `extension.install` steps: `Check the registry`, `Check the packages on server <id>` and `Check the requirements on server <id>` (one each per server), `Create the extension on every node`, `Read back on server <id>` (one per server), `Record the extension`. `extension.update` adds `Take a restore point` before the create step; `extension.remove` has `Check the dependents`, `Drop the extension on every node`, `Read back on server <id>`, `Record the removal`. The create, update and drop steps need the sharding extension of phase 15; a cluster that has not got it answers 422 `unsupported_operation` at the request |
| `preload.update`, `preload.check` (0.35.0) | `cluster` | `preload`: the cluster-wide preload list; one preload or configuration task at a time. `preload.update` steps: `Check the libraries on server <id>`, `Write the list on server <id>`, `Record the list`, `Restart instance <n> (<role>) on server <id>` (with `restart`), `Read back`. `preload.check` has the first kind of step only and ends `failed` when any server failed, after all were checked |
| `backup.run`, `backup.expire`, `backup.repository.probe`, `backup.verify`, `backup.restorepoint`, `backup.catalog.rebuild`, `backup.enable`, `backup.disable`, `backup.restore.table`, `backup.restore.database`, `backup.repository.credentials` (0.42.0) | `cluster`, `repository`, `repository-probe`, `repository-credentials`, `backup` | `backup.run`: subject `cluster/backup`, one at a time. `backup.expire`: subject `repository/<id>`. `backup.repository.probe`: subject `repository-probe/<id>`. `backup.verify`: subject `backup/<id>`, never started by itself. `backup.restorepoint`: subject `cluster/backup-restorepoint`. `backup.catalog.rebuild`: subject `cluster/backup-catalog`, never refused by another task. `backup.enable` and `backup.disable`: subject `cluster/backup-enable`, one of the two at a time; the switch-on stages the archive parameters and never restarts an instance. `backup.restore.table` and `backup.restore.database`: subject `cluster/backup-restore`, one restore of any kind at a time; the object is restored into a scratch instance and loaded under a new name, nothing that exists is overwritten. `backup.repository.credentials`: subject `repository-credentials/<id>`, never refused by another task and never refusing one; its input holds the repository and the generation and never a key. All give way to a failover, a server operation, a configuration task and a rebalance and never refuse one of them (SQLSTATE KX013 to KX016, placeholders). |
| `memory.run`, `memory.apply`, `warmup.install` (0.41.0) | `warmup` (`memory.run`: id `run`, one manual run at a time; `warmup.install`: id `database:<name>`), `memory` (`memory.apply`: id `apply`) | Warm-up (phase 20). `memory.run` steps: `Plan the run`, `Warm` (every server of the scope at once, inside a server its instances one after the other), `Record the run`; it only reads, so it takes part in no exclusion and a switch that is turned off ends it canceled. `memory.apply` steps: `Check the plan on server <id>`, `Stage the memory settings on server <id>`, `Record`; its input has `mode` `stage` or `revert`; it stages values that no running instance reads. `warmup.install` installs the two extensions on every node of a database and switches the database on only when every node succeeded, otherwise it undoes what it created |
| `wal.move` (0.41.0) | `walmove` | the `ServerId` whose instances move their WAL to `/var/lib/kingres/wal`: one move per server (not `server`, which is the subject of a failover of the server). The instances of the server are stopped one at a time, their WAL is copied, and they are started again; after the first stop the task is committed and is brought to its end or to its rollback, never left half-done |
| `cluster.upgrade` (0.39.0) | `cluster` | `upgrade`: one unfinished upgrade at a time (409 `upgrade_in_progress`). The step list is frozen (a change is a new kind): `Preflight`, `Receive and verify on server <id>` (one per server), `Take a restore point`, `Switch the routing settings off`, `Install on server <id>` and `Wait for server <id>` (one pair per server, the manager leader's server last), `Migrate the system database`, `Mark the point of no return`, `Update the extensions`, `Switch the routing settings back`, `Restore the atomic visibility modes`, `Restore the preferred primaries`, `Final check`, `Clean the store`. `cancelTask` refuses it (422 `use_cancel_upgrade`); `cancelUpgrade` ends it |
| `cluster.upgrade.image` (0.48.0) | `cluster` | `upgrade`, shared with `cluster.upgrade`: the run of a cluster whose servers all run from the container image, started only by the Kubernetes operator. The step list is frozen: `Preflight`, `Take a restore point`, `Switch the routing settings off`, `Await image on server <id>` and `Wait for server <id>` for every server, `Migrate the system database`, `Update the extensions`, `Switch the routing settings back`, `Restore the atomic visibility modes`, `Restore the preferred primaries`, `Final check`, `Clean the store` |
| `transfer.preflight`, `transfer.out.prepare`, `transfer.out.cutover`, `transfer.out.finish`, `transfer.abandon` (0.52.0) | `transfer` | the numeric id of the transfer (`kingres_cp.live_transfer`); none of them is in a failover exclusion; `transfer.abandon` cannot be canceled, `transfer.out.finish` only before its first step is done, `transfer.out.prepare` until its last step starts |
| `transfer.failoverslots.apply` (0.52.0) | `cluster` | `failover-slots`: applies the settings that make the slots of outgoing transfers follow a failover; it gives way and is in no exclusion |
| `cdc.preflight`, `cdc.prepare`, `cdc.snapshot.table`, `cdc.stop`, `cdc.guard.repair`, `cdc.resumeAfterRestore`, `cdc.release`, `cdc.abandon`, `cdc.cutover.plan`, `cdc.cutover`, `cdc.cutover.cancel`, `cdc.finish` (0.55.0) | `cdc` | the mirror id: one unfinished task per mirror (the mirror is a record with a state and a keeper; a task is a short list of steps around it). None is in a failover exclusion |
| `upgrade.fetch` (0.39.0) | `cluster` | `upgrade-fetch`: fetches the files of a release from GitHub into the store and has every server verify them; installs nothing |
| `config.apply` (0.8.0) | `config` | `cluster`: one configuration task at a time; one step per server (`TaskStep.detail` names the server a step waits for) |
| `config.restart` (0.8.0) | `config` | `restart`: restarts the instances that wait for a restart, one server at a time |
| `standby.reconcile` (0.7.0) | `replication` | `standbys`: adds, removes and rebuilds standby instances until every group has `defaultReplicaCount` of them; the step `standby.register_in_catalog` ends in the step state `skipped` (0.9.0; `done` before) with the task `detail` `skipped: needs kingres_shard 0.5` until `kingresd` registers standbys in the sharding catalog |

`Task.subject` is null only for tasks whose subject is not known (system tasks such as auto-failover use
`server.failover` with the failed server as subject and `createdBy: system`).

## Authentication and roles

- `POST /auth/login` with a PostgreSQL role and password sets the `kingres_session` cookie (security scheme
  `sessionCookie`) and returns the `Session`, including a `csrfToken`. Browsers send it as `X-CSRF-Token` on
  POST/PUT/PATCH/DELETE. With `issueToken: true` the response also holds a bearer `token` (scheme `bearerAuth`) for
  the CLI; bearer requests need no CSRF header. `POST /auth/logout` ends the session; `GET /auth/session` returns it.
- **The CSRF token is fixed per session.** `login` issues it; `GET /auth/session` returns the current token and
  never rotates it (rotation would break parallel requests). A new token exists only after a new `login`. For
  bearer authentication `csrfToken` is null.
- **The session carries the cluster identity.** `Session.clusterId` and `Session.clusterName` (null only when the
  server is not part of a cluster) are returned by `login` and `GET /auth/session` for every role, so an account
  that only has `kingres_stats` can render the application shell.
- The setup endpoints use the `setupToken` scheme (`X-Setup-Token` header). While a node is `uninitialized`, only
  `/healthz`, `/readyz` and `/setup/*` work; everything else returns 503 `node_uninitialized`.
- Every operation has `x-required-role`: `none`, `kingres_stats`, `kingres_readonly`, `kingres_ops` or
  `kingres_admin`. Hierarchy: admin includes ops, ops includes readonly, readonly includes stats (metrics and
  session). `kingres_stats` alone only reaches `/metrics/query` and `/auth/*`. The backend enforces the minimum
  role; the query workbench additionally runs as the caller's PostgreSQL role, so PostgreSQL privileges apply.
- A mutating cluster operation received by a server that is not the manager leader is forwarded to the leader;
  the client sees the leader's response. If the leader cannot be reached: 503 `leader_unavailable`.

## Setup flow

The wizard needs no session and never calls `GET /tasks/{taskId}` before sign-in (that operation needs a session;
the setup token is consumed by a successful init or join, so the final poll could otherwise be 401).

1. `GET /setup/state` (no authentication). `state: uninitialized` shows the wizard; `standalone`/`clustered` shows
   the login page.
2. Optional: `POST /setup/token-check` with `X-Setup-Token` returns 204 for a valid token and 401
   (`setup_token_invalid`) otherwise, without consuming the token and without a body, so the wizard can reject a
   wrong token before the user fills in the form. Rate limited (429).
3. `POST /setup/init-cluster` or `POST /setup/join-cluster` with the setup token returns 202 with a `Task` and a
   `Location`. The wizard ignores both and polls only `GET /setup/state`.
4. `NodeStateInfo.setupTask` is null until a setup request was accepted. From acceptance on it is
   `{ id, kind, state, progressPercent, error }` (kind `cluster.init` or `cluster.join`, state as for tasks, error
   as `TaskError` or null). It stays available after the task finished and after the node left `uninitialized`.
5. Outcomes: `setupTask.state` = `done` and `state` = `standalone` or `clustered`: setup finished, show the login
   page (the token is consumed, `setupTokenRequired` is false). `failed`: the node is still `uninitialized`, the
   token is still valid and `setupTask.error` explains why; the wizard can submit again (a second submit while the
   task runs is 409 `operation_in_progress`).
6. After sign-in the same task is readable with `GET /tasks/{id}` (`setupTask.id`).

## Audit actions

`AuditEvent.action` is the `operationId` of the audited operation (`createDatabase`, `dropDatabase`, `login`,
`executeQuery`, ...), or one of three events that are not an operation: `loginFailed` (a rejected sign-in, also
for an unknown user), `setupTokenRejected` and `autoFailover` (actor `system`; 0.11.0 adds the operations `updateLedgerSettings`, `createLedgerSigningKey`, `retireLedgerSigningKey`, `revokeLedgerSigningKey`, `createLedgerAnchorTarget`, `updateLedgerAnchorTarget`, `deleteLedgerAnchorTarget`, `testLedgerAnchorTarget`, `anchorLedgerNow`, `retryLedgerAnchor`, `createLedgerBundle`, `registerLedgerClientKey`, `revokeLedgerClientKey`, `setTableSignaturePolicy`, `upgradeLedgerExtension` and `acknowledgeLedgerDivergence`, whose entries never hold a key, a passphrase or a credential; 0.10.0 adds the events `failoverGroupStarted`, `failoverGroupPromoted`, `failoverGroupFailed` and `oldPrimaryRebuilt`, resource type `shardGroup`). A denied or failed call of an
operation is recorded under that operation's id with `outcome` `denied` or `failure`. Read-only operations are not
audited except `executeQuery`. The list is the closed enum `AuditAction`, which is also the type of the `action`
filter of `GET /audit`.

## Data transfer (0.19.0)

Tag `Data transfer`: export a table to a CSV file, upload a CSV file, import it into a table. Ten operations (`exportTable`, `importTable`,
`createDataUpload`, `getDataUpload`, `uploadDataChunk`, `deleteDataUpload`, `listDataExports`, `getDataExport`, `downloadDataExport`,
`deleteDataExport`). The design is `kingres/docs/design/data-export-import.md` (phase 14a).

- **Who.** Every operation needs `kingres_admin` and the cluster setting `ClusterSettings.dataTransfer.enabled` (off by default; 403
  `data_transfer_disabled`), and refuses a request that did not arrive over TLS (403 `insecure_transport`). The PostgreSQL privileges of the signed-in role
  (`SELECT` to export, `INSERT` to import) decide what data can be read or written. A staged file belongs to the role that made it: `getDataUpload`, `getDataExport`
  and `downloadDataExport` answer 404 to another role, `listDataExports` lists only the caller's files. `deleteDataExport` also accepts any `kingres_admin`.
  This is defence in depth, not a boundary: an administrator can often become another role.
- **Staged files.** An export and an upload are files on the manager leader, encrypted at rest, with a retention time (`retentionHours`, 24 by default; an
  upload that received nothing for 48 hours, or that was complete and unused for 24 hours, is deleted). Limits: `maxFileBytes` (20 GiB), `stagingQuotaBytes`,
  `maxConcurrent` (2 in the cluster, 1 per role), and an import of at most 2 GiB decompressed (`import_too_large`: split the file).
- **Consistency of an export.** `DataExport.consistency` says, per table, `single-snapshot` (a local table, a reference table, or a distributed table whose buckets are
  all on one group), `per-group` (each group's rows are one snapshot of that group; the groups' snapshots are not one instant) or `per-group-and-partition`.
  Every row was committed. **There is no global snapshot.** Exporting twice and getting the same SHA-256 means nothing changed in between.
- **Streaming operations.** `uploadDataChunk` carries `x-streams: upload` and `downloadDataExport` carries `x-streams: download`. They do not use the 30 s request timeout,
  the 60 s write timeout and the 1 MiB body limit of the other operations; they use an idle limit of 60 s, and a follower relays them to the leader without buffering.
  The checker knows the extension: exactly these two operations carry it, and they carry the headers below.
- **Resumable upload.** `createDataUpload` declares the size and reserves the quota; the client sends chunks with `PATCH` and the header `Upload-Offset`, strictly in
  order, each a multiple of `chunkAlign` (65536) except the last and at most `chunkBytesMax`; 409 `upload_offset_mismatch` answers with the right `Upload-Offset`;
  after a break the client reads `offset` from `getDataUpload`. When the last byte is in the server computes the SHA-256 (`upload_checksum_mismatch` when it differs
  from a declared one) and the upload is `complete`.
- **Download.** `Range` (one range) answers 206 with `Content-Range`; every answer has `Content-Length`, `Accept-Ranges`, `ETag` (the SHA-256),
  `Content-Disposition` (a name the server builds), `Cache-Control: no-store` and `X-Content-Type-Options: nosniff`. 410: expired. 416: bad range.
- **Import is all or nothing.** One transaction: the number of rows PostgreSQL reports must equal the number of records the control plane counted, or nothing is stored. The outcome
  is read from a marker that commits with the rows; only when it cannot be read (a change of leader) does a task fail with `import_outcome_unknown` (not retryable): check the table before repeating.
- **Error text.** No problem, task error, task detail or audit event of a data transfer carries a value, a row, a key or the message of PostgreSQL. The text is a fixed sentence per
  SQLSTATE, the names of the column and the constraint, and the absolute line number.
- **Task codes** (`TaskError.code`): `export_too_large`, `insufficient_disk`, `transfer_quota_exceeded`, `transfer_timeout`, `transfer_leader_changed` (retryable),
  `transfer_session_lost` (retryable), `transfer_key_lost`, `copy_interrupted` (retryable), `row_count_mismatch`, `import_outcome_unknown`, `forbidden`, `cancelled`, `sql_error`; the import finds
  in the file itself: `import_header_mismatch` (`header: match` failed; PostgreSQL checks it at load time and its text is not passed on), `import_end_marker` (with the line),
  `import_record_too_large` (with the line) and `import_too_large` (the decompressed file passes the limit).
- **Identity columns.** The sequences behind the identity or serial columns of a distributed table are node-local: rows loaded without the column from different servers
  can repeat values. List the column in the file. The console should warn for such a table.
- **Audit.** The mutating operations, `downloadDataExport` (a read, audited because data leaves; written when the stream ends), and the system events `dataTransfer.completed` and
  `dataTransfer.purged`. An upload chunk is not an event.

### Database archives (0.29.0)

`exportDatabase` writes one zip archive of a database and `validateDatabaseArchive` checks an uploaded one without touching any database. Importing an archive is a later revision.
The design is `kingres/docs/design/data-export-import.md` (phase 14b).

- **The archive.** Exactly these entries: `manifest.json` (written last, read first), `catalog.json`, `schema/pre-data.sql`, `schema/views.sql`, `schema/post-data.sql` and `data/NNNNN.csv` (one per table that is a standalone table
  or a partition root; leaves are structure only). Data is UTF-8 CSV with `NULL '\N'` and every field quoted, so an empty string and a null differ. The file is a zip file with data descriptors (the shape a streaming writer produces); the validator
  accepts that shape and no other. The checksums find damage; they are **not** signatures. `DataExport.sha256` is the SHA-256 of the whole file.
- **What it does not carry.** Large objects and `oid` or `reg*` columns (422 `large_objects_present` unless acknowledged), roles, tablespaces, policies, rules, event triggers, functions, triggers, publications, foreign objects, extended
  statistics, collations, unlogged tables (422 `schema_unrecognised`, naming the kind), the placement of buckets, the history of the ledger and of the time-partition runs, and node-local sequence state other than the coordinator's.
- **Who and what is checked.** `kingres_admin`, `dataTransfer.enabled`, TLS, and the privileges of the signed-in role on **every** table: the first 20 objects it cannot read are named in the 422 `export_not_readable`.
- **Consistency.** `archive-single-snapshot` when every table is local, reference or on the group of the connection (one `REPEATABLE READ` transaction); otherwise one label per table as for a table export.
  A change of the structure while the export runs fails the task with `schema_changed`. **There is no global snapshot.**
- **The report.** `DataUpload.report` (`ArchiveReport`) after a validation: the versions, the tables by kind, the statements by kind and the ones the shape grammar refused (kind, position, fingerprint; never the text), what the
  archive needs, warnings and `reasons`. An archive that is not valid is a finished task whose report says `valid: false`.

### Database import (0.30.0)

`importDatabase` (`POST /database-imports`) loads a database archive into a **new** database. The design is `kingres/docs/design/data-export-import.md` (phase 14c).

- **The archive is hostile.** The task reads it again from its bytes (the validator, the shape grammar, `expectedSha256`), whatever the state of the upload says. A statement that the shape grammar does not consume completely is never run;
  a refusal is 422 `archive_statement_refused` and names the kind, the position and a fingerprint, never the text. There is no `allowCode` and no `privileges`.
- **As the signed-in role.** Statements run on a connection of the role, one per round trip, with `search_path = pg_catalog`; PostgreSQL's privileges are the guarantee, and a role that is a superuser, replicates, bypasses
  row-level security or reads server files, programs or logs is refused (403 `forbidden`).
- **A private name.** The work is done in `kingres_import_<task id>`; the last step renames it. A failed or cancelled task drops it (not with `keepOnFailure`).
- **Ledger and policies.** Ledger tables start a new chain (`acknowledgeLedgerRestart`); time-partition policies come back disabled.

## Inclusion proofs and `kingres-verify`

`POST /databases/{databaseName}/ledger/inclusion-proofs` answers with the proof document of
`kingres.ledger_inclusion_proof` (see `contrib/kingres_ledger/README.md`, "Inclusion proof") unchanged, with one added
member `shard_group_id` that the verifier ignores. The members are snake_case:

```
format, chain_id, relation (optional), table_id, ledger_txid, seq, op ("I"|"D"), row_hash,
entry_index, entry_count, entry_path[hex], tx_root, user_name, tx_index, tx_path[hex],
block {height, hash_version, prev_hash, tx_merkle_root, tx_count, closed_at_us, block_hash},
chain [ {height, hash_version, prev_hash, tx_merkle_root, tx_count, closed_at_us, block_hash?} ... ],
shard_group_id
```

The leaf of the row is `row_hash` (the entry leaf is derived from it, `seq`, `table_id` and `op`), the paths are lists of
sibling hashes without left/right marks (the side follows from `entry_index` and `tx_index` in trees of `entry_count`
and `block.tx_count` leaves), and the root of the proof is the `block_hash` of a digest of the same chain, reached
through `chain`. There is no digest reference in the proof: the digest is chosen by the verifier and must come from
outside the database (`generateLedgerDigest` returns it as `chains[].document`).

```
curl ... -X POST /api/v1/databases/shop/ledger/inclusion-proofs -d '{"schema":"app","table":"accounts","primaryKey":{"id":1}}' > proof.json
kingres-verify proof --proof proof.json --digest digest.json --table-id 1 --row-hash <hash recomputed from your own copy of the row>
```

The request names the row by `schema`, `table` and the whole primary key; the server reads the row as the signed-in role,
computes `ledger_row_hash` and asks for the proof (`ledgerTxId` selects a removed version of an updatable table,
`op: D` proves its removal). A row that is not in a block yet answers 409 `ledger_entry_pending`.

## Design notes and assumptions

Where the architecture document leaves something open, the simplest option was chosen:

1. **Endpoint names** were redesigned to be resource-oriented: `POST /servers` (add), `DELETE /servers/{id}`
   (remove/drain), `POST /servers/{id}/failover`, `POST /replication/restore-preferred-primaries`,
   `GET/POST /rebalance`, `POST /rebalance/plan`, `POST /rebalance/stop`, grants as `GET/POST /grants` plus
   `POST /grants/revocations` and `POST /grants/template-applications` (a DELETE with a body was avoided),
   settings under `/settings/cluster` and `/settings/network-access`.
2. **Replica count is a cluster setting** (open decision 6). It is writable only through `PATCH /settings/cluster`
   (`defaultReplicaCount`, 0 to 3). `Database.replication.replicaCount` exists only in the response schema
   `ReplicationSettings` (the cluster's current value); the request schemas `ReplicationCreateSettings` and
   `DatabaseUpdateRequest.replication` cannot contain it. The only per-database replication setting is
   `durability`, which is mutable. The levels map to PostgreSQL `synchronous_commit` as follows:

   | `durability` | `synchronous_commit` | A commit waits for |
   |---|---|---|
   | `async` | `local` | the local flush only |
   | `sync` (default) | `on` | the flush on a quorum of synchronous standbys |
   | `syncApply` | `remote_apply` | those standbys to have applied the commit |
3. **Bucket count** defaults to 128, range 1 to 4096, and is immutable after creation (`GET
   /database-create-options` returns the default and the range for the dialog). Other immutable database fields:
   `name`, `encoding`, `lcCollate`, `lcCtype`. Mutable: owner, connection limit, durability, ledger mode and digest
   interval, and sharding from off to on.
4. **One-way switches.** Sharding on a database, the ledger mode (back to `off`), and the cluster feature flags
   can be turned on but never off; a ledger table cannot lose its ledger. `PATCH /databases/{name}` returns 200
   for synchronous changes and 202 + Task when background work is needed (enabling sharding or the ledger).
5. **Table classes.** A table has `classes` (`plain|distributed|reference|ledger`), a `distribution` object
   (null for plain) and a `ledger` object (null if not a ledger table). A table that is distributed and ledger has
   `classes: [distributed, ledger]`; `plain` never combines with the others. Distributing uses
   `PUT .../tables/{table}/distribution`. The table detail (`GET .../tables/{table}`) adds `columns[]` with
   `name`, `type`, `nullable`, `canBeDistributionColumn` and, when false, `distributionBlockedReason`
   (`shardingDisabled`, `tableNotPlain`, `unsupportedType`, `notInUniqueKey`, first applicable wins), so the panel
   can offer only valid distribution columns.
6. **Ledger per shard group.** A sharded database has one chain per shard group; status and blocks are per chain
   (`chains[]`, `shardGroupId`), and a digest contains every chain head plus an `aggregateHash` for sharded
   databases. Digest generation is synchronous (201); verification is a task and also a resource
   (`/ledger/verifications/{id}`). Digest anchoring targets are listed in `anchors[]` (anchoring exists since phase 7). Generating digests and verifying need `kingres_ops`; no operation can turn the ledger off.
7. **Server groups** are named racks/zones, created and deleted via `/server-groups`; membership is set with
   `PATCH /servers/{id}` (`serverGroup`). Deleting a non-empty group is 409 `server_group_not_empty`; a duplicate
   name is 409 `already_exists`; a name that breaks the pattern is 400.
8. **Rebalance** has one cluster-wide lock (409 `rebalance_in_progress`). `maxConcurrentMoves` is 1 to 64 and is recorded as 1 when a start leaves it out (the cluster setting `rebalance.maxConcurrentMoves`, default 4, is a default that is shown and changed in the settings, not what a start without the option records); a run makes one move at a time whatever the value. The plan preview lists at most `moveLimit` moves and always reports totals.
   Removing a server and changing replica count do not rebalance implicitly: `DELETE /servers/{id}` removes a server
   that holds no buckets (409 `server_owns_buckets` otherwise); to empty one, drain it (`POST /servers/{id}/drain`) or set `shouldHaveShards: false` and run
   `POST /rebalance` first. `GET /rebalance` reports `progress` only while a run is active and
   always `lastReport`, the nullable summary of the most recent finished, stopped or failed run.
9. **Auto-failover** settings live in `/settings/cluster` (`enabled`, `timeoutSeconds` 1 to 3600 default 120,
   `maxCount` default 1, read-only `eventsSinceReset`). The counter is reset by a rebalance and by `resetAutoFailoverCounter` (0.10.0).
10. **Network access** is replaced as a whole list with optimistic concurrency (`revision`); applying it on all
    servers is a task. TLS-required mode rejects plain `host` rules. Client certificates are expressed as
    method `cert`.
11. **Roles.** PostgreSQL roles are the only accounts. Membership of ordinary roles and of the four built-in cluster
    roles are separate replace-style sub-resources (`/memberships`, `/cluster-roles`). The last `kingres_admin`
    cannot be removed or disabled. Passwords are write-only and never returned.
12. **Query workbench** executes exactly one statement per request as the signed-in role; SQL errors are 422
    `sql_error` with `sqlState`. Large integers beyond 2^53 and bytea are returned as strings.
13. **Metrics** are one endpoint (`GET /metrics/query`) with a closed metric-name enum; max 5000 points per series.
    The backend answers from a short in-memory history that `kingresd` keeps (there is no bundled metrics store).
14. **Health.** `/healthz` and `/readyz` have no authentication and live under `/api/v1` like everything else. An
    uninitialized node is ready.
15. **Setup.** `GET /setup/state` is unauthenticated, tells the panel whether to show the wizard and reports the
    setup task (see "Setup flow"). `init-cluster` and `join-cluster` return tasks. Server addresses are `host:port`
    of the panel/REST port (default 8091 in the server template, configurable); the port is 1 to 65535.
16. **Idempotency keys** and ETags are not used; durable tasks provide idempotency (see above).
17. **Server identity** is the host of the catalog (see "Identifiers"). `Server.address` is the `host:port` of the
    REST API; its host part normally equals the id but the id, not the address, is the key.
18. **Create-database options.** `GET /database-create-options` lists valid encodings, collations (one list for
    `lcCollate` and `lcCtype`), the default bucket count with range, the default durability, the digest interval
    range and the cluster's replica count.

## Extension management (0.35.0)

Tag `Extensions`: fourteen operations for phase 15 (`kingres/docs/design/extension-management-phase15.md`, ADR 0029).

- **Registry.** `listExtensionCatalog` and `getExtensionCatalogEntry` return the reviewed registry that `kingresd` embeds (`kingres/extensions/extensions.yaml`, generated into Go). Status `supported`,
  `localOnly` or `refused`; a refused entry has a reason and a `KE` SQLSTATE. `getExtensionPackages` reads the bundled files of every server (digest against the registry's; `matches` is null while the registry has no digest).
- **Switches of a database.** `getDatabaseExtensionCatalogue` is the list of switches the console shows (colour, servers, scope, blockers); `planDatabaseExtensionSwitch` is the read-only plan behind a switch (a POST that writes nothing);
  `getDatabaseFeatureSet` is the feature set of the database. They are served from the registry plus live reads of `pg_available_extensions` and `pg_extension` on every server. The feature set says in `source` and `basis` whether a
  row comes from the catalogues (`catalogues`, what `kingresd` reads today) or from the sharding extension's `kingres.feature_set` view (`extensionView`, later); `known: false` marks a feature whose use cannot be read yet.
- **Tasks.** `installDatabaseExtension`, `updateDatabaseExtension` and `removeDatabaseExtension` start tasks. They need the sharding extension's cluster-wide install, which does not exist in every server version: until it does, the request is
  422 `unsupported_operation` and no task is made. There is no cascade and no escape hatch in REST.
- **Preload.** `getPreloadLibraries`, `setPreloadLibraries` (task `preload.update`) and `checkPreloadLibraries` (task `preload.check`) edit the cluster-wide ordered list. The fixed head (`kingres_shard`, `kingres_ledger`, `kingres_columnar`, and the
  first release's `pg_stat_statements` once it is part of the fixed list) is always present and first; the rest follows the registry's rank. Standbys restart first when a library is added, primaries first when one is removed.
- **Delivery is bundled.** Only tested versions ship inside the KingresDB package and image, in the extensions directory of the installed layout; there is no download and no URL anywhere in the registry. `ExtensionCatalogEntry.bundled` and `testedVersion` say what ships; `DatabaseExtensionCatalogueEntry.bundled` and `digestState` (per server in `ExtensionServerState`) say whether the files are there and equal the registry's SHA-256 (`match`, `mismatch`, `missing`, `notApplicable` for contrib and for what is not bundled, `unknown`). Before an extension is switched on the task checks the files on every server: a missing file is 409 `server_requirement_missing` (`KE004`), another digest 409 `extension_version_mismatch` (`KE003`).
- **Refused entries.** The class `refused` marks an extension that is never installed. It duplicates a function of KingresDB (sharding, time partitioning, ledger, columnar storage, sketches, failover): Citus, TimescaleDB, pg_partman, a second columnar engine, pglogical; then `overlaps` names the component and `reason` says so. The entry is visible in the catalogue and never switchable. Until the project owner approves a list, the registry has only the first release's `plpgsql` and `pg_stat_statements` and the refused entries.
- **Escape hatch (provisional).** An extension that the registry does not list can be accepted only when the configuration file of `kingresd` has `extensions-allow-unlisted` (off by default; a restart changes it). Every use is audited with the flag `unsupported`, `ClusterOverview.unsupported` is true while it is on, and it never overrides a refused entry, a locked feature or a ledger lock. No operation of this API sets it.
- **Problem.reasons** has the shape of `blockers` (`code`, `object`, `message`), one entry for each object. **Refused entries** are shown with a disabled switch and their reason (the catalogue entry carries `reason`, `sqlState`, `overlaps` and `preloadLibraries`). `planPreloadLibraries` plans a change of the preload list without a database. `ExtensionSwitchPlan.restartPlan` is set only for state on, with allowed false and the blocker `libraryNotPreloaded`; `libraryPresent` is null for an entry that lists no library file and `ExtensionPackageFiles.digestState` is typed. `AuditEvent.taskId` is filled for every operation that starts a task. In `FeatureState` `locked` wins over `inUse`. `FeatureState.state` is also `unknown` when the use of the feature could not be read on every server (`known` false, `inUseCount` null): nothing is shown as free that was not seen. The blocker `notChecked` says that a check could not be made; it blocks, so `canTurnOn`, `canTurnOff` and `allowed` are false. An update of an extension is not refused for its dependents (only the removal is).
- **Problem codes** are snake_case like the others (`feature_locked`, `extension_not_listed`, `extension_refused`, `server_requirement_missing`, `extension_has_dependents`, `preload_rolled_back`); the design wrote them in camelCase. The
  `KE` SQLSTATE of the sharding extension is in the `detail`.

## Atomic visibility of distributed transactions (0.51.0, phase 8)

Tag `Atomic visibility`: four operations for phase 8 (`kingres/docs/design/phase8-atomic-visibility.md`, the seams in `kingres/docs/design/phase8-av-seams.md`), released in 0.4.0 with the revision 0.51.0. The extension side is `kingres_shard` 0.12, and atomic visibility is **not recognised by a version number** (owner decision R-INT-1 of 2026-11-30): a server checks, on every primary, that the functions and tables that atomic visibility calls exist with the shape of the seams document, and answers `getAtomicVisibility` for a cluster whose primaries lack any of them with
`supported: false` (the node's `detail` says what is missing) and refuses every stage above `off` with 422 `av_objects_missing`.

- **`getAtomicVisibility`** (`GET /databases/{databaseName}/atomic-visibility`, `kingres_readonly`) reads what the manager keeps and what every node says: mode, scope, cluster readiness and its reason, the first group and node that block, one entry per node,
  the effective settings with their problems, the metrics summed over the nodes, the kill switch, and `switch` (what the next stage needs now, with the reasons).
- **`setAtomicVisibility`** (`PUT` on the same path, `kingres_admin`) starts the task `atomicVisibility.setMode` (subject `database`). Going up is one stage at a time (`off`, `record`, `observe`, `enforce`); going down may skip. Refusals carry the code of the first
  reason and every reason in `Problem.reasons`.
- **`killAtomicVisibility`** (`POST /atomic-visibility/kill`) and **`unkillAtomicVisibility`** (`DELETE`), `kingres_admin`: the cluster-wide kill switch, applied to every instance and repeated by the manager for the servers that were away. Not a task.
- **Alerts** `dtxMemberBacklog`, `atomicVisibilityWaitHigh`, `inDoubtDecidedTransaction`, `atomicVisibilityErrorsHigh`, `atomicVisibilityGroupNotReady` (it names the group and the node that block), `dtxWindowOverrun`, `dtxIncident` and `monotonicClockAnomaly`
  (subject `cluster` with `database`; the design's `clockSkew` is not raised: the existing `clockDifference` says when the wall clocks differ).
- **Settings** are the `kingres_shard` settings of the design (`dtx_window`, `av_slop`, `av_wait_timeout`, ...); the answer shows the effective ones and whether they are valid together (`Wt = 2 * (dtx_window + av_slop)`, `av_young_wait >= Wt + dtx_window`,
  `dtx_member_retention >= 2 * Wt`). They are changed with the configuration operations of 0.8.0, not here.

## Changelog

### 0.62.0

Revision for release 0.6.0. 7 operations added (406 operations, 320 paths), new optional fields, enum values and texts. The revision is additive; a client built for 0.61.0 keeps working.

#### Breaking

None.

#### Additive

- **`assessDistribution`** (`POST /databases/{databaseName}/distribution/assessment`, `kingres_admin`; issue 115): one read-only report for a set of proposed distribution keys and planned statements.
- **`getConfigReadiness`** (`GET /config/readiness`, `kingres_readonly`; issue 117): whether a configuration change is effective on every server.
- **`getFailoverRecoveryReport`** (`GET /failover/reports/{reportId}/recovery`), **`listRedundancyEpisodes`** (`GET /replication/redundancy-episodes`), **`recordRecoveryObservation`** (`POST /recovery/observations`, `kingres_ops`), **`getRestoreDrill`** (`GET /backup/restores/{restoreId}/drill`) and **`listRestoreDrills`** (`GET /backup/restore-drills`) (issue 118).
- The value `primaryHeldBack` of `AlertKind` (a primary that is held back by the epoch of its group; issue 120), the value `certificateAuthorityNotEscrowed` (issue 123), and the value `takeGroupEpoch` of `AuditAction` (the local command `kingresd -take-epoch`).
- `oldPrimaryRefused` and `oldPrimaryWaitsFor` on a shard group's lease (issue 120); `ClusterSettings.warnings` (issue 123); `healthReasons` on the cluster overview and summary (issue 126); `UpgradeStatus.method` (issue 127).
- Change data capture: `maxRunners`, `runnerFailures`, `runnerFailing`, `lastRunnerExit` and `lastRunnerExitAt` on the servers of `listCdcServers`, `notes` on the test of a source, and `columnDefaults` in the cutover plan (issue 121).

#### Behaviour

- A copy again of a table of a mirror of a MySQL, MariaDB, SQL Server, Oracle or Db2 source is refused with 503 `runner_unavailable` and no task is made.
- The start of a Debezium mirror and the test of such a source answer 503 `runner_memory_unavailable` when the runner has too little free memory.
- The audit event of every operation that starts a task names it in `taskId` (issue 132).
- `health` of the cluster overview is at least `degraded` when a group is not healthy, a critical alert is open, or the alerts of a server could not be counted (issue 126).

#### Documentation

- The warm-up list operations declare the `409 warmup_disabled` they already answered (issue 133), and the descriptions of the changed operations follow the behaviour above.

### 0.61.0

Revision for the patch release 0.5.6 (the fixes of the GitHub issues 101 to 114 and 116): one operation, one optional field on each of two answers, two problem codes, and texts. 1 operation added (399 operations, 313 paths). The revision is additive; a client built for 0.60.0 keeps working.

#### Breaking

None.

#### Additive

- **`repairRestoredTableLedger`** (`POST /databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/ledger/repair-restored`, role `kingres_admin`; issue 105), with the schema `RepairRestoredTableLedgerRequest` (`mode`, `history` `rename|drop`, `acknowledgeLedgerRestart`), the new value `repairRestoredTableLedger` of `AuditAction`, and 409 `conflict` for a table that is registered or has no orphaned ledger triggers. It puts a table of a database restored from `pg_dump` under a new ledger chain.
- `FailoverPlan.warnings` (optional, a list of strings; issue 111): things to know that do not stop a failover. A cluster of two servers says so there.
- `BackupOverview.runReadiness` (optional; `BackupRunReadiness`: `ready`, `reason` `archiveWaitingForRestart`, `detail` and the `instances` that still wait for the restart; issue 114): whether a backup run can be started now.
- `ProblemCode` has `backup_archive_waiting` (409; `startBackupRun` while an instance still waits for the restart that switches `archive_mode` on; `Problem.instances` names them) and `mirror_targets_database` (409; `dropDatabase` while any mirror of change data capture targets the database).

#### Behaviour

- `startRebalance`, `previewRebalancePlan` and the automatic rebalance plan each sharded database on its own, so the buckets of every database are spread over the servers (issue 110); the number of moves of a preview is the number the run makes, and `movesTotal` of a report is done + failed + skipped.
- `dropDatabase` answers 409 `mirror_targets_database` while a mirror targets the database, in any state of the mirror (before, only an active mirror stopped it).
- `startBackupRun` answers 409 `backup_archive_waiting` between `backup enable` and the restart of the instances, and a scheduled run is skipped with that reason.
- `listDatabases` and `getDatabase` fill `Database.ledgerSummary` from the same source as `getLedgerStatus` (before, `verificationState` and `lastVerifiedBlockHeight` were always null; issue 106).
- `failoverServer` in mode `hard` on the map group is accepted by a server that can authorize the session and reach a majority of the servers, not by the lone survivor of a cluster of two servers; the 503 that a survivor answers now says that its PostgreSQL was stopped by the lease watchdog and what to do (issue 111).

#### Documentation

- The descriptions of `failoverServer`, `dropDatabase`, `startBackupRun`, `Problem.instances` and `Database.ledgerSummary` follow the behaviour above.

### 0.60.0

Revision for the patch release 0.5.5 (console and control-plane fixes found with the screenshots of 0.5.4): one new optional field (additive), and texts. 0 operations added (398 operations, 312 paths), as in 0.59.0. A client built for 0.59.0 keeps working.

#### Breaking

None.

#### Additive

- `StoredSecretKind` lists `cdc-source`, the login of the source of a mirror. Servers of release 0.5.0 and later already sent it in `listSecrets` and `getSecret`; the enum did not name it, so a generated client could reject the answer.
- `LiveTransferIncomingTable.keyColumns` (optional): the columns of the key of the source table (its primary key, or the unique index that is its replica identity), in key order. Absent when the table has no key. A client can check a distribution column against it before it starts the transfer.

#### Behaviour

- `previewLiveTransferIncoming` and `startLiveTransferIncoming` refuse a choice that distributes a table by a column that is not part of its key: the preview carries a blocker `choice_invalid` (`distribution_column_not_in_key`) and the start answers 422 `preflight_failed`. Before, the transfer failed late, while it made the table (SQLSTATE 42P16).
- `GET /cdc/servers` answers `[]` and not `null` for the lists `runners` and `drivers` of a server that has none.
- `listDatabases` and the database counts leave out the private databases of the service (`kingres_transfer_`, `kingres_import_`, `kingres_clone_`, `kingres_snap_` and a database that carries the service's marker); one asked for by name is still answered.
- The downloaded rate of a restore plan (`estimateInputs`) is 0 and `downloadMeasured` false for a repository of the kind `directory`.

#### Documentation

- The description of `listThisServerLogs` says that it lists the log of the PostgreSQL instance only; the log of `kingresd` is in the journal, on the standard output of a container or in `kubectl logs`.

### 0.59.0

Revision for the patch release 0.5.3 (released with 0.5.3): one new value in an enum (additive), and documentation. 0 operations added (398 operations, 312 paths), as in 0.58.0. A client built for 0.58.0 keeps working.

#### Breaking

None.

#### Additive

- `InstalledPackage.name` (the optional packages in `ServerPackageState.packages`, the package state of a server) has the value `kingres-cdc`, the optional package of change data capture. Before 0.5.3 the server never reported it, although the package could be installed. Clients must already tolerate enum values they do not know.

#### Documentation

- The description of `InstalledPackage.name` says that `kingres-cdc` is listed from release 0.5.3.

### 0.58.0

Revision for the patch release 0.5.2: the review of the REST server against its contract (the contract now says what the server answers, and the server refuses what the contract refuses). 1 operation added (398 operations, 312 paths), on top of the 397 of 0.57.0: `deleteBackupRepository` (tag `Backup`, `kingres_admin`; 409 `repository_in_use` while something still needs the repository). A client built for 0.57.0 keeps working for every request it sends that the contract allowed, but **this revision is not only additive**: the items under Breaking are changes that a script written against the loose server of 0.57.0 can hit.

#### Breaking

- `DELETE /databases/{databaseName}` needs the query parameter `confirm` equal to the database name; the contract always required it, the server did not check it. A drop without it is now 400 `validation_failed`.
- `GET /setup/state` of an initialized server no longer carries `address`, `hostname` or `postgresVersion` for a caller without a session. `NodeStateInfo.required` shrank from `state`, `address`, `hostname`, `version`, `postgresVersion`, `setupTokenRequired`, `localhostOnly`, `setupTask` to `state`, `version`, `setupTokenRequired`, `localhostOnly`, `setupTask`. A client that treats the removed members as always present must read them as optional.
- Stricter validation, each a 400 `validation_failed` (or `unknown_property`) where 0.57.0 read the request loosely: a required boolean or number that is left out, a member sent empty (`""`, `0` or `null`) where the contract forbids empty, a member whose key differs in case from the contract (`Mode` for `mode`), a value sent twice where `uniqueItems` holds, a path id below its minimum, a `GET /servers` with a `status` that is not in the enum, and the new limits (`additionalProperties: false` on the closed schemas, the maxima of `stripeRowCount`, `chunkRowCount`, the memory quota and `compressionLevel`, a partition name of at most 63 characters, an S3 endpoint that is link-local, multicast or unspecified, an automatic failover time under 30 seconds, a `sharding.bucketCount` or `ledger.digestIntervalSeconds` of 0, an empty `serverId` or `shardGroupIds`).
- The path parameter `alertId` of `acknowledgeAlert` has `minimum: 1`; `PUT /alerts/0/acknowledgement` is 400, not 404.
- **S3 endpoints in shared address space are refused.** A backup repository or anchor target whose S3 endpoint is, or resolves to, an address in `100.64.0.0/10` (shared address space: carrier-grade NAT, and the range that Tailscale uses) is now refused, like link-local, multicast, unspecified, broadcast and cloud metadata addresses; IPv4 addresses carried in IPv6 forms (`::ffff:a.b.c.d`, the compatible form `::a.b.c.d`, 6to4, Teredo, NAT64) are judged as the IPv4 address they carry. A MinIO or another S3 store that is reached through such an address stops working until it gets an address outside these ranges.

#### Additive

- Operation `deleteBackupRepository` (`DELETE /backup/repositories/{repositoryId}`).
- Partial warm-policy options: `putWarmPolicy` and `previewWarmPolicy` accept a partial `options` object: the request schema is the new `WarmPolicyOptionsInput`, whose members are all optional (`WarmPolicyOptions`, what a policy carries when it is read, is unchanged). A member that is left out keeps the STORED value when the policy exists and takes its default when it is new, so `{"options":{"priority":200}}` leaves a paused table paused. This relaxes a request that 0.57.0 refused, so it is additive.
- `AlertKind` has `archiveAwaitingGroup`; `ProblemCode` has `copy_speed_not_measured`; `executeQuery` answers `notices` (what PostgreSQL sent as notices); `GET /servers` applies its `status` and `serverGroup` filters. Clients must already tolerate alert kinds and problem codes they do not know.
- Every authenticated operation lists the 400 response, which the guard and the path-parameter validators can answer.

#### Documentation

- The operations of the contract state what the server answers: the 409 and 410 answers of `listLedgerClientKeys`, `getLedgerBundle`, `getCaEscrow` and `setCaEscrow`, the limits of the cdc settings, storage, partition policy, memory quota and anchor target names, and the audit actions that the task engines write.

### 0.57.0

Revision for the patch release 0.5.1: one new alert kind, one wider meaning of an existing state, and documentation. The example of `addServer` and the descriptions of `JoinClusterRequest.serverGroup` and `AddServerRequest.serverGroup` said that a server can be placed in a group when it joins or is added; the server has always refused it (422 `unsupported` on `/serverGroup`), so they now say that the member must be null or left out and that the group is set afterwards with `updateServer`. 0 operations added (397 operations, 312 paths), on top of the 397 of 0.56.0. **No change that is not additive:** no operation, schema member, enum value or problem code is added, removed or changes meaning, and a client built for 0.56.0 keeps working. The two new calls of the failover of the map group (`POST /failover/map/attempt` and `GET /failover/map/status`) are internal peer calls of the server-to-server API (`control-plane/internal-api.md`), not operations of this contract. The operation table of `kingres-cli` and the embedded copy of the document are regenerated; the console types need no change (`kingres-cli server add` loses its `--group` flag, which the server refused).

#### Breaking

None.

#### Additive

- `AlertKind` has the value `systemMigrationPending`: the system database of a server could not be migrated for three minutes, so the tables of the new migrations are missing there (issue 87). Clients must already tolerate alert kinds they do not know.
- The `state` of the upgrade status is `mixed` also whenever the servers of the cluster run different builds, not only during an install run (issue 91). The enum is unchanged.

#### Documentation

- The example of `addServer` has no `serverGroup`, and the descriptions of `serverGroup` of `AddServerRequest` and `JoinClusterRequest` say that it must be null or left out and that `updateServer` sets the group afterwards.

### 0.56.0

Revision for phase 25 (change data capture: a permanent read-only mirror of another database, and the cutover; released in 0.5.0). Built on top of 0.55.0 (the incoming direction of the live transfer). Summary for the panel:
33 operations added (397 operations, 312 paths), on top of the 364 of 0.55.0: the tag `Cdc` with `listCdcSources`, `createCdcSource`, `getCdcSource`, `updateCdcSource`, `deleteCdcSource`, `testCdcSource`, `listCdcMirrors`, `createCdcMirror`, `getCdcMirror`, `updateCdcMirror`, `deleteCdcMirror`, `updateCdcMirrorSettings`, `preflightCdcMirror`, `startCdcMirror`, `pauseCdcMirror`, `resumeCdcMirror`, `stopCdcMirror`, `resnapshotCdcMirror`, `listCdcMirrorTables`, `retryCdcTable`, `excludeCdcTable`, `applyCdcTruncate`, `listCdcMirrorEvents`, `repairCdcMirrorGuard`, `resumeCdcMirrorAfterRestore`, `releaseCdcMirrorTables`, `listCdcServers`, `confirmCdcDriver`, `planCdcCutover`, `cutoverCdcMirror`, `getCdcCutover`, `finishCdcMirror` and `cancelCdcCutover`. **No change that is not additive.**

#### Breaking

None.

#### Additive

- `GroupLease.enforcedBy` (optional, nullable `ServerId`; issue 81): the server whose knowledge `GroupLease.enforced` is, the one that runs the primary of the group. `enforced` is now the same on every server (it was `true` only on the server that ran the primary); null means that server could not be asked and `enforced` is then `false` and unknown. A server of 0.55.0 or older does not send it.
- Every operation of the tag needs the cluster setting `cdc.enabled` (403 `cdc_disabled` while it is off) and a request over TLS. `ClusterSettings.cdc` (`CdcSettings`) and `ClusterSettingsUpdateRequest.cdc` (`CdcSettingsUpdate`) hold the settings of design section 15; a value outside its range is 422 `validation_failed` with the field; `cdc.enabled` cannot go off while a mirror is active (409 `mirror_active`).
- The secret of a source (`password`, `clientKey`, `clientCertificate`, `rootCertificate`) is write-only and is kept in the shared credential store as a secret of the kind `cdc-source`; no response has one. A change of the kind, host, port, user, database, container or instance needs the secret again (422 `secret_rebind_required`).
- `updateCdcMirrorSettings` changes `onTruncate` (`block` or `apply`) of a mirror and per table (`inherit`, `block`, `apply`) while the mirror runs; it is audited with the old and the new value.
- Tasks that take time answer 202 with a `Task`: `deleteCdcMirror`, `preflightCdcMirror`, `startCdcMirror`, `stopCdcMirror`, `resnapshotCdcMirror`, `repairCdcMirrorGuard`, `resumeCdcMirrorAfterRestore`, `releaseCdcMirrorTables`, `planCdcCutover`, `cutoverCdcMirror`, `finishCdcMirror` and `cancelCdcCutover`. `TaskKind` has the twelve kinds `cdc.preflight`, `cdc.prepare`, `cdc.snapshot.table`, `cdc.stop`, `cdc.guard.repair`, `cdc.resumeAfterRestore`, `cdc.release`, `cdc.abandon`, `cdc.cutover.plan`, `cdc.cutover`, `cdc.cutover.cancel` and `cdc.finish`, and `TaskSubject.type` has `cdc`; a client that does not know them shows them as sent.
- `ProblemCode` has `cdc_disabled` (403), `mirror_active`, `source_in_use`, `mirror_targets_database` (409; `dropDatabase` while any mirror targets the database, added in 0.61.0), `cutover_not_ready`, `cutover_open`, `settings_not_applicable`, `cutover_not_level`, `finish_committed`, `not_blocked_by_truncate`, `resnapshot_required`, `driver_changed`, `position_lost`, `restore_unsafe` (409), `verification_failed`, `fk_unresolved`, `owner_role_invalid`, `secret_rebind_required`, `durability_async`, `ack_required`, `package_missing`, `driver_missing`, `runner_incompatible`, `source_not_ready`, `source_version_unsupported`, `type_refused`, `tables_without_key`, `name_collision`, `snapshot_too_long`, `not_available_in_container` (422), `runner_unavailable` and `runner_memory_unavailable` (503). `plan_stale`, `preflight_stale`, `address_refused` and `credential_seal_unavailable` are used as they are.
- `AlertKind` has `cdcBehind`, `cdcRetentionRisk`, `cdcRetentionLost`, `cdcBroken`, `cdcStructureChanged`, `cdcTableBlocked`, `cdcCutoverBlocked`, `mirrorGuardBroken`, `cdcRunnerFailing`, `cdcPackageMissing`, `cdcSlotBehind`, `cdcSecretUnsealed`, `cdcConnectionHint` and `cdcReferenceWritable` (a role can write to a mirrored reference table, decision P25-16; `warning`).
- `AuditAction` has the operation ids of the tag that change something and the events `cdc.broken`, `cdc.positionLost`, `cdc.tableBlocked`, `cdc.truncateApplied`, `cdc.guardBroken`, `cdc.cutoverLevel`, `cdc.cutoverVerified` and `cdc.finished` (actor `system`). A change of the cluster settings is audited as `updateClusterSettings` with the member `cdc`.
- Schemas: `CdcSource`, `CdcSourceCreate`, `CdcSourceUpdate`, `CdcSourceTest`, `CdcMirror`, `CdcMirrorCreate`, `CdcMirrorUpdate`, `CdcMirrorSettings`, `CdcMirrorSettingsUpdate`, `CdcMirrorTable`, `CdcEvent`, `CdcServerList`, `CdcCutover`, `CdcCutoverRequest`, `CdcFinishRequest`, `CdcSettings` and `CdcSettingsUpdate`.
- `ConfigParameter.differsInGroup` and `ConfigSummary.differingInGroup` (issue 80, 0.5.0): the parameters that kingresd sets for each instance (the list is in the description of `differsInGroup`) are no longer reported as differing inside a group; no schema changed.
- `planPreloadLibraries` (issue 77, 0.5.0): the blocker `preloadWorkerSlots` for a change that adds `pg_prewarm` on a server that would run too few `max_worker_processes`; the check of `setPreloadLibraries` and the plan read the value of the next start, so a value staged with `applyConfig` counts. `SwitchBlocker.code` is a free string; the list in its description grew by one.
- `createDatabase` (issue 75, 0.5.0): the owner role must exist on every server; a missing one is 422 `unprocessable` at once, naming the server and the role and saying `PATCH /roles/{roleName}`. A step that a server refuses with an error that does not heal (a SQLSTATE of class 22, 23, 28, 2B, 42 or 0A, also in the text of a raw PostgreSQL error) fails the task at once, and the detail of a step that is tried again carries the last error. No schema changed.
- `RoleCreateRequest.passwordVerifier` and `RoleUpdateRequest.passwordVerifier` (issue 76, 0.5.0): a ready SCRAM-SHA-256 verifier `SCRAM-SHA-256$<iterations>:<salt>$<StoredKey>:<ServerKey>` of a role copied from another PostgreSQL, used instead of `password` (both together are 400 `validation_failed`; md5 and other formats are refused with a reason that does not repeat the value). It is write-only and never returned, logged, audited or put in a task detail, and is copied to every server like the verifier made from a password. `updateRole` now says that the role is copied to every server, so a PATCH also brings a role that was made with SQL on one server to the others. Added only; `createDatabase` and the other operations are unchanged.

#### Documentation

The description of every operation of the tag names its codes; design section 16 of `docs/design/cdc-phase25.md` is the text behind them.

### 0.55.0

Revision for the incoming direction of the live transfer (phase 24).
6 operations added (364 operations, 286 paths), on top of the 358 of 0.54.0. **No change that is not additive.**

#### Breaking

None.

#### Additive

- `previewIncomingTransfer` (`POST /live-transfers/incoming/preview`), `startIncomingTransfer` (`POST /live-transfers/incoming`), `getIncomingTransferReport` (`GET /live-transfers/{transferId}/report`), `cutoverIncomingTransfer` (`POST /live-transfers/{transferId}/cutover`), `pauseLiveTransfer` (`POST /live-transfers/{transferId}/pause`) and `resumeLiveTransfer` (`POST /live-transfers/{transferId}/resume`); the shared `listLiveTransfers`, `getLiveTransfer` and `abandonLiveTransfer` serve both directions. A table choice has `ledger` (`append_only` or `updatable`: the table becomes a ledger table at the finish) and the cutover body has `acknowledge` (`not_valid_constraints:<name>`).
- Schemas `LiveTransferIncomingStart`, `LiveTransferIncomingChoice`, `LiveTransferIncomingDistribution`, `LiveTransferIncomingPreview`, `LiveTransferIncomingReport`, `LiveTransferIncomingReportItem`, `LiveTransferIncomingTable` and `LiveTransferIncomingCutover`.
- Problem codes `transfer_not_ready` (409), `cutover_not_level` (409) and `acknowledgement_missing` (422). `AuditAction` gains `previewIncomingTransfer`, `startIncomingTransfer` and `cutoverIncomingTransfer`, `pauseLiveTransfer` and `resumeLiveTransfer`.

#### Documentation

The description of `Problem.code` names the three new codes; the guide `live-transfer.md` describes the incoming direction.

### 0.54.0

Revision for the patch release 0.4.1: the texts of the operations and schemas of phase 8 (atomic visibility and the ledger witnesses and notary) said "not released" or "added in 0.36.0 (not released)"; they now say that they were added in 0.51.0 and released in 0.4.0. 0 operations added (358 operations, 280 paths), on top of the 358 of 0.53.0. **No change that is not additive**: the revision adds two optional members, one problem code and one listed response, and corrects descriptions; no operation, member, enum value or code is removed or changes meaning, and a client built for 0.53.0 keeps working. The console types and the operation table of `kingres-cli` are regenerated.

#### Breaking

None.

#### Additive

- `BucketCounts.unknown` (integer, optional, always present from 0.4.1): buckets of a shard group whose primary could not be asked or runs on a server that is late with its heartbeats; and `ClusterSummary.underReplicatedGroups` (integer, optional, always present from 0.4.1): the shard groups with a live primary and fewer live standbys than the replica count. A server of 0.4.0 does not send them.
- The problem code `no_cluster_role` (403 of `login`): the user name and the password are right and the PostgreSQL role is in no cluster role. Before, the login answered 401 `invalid_credentials`, which read like a wrong password.
- `getWalDirectory` lists the answer 409 (`server_unreachable`: a server that does not answer within 4 seconds, with no `Retry-After`; before, 503 after the full wait).
- `LiveTransferStart.targetAddresses` (array of at most 16 strings, optional): the addresses or networks (CIDR) that the target of an outgoing push connects from; the replication login of the transfer is admitted from them only (a pg_hba.conf rule on every instance, ahead of the administrator's rules). 400 field codes `pattern`, `out_of_range`, `duplicate` per entry. The acknowledgement ids `transfer_role_any_address` (no address given), `wide_target_network` (a network wider than /24 or /64) and the blocker `target_address_refused` are items of the preflight report, not new members of the schema. **The behaviour of a start without `targetAddresses` is not additive:** a client built for 0.53.0 that sends no addresses and only the acknowledgement `trusted_target` is now refused with 422 `preflight_failed` (open acknowledgement `transfer_role_any_address`); it has to add the addresses or the acknowledgement. The schema itself is unchanged for such a client.

#### Documentation

- The descriptions of `getAtomicVisibility`, `setAtomicVisibility`, `killAtomicVisibility`, `unkillAtomicVisibility`, the tag `Atomic visibility`, the problem codes `av_*`, the schemas of atomic visibility and the text of the audit events say "released in 0.4.0" instead of "not released". The schemas that carried the working number 0.36.0 say 0.51.0, the revision in which they entered the contract. This is the "released in 0.4.0" of the phase 8 text of the 0.51.0 entry below; nothing of the contract of 0.4.0 changes.

- The description of `FailoverReadiness` (`ShardGroup.failover`, in the contract since 0.10.0) says what the server computes now: the choice and the data loss verdict of the planner of `failoverServer` on the lag of the last standby check, and the refusals of its preflight that need no call to a server (`failover_in_progress`, `rebalance_in_progress`, `quorum_unavailable`, `cluster_inconsistent`, `no_replica_available`, `standby_unreadable`). It lists the checks that are not made (lease settings, version, watchdog, the synchronous names of the primary, the registration in every database, the real positions) and says that the dry run is the answer that counts. The 0.4.0 server did not send the field at all; no member, enum value or code changes.

### 0.53.0

Revision for issue 66 (the open alert counts of the cluster overview; released in 0.4.0). The number was taken at its merge into the 0.4.0 line, on top of 0.52.0 of phase 24.
0 operations added (358 operations, 280 paths), on top of the 358 of 0.52.0: `getCluster` and `getClusterSummary` answer real counts. **No change that is not additive.**

#### Breaking

None. The members that gain a value (`ClusterOverview.openAlerts` and `ClusterSummary.openAlerts`) were always present and always 0; a client that ignored them is not affected.

#### Additive

- `openAlerts` of `getCluster` counts the alerts in state `open` per severity over **all servers** of the cluster: the set that `listAlerts` with `state=open` lists, including the local alert store of a server whose system database is a standby. Before this revision `critical`, `warning` and `info` were always 0 (issue 66, since 0.1.0).
- `openAlerts.partial` (boolean, optional, present and true only when it applies) and `openAlerts.missingServers` (an array of `MissingServer`, the same item type as `AlertPage.missingServers`): true and named when the count of at least one server is missing. A server that does not answer in time, refuses, or runs a version before 0.53.0 (during an upgrade; it does not know the gathered call) is missing, never counted as zero; the numbers are then the sum over the servers that answered and may be too low. `getCluster` never fails or waits longer than the bound of the other cluster-wide reads because of a server.
- `getClusterSummary`: `openAlerts` is the sum of the three counts (it was always 0); the new optional `openAlertsPartial` (boolean, present and true only when it applies) says that the count of at least one server is missing.
- Between servers the counts travel in the gathered form of `getClusterSummary` (`POST /internal/v1/gather`; not a public operation, no new path).

#### Documentation

- `getCluster`, `getClusterSummary`, `ClusterOverview.openAlerts`, `ClusterSummary` and `MissingServer` say that the counts span all servers and what `partial` means.

### 0.52.0

Revision for phase 24 (live transfer of a database, in and out), the first part: the cluster settings of the feature. The number was taken at its merge into the 0.4.0 integration branch (after 0.51.0 of phase 8). Summary for the panel:
12 operations added (358 operations, 280 paths), on top of the 346 of 0.51.0: `listLiveTransfers`, `startLiveTransfer`, `getLiveTransfer`, `abandonLiveTransfer`, `rotateLiveTransferSecret`, `setLiveTransferSequences` and the six of the connections `listTransferConnections`, `createTransferConnection`, `getTransferConnection`, `updateTransferConnection`, `deleteTransferConnection`, `testTransferConnection` (the new tag `LiveTransfer`); thirteen schemas added, one member added to two existing schemas, nine problem codes and eleven audit actions added; **no change that is not additive**.

#### Breaking

None.

#### Additive

- The connections to other servers (tag `LiveTransfer`): a `source` is read by an incoming transfer and a `target` is written to by an outgoing push. Every operation needs `liveTransfer.enabled` (403 `live_transfer_disabled`) and a request over TLS. The secrets of a connection are write-only and no response has one; the test returns a code and the checks made, never a text of the other server. A change of the host, the port or the user needs the password again.
- Sequences (review of 2026-12-08, F4): `setLiveTransferSequences` (`POST /live-transfers/{transferId}/sequence-settings`, `kingres_admin`, 200 with the result per sequence) sets the sequences of the target ahead of the cluster's now; `LiveTransfer` has `sequencesSetAt` and `sequencesResult`; `LiveTransferAbandon` has `targetGone` (the target will never answer again: it is not contacted and not verified, and its subscriptions and the objects left on it are named in `stateDetail`; not together with `removeTargetTables`, which is 422); `AlertKind` has `liveTransferSequencesFailed`.
- The outgoing push (tag `LiveTransfer`): `listLiveTransfers`, `getLiveTransfer`, `startLiveTransfer` (201; the preflight runs first, the request names every open acknowledgement, always `trusted_target`; 422 `preflight_failed`, 409 `preflight_stale`, 409 `transfer_in_progress`, 422 `validation_failed` with the field code `mode_not_available` for `pull`), `abandonLiveTransfer` (200, the state `abandoning`; 409 `conflict`) and `rotateLiveTransferSecret` (`POST /live-transfers/{transferId}/secret-rotations`, 200 with the transfer, no body, the new password is never returned; 409 `conflict` when the transfer is not copying or streaming, or when the rotation is done but an older role could not be dropped yet (the password is new and the record is complete; the old role has no login by then, the keeper drops it again at every pass until it is gone, and a call made again drops it too; this answered 500 before the run fixes of phase 24), 409 `target_unreachable` when the target does not answer, nothing changed). Schemas `LiveTransfer`, `LiveTransferList`, `LiveTransferStart`, `LiveTransferAbandon`; the audit actions `startLiveTransfer`, `abandonLiveTransfer` and `rotateLiveTransferSecret`.
- `ClusterSettings.liveTransfer` (`LiveTransferSettings`) and `ClusterSettingsUpdateRequest.liveTransfer` (`LiveTransferSettingsUpdate`): the 25 settings of the live transfer (`enabled`, `paused`, `maxActive`, `copyWorkers`, the limits of the copy and of the applier, the caps on retained WAL, the timeouts and `maxOutDays`), each with its range and default. The feature is off until `liveTransfer.enabled` is true.
- `AuditAction` has `liveTransfer.slotDropped`, `liveTransfer.broken` and `liveTransfer.cleanup`, written by the keeper of the live transfer (actor `system`).
- `TaskKind` has `transfer.preflight`, `transfer.out.prepare`, `transfer.out.cutover`, `transfer.out.finish`, `transfer.abandon` and `transfer.failoverslots.apply`, and `TaskSubject.type` has `transfer`; a client that does not know them shows them as sent.
- `AlertKind` has fourteen alerts of the live transfer (the last six are `clusterSlotMissing`, `slotHeadroomLow`, `foreignSlotRetainsWal`, `transferSlotUntracked`, `liveTransferStructureChanged` and `liveTransferConnectionHint`); the first eight are: `liveTransferBehind`, `liveTransferSlotBehind`, `liveTransferBroken`, `liveTransferWaiting`, `liveTransferCleanupLeft`, `liveTransferExpiring`, `liveTransferUnusedLogin` and `liveTransferSecretUnsealed`. The subject of a transfer alert is `transfer:<id>` (read as the `aspect`), with `group:<n>` when it is about one group; a client that does not know the kinds shows them as sent.
- Problem codes `live_transfer_disabled` (403), `transfer_in_progress`, `connection_in_use`, `preflight_stale` (409), `target_unreachable` (409), `preflight_failed` (422), `credential_seal_unavailable`, `address_refused` and `transfer_connection_failed` (422). `updateClusterSettings` answers 422 `credential_seal_unavailable` when `liveTransfer.enabled` is switched on while a server holds no passphrase file, and 409 `transfer_in_progress` when it is switched off while a transfer is active.

- The logins and the replication password are secrets of the shared credential store (kinds `transfer.connection` and `transfer.role`, [credential-store-040](../docs/design/credential-store-040.md)), so the wording of `credential_seal_unavailable` and of the alert `liveTransferSecretUnsealed` changed from "a passphrase file on every server" to "every server that can lead can open the key of the store" (the codes are the same); the acknowledgement `target_may_log_password` is asked at every start of a push whose login is not a superuser of the target (the member `acknowledge` of `LiveTransferStart` is a list of ids and gains no schema change).

#### Documentation

The descriptions of `updateClusterSettings`, `ProblemCode` and the two schemas say so; the console has a "Live transfer" block in Settings, and `kingres-cli live-transfer settings` and `live-transfer set` read and change it.

### 0.51.0

Revision for phase 8 (the multi-node ledger and atomic visibility of distributed transactions; released in 0.4.0, after phase 23). It is the one revision that two phase 8 lines built under the working numbers 0.80.0 (witnesses and notary of the ledger) and 0.81.0 (atomic visibility). Summary for the panel and for `kingres-cli`:
16 operations added (346 operations, 272 paths), on top of the 330 of 0.50.0: 12 of the ledger line and 4 of atomic visibility; one task kind, eleven problem codes, fifteen alert kinds, eleven audit actions and five audit events added; two optional members added to `LedgerAggregate`; two optional query parameters on `getLedgerTrustFile`; **no change that is not additive**.

#### Breaking

None.

#### Additive

Atomic visibility (built first as 0.81.0):

- Tag `Atomic visibility` with `getAtomicVisibility`, `setAtomicVisibility`, `killAtomicVisibility` and `unkillAtomicVisibility`.
- `TaskKind` has `atomicVisibility.setMode` (subject type `database`, id the database name: one unfinished task per database, and not while another `database.*` task runs on it).
- `ProblemCode` has `av_objects_missing` (422), `av_node_unreachable`, `av_cluster_not_ready`, `av_settings_differ`, `av_window_action`, `av_overrun_recent`, `av_prepared_too_old`, `av_invalid_transition` and `av_ack_timeout` (409). The refusals of `setAtomicVisibility`
  carry every reason in `Problem.reasons` (the shape of `TableBlocker`).
- `AlertKind` has `dtxMemberBacklog`, `atomicVisibilityWaitHigh`, `inDoubtDecidedTransaction`, `atomicVisibilityErrorsHigh`, `atomicVisibilityGroupNotReady`, `dtxWindowOverrun`, `dtxIncident` and `monotonicClockAnomaly`.
- `AuditAction` has the operation ids `setAtomicVisibility`, `killAtomicVisibility` and `unkillAtomicVisibility` and the events `atomicVisibilityNotReady`, `atomicVisibilityReady`, `atomicVisibilityModeChanged`, `atomicVisibilityKillApplied` and `atomicVisibilityPromotion`.
- Schemas: `AtomicVisibility`, `AtomicVisibilityNode`, `AtomicVisibilityBlocking`, `AtomicVisibilitySettings`, `AtomicVisibilityMetric`, `AtomicVisibilityKill`, `AtomicVisibilitySwitch`, `AtomicVisibilityReason` and `SetAtomicVisibilityRequest` (closed).

Witnesses and notary of the ledger (built first as 0.80.0):

- `listLedgerWitnesses` (`GET /ledger/witnesses`), `addLedgerWitness` (`POST`), `updateLedgerWitness` (`PATCH /ledger/witnesses/{witnessId}`), `removeLedgerWitness` (`DELETE`), `updateLedgerWitnessSettings` (`PUT /ledger/witness-settings`) and `getLedgerWitnessPolicy` (`GET /ledger/witness-policy`). Tag `Ledger`; the reads are `kingres_readonly`, the changes `kingres_admin`; all run on the manager leader.
- `LedgerAggregate` gains the optional `witnessCosignatures` and `witnessSummary`; they are absent when the cluster lists no witness. The checkpoint file of the publication carries the cosignature lines of the witnesses as extra signature lines after those of the log.
- `abandonLedgerAggregateEpochStart` (`POST /databases/{databaseName}/ledger/aggregate-epoch/abandon`) and `resendLedgerAggregateEpochClosing` (`POST /databases/{databaseName}/ledger/aggregate-epoch/resend`), both `kingres_admin`: a start of a new epoch freezes the aggregate log at the head it chose; abandon removes the freeze when no witness recorded the closing statement, resend sends the statement again to the witnesses that are behind at any time. `LedgerAggregateEpoch` gains `frozen` and `frozenHead`. Alert kind `ledgerEpochStartFrozen` (a freeze that lasts more than five minutes). Audit actions `abandonLedgerAggregateEpochStart` and `resendLedgerAggregateEpochClosing`.
- `getLedgerNotary` (`GET /ledger/notary`, `kingres_readonly`) and `updateLedgerNotarySettings` (`PUT /ledger/notary-settings`, `kingres_admin`): the state of the notary as the manager leader knows it (the node, the process kingresd supervises, every aggregate log with its phase at the notary) and the switch of the submitter, off by default. `AlertKind` gains `ledgerNotaryStalled`, `ledgerNotaryEquivocation` and `ledgerNotaryRefused`; `AuditAction` gains `updateLedgerNotarySettings`. The registration proof of the notary is a file of the publication (`notary-proof.json` beside the checkpoint of an aggregate log, and in a bundle), not an operation.
- `getLedgerTrustFile` gains the optional query parameter `witnessPolicy` (boolean, default false): with `true` the download also has the member `witness_policy` (the value of `getLedgerWitnessPolicy`), added after the last member the signer wrote; 400 for a value that is not a boolean and `ledger_witness_policy_invalid` (422) when the threshold is 0 or the policy is not valid. `LedgerTrustFile` gains the optional member `witness_policy`. Without the parameter the file is unchanged.
- `getLedgerTrustFile` also gains the optional query parameter `notaryPolicy` (boolean, default false): with `true` the download also has the member `notary_policy` (the chain id and the validator set that the stored registration proofs of the notary name, pinned at the time of the download, trust period 720 hours, maximum notary age 24 hours, `independent_of_log_operator` false), added after the members before it (the witness policy, when asked for too); 400 for a value that is not a boolean, 409 `conflict` when no registration proof is stored yet or the stored proofs name different sets, 422 `unsupported_operation` on a server without the notary. `LedgerTrustFile` gains the optional member `notary_policy`. The member is the operator's statement; an auditor who needs protection from the operator takes the validator set from a channel of his own.
- `getLedgerAggregateEpoch` (`GET /databases/{databaseName}/ledger/aggregate-epoch`) and `startLedgerAggregateEpoch` (`POST`, `kingres_admin`): after a restore of the system database that the operator accepted, the witnesses refuse the forked aggregate log; the operator reads the next origin, declares it as a successor at every witness and starts a new epoch (a new aggregate log under a new origin of the same prefix, accepted by the witnesses through a closing statement). The answer of the start lists the witnesses that recorded the statement and those that did not. The problem code `ledger_epoch_refused` (409) says that nothing was changed. `AuditAction` gains `startLedgerAggregateEpoch`.
- `AuditAction` also gains `addLedgerWitness`, `updateLedgerWitness`, `removeLedgerWitness` and `updateLedgerWitnessSettings`. `AlertKind` gains `ledgerWitnessRefused`, `ledgerWitnessBelowThreshold` and `ledgerWitnessStale`. `ProblemCode` gains `ledger_witness_policy_invalid` (422).

#### Documentation

- The section "Atomic visibility of distributed transactions" says what is served now and what waits for the objects of the extension (checked by their presence, not by a version number). The table "Task kinds and subjects" has the new kind.
- What witnesses prove: a witness run by the operator or by the project is one trust domain with the operator. `LedgerWitnessSummary` counts the witnesses that are stated independent, and its `statement` is the text the console shows.

### 0.50.0

Revision for phase 23 (clone and snapshot of a database and of a table), written first so that the control plane, the console and the CLI are built against it. Summary for the panel:
22 operations added (330 operations, 261 paths), on top of the 41 of 0.49.0 below: `getCloneSnapshotSettings`, `updateCloneSnapshotSettings`, `getDatabaseClonePlan`, `reopenDatabase`, `cloneDatabase`, `listDatabaseSnapshots`, `createDatabaseSnapshot`, `getDatabaseSnapshot`, `updateDatabaseSnapshot` and `deleteDatabaseSnapshot`, `getDatabaseSnapshotGoBackPlan` and `revertDatabaseToSnapshot`, `listOrphanDatabaseSnapshots`, `cloneDatabaseFromSnapshot`, `listTableSnapshots`, `getTableSnapshotPlan`, `createTableSnapshot`, `getTableSnapshot`, `updateTableSnapshot`, `deleteTableSnapshot`, `getTableSnapshotGoBackPlan` and `revertTableToSnapshot`; thirty-one schemas, twelve audit actions, eight task kinds and 31 problem codes added; **no change that is not additive**. The other operations of the phase are added to this revision as they are built.

#### Breaking

None.

#### Additive

- Tag `Settings` has `getCloneSnapshotSettings` (`GET /settings/clone-snapshot`, `kingres_readonly`) and `updateCloneSnapshotSettings` (`PUT /settings/clone-snapshot`, `kingres_admin`, audit action `updateCloneSnapshotSettings`). The three switches `clone.enabled`, `databaseSnapshots.enabled` and `tableSnapshots.enabled` are off until an administrator turns them on; every other member is a limit with its range and default in the schema. A change applies to the next task. Every member of the update is optional, a member that is not in the schema and a value outside its range are 400 `validation_failed` (every refused field is reported at once).
- Schemas `CloneSnapshotSettings` and `CloneSnapshotSettingsUpdate` (closed). `AuditAction` has `updateCloneSnapshotSettings`.
- Tag `Databases` has `reopenDatabase` (`POST /databases/{databaseName}/reopen`, `kingres_admin`, audit action `reopenDatabase`, 202 with the task `database.reopen`): it puts back a database that a clone or a snapshot left closed (the connection limit and the comment that were recorded before the closure, on every group), also from the stamp `kingres-closure:<task>:<nonce>:<limit>` when the record is lost. Always allowed, also while `clone.enabled` is off. 404 `not_found` when the database is not closed, 409 `closure_task_running` while the task that closed it is alive. `TaskKind` has `database.reopen` (subject `database`, the name of the database).
- Tag `Databases` has `getDatabaseClonePlan` (`GET /databases/{databaseName}/clone-plan?mode=data|structure&from=<snapshotId>&strategy=`, `kingres_ops`): what a clone would do, per server and instance (the strategy, the space before and after the worst case, the estimated closed time and its basis, the replay of each standby, what is carried and what is left out, the warnings and the refusals). **A `GET` with a side effect**: each server writes and removes a few files below the data directory of each instance to probe the file system; the result is kept ten minutes per instance, and a plan of one database asked more than once in ten seconds is 429 `rate_limited`. 403 `clone_snapshot_disabled` while `clone.enabled` is off. Schemas `ClonePlan`, `ClonePlanServer`, `ClonePlanInstance` and `ClonePlanNote`.
- Tag `Databases` has `cloneDatabase` (`POST /databases/{databaseName}/clone`, `kingres_admin`, audit action `cloneDatabase`, 202 with the task `database.clone`): a copy of the database by its files, the source closed on every server while they are copied. The body (`CloneDatabaseRequest`, closed) must acknowledge the closure and give the estimate of the plan (`expectedClosedSecondsMax`); only `mode: data` in this revision. `TaskKind` has `database.clone` (subject `database`, the new name).
- Tag `Databases` has the snapshots of a database (design 12): `listDatabaseSnapshots` (`GET /databases/{databaseName}/snapshots`, `kingres_readonly`, at most 50, with the limits against what the database holds), `createDatabaseSnapshot` (`POST`, `kingres_admin`, audit action `createDatabaseSnapshot`, 202 with the task `database.snapshot.create`; the database is closed while it is copied, the body confirms it as a clone does; 409 `snapshot_limit` for the count and for the share of the fullest disk), `getDatabaseSnapshot` (`GET /databases/{databaseName}/snapshots/{snapshotId}`), `updateDatabaseSnapshot` (`PATCH`, `kingres_admin`, `label`, `note` and `expiresAt` only, null clears the date) and `deleteDatabaseSnapshot` (`DELETE`, `confirm` is the label or the id, 202 with the task `database.snapshot.delete`, subject type `snapshot`, id `db:<id>`; allowed with the part off and never held up by a layout task, a failover or a closure). A snapshot is a copy that accepts no connection, kept on the same servers: **it is not a backup**. Nothing expires unless an administrator gives a date (`expireAfterDays` of the request or of the setting, or `expiresAt` of the update). Schemas `DatabaseSnapshotRequest`, `DatabaseSnapshotUpdate`, `DatabaseSnapshot`, `DatabaseSnapshotSize`, `DatabaseSnapshotTopology`, `DatabaseSnapshotLimits` and `DatabaseSnapshotList`. `Database` has `snapshotCount`; `ClonePlanInstance` has `dataDirTotalBytes`; `getDatabaseClonePlan` has the query parameter `for` (`clone` or `snapshot`); `TaskSubject.type` has `snapshot`.
- Tag `Databases` has going back to a snapshot (design 13): `getDatabaseSnapshotGoBackPlan` (`GET /databases/{databaseName}/snapshots/{snapshotId}/go-back-plan`, `kingres_ops`: the checks of the refusal list, what is lost and the three methods side by side with what each costs now) and `revertDatabaseToSnapshot` (`POST ./go-back`, `kingres_admin`, audit action `revertDatabaseToSnapshot`, 202 with the task `database.snapshot.revert`). The body has `method` (`swap`, `copy` or `copyOpen`: **required, no default**), `confirm` (the exact name of the database) and `acknowledge` (`logicalSlotsLeft`). The database is replaced under a closure and the old one is kept as a snapshot of kind `beforeGoBack` that never expires by itself. Schemas `GoBackRequest`, `GoBackPlan`, `GoBackMethodPlan`, `GoBackCheck` and `GoBackNote`; the reasons in `cannotGoBackBecause` grow by the checks of the plan.
- Tag `Databases` has `cloneDatabaseFromSnapshot` (`POST /databases/{databaseName}/snapshots/{snapshotId}/clone`, `kingres_admin`, audit action `cloneDatabaseFromSnapshot`, 202 with the task `database.clone`; design 12.5): a new database made from a snapshot, the live database neither closed nor touched. The body (`CloneFromSnapshotRequest`, closed) is the one of `cloneDatabase` without the closure confirmation; the registry row comes from the snapshot. 409 `topology_changed`, `snapshot_not_ready`, `ledger_in_use` and the refusals of the plan.
- Tag `Tables` has going back to a snapshot of a table (design 15): `getTableSnapshotGoBackPlan` (`GET .../snapshots/{snapshotId}/go-back-plan?keepBefore=`, `kingres_ops`: the refusals, the lock and its estimate, the cost of the kept state, the publications that would see a TRUNCATE, what is lost) and `revertTableToSnapshot` (`POST .../snapshots/{snapshotId}/go-back`, `kingres_admin`, audit action `revertTableToSnapshot`, 202 with the task `table.snapshot.revert`). The body has `confirm` (`schema.table`), `keepBefore` (default true) and `acknowledge` (`tableReplaced`). The table is emptied and refilled in one transaction under a lock that every reader and writer waits for; the structure and what depends on it are not touched; `canGoBack` of a table snapshot is true for a snapshot that is ready and whose table is as it was. Schemas `TableGoBackRequest`, `TableGoBackPlan`, `TableGoBackLock` and `TableGoBackKeep`.
- Tag `Tables` has the snapshots of a table (design 14): `listTableSnapshots` (`GET .../tables/{tableName}/snapshots`, `kingres_readonly`), `getTableSnapshotPlan` (`GET .../snapshots/plan`, `kingres_ops`: reads the catalog only), `createTableSnapshot` (`POST`, `kingres_admin`, audit action `createTableSnapshot`, 202 with the task `table.snapshot.create`), `getTableSnapshot`, `updateTableSnapshot` (`PATCH`, `label`, `note` and `expiresAt` only, audit action `updateTableSnapshot`) and `deleteTableSnapshot` (`DELETE ...?confirm=`, audit action `deleteTableSnapshot`, task `table.snapshot.delete`, subject type `snapshot`, id `table:<id>`). An ordinary, a reference and a hash-distributed table are supported (the plan's `tableClass` and `cut`: `statement`, or `barrier` for a distributed table, which needs `kingres_shard` 0.11 on every group, 409 `extension_version_required`, and has the free space of the servers checked, 409 `insufficient_disk`); a user-partitioned or columnar table, a partition and the like are 409 `table_not_supported`. `Table` has the optional `snapshotCount`, and the requests of `distributeTable`, `alterTableDistribution`, `setTableStorage`, `setPartitionStorage`, `createTablePartition`, `attachTablePartition` and `detachTablePartition` have the optional `deleteSnapshots` (a query parameter of `undistributeTable` and `dropTablePartition`): true deletes the snapshots of the table first, false (the default) is 409 `table_has_snapshots`. The copy lives in the schema `kingres_snapshot` of the same database, which `listTables`, `listSchemas` and the table count of a database never show.
- `AlertKind` has `databaseClosedStale` (`warning`; subject `database:<name>`): a database that a closure left closed and that no task is putting back. The leader scans for it at its start; `reopenDatabase` clears it.
- `ProblemCode` has the codes of the phase: `clone_snapshot_disabled`, `source_busy`, `database_task_running`, `database_closed`, `closure_task_running`, `closure_deadline`, `plan_changed`, `shared_blocks_required`, `servers_mixed_versions`, `in_doubt_transactions`, `layout_changed`, `server_unreachable`, `sync_apply_in_use`, `ledger_in_use`, `extension_version_required`, `standby_replay_too_long`, `tablespace_in_use`, `truncate_trigger_present`, `snapshot_limit`, `snapshot_not_ready`, `topology_changed`, `settings_changed`, `logical_slots_present`, `table_is_ledger`, `table_not_supported`, `table_has_code`, `table_referenced`, `table_changed`, `table_has_snapshots`, `restore_violates_constraints` and `restore_count_mismatch`; `insufficient_disk` is now used.

#### Documentation

The descriptions of the two operations say that a change applies to the next task and that turning a part off leaves what exists.

### 0.49.0

Revision for phase 22 (the number was taken at its merge into the 0.4.0 integration branch, above 0.48.0 of the image run of the upgrade): the first operations of backup and restore. Summary for the panel:
41 operations added (308 operations, 246 paths): tag `Backup`; fifteen task kinds, twenty-three audit actions and twenty-one problem codes added; **no change that is not additive**.

#### Breaking

None.

#### Additive

- `RestorePlan.upgrade` and `BackupRestoreStartRequest.confirm.upgrade` (the unfinished upgrade of the cluster that a cluster restore names and ends; design 24).
- Tag `Backup` has `getBackupOverview`, `getBackupSettings`, `updateBackupSettings`, `listBackupRepositories`, `createBackupRepository`, `getBackupRepository`, `probeBackupRepository`, `expireBackups` (`dryRun` answers 200 with the plan), `getBackupArchive`, `listBackupLineages`, `listBackups`, `getBackup`, `startBackupRun`, `verifyBackup` the five operations of the schedules (`listBackupSchedules`, `createBackupSchedule`, `getBackupSchedule`, `updateBackupSchedule`, `deleteBackupSchedule`), `listBackupRuns`, `getBackupRun`, `createRestorePoint`, `listRestorePoints`, `getRestorePoint`, `rebuildBackupCatalog`, `enableBackup`, `disableBackup`, `planRestore`, `startRestore`, `listRestores`, `getRestore`, `setBackupRepositoryCredentials` (write-only keys, 202 and the task) `checkBackupKey`, `getBackupRetention` and `setBackupRetention` (the retention policy of one repository: the five numbers it owns, with the two cluster settings shown beside them), and `getServerBackupSettings` and `setServerBackupSettings` (the four settings that one server may override: the push parallelism, the read rate, the scratch memory and the reserve; `getBackupSettings` shows the overrides in `servers`). While the feature is off every one of them but the overview, the settings, `enableBackup` and the three operations that make and read a repository (`listBackupRepositories`, `createBackupRepository`, `getBackupRepository`) answers 409 `backup_disabled`.
- `TaskKind` has `backup.run`, `backup.expire`, `backup.repository.probe`, `backup.verify`, `backup.restorepoint`, `backup.catalog.rebuild`, `backup.enable`, `backup.disable`, `backup.restore.table`, `backup.restore.database`, `backup.restore.instance`, `backup.restore.cluster`, `backup.restore.rollback`, `backup.restore.cleanup` and `backup.repository.credentials`; `AuditAction` has `updateBackupSettings`, `createBackupRepository`, `probeBackupRepository`, `expireBackups`, `startBackupRun`, `verifyBackup`, `createBackupSchedule`, `updateBackupSchedule` and `deleteBackupSchedule`, `createRestorePoint`, `rebuildBackupCatalog`, `enableBackup`, `disableBackup`, `planRestore`, `startRestore`, `resumeRestore`, `rollbackRestore`, `takeOverRestore`, `cleanupRestore`, `setBackupRepositoryCredentials`, `checkBackupKey`, `setBackupRetention` and `setServerBackupSettings`; `ProblemCode` has `backup_disabled`, `backup_setting_conflict`, `repository_belongs_to_another_cluster`, `repository_unreachable` `repository_on_data_disk`, `schedule_interval_too_short`, `wal_device_choice_required`, `target_not_allowed`, `archive_gap`, `topology_changed`, `plan_stale`, `restore_in_progress`, `new_name_exists`, `scratch_no_room`, `restore_promoted`, `older_generation`, `credentials_missing`, `key_check_failed`, `key_sheet_unchecked`, `repository_full` (a directory repository under `repository.fullPercentFree` refuses a new backup run) and `engine_major_mismatch` (the plan refuses a backup of another PostgreSQL major than the servers run); `AlertKind` has `backupOverdue`, `repositoryFull`, `restoreNeedsAttention`, `restoreRunning` and `noVerifiedBackup`. The restore of an instance (`startRestore` with kind `instance`, the typed `confirm`) runs `backup.restore.instance`; `resumeRestore`, `rollbackRestore`, `takeOverRestore` and `cleanupRestore` end or continue a restore that is paused or finished.
- The default of `archive.compression` is `gzip`; `zstd` and `lz4` are in the enum but the helper of this release refuses them.
- `expireBackups` needs `kingres_admin` (it deletes backups and WAL for good; the other operations of a backup stay `kingres_ops`). A table or a database is restored by a person who is not `kingres_admin` only when the role may read the live object (the task fails with `forbidden`); `expireBackups`, `verifyBackup` and `planRestore` answer 409 `credentials_missing` for a repository that is encrypted to a public key (a known limit of this release: no server holds the private key). The task `backup.restore.rollback` and `backup.restore.cleanup` have the subject id `backup-restore`, the one of the restore.

#### Documentation

The descriptions of the operations say what each does and which 409 it answers; the design is `docs/design/backup-restore-phase22.md`.

### 0.48.0

The upgrade of a Kubernetes cluster by the operator (the image run of the upgrade, [ADR 0075](../docs/adr/0075-the-operator-upgrades-a-kubernetes-cluster-by-replacing-pods-in-the-order-of-an-image-run-of-kingresd.md)). Summary for the panel:
0 operations added (267 operations, 215 paths): the Upgrade tag gets the variant of a cluster whose servers all run from the container image. Nothing is removed and nothing that was required becomes more strict.

#### Breaking

None.

#### Additive

- All members are additive and optional. `StartUpgradeRequest` has the optional `driver` (`console`, the default, or `operator`), `approvedBy` and `imageDigest` (the last two only with `driver: operator`, and required with it); `UpgradePreflightRequest` has the optional `driver`. A cluster whose servers all run from the container image is started only by the Kubernetes operator (`driver: operator`); every other start of it is 409 `upgrade_blocked` with the check P3.
- `UpgradeStatus` has `imageRun`, `variant` (`packages`, `image`) and `awaiting` (`UpgradeAwaiting`: `serverId` and `since`; present only while the image run waits for a server to run the new image); `UpgradeServerState` has `fromImage` and `orchestrator`.
- `TaskKind` has `cluster.upgrade.image` (subject `cluster`/`upgrade`, one unfinished upgrade of either kind at a time). Its step list is frozen like the other's: `Preflight`, `Take a restore point`, `Switch the routing settings off`, then `Await image on server <id>` and `Wait for server <id>` for every server, and the same tail. `pauseUpgrade`, `resumeUpgrade`, `cancelUpgrade` and `declareUpgradeConsistent` serve a run of either kind; `cancelTask` refuses both kinds (422 `use_cancel_upgrade`).
- The audit event `upgrade.start` has `variant`, `driver`, `approvedBy` and `imageDigest` in its details for an image run.
- The system database has a migration for the exclusion codes `KX011` and `KX012` of the new kind (migration 0052, no contract effect).

#### Documentation

The design is `kingres/docs/design/kubernetes-upgrade-image-run.md`. The operations of the tag are the same 20; a client that does not know the new members ignores them.


### 0.47.0

The OpenAPI document served by the server (issue 61). Summary for the panel:
2 operations added (267 operations, 215 paths): the tag `Reference` with `getOpenApiYaml` (`GET /openapi.yaml`) and `getOpenApiJson` (`GET /openapi.json`).

#### Breaking

None.

#### Additive

- `getOpenApiYaml` returns the document of record of the build of the server that answers, byte for byte (`application/yaml`); `getOpenApiJson` returns the same document converted once to JSON. Both need a sign-in, any role (`kingres_stats` and up: all four cluster roles); they are not public. `HEAD` is not offered.
- Each representation has a strong `ETag` (`"sha256-<hex>"`, suffix `-gzip` for the gzip variant), `Cache-Control: private, no-cache`, `Vary: Accept-Encoding` and answers `If-None-Match` with 304 and a `Range` request with 206; `Accept-Encoding: gzip` receives the embedded compressed bytes with `Content-Encoding: gzip`.
- During a rolling upgrade two servers answer with two revisions; `info.version` says which. The release page of a version carries the same YAML file (from 0.3.1) and `kingresd -print-openapi` prints it.
- The revision is additive: no schema and no existing operation changes. `kingres-cli openapi` fetches the document (`--format`, `--out`, `--check`).

#### Documentation

- The operator guide says where to fetch the document and how; the limitations and the migration guide no longer say that a server does not serve it.


### 0.46.0

Adoption of an existing database (GitHub issue 59, ADR 0070). Summary for the panel:
3 operations added (265 operations, 213 paths): `listUnmanagedDatabases` (`GET /unmanaged-databases`), `getDatabaseAdoption` (`GET /databases/{databaseName}/adoption`, the read-only preflight) and `adoptDatabase` (`POST /databases/{databaseName}/adopt`, task kind `database.adopt`); `Database.managed` and `Database.adoption`; the problem code `adoption_refused` with `Problem.checks`; the audit action `adoptDatabase`; **no change that is not additive**.

#### Breaking

None.

#### Additive

- The three operations above, all for `kingres_admin`. Adoption registers a database that SQL made (the row of `kingres_cp.database_setting` and the record `kingres_cp.database_adoption`); it creates no database on any server, moves no data, and installs the ledger, changes the owner or sets the durability only when the request asks. A database that already has the ledger is adopted with `ledger.mode: optIn`, after the checks `ledger_stale`, `ledger_chain_shared` and `ledger_verify_failed`. There is no way back in 0.4.0.
- `Database.managed` (always present) and `Database.adoption` (null for a database that the control plane made); `Problem.checks` for `adoption_refused` (409).
- The internal call `POST /internal/v1/database/inspect` (leader to server) and three kinds of `POST /internal/v1/apply` (see `control-plane/internal-api.md`); they are not part of this contract.

#### Documentation

- The three 409 answers of an unmanaged database (`configureApproximateAggregates`, `updateDatabase`, `enableTableLedger`) now say that the database is not managed and point to `POST /databases/{databaseName}/adopt`; their codes (`conflict`) do not change.


### 0.45.0

An empty default partition is accepted by the partition policy (issue 58, [ADR 0069](../docs/adr/0069-a-default-partition-that-is-empty-at-run-time-is-accepted-by-the-partition-policy.md)), with the part of issue 55 that needs the extension. Summary for the panel:
0 operations added (262 operations, 210 paths): fields only, additive.

#### Breaking

None. A table with a default partition, which `putPartitionPolicy` refused with 409 `partition_policy_conflict`, is accepted; a client that showed the refusal no longer sees it.

#### Additive

- `PartitionPolicy` has `defaultPartition` (`PartitionDefaultState`: `name`, `state` one of `none`, `empty`, `clear`, `hasRows`, `notEmpty`, `unknown`, `detail`), null when the table has no default partition.
- A `PartitionAction` of a plan has `defaultPartition` for the ranges to create and the new kind `gap` (a range that the policy would leave with no partition; not an action).
- `PartitionPolicyHealth.problems` has `defaultPartitionHasRows`, `defaultPartitionNotEmpty` and `gapAhead`; `defaultPartitionPresent` stays for a distributed table. `partitionsAhead` counts only the unbroken run of partitions that holds now.
- The refusal of a range by the default partition is an action `failed` of the run (the detail starts with `default_partition_has_rows:` or `default_partition_not_empty:`), the ranges after it are `skipped`, the run is `partial`; retention and conversion go on.

#### Documentation

The design is `kingres/docs/design/empty-default-partition-issue58.md`. The new setting is `kingres_timepart.default_scan_max_mb` of the extension (default 0), not a setting of the control plane.
### 0.44.0

Trusted table owners (issue 57, [ADR 0068](../docs/adr/0068-a-cluster-setting-lists-the-table-owners-that-the-analytics-operations-trust.md)). Summary for the panel:
0 operations added (262 operations, 210 paths): fields only, additive.

#### Breaking

None. `ClusterSettingsUpdateRequest.analytics.allowNonSuperuserOwners` is no longer required to be present in the object (the object needs one of its two members), which only accepts more requests.

#### Additive

- `ClusterSettings.analytics` has `trustedOwners` (the roles whose tables the analytics operations may touch; always present, empty by default) and the read-only `trustedOwnersInfo` (`name`, `exists`, `canLogin`, `identity`, `members`). `allowNonSuperuserOwners` is **deprecated** and keeps its meaning (every role is trusted).
- `ClusterSettingsUpdateRequest.analytics.trustedOwners` takes `add`, `remove` and `allowGroupRole`; the errors are `validation_failed` with the field `/analytics/trustedOwners/add/<index>` and the codes `not_found`, `already_trusted`, `group_role`, `too_many`, `conflict`. An entry is bound to the identity of the role on each server group, not its name.
- `ClusterSettingsUpdateRequest.analytics.trustedOwners.confirmDifferences`, the codes `groups_differ` and `not_bound`, and, in the answer, `trustedOwnersInfo[].boundGroups` and `analytics.trustedOwnersWarnings`: an add is refused when the role of the same name has other attributes or memberships on another server group, unless the administrator confirms it by name.
- `PartitionPolicy` and `TableStoragePreview` have `ownerTrustedBy` (`superuser`, `listed`, `switch` or null); `TableBlocker` has the optional `owner` and the codes `owner_not_trusted` and `trusted_owner_changed`.
- `AlertKind` has `trustedOwnerMissing` (`critical`; subject `aspect` `role:<name>`).
- Every change of an analytics setting is audited with the old and the new list (role names and booleans only), and `deleteRole` of a listed role removes it from the list first and says so in its audit event.

#### Documentation

The design is `kingres/docs/design/trusted-table-owners-issue57.md`.
### 0.43.0

The shared credential store of 0.4.0 (ADR 0067). Summary for the panel:
5 operations added (262 operations, 210 paths): the tag `Secrets` with `listSecrets`, `getSecret`, `discardStagedSecret`, `confirmSecretRotated` and `rekeyServerStore`; the schemas `StoredSecret`, `StoredSecretList`, `StoredSecretKind`, `StoredSecretOwner`, `StoredSecretServerState`, `StoredSecretRotationConfirmation` and `StoredSecretRotationConfirmationResult`; the task kind `secret.rekey`; eight alert kinds (`secretMissing`, `secretBehind`, `secretUnreadable`, `secretBindingMismatch`, `secretReadableByDbRole`, `secretRotationDue`, `secretKeyLocationWarning`, `secretSurroundingsUnsafe`) and eleven audit actions (`secret.stage`, `secret.activate`, `secret.discard`, `secret.delete`, `secret.rekey`, `secret.use`, `secret.unreadable`, `secret.bindingMismatch`, `secret.pushRefused`, `discardStagedSecret`, `confirmSecretRotated`, `rekeyServerStore`).

#### Breaking

None.

#### Additive

- **No operation of the store returns a secret.** The answers carry the kind, the owner, the audience, the generations, a random `version`, who changed the secret and when, when it was last used, and the state on every server (`ok`, `behind`, `missing`, `unreadable`, `bindingMismatch`, `staged`, `unreachable`); no member holds a value, a sealed value or a number derived from one (no fingerprint). Every answer of the store is `Cache-Control: no-store`. The write calls stay with the owner of each kind (a backup repository, a transfer connection, an LDAP rule), which calls the store; there is no generic write.
- `discardStagedSecret` drops a staged generation that was not activated; `confirmSecretRotated` clears the reminder `secretRotationDue` of a server that held a secret and was removed; `rekeyServerStore` starts the task `secret.rekey`.
- The problem codes `secret_servers_unavailable` (a server that cannot be reached or is not level blocks the call and is named), `secret_generation_mismatch` and `secret_in_use` (an owner still references the secret) are the existing codes of the stored LDAP bind password and are used for the same meanings. The release is additive only.

#### Documentation

The design is [credential-store-040.md](../docs/design/credential-store-040.md); the guide chapter is "The credential store" in `docs/guide`.

### 0.42.0

Release 0.3.1. The setup request can carry network access rules, and the texts of several fields were corrected. Summary for the panel:
0 operations added (257 operations, 205 paths); one optional member added to `InitClusterRequest`; **no change that is not additive**, and no type, enum value or problem code changes otherwise (the corrected texts change only the comments of the generated types). The console and `kingres-cli` do not use `initCluster` (it is a setup operation), so neither changes; a client built for 0.41.0 keeps working unchanged.

#### Breaking

None.

#### Additive

- `InitClusterRequest.networkRules` (optional array of `NetworkAccessRule`, at most 50): rules stored as part of revision 1 after the default rules, so that a cluster made by the Kubernetes operator or chart can admit its first clients without a step in the console. Only `hostssl` rules with `scram-sha-256` or `cert` for a network of at least /8 (IPv4) or /32 (IPv6) and no `options` are accepted (400 `validation_failed` on `/networkRules/N/...` otherwise). A client that does not send it gets the default rules, as before.

#### Documentation

- `Health.partitionsAhead` (time partitioning, issue 55): the text now says that the value is the duration from now to the end of the unbroken run of partitions that holds now, that the count stops at the first range that no partition holds, and that it is `PT0S` when no partition holds now. The type stays `string | null`; a server that answers with this text never sends `null`. The console shows `PT0S` like `null` (no coverage).
- `digestId` of the request (`LedgerVerifyRequest`) and of the run record (`LedgerVerification`): the request text says that it names a recorded digest (`kingres.ledger_digest`) to check the chain against, in addition to the chain check, and that null checks no digest; the run record says that `digestId` is the digest the run was checked against, or null. The type is unchanged.
- `acknowledgeClearPassword` (`NetworkRuleOptions` and `LdapBindSecretWriteRequest`) and `setLdapBindSecret`: the text says what 0.3.1 does, namely that the bind password is sealed in the secret store of every server and that `pg_hba.conf` carries only a reference to it (read at login by the preloaded library `kingres_ldap_password`), and what stays exposed to code that runs as the server user. The member keeps its name, its type and its meaning (the administrator has read what stays exposed); it is still required to be `true`.

### 0.41.0

Warm-up (phase 20). Summary for the panel:
31 operations added (257 operations, 205 paths): the tag `Warm-up` with the operations `getWarmup`, `getWarmupSettings`, `updateWarmupSettings`, `pauseAllWarming`, `setServerWarmupSettings`, `getWarmupReport`, `refreshWarmupReport`, `listWarmupDatabases`, `setWarmupDatabase`, `listWarmTables`, `getWarmPolicy`, `putWarmPolicy`, `deleteWarmPolicy`, `previewWarmPolicy`, `adoptWarmPolicy`, `startWarmupRun`, `listWarmupRuns`, `getWarmupRun`, `pauseWarmupRun`, `resumeWarmupRun`, `computeMemoryAdvice`, `calculateMemory`, `applyMemoryAdvice`, `revertStagedMemory`, `getAutoPrewarm`, `stopAutoPrewarm`, `getHostReport`, `refreshHostReport`, `getWalDirectory`, `moveWalDirectory` and `checkSetupMemory`; four task kinds, five alert kinds, twenty audit actions and thirty problem codes added; **no change that is not additive**.

#### Breaking

None.

#### Additive

- Every part of Warm-up is off in a new cluster and in a cluster upgraded from 0.2.x. The master switch `enabled` and the switch of each part (`manual`, `autoPrewarm`, `keeper`, `advice`, `profiles`, `walMove`) are members of `WarmupSettings`, written only by `updateWarmupSettings`; an operation whose part is off answers 409 `warmup_disabled`. `getWarmup`, `getWarmupSettings`, `updateWarmupSettings`, the ways out of what was started before (`getWalDirectory`, `revertStagedMemory`, the cancel and the resume of a move or an apply, `setWarmupDatabase` with `enabled: false`) and `calculateMemory` without `fresh` stay reachable while it is off.
- `TaskKind` has `memory.run`, `memory.apply`, `warmup.install` and `wal.move`; `TaskSubject.type` has `warmup`, `memory` and `walmove`; `AlertKind` has `warmTableBelowTarget`, `warmBudgetExceeded`, `warmupFailing`, `walMoveIncomplete` and `walDirectoryUnrecognised`.
- `AuditAction` has the audited operations above and the events `warmupKeeperPass`, `walMoveLocalRecovery`, `warmupExtensionInstalled` and `warmupExtensionRemoved`.
- `ProblemCode` has thirty codes for Warm-up, listed in the description of the enum (`warmup_disabled` first).
- `WarmupDatabaseRequest.revokePublic` and `WarmupDatabase.installed[].publicExecute` (the report of PUBLIC EXECUTE on the functions of `pg_prewarm` and the one-click revoke on an existing, trusted installation).
- `resumeTask` takes a paused `wal.move` as well as a paused `preload.update` (no new operation, no new schema): the move is entered again and the server goes on from the phase in its state file, so a cause that still holds brings the same pause again; a move whose server does not answer is refused with 503. The pauses `startedWithWarning` and `stopWaitExceeded` had no way on but the cancel.
- The exclusion code `KX012` is raised by the system database when a `wal.move` meets an instance task of its server or an unfinished upgrade; the API answers it as 409 `operation_in_progress`.

#### Documentation

The design is `kingres/docs/design/memory-warmup-phase20.md`. This revision carries the whole contract of the phase; the operations are answered as the build of each part lands, and until then an operation that is not built answers 422 `unsupported_operation`.

### 0.40.0

Revision for phase 16 (build options and package split): three more authentication methods in the network rules, roles that log in without a password, the package state of every server, the language entries of the registry (the mechanics: the package, the confirmation and the reason) and eight alert kinds. Summary for the panel:
7 operations added (226 operations, 180 paths): `getServerPackages`, `listLdapBindSecrets`, `getLdapBindSecretStatus`, `setLdapBindSecret`, `activateLdapBindSecret`, `deleteLdapBindSecret` and `confirmLdapBindPasswordChanged`; four schemas of the package state, one of the rule options and several members added to existing schemas; **no change that is not additive**.

#### Breaking

None.

#### Additive

- `NetworkAccessRule.method` has `gss`, `ldap` and `pam`, `NetworkAccessRule.type` has `hostgssenc` (valid for `gss` only; `ldap` and `pam` need `hostssl`), and the rule has an optional `options` object (`NetworkRuleOptions`, closed: `includeRealm`, `krbRealm`, `map` for `gss`; `scheme`, `servers`, `port`, `startTls`, `prefix`, `suffix`, `baseDn`, `searchAttribute`, `searchFilter` for `ldap`). A rule set that uses a method is refused with 422 while a server of the cluster has no build with it; a server whose build lacks it later writes the rule as `reject`, and `applyStatus[].rejectedRules` lists the positions. `NetworkRuleOptions` also has `bindDn`, `bindPasswordRef` (only together) and `acknowledgeClearPassword`: the search and bind of a service account whose password is stored with `setLdapBindSecret`; the rule names the reference and never carries the password.
- `Role.externalAuth` and `RoleCreateRequest.externalAuth`: a role that logs in without a password verifier; it cannot sign in to the console.
- `getServerPackages` (`GET /servers/packages`, `kingres_readonly`): per server the build options, the optional packages, the state of the keytab file, of the PAM service file and of the LDAP TLS verification; the cluster's required packages and whether the servers differ.
- **0.3.1 opens the gate that this item describes as closed (no contract change; the real fix is the hook library of [docs/design/ldap-password-hook-0.3.1.md](../docs/design/ldap-password-hook-0.3.1.md): `pg_hba.conf` holds a reference and never the password, and the six operations work).** The wording of `acknowledgeClearPassword` below ("clear text in `pg_hba.conf`") is the wording of 0.3.0 and is replaced in 0.42.0 (descriptions only): the field keeps its name and meaning (the administrator has read what stays exposed). The stored LDAP bind password was HELD OUT of 0.3.0 (owner decision of 2026-12-04, ADR 0062; no contract change): `setLdapBindSecret`, `activateLdapBindSecret`, `deleteLdapBindSecret` and `confirmLdapBindPasswordChanged` answer 422 `unsupported_operation` with "Storing an LDAP bind password is not available in this release; it is planned for 0.3.1. Use simple bind or search and bind with an anonymous search.", and a rule that names `bindPasswordRef` is refused with 422 on `/rules/N/options/bindPasswordRef`; the two reads stay and are empty on an install that never stored one. The rest of this item describes what 0.3.1 turns on (decision R-P16-1: the password stands in clear text in `pg_hba.conf` as PostgreSQL requires, and the exposure is told before it is stored): `setLdapBindSecret` (`PUT /settings/ldap-bind-secrets/{secretId}`, write-only `password`, stages a generation and renders nothing), `activateLdapBindSecret` (`POST .../activation`, `generation` required, 409 `secret_generation_mismatch`), `deleteLdapBindSecret` (a tombstone; 409 `secret_in_use` while a rule names it), `confirmLdapBindPasswordChanged` (`POST .../directory-confirmation`), `getLdapBindSecretStatus` and `listLdapBindSecrets` (metadata only: no response schema has a password member). All six need `kingres_admin`. Problem codes `secret_generation_mismatch`, `secret_in_use` and `secret_servers_unavailable` (all 409); task kinds `ldapSecret.stage`, `ldapSecret.activate` and `ldapSecret.delete` (subject type `ldapSecret`); audit actions are the four mutating operation ids.
- Alert kinds `packageSetDiffers`, `authMethodUnavailable`, `kerberosKeytabMissing`, `ldapBindSecretStale` and `ldapTlsUnverified`, `ldapBindPasswordChangeDue` and `ldapRoleNameUnsafe`, and `serverFactsUnreadable` (the facts of a server could not be read for ten minutes; `warning`; cleared when they can be read again); audit actions `language.untrusted.enable`, `language.untrusted.disable` and `package.set.changed`.
- `InstallExtensionRequest.acknowledgeUntrustedLanguage` and `reason` (required by the server for an untrusted language, optional in the schema), the query `reason` of `removeDatabaseExtension`, and the members `package`, `untrustedLanguage` and `untrustedLanguageText` of `ExtensionCatalogEntry`.

#### Documentation

The descriptions of the schemas and of `getServerPackages` say so.

### 0.39.0

Revision of phase 19, the upgrade of a cluster from the console (`kingres/docs/design/cluster-upgrade-phase19.md`, ADR 0038 and 0039). 0.38.0 is the revision of the descriptions of the extensions (0.37.0 added `resumeTask`), so this revision is the next one.
Summary for the panel: 20 operations added (219 operations, 175 paths); two task kinds, ten problem codes, five alert kinds and fourteen audit actions added; **no change that is not additive**.
The four operations of the chunked upload of release files (for a cluster that cannot reach GitHub) are in this revision: `createUpgradeUpload`, `getUpgradeUpload`, `uploadUpgradeChunk` (`x-streams: upload`, the third streaming operation) and `deleteUpgradeUpload`; the problem code `upgrade_upload_order` says that the sums and the note must be uploaded first.

#### Breaking

None.

#### Additive

- Tag `Upgrade` with `createUpgradeUpload`, `getUpgradeUpload`, `uploadUpgradeChunk`, `deleteUpgradeUpload` (chunked upload) and `getUpgradeStatus`, `getUpgradeSettings`, `updateUpgradeSettings`, `checkUpgrade`, `listUpgradeReleases`, `fetchUpgradeRelease`, `getUpgradePreflight`, `startUpgrade`, `pauseUpgrade`, `resumeUpgrade`, `cancelUpgrade`,
  `declareUpgradeConsistent`, `restoreUpgradePrimaries`, `listUpgradeKeys`, `addUpgradeKey` and `retireUpgradeKey`. Administrators change; read-only users read; `kingres_ops` reads and does no more. `AuditAction` also has `createUpgradeUpload` and `deleteUpgradeUpload`.
- `TaskKind` has `cluster.upgrade` and `upgrade.fetch` (subject type `cluster`). `cancelTask` refuses `cluster.upgrade` with 422 `use_cancel_upgrade` (a description change of an operation, no new field).
- `ProblemCode` has `cluster_upgrade_in_progress`, `upgrade_in_progress`, `upgrade_blocked`, `upgrade_check_unavailable`, `upgrade_fetch_unavailable`, `upgrade_not_consistent`, `key_withdrawn`, `statement_invalid` and `use_cancel_upgrade`.
- `AlertKind` has `upgradeAvailable`, `upgradeStopped`, `releaseKeyPending`, `upgradeHelperMissing` and `clusterMixed`. `AuditAction` has the operation ids `updateUpgradeSettings`, `checkUpgrade`, `fetchUpgradeRelease`, `getUpgradePreflight`,
  `startUpgrade`, `pauseUpgrade`, `resumeUpgrade`, `cancelUpgrade`, `declareUpgradeConsistent`, `restoreUpgradePrimaries`, `addUpgradeKey` and `retireUpgradeKey`.
- Schemas: `UpgradeSettings` (closed), `UpgradeServerState`, `UpgradeRelease`, `UpgradeReleaseList`, `UpgradeStatus`, `UpgradePreflightRequest` (closed), `UpgradeCheck`, `UpgradeGroupPause`, `UpgradePreflight`, `StartUpgradeRequest`,
  `CancelUpgradeRequest`, `DeclareUpgradeConsistentRequest`, `AddUpgradeKeyRequest` and `RetireUpgradeKeyRequest` (all closed), `UpgradeKey`, `UpgradeKeyList`; parameters `UpgradeVersion` and `UpgradeKeyFingerprint`.

#### Documentation

- Validation of the Upgrade operations answers 400 `validation_failed` as everywhere; 422 is `unsupported_operation`, `statement_invalid` and `use_cancel_upgrade`. The text of the operations names the audit action (the operation id), and `operation_in_progress` is the answer of a pause of a run that is not going and of a resume of one that is not paused.
- The task table has the two new kinds and the frozen step list of `cluster.upgrade`. While the cluster state is `mixed` the operations that the state refuses answer 409 `cluster_upgrade_in_progress` (the allow-list is in section 9 of the design).

### 0.38.0

Revision for the descriptions of the extensions (release 0.3.0; [design](../docs/design/extension-management-phase15.md), "Descriptions and conflicts between extensions"). Summary for the panel:
0 operations added (199 operations, 159 paths); one schema added, two members added to two existing schemas; **no change that is not additive**.

#### Breaking

None.

#### Additive

- `ExtensionCatalogEntry.description` and `DatabaseExtensionCatalogueEntry.description` (always present): a short paragraph in plain English that says what the extension is, what it does and what it needs in KingresDB.
- `ExtensionCatalogEntry.extensionConflicts` and `DatabaseExtensionCatalogueEntry.extensionConflicts` (always present, may be empty): `OtherExtensionConflict` lines (`name` of another entry of the registry, `text`). A relation is listed on both sides. It is information, never a refusal: a conflict with a component of KingresDB stays in `compatibility.conflicts` and a dependency in `requires`.

#### Documentation

None.

### 0.37.0

Full fix of the standby/preload race: the preload list is read and shown for every instance, not only the primary instance of each server. Summary for the panel:
1 operation added (199 operations, 159 paths): `resumeTask`; one schema added, one member added to an existing schema; **no change that is not additive**.

#### Breaking

None.

#### Additive

- Tag `Tasks` has `resumeTask` (`POST /tasks/{taskId}/resume`, `kingres_ops`, audit action `resumeTask`): a paused `preload.update` goes on (409 `operation_in_progress`, 422 `unsupported_operation` for another kind).
- `PreloadServerState.instances` (always present, may be empty): `PreloadInstanceState` for every instance of the server (`instanceId`, `role`, `shardGroupId`, `state` of `running`, `stopped`, `copying`, `unknown`, `configured`, `running` (null when the instance does not run), `pendingRestart`), the ones that are behind first. `PreloadServerState.differs` is true when ANY instance of the server has or runs another list than the cluster's.
- `setPreloadLibraries` answers 409 `operation_in_progress` while a standby is being created or rebuilt, and its step `Read back` covers every instance (it restarts an instance that runs another list, waits for a copy, and pauses the task naming the instance when the wait is over). The alert `preloadDiffers` is raised for an instance (subject `server:<id>|aspect:instance:<n>`) whose file or running list differs from the record.

#### Documentation

The description of `setPreloadLibraries` and of the schemas says so; the console shows the instances of a server in the table of the preload list.

### 0.36.0

Revision for phase 18 task 1: the check `anchors` of a ledger verification and the scheduled audit of the ledger publication. Summary for the panel:
6 operations added (198 operations, 158 paths); two alert kinds and three audit actions added; **no change that is not additive**.

#### Breaking

None.

#### Additive

- Tag `Ledger` with `getLedgerPublicationAudit`, `updateLedgerPublicationAudit`, `runLedgerPublicationAudit`, `acknowledgeLedgerPublicationAlteration`, `listLedgerCheckReports` and `getLedgerCheckReport`. An altered finding of the audit is sticky until the acknowledgement.
- `LedgerVerifyRequest.checks` `anchors` is implemented: the task verifies the anchors of the database on the server and stores a report with its evidence (`listLedgerCheckReports` with the `taskId`). It no longer answers 422
  `unsupported_operation` on a server that anchors.
- `AlertKind` has `ledgerPublicationAltered` and `ledgerPublicationUnreadable`; `ledgerPublicationBehind`, which was in the enum since 0.11.0 and never raised, is raised by the audit. `AuditAction` has the operation ids
  `updateLedgerPublicationAudit`, `runLedgerPublicationAudit` and `acknowledgeLedgerPublicationAlteration`.
- `LedgerCheckReport.source` has `acknowledged` (the report that an acknowledgement writes, with `publication.acknowledgements`), `acknowledgeLedgerPublicationAlteration` takes an optional `shardGroupId`, and every database of `LedgerPublicationAudit` says its newest acknowledgement (`lastAcknowledgedAt`, `lastAcknowledgedBy`, `lastAcknowledgedReason`).
- Schemas: `LedgerCheckProblem`, `LedgerAnchorCheckItem`, `LedgerAnchorsCheck`, `LedgerPublicationLogCheck`, `LedgerPublicationCheck`, `LedgerCheckReport`, `LedgerCheckReportPage`, `LedgerAuditDatabase`,
  `LedgerPublicationAudit`, `LedgerPublicationAuditUpdate` and `LedgerPublicationAcknowledge` (closed).

#### Documentation

- A result of `incomplete` is never `ok`: an input the check needs was missing (a store that cannot be reached, no CA bundle, no Bitcoin header, an anchor that is not final). Every item says what was checked and what was
  not, and every report says what no result proves (`notProved`). The server's check is not the independent check: `kingres-verify anchors` run by an auditor with a trust file of their own is.

### 0.35.0

Revision written first for extension management of phase 15, so that the control plane and the console are built against it. Summary for the panel:
20 operations added (192 operations, 153 paths); five task kinds, six problem codes, three alert kinds and seven audit actions added; **no change that is not additive**.

#### Breaking

None.

#### Additive

- Tag `Extensions` with `listExtensionCatalog`, `getExtensionCatalogEntry`, `getExtensionPackages`, `listDatabaseExtensions`, `installDatabaseExtension`, `updateDatabaseExtension`, `removeDatabaseExtension`,
  `getDatabaseExtensionCatalogue`, `planDatabaseExtensionSwitch`, `getDatabaseFeatureSet`, `getPreloadLibraries`, `setPreloadLibraries` , `checkPreloadLibraries` and `planPreloadLibraries`.
- `TaskKind` has `extension.install`, `extension.update`, `extension.remove` (subject type `extension`, a new value of `TaskSubject.type`), `preload.update` and `preload.check` (subject type `cluster`, id `preload`).
- `ProblemCode` has `extension_not_listed`, `extension_refused`, `server_requirement_missing`, `extension_has_dependents`, `feature_locked` and `preload_rolled_back`.
- `AlertKind` has `extensionDiffers`, `extensionUnmanaged` and `preloadDiffers` (raised by the manager leader from what it reads of every server; they need nothing of the sharding extension). `AuditAction` has the operation ids
  `installDatabaseExtension`, `updateDatabaseExtension`, `removeDatabaseExtension`, `planDatabaseExtensionSwitch`, `setPreloadLibraries` and `checkPreloadLibraries`.
- Schemas: `ExtensionName`, `FeatureName`, `ExtensionStatus`, `ExtensionClass`, `ExtensionPlacement`, `ExtensionCatalogEntry`, `ExtensionCatalog`, `ExtensionCompatibility`, `ExtensionPackages`, `DatabaseExtension`,
  `DatabaseExtensionList`, `SwitchBlocker`, `ExtensionSwitch`, `DatabaseExtensionCatalogue`, `InstallExtensionRequest`, `UpdateExtensionRequest` (closed), `ExtensionRemovalPlan`, `ExtensionSwitchPlanRequest` (closed),
  `ExtensionSwitchPlan`, `PlanCheck`, `FeatureState`, `DatabaseFeatureSet`, `PreloadLibraries`, `PreloadRestartPlan`, `PreloadUpdateRequest` and `PreloadCheckRequest` (closed).

#### Documentation

- The section "Extension management" says what is served from the registry and the catalogues, what waits for the sharding extension (the install, update and drop steps, `kingres.feature_set`), and that an unlisted extension is
  `extension_not_listed` for the tasks and a blocker, not an error, for the plan. The task table has the new kinds. `unsupported_operation` is the answer of the three extension tasks until the extension side exists; it is additive:
  no earlier operation changes.
- Description text only, in the revision of release 0.2.0 (no schema, no operation, no enum changes): the blocker `unsupportedHere` of `planDatabaseExtensionSwitch` now says that the database cannot take a cluster-wide install because the install, update and removal of an extension go through the sharding extension of the database (a database with sharding off has none), and the `PlanCheck` subject `sharding` is named in the description of its `check` values. The registry also lists `pg_cron` as a refused entry for 0.2.0 only (`status: refused`, no `overlaps`, its reason says it is not part of the release); the contract text of `refused` ("the class of an extension that duplicates a function of KingresDB") describes the refusals of principle, and `overlaps` stays null for this one. Corrected after the release gate of 0.2.0 (description text only, no schema, operation or enum changes, so the contract version stays 0.35.0): the descriptions of `ExtensionStatus`, `ExtensionClass` and `overlaps` (in `ExtensionCatalogEntry` and `DatabaseExtensionCatalogueEntry`) now say that a refused entry either duplicates a component (with `overlaps`) or is withheld from the release (no `overlaps`, the reason says why).

### 0.34.0

Revision for the local recovery of a map group that is held back for good. Summary for the panel:
0 operations added (178 operations, 142 paths); **one audit action added**; nothing else changes in the contract.

#### Breaking

None.

#### Additive

This revision is additive:

- `AuditAction` gains `releaseMapGroupHold`, written by the local command `kingresd -release-map-hold -lost <serverId> -accept-data-loss` (source `cli`, resource type `shardGroup`, resource id `0`). A client that lists the audit log must accept the new value.

#### Documentation

- `AuditAction` describes the event. The command is not a REST operation.
- `abandonMapGroupBootstrap`: the text of `lostServerId` now says "seen dead", who receives the proof, and the errors (409 or 503) of a declaration that releases nothing.
- `importDatabase`, `addServer`, `updateServer`, `removeServer`, `drainServer` and `startRebalance` say that a database import that is pending, running or paused and a rebalance (a drain is one), the addition or the removal of a server, and a change of `shouldHaveShards` refuse each other with 409 `operation_in_progress`, and that the buckets of a kept private database of a failed import keep a server from being drained or removed (`server_owns_buckets` names the database). Descriptions only: no member, code or role changes, the contract stays 0.34.0.

### 0.33.0

Revision of the review of phase 5 (high availability). Summary for the panel:
0 operations added (178 operations, 142 paths); **one stricter role for a request that accepts a loss of data**; nothing else changes in the contract.

#### Breaking

- `failoverServer`: a hard request that includes the map group of a server that is alive and carries `allowDataLoss: true` needs `kingres_admin` (403 `forbidden` otherwise). Every other request keeps `kingres_ops`.

#### Additive

None.

#### Documentation

- `failoverServer` names the role for that request. `abandonMapGroupBootstrap` is unchanged; a declaration `lostServerId` is now proven to the old leader of the map group by the operator's session (internal, no change for clients).

### 0.32.0

Revision written first for the two open items of phase 9 (`kingres/docs/design/shard-phase9.md`): distribute with related tables and the operation indicator of a table. Summary for the panel:
1 operation added (178 operations, 142 paths); six objects added; **no change that is not additive**.

#### Breaking

None.

#### Additive
- `listRelatedTables` (`GET .../tables/{tableName}/related-tables`, needs `kingres_readonly`): the plan of "distribute with related tables".
- `DistributeTableRequest.relatedTables` (optional): the tables linked by foreign keys that `distributeTable` distributes together with the table, colocated with it, in one `table.distribute` task. `previewTableChange` accepts the same field and lists those tables with the role `related` (`TableChangeTable.role` has the new value `related`).
- `Table.operation` (optional, nullable `TableOperation`: `kind`, `role`, `source`, `taskId`, `state`, `startedAt`, `percent`, `step`) in `listTables`, `getTable` and the answers that return a table: the long operation that runs on the table now.
- Schemas: `RelatedTableChoice`, `RelatedKey`, `RelatedTable`, `RelatedTablesPlan`, `TableOperation`. The blocker code `related_table_missing` (and `related_column_unknown`, `related_table_distributed`, `related_table_busy`) comes in `TableBlocker.code`; clients tolerate codes they do not know.

#### Documentation

- `distributeTable` says what the task does with the keys between the tables, that no key between them is enforced from the first drop to the last add, and that only the blocking copy is used.

### 0.31.0

Revision written first for the schema items of the rebalance and the drain (phase 11, `kingres/docs/design/shard-phase11.md` section 9.9). Summary for the panel:
0 operations added (177 operations, 141 paths); two optional members added; **no change that is not additive**.

#### Breaking

None.

#### Additive
- The result of one move in `getRebalanceReport` (`RebalanceReport.moves[]`) has the optional `kind` (`schema` for a distributed schema, absent for a bucket) and `schemaName`, as `PlannedMove` and `BucketMove` have had since 0.15.0. The plan, the status and the drain preview fill the same two members for a schema now: a rebalance and a drain move the distributed schemas of the extension as items of the plan.

#### Documentation

- `drainServer` and `previewServerDrain` say that the distributed schemas of the server move with the buckets, and which blockers a schema gives (`schema_pinned`, `unprocessable`); the drain ends only when no bucket and no schema is left on the server.

### 0.30.0

Revision written first for the database import of phase 14c (`kingres/docs/design/data-export-import.md`). Summary for the panel:
1 operation added (177 operations, 141 paths); one task kind, two problem codes and one object (`ImportDatabaseRequest`) added; **no change that is not additive**.

#### Breaking

None.

#### Additive
- `importDatabase` (`POST /database-imports`, task kind `database.import`; needs `kingres_admin`).
- `ProblemCode` has `archive_statement_refused` and `ledger_restart_not_acknowledged`; `foreign_key_violation` is a code of a failed task.
- `AlertKind` has `extensionSkipped` (`warning`; subject `server:<id>|database:<name>|extension:<name>`, one alert for each skipped extension, `aspect` is `extension:<name>`): an extension of a database was not installed on a server because a role of the tenant made a schema of the extension its own, so its owner there differs from the owner on the leader. The operation that found it (adding a server, for one) goes on without that extension. The alert is cleared when a later apply of that extension on that server succeeds, or when the database is dropped; its message names the extension, the schema and the two owners.
- `TaskKind` has `database.import`; `AuditAction` has `importDatabase`.
- Schemas: `ImportDatabaseRequest` (closed; `acknowledgeLedgerRestart`, `onForeignKeyViolation`, `keepOnFailure`). The work is done in a private database name.

#### Documentation

- The section "Database import" states what the import runs, as whom, under which name, and what it does with ledger tables and time-partition policies.

### 0.29.0

Revision written first for the database export and the archive validation of phase 14b (`kingres/docs/design/data-export-import.md`). Summary for the panel:
2 operations added (176 operations, 140 paths); two task kinds, five problem codes and one object (`ArchiveReport`) added; **no change that is not additive**.

#### Breaking

None.

#### Additive
- `exportDatabase` (`POST /databases/{databaseName}/export`, task kind `database.export`) and `validateDatabaseArchive` (`POST /data-uploads/{uploadId}/validation`, task kind `archive.validate`). Both need `kingres_admin`.
- `CreateDataUploadRequest.purpose` has `databaseArchive`; `DataUpload.state` has `validating`, `valid` and `invalid`, and `DataUpload.report` (optional) is the `ArchiveReport` of the last validation.
- `DataExport.kind` has `databaseExport`, `DataExport.format` has `archive/1`, `DataExport.warnings` (optional) and `TableConsistency.level` has `archive-single-snapshot`.
- `ProblemCode` has `export_not_readable`, `large_objects_present`, `schema_unrecognised`, `archive_invalid` and `archive_incompatible`; `schema_changed` is a code of a failed task.
- `TaskKind` has `database.export` and `archive.validate`; `AuditAction` has `exportDatabase` and `validateDatabaseArchive`.
- Schemas: `ExportDatabaseRequest` (closed), `ArchiveReport`.
- `AlertKind` has `extensionSchemaUntrusted` (`critical`; subject `server:<id>|database:<name>`): the schema of a KingresDB extension in a database is owned by a role that is not a superuser, holds an object that is not a member of an extension, or lets a role that is not a superuser create objects in it. The control plane then reads and calls nothing in that schema, and the operations that need the extension, the database export among them, are refused.

#### Documentation

- The section "Database archives" states what the archive holds and does not carry, the consistency labels and the report. The archive is for inspection and for loading by hand; the import of an archive is a later revision.


### 0.28.0

Revision written for the hard failover of the map group while its server is alive (`kingres/docs/design/ha-phase5-part2.md`, "a hard failover of a live leader's server").
0 operations added (174 operations, 138 paths); the text of `failoverServer` changes; **no change that is not additive**, and no schema, member, code or enum value changes.

#### Breaking

None.

#### Additive

- `AbandonMapGroupBootstrapRequest.lostServerId` (optional): the operator declares the server the map group was handed to lost, so that the old leader ends its hold without its word (`abandonMapGroupBootstrap`, audited, `kingres_admin`).
- A request that was answered 422 `unsupported_operation` (mode `hard` for the server that runs the primary of the map group, sent to the leader while it answers) is accepted and answered 202 like any failover.

#### Documentation

- `failoverServer` (0.28.0 paragraph): how a hard failover of the map group of a live leader's server runs (the loss is judged before anything is stopped, the old primary is fenced in one step, the lease is handed to the standby's server only after the stop, the map group is the last group), what a pause after the stop means and where the repeated request goes.


### 0.27.0

Revision of the branch `p10-drain4`: the last two open items of phase 10. Summary for the panel:
0 operations added (174 operations, 138 paths); no schema, no problem code and no task kind added; **no change that is not additive**.

#### Breaking

None.

#### Additive

- `drainServer` also drains the server that runs the primary of the map group (the manager leader). The task of the drain gets the step `Hand over the map group` (between `Wait until the server owns no bucket` and
  `Relocate the standbys hosted on the server`): it pauses the task, asks for a planned switchover of shard group 0 (`failoverServer`, mode `graceful`) to a standby on another server, and the drain goes on under the
  new manager leader when the switchover has ended. The task keeps its id; `getRebalanceStatus` shows it `stopped` (`stoppedBy` `safetyRule`) while it waits. A switchover that is refused or rolled back fails the task with
  the code of the refusal, or with `server_hosts_map_group` when the server still runs the map group; the server stays `draining`.
- `RebalanceAutomatic.lastEvaluation.blockedBy` `groupDegraded` also names a group whose standby is behind its primary by more than `rebalance.maxStandbyLagBytes` (default 64 MiB) when a run is started or resumed; inside a run the lag has to be over twice the limit on three evaluations in a row (the run's own writes make the standbys lag for a while); a pause of a run by this rule
  is the same `stoppedBy: safetyRule` as for the other rules.

- `RebalanceOptions.force` (boolean, optional): a manual start (`startRebalance`) is refused with 409 `group_degraded` while a group has a standby that is behind its primary by more than `maxStandbyLagBytes` or whose lag cannot be read, unless `force` is true; it lifts only that refusal.

#### Documentation

- `drainServer`: 409 `server_hosts_map_group` is now only for a server that runs the primary of the map group when no other server runs a standby of it (before: always).


### 0.26.0

Revision written with the escrow of the key of the certificate authority (phase 5, `kingres/docs/design/ha-phase5-part2.md`, section 3.4). Summary for the panel:
3 operations added (174 operations, 138 paths); two values added to an enum; **no change that is not additive**.

#### Breaking

None.

#### Additive

- `getCaEscrow` (`GET /certificate-authority/escrow`), `setCaEscrow` (`PUT /certificate-authority/escrow`) and `rotateCaEscrow` (`POST /certificate-authority/escrow/rotations`): the escrow of the CA key, on the leader, `kingres_admin`.
  Schemas `CaEscrowStatus`, `CaEscrowRecipient` and `CaEscrowUpdate`. The answers are immediate (no task).
- `AuditAction` has `setCaEscrow` and `rotateCaEscrow`.
- `CaEscrowRecipient.state` is `current`, `pending`, `refused` or `dropPending`.

#### Documentation

- `certificateAuthorityUnavailable` is no longer raised after a failover of the map group when the escrow was on and complete before it; the new leader adopts its sealed copy.


### 0.25.0

Revision for time partitioning of distributed tables (kingres_timepart 0.3 and kingres_shard 0.9; `kingres/docs/design/analytics-phase12-storage.md`, section 11). Descriptions only.
0 operations added (171 operations, 136 paths); no setting, task kind or problem code added; **no change that is not additive**.

#### Breaking

None.

#### Additive

- `TablePartition.accessMethod` can be `mixed` (the leaves of a user partition of a distributed table are in both formats) or `other` (a leaf is missing or has another access method); `accessMethod`, `rangeFrom` and `rangeTo` are filled for the user partitions of a distributed table too (a free text member: no schema change).

#### Documentation

- The operations of the time-partitioning policy (`getPartitionPolicy`, `putPartitionPolicy`, `deletePartitionPolicy`, `planPartitionPolicy`, `runPartitionPolicy`, `listPartitionPolicyRuns`, `getPartitionPolicyRun`) say that a user-partitioned distributed table (hash on top, range partitions below) is a table of the instance of the manager leader: a run creates the partitions ahead on every server that holds a bucket, converts the leaves of the old ones to columnar storage on the servers that hold them, and drops or detaches the partitions older than the retention. `partitionColumn` and `partitionColumnType` name the key of the partitions, not the distribution column.
- `putPartitionPolicy`: 409 `partition_policy_conflict` also when the policy would give a distributed table more leaves (buckets times partitions) than `kingres_shard.max_partition_leaves` allows.
- `getPartitionPolicyRun`: an action of a distributed table may end `failed` with a detail that starts with `lock_timeout` and `retry_later` (the run is `partial` and comes back within five minutes) or `skipped` with a detail that starts with `conversion_refused`; an action of a distributed partition has no `bytesBefore` and `bytesAfter`.
- kingresd keeps kingres_timepart at the version of the package on every server of every database (job `extension.update` of the leader): no operator step, no new operation or setting.

### 0.24.0

Revision for the security fix of the extension schemas (`kingres/docs/reviews/2026-11-23-extension-schema-trust.md`). **No change that is not additive.**

#### Additive

- `AlertKind` has `extensionSchemaUntrusted` (`critical`; subject `server:<id>|database:<name>`): the schema of a KingresDB extension in a database is owned by a role that is not a superuser, holds an object that is not a member of an extension, or lets a role that is not a superuser create objects in it. The control plane then reads and calls nothing in that schema, and the operations that need the extension are refused.


### 0.19.0

Revision written first for the data transfer of phase 14a (`kingres/docs/design/data-export-import.md`), so that the control plane and the console are built against it. Summary for the panel:
10 operations added (171 operations, 136 paths); one setting, two task kinds, twelve problem codes and the vendor extension `x-streams` added; **no change that is not additive**.

#### Breaking

None.

#### Additive
- Tag `Data transfer` with `exportTable` (`POST .../tables/{tableName}/export`, task kind `table.export`), `importTable` (`POST .../import`, task kind `table.import`), `createDataUpload`,
  `getDataUpload`, `uploadDataChunk` (header `Upload-Offset`, binary body), `deleteDataUpload`, `listDataExports`, `getDataExport`, `downloadDataExport` (header `Range`, 200 or 206) and `deleteDataExport`.
  All need `kingres_admin`.
- `uploadDataChunk` carries `x-streams: upload` and `downloadDataExport` carries `x-streams: download`: they leave the request timeout and the body limit of the other operations.
- `ClusterSettings.dataTransfer` (optional) and `ClusterSettingsUpdateRequest.dataTransfer`: `enabled` (default false), `retentionHours`, `maxFileBytes`, `stagingQuotaBytes`, `maxConcurrent`.
- `ProblemCode` has `data_transfer_disabled`, `insecure_transport`, `transfer_quota_exceeded`, `upload_incomplete`, `upload_offset_mismatch`, `chunk_too_large`, `upload_checksum_mismatch`,
  `import_header_mismatch`, `import_ledger_policy`, `import_too_large`, `import_end_marker` and `export_untrusted_code`; `Problem` has the optional `reasons`; an expired file is 410 with the code `not_found`.
- `MetricName` has `transferStagingUsedBytes`, `transferStagingFreeBytes`, `transfersRunning` and `transfersStaged`, and `AlertKind` has `transferStagingLow` (added later in 0.19.0, before its release).
- `TaskKind` has `table.export` and `table.import`; `AuditAction` has `exportTable`, `importTable`, `createDataUpload`, `deleteDataUpload`, `downloadDataExport`, `deleteDataExport`, `dataTransfer.completed`
  and `dataTransfer.purged` (`uploadDataChunk` is not audited).
- Schemas: `ExportTableRequest`, `ImportTableRequest` (closed), `CreateDataUploadRequest`, `DataUpload`, `DataExport`, `DataExportPage`, `TableConsistency`, `DataTransferSettings`, `DataTransferSettingsUpdate`.

#### Documentation

- The section "Data transfer" states who may use the operations, the limits, the consistency labels (**there is no global snapshot**), the resumable upload, the download, the all-or-nothing import (a task that fails after the commit was sent has the code `import_outcome_unknown`, not retryable) and the rule
  that no error carries a value or the text of PostgreSQL. Every request and response has an example.
- `DataUpload.state`, `DataExport.kind`, `DataExport.format`, `CreateDataUploadRequest.purpose` and `TableConsistency.level` list the values of this revision; later revisions add values (`validating`, `valid`, `invalid`,
  `databaseExport`, `archive/1`, `databaseArchive`, `archive-single-snapshot`), so clients must tolerate values they do not know.

### 0.18.0

Revision written with the end of the failover increments (`kingres/docs/design/ha-phase5-part2.md`, open items F4-06 and the plan of a restore). Summary for the panel:
1 operation added (161 operations, 129 paths); one optional member added to `FailoverGroupPlan`; **no change that is not additive**.

#### Breaking

None.

#### Additive

- `abandonMapGroupBootstrap` (`POST /failover/map/abandon`, `kingres_admin`, body `{reason}`, answer `{abandoned, resumedServerId?}`): gives up a bootstrap of the map group that did not reach the promotion
  (409 `conflict` after it), and ends the hold of the old leader of a planned switchover that it gave up (`resumedServerId` names the server started again; with no bootstrap in progress it asks every server to resume a hold that nothing owns). Any server answers it, because the manager leader may be the server that is gone. `AuditAction` has `abandonMapGroupBootstrap`.
- `FailoverGroupPlan.skipped` (`{reason, message}`, `reason` is `preferredNotReady` or `mapGroup`): present for a group that a `restorePreferredPrimaries` leaves alone; such a group has
  no target, no candidates and no steps in the plan (before 0.18.0 the plan listed only the groups that are restored, and the report listed the skipped ones).

#### Documentation

- `restorePreferredPrimaries` (contract of 0.10.0, implemented): no change of schema. The task kind is `replication.restorePreferredPrimaries` with the subject `replication` / `preferred-primaries`; the groups that are left alone are reported `skipped` with the reason in `error` (`preferredNotReady`); a group that fails before its promotion is `failed` and the task ends `partial`; 422 `unprocessable` when nothing needs to be restored. `GET /failover` names the phase of a group of a switchover or a restore (`quiescing`, `waitingForTransactions`, `stopping`, `verifying`, ...) and `writesPausedSince` while its writes are stopped.
- `failoverServer`, `mode: graceful`: a planned switchover of the map group is accepted by the leader (that server) and handled as described; a hard failover of a server whose map group primary answers is
  still refused with 422 `unsupported_operation`. `restorePreferredPrimaries` restores the map group like any group (skipped with `preferredNotReady` when its preferred server has no ready standby of it).

### 0.17.0

Revision written with the control plane of phase 12 (analytics; `kingres/docs/design/analytics-phase12-queries.md` section 12 and `analytics-phase12-storage.md` section 13).
11 operations added (160 operations, 128 paths); one query parameter, optional properties of three schemas and enum values added; **no change that is not additive**.

#### Breaking

None.

#### Additive

- `getApproximateAggregates` and `configureApproximateAggregates` (`GET` and `PUT /databases/{databaseName}/approximate-aggregates`, task kind `database.approximateAggregates`): install `kingres_sketch` on every server, check version and hash, apply `kingres_shard.count_distinct_mode`, `count_distinct_error_rate` and `enable_sketch_pushdown`, and record the setting. Turning it off never drops the extension. `Database` has the optional `approximateAggregates`.
- `setTableStorage` (`PUT .../tables/{tableName}/storage`) and `setPartitionStorage` (`PUT .../partitions/{partitionName}/storage`), task kind `table.setStorage`: convert a table or one partition between heap and columnar.
- `getPartitionPolicy`, `putPartitionPolicy`, `deletePartitionPolicy`, `runPartitionPolicy` (task kind `partition.maintain`), `listPartitionPolicyRuns`, `getPartitionPolicyRun` and `planPartitionPolicy` (`POST .../partition-policy/plan`, a dry run, `kingres_readonly`, not audited): the time-partitioning policy of a table, its runs and a preview.
- `Table` has the optional `storage` and, inside `partitioning`, the optional `columnType`, `hasPolicy` and `defaultPartition`; `listTables` has the query parameter `storage`; `TablePartition` has the optional `accessMethod`, `rangeFrom`, `rangeTo`, `estimatedRows` and `compressionRatio`.
- `ProblemCode` has `extension_unavailable`, `extension_version_mismatch`, `sketch_hash_mismatch`, `extension_missing`, `conversion_refused` and `partition_policy_conflict`; `TaskKind` has `database.approximateAggregates`, `table.setStorage` and `partition.maintain`; `AlertKind` has `partitionsAheadLow` and `partitionPolicyFailed`; `AuditAction` has the six new mutating operations.

#### Documentation

- `listTablePartitions` (0.14.0) lists the user partitions of a distributed table; from 0.17.0 it also lists the partitions of an ordinary range- or list-partitioned table (an empty list for a table that is not partitioned, 404 only for a table that is not on the instance of the manager leader). A client that does not know the new properties and codes works as before.
- Revised after the independent reviews of the control plane (still 0.17.0; the second round added `ClusterSettings.analytics.allowNonSuperuserOwners`, `tableOwner` and `ownerTrusted` of the policy and the preview, and the blocker `owner_not_trusted`): `setTableStorage` and `setPartitionStorage` have the query parameter `dryRun` (200 `TableStoragePreview`), and 409 `conversion_refused` carries `Problem.blockers`; `AlertSubject` has the optional `tableSchema` and `tableName`, which the two partition alerts set (`aspect` stays null); `runPartitionPolicy` takes an `asOf` only within five minutes of the time of the server; `PartitionPolicyRequest.partitionEvery` lists the allowed shapes. Every storage and policy operation says that it acts on the tables of the instance that the manager leader runs. `getPartitionPolicy` and the other reads never install an extension.
- A disable of approximate aggregates runs the same five steps as an enable. The steps of `table.setStorage` and `partition.maintain` are sentences (the table above).

### 0.16.0

Revision written with the closing of phase 13 (`kingres/docs/design/config-phase13.md`). Summary for the panel:
0 operations added (149 operations, 121 paths); one schema, one optional response property and one optional request property added; **no change that is not additive**.

#### Breaking

None.

#### Additive

- `ConfigChangePreview` has the optional `warnings` (`ConfigWarning`: `index`, `pointer`, `code`, `message`), the codes `config_value_unusual`, `config_reserved_connections` and, from 0.41.0, `config_wal_device_too_small`.
  A warning never makes a request invalid; `valid` is still a function of `problems` only.
- `ConfigChangeRequest` has the optional `expectedRevision`: `applyConfigChange` answers 409 `config_change_superseded` when a value the request changes was changed by a later revision (the repeat of a recorded change passes).

#### Behaviour (not a change of the schema)

- A server that is down no longer keeps the task `config.apply` open: it is recorded as waiting and the leader brings it up to date when it answers. A stored value can always be removed, also when its parameter has become managed or refused. More parameters are refused or managed (`default_transaction_read_only` and the other settings of the sessions of the control plane, `unix_socket_permissions`, `unix_socket_group`, every `ssl*`, `huge_pages`, `log_destination`, `syslog_*`): they answer 422 `config_parameter_refused` or `config_parameter_managed` as before for their class. The task codes `validation_failed` and `config_incomplete` are set on the task error.

#### Documentation

- The text of `previewConfigChange` and `ConfigWarning` says what each code means. A client that does not know `warnings` works as before.

### 0.15.0

Revision written with the control plane of phases 10 (elasticity) and 11 (distributed schemas) of `kingres/docs/design/shard-phase10.md` and `shard-phase11.md`. It is built in increments; this
entry grows with them. Summary for the panel:
9 operations added (149 operations, 121 paths) (`drainServer`, `previewServerDrain`, `previewBucketSplit`, `splitBucket`, `listSchemas`, `getSchema`, `distributeSchema`, `undistributeSchema`, `moveSchema`); the six rebalance operations, `updateServer` and the cluster settings gain optional members; **no change that is not additive**.

#### Breaking

None.

#### Additive

- `RebalanceOptions` (the request of `startRebalance` and `previewRebalancePlan`, and the `options` of the status and the reports) has `strategy` (`byBucketCount` or `byDiskSize`, the new schema
  `RebalanceStrategy`), `threshold`, `drainOnly`, `maxMovesPerServer`, `acknowledgeFailures` and `cleanupDelaySeconds`; `RebalancePlanRequest` has `excludeServerIds` (plan as if these servers
  should not hold shards: the preview of a drain).
- `PlannedMove` has `cost` and `reason` (`balance` or `drain`); `RebalancePlan` has `strategy`, `threshold` and `imbalance`, and its server impacts `loadBefore` and `loadAfter`;
  `RebalanceStatus` has `strategy`, `threshold` and `trigger`; `RebalanceReportSummary` has `trigger`, `strategy` and `threshold`; a report move has `reason`.
- `Server` has the optional `weight`, and `updateServer` accepts it (above 0, at most 1000): the capacity of the server relative to the others. It needs the sharding extension 0.8.
- `drainServer` (`POST /servers/{serverId}/drain`, `kingres_ops`) and `previewServerDrain` (`GET /servers/{serverId}/drain-preview`): empty a server so that it can be removed. A drain is a task of kind
  `rebalance` (trigger `drain`), not a new kind: the status, the stop, the report and the exclusion of server operations are the rebalance's. New schemas `DrainRequest`, `DrainBlocker`, `DrainPreview`;
  new problem codes `replicas_cannot_be_kept`, `bucket_busy` and `split_unsupported` (the last two are for the split, below); `AuditAction` has `drainServer`.
- `previewBucketSplit` (`POST .../buckets/{bucket}/split-preview`, `kingres_readonly`) and `splitBucket` (`POST .../buckets/{bucket}/split`, `kingres_admin`, task kind `bucket.split`, subject type `bucket`, id
  `database/colocationId/bucket`): replace one bucket by 2, 4, 8 or 16 of a larger modulus on the same shard group. New schemas `BucketSplitRequest`, `BucketSplitPreview`, `BucketSplitChild`;
  `BucketState` has `splitting`; `ColocationGroup` has the optional `baseBucketCount`, `maxModulus`, `kind` and `schemaName` (`bucketCount` is now the current number of buckets); `Bucket` has `modulus` and
  `remainder`; `listColocationGroups` has the query `kind`; `TaskKind` has `bucket.split`, `TaskSubject.type` has `bucket`; `AuditAction` has `splitBucket`.
- Distributed schemas (phase 11), tag `Schemas`: `listSchemas` and `getSchema` (`kingres_readonly`), `distributeSchema` and `undistributeSchema` (`kingres_admin`), `moveSchema` (`kingres_ops`); new schemas
  `SchemaSummary`, `SchemaDistribution`, `SchemaDetail`, `SchemaBlocker`, `SchemaPage`, `DistributeSchemaRequest`, `MoveSchemaRequest`; task kinds `schema.distribute`, `schema.move`, `schema.undistribute` (subject type `schema`);
  problem codes `sharding_mode_in_use`, `schema_not_distributable`, `schema_pinned`, `schema_move_in_progress`. The sharding mode: `ShardingCreateSettings` and `ShardingSettings` have `mode` (`row`, `schema`, `both`; the new
  schema `ShardingMode`) and `distributeNewSchemas`, `bucketCount` is no longer required in a create request, `updateDatabase` takes `sharding.mode` and `sharding.distributeNewSchemas` (and `enabled` is optional),
  `DatabaseCreateOptions` has `shardingModes`, `DatabaseStats` has `distributedSchemaCount`, `TableDistribution.method` has `schema`.
- `BucketMove` (the moves in flight) and `PlannedMove` have the optional `kind` (`move`, `split` or `schema`) and `schemaName`; the extension plans no schema yet, a panel shows one when a server sends it.
- The automatic mode: `RebalanceSettings.automatic` (new schema `RebalanceAutomaticSettings`, with `RebalanceWindow`), updated through `RebalanceAutomaticSettingsUpdate`, and
  `RebalanceStatus.automatic` (`RebalanceAutomaticStatus`: whether it is on, when it looks next, what the last look decided and which rules held it back). `AlertKind` has `rebalanceFailed`.
- `RebalanceSettings` has `strategy`, `threshold`, `maxMovesPerServer`, `maxMoveAttempts`, `maxDiskUsedFraction` and `maxStandbyLagBytes`; `updateClusterSettings` takes them in the new
  `RebalanceSettingsUpdate`, in which every member is optional (`maxConcurrentMoves` was required before).

#### Documentation

- A client that does not know the new members works as before. The plan of an older extension (before 0.8) is still the plan by bucket count; asking for anything else is refused with 422 `unsupported_operation`.


### 0.14.0

Revision written with the control plane of the table lifecycle (increment 9.6 of `kingres/docs/design/shard-phase9.md`). Summary for the panel:
8 operations added (140 operations, 113 paths); one operation changed (`distributeTable`: a table with rows can be distributed, three optional request properties);
three task kinds, one problem code and one optional `Table` property added; **no change that is not additive**.

#### Breaking

None.

#### Additive

- `previewTableChange` (`POST .../tables/{tableName}/distribution/preview`): the blockers, warnings and notes of the report of the sharding extension and an estimate, without changing anything.
- `undistributeTable` (`DELETE .../distribution`, task kind `table.undistribute`) and `alterTableDistribution` (`PATCH .../distribution`, task kind `table.alter`),
  with the request properties `mode` (`auto`, `online`, `blocking`), `dependentViews` (`refuse`, `recreate`), `cascadeViaForeignKeys`, `targetGroupId`, `cascadeToColocated`.
- `listTablePartitions`, `createTablePartition`, `attachTablePartition`, `detachTablePartition`, `dropTablePartition` (task kind `table.partition`): the user partitions of a distributed table.
- `DistributeTableRequest` has optional `bucketCount`, `mode` and `dependentViews`; a table with rows can be distributed (online or blocking); a table that cannot is refused with
  422 `table_not_eligible` and `Problem.blockers` before the task exists.
- `ProblemCode` has `table_not_eligible`; `Problem` has optional `blockers`; `TaskKind` has `table.undistribute`, `table.alter`, `table.partition`; `Table` has the optional `partitioning`;
  `AuditAction` has the six new mutating operations.

#### Documentation

- The text of `distributeTable` says what changed: before 0.14.0 the table had to be empty. A client that does not know the new properties and codes works as before.
- `undistributeTable` and `alterTableDistribution` do not accept a user-partitioned table in this version (`table_not_eligible`).

### 0.13.0

Revision written with the failover of the map group (increment 5 of `kingres/docs/design/ha-phase5-part2.md`). Summary for the panel:
0 operations added (132 operations, 108 paths); one value added to an enum, the meaning of one id and the answer of one operation
extended; **no change that is not additive**.

#### Breaking

None.

#### Additive

- `AlertKind` has `certificateAuthorityUnavailable` (`critical`, subject `cluster`): the map group was failed over, the new manager leader
  holds no key of the certificate authority, and no certificate can be issued, renewed or revoked until the operator restores `pki/ca.key` and
  `pki/revoked.json` from the backup of the old leader. A client that does not know the kind shows it as an alert of an unknown kind.
- `failoverServer` for the server that runs the primary of the map group (the manager leader) is answered by a server that does not hear it and that can authorize the session and reach a majority of the servers (a lone survivor of a cluster of two servers can do neither, issue 111; see the operator guide):
  202 with a `Task` whose `id` is 0 while no task can be recorded (the steps of the bootstrap, `state` `running`), `Location: /api/v1/failover`.
  `GET /tasks/0` and `GET /failover` are answered by the server that runs the bootstrap until the task is recorded; `GET /failover` then names it
  in `taskId`. In mode `hard` only; `dryRun` and `graceful` answer 422 `unsupported_operation`.

#### Documentation

- The planned switchover (`failoverServer` with `mode: graceful`, ordinary groups): no change of schema. The text of the operation lists the steps and the
  task error codes `standby_behind`, `switchover_unproven`, `cannot_quiesce` and `prepared_transactions_pending`; `group_degraded` (409) is used for the
  first time (no standby streams from the primary); a request that includes the map group still answers 422 `unsupported_operation`. The console
  should show the pause of the writes (events `quiesced` and `writesResumed` with `pauseMs` in the report) and treat `Task.cancellable` as false from the promotion on.
- `Task.id`: 0 is the task that stands for the bootstrap; it never names a stored task.
- The console should show: the pseudo task (a progress bar of the eight steps B1 to B8 while `id` is 0, then the recorded task), the paused
  rebalance (`stoppedBy` `safetyRule`, text "The map group was failed over."), and the alert `certificateAuthorityUnavailable` with the
  steps of its message.

### 0.12.0

Revision written with the fixes for the review of the manual failover and the map group (kingresd). Summary for the panel:
0 operations added (132 operations, 108 paths); one value added to an enum, one optional property added to a schema, the text of one
state corrected; **no change that is not additive**.

#### Breaking

None.

#### Additive

- `FailoverReportSummary.outcome` has the value `completedWithWarnings`: every group was moved, and something that never fails a
  step was left undone or needs reading (a standby that could not be pointed at the new primary, a list of synchronous standbys that is
  still empty, prepared transactions that remain, an incident of `check_cluster`, a skipped call). A client that knows `completed`
  only must show it like `completed` and offer the report.
- `Problem.plan` (`FailoverPlan`, optional): present only on 409 `failover_needs_decision`; it is the plan that `dryRun` would answer, so
  that the console shows the groups, the candidates and the verdict of the refusal without a second request.

#### Documentation

- `FailoverOldPrimary.state` `notScheduled`: the text said that this revision does not rebuild the old primary. It does (the states
  `rebuildScheduled`, `rebuilding` and `standby` exist); `notScheduled` is now the record of an earlier revision and of a group whose
  old primary has no directory to rebuild.
- A failover and the creation or drop of a database, or the distribution of a table, exclude each other (409
  `failover_in_progress` for the database operations, `operation_in_progress` for the failover); the web console shows the message.

### 0.11.0

Revision written with phase 7 of the ledger, signing, publication and anchoring (steps 3 and 4 of the implementation plan of
`kingres/docs/design/ledger-phase7.md`; the design called the revision 0.9.0 before the numbers were taken). Summary for the panel:
28 operations added (132 operations, 108 paths); every operation answers 422 `unsupported_operation` until the version of
`kingresd` implements it (the signing operations, the settings and the trust file are the first); 5 problem codes, 9 alert kinds,
16 audit actions, 8 task kinds, 1 task subject type, **no change that is not additive** (the redefinition of `LedgerBlock.signed`
changes a value that was always false).

#### Breaking

None. `LedgerBlock.signed` keeps its name and type; it was always `false` because no server signature existed, and from 0.11.0 it
means that a signed checkpoint of the chain log covers the block.

#### Additive

- Operations: `getLedgerSettings`, `updateLedgerSettings`, `getLedgerSigning`, `createLedgerSigningKey`, `retireLedgerSigningKey`,
  `revokeLedgerSigningKey`, `getLedgerTrustFile`, `getLedgerPublication`, `listLedgerAnchorTargets`, `createLedgerAnchorTarget`,
  `getLedgerAnchorTarget`, `updateLedgerAnchorTarget`, `deleteLedgerAnchorTarget`, `testLedgerAnchorTarget`, `getLedgerAggregate`,
  `listLedgerAggregates`, `listLedgerAnchors`, `anchorLedgerNow`, `retryLedgerAnchor`, `downloadLedgerAnchor`, `createLedgerBundle`,
  `getLedgerBundle`, `listLedgerClientKeys`, `registerLedgerClientKey`, `revokeLedgerClientKey`, `setTableSignaturePolicy`,
  `upgradeLedgerExtension`, `acknowledgeLedgerDivergence`. `anchorLedgerNow` answers 201 with the records (the design said 202; a 202 of
  this contract is always a task).
- Schemas: `LedgerSettingsCluster`, `LedgerSettingsUpdate`, `LedgerSigning`, `LedgerSigningKey`, `LedgerSigningEvent`,
  `CreateLedgerSigningKeyRequest`, `RevokeLedgerSigningKeyRequest`, `LedgerTrustFile`, `LedgerPublication`, `LedgerAnchorTarget` (with its
  create, update and test shapes), `LedgerAnchor`, `LedgerAggregate`, `LedgerBundleRequest`, `LedgerClientKey` and the request shapes of the
  other operations.
- `LedgerStatus` gains the optional `publication` and `anchoring`; `LedgerVerifyRequest` gains `checks`; `LedgerDigest` gains
  `aggregateSize`; `TaskSubject.type` gains `ledgerKey`.
- Alert kinds `ledgerNotAnchored`, `ledgerAnchorBehind`, `ledgerAnchorFailed`, `ledgerAnchorConflict`, `ledgerChainDiverged`,
  `ledgerGroupUnread`, `ledgerPublicationBehind`, `ledgerSignerUnavailable`, `ledgerDigestOverdue`; problem codes `ledger_not_published`,
  `origin_prefix_locked`, `signing_key_missing`, `last_signing_key`, `chain_not_diverged`; task kinds `ledger.key.create`, `ledger.key.rotate`,
  `ledger.key.retire`, `ledger.key.revoke`, `ledger.key.distribute`, `ledger.bundle.create`, `ledger.epoch.start`, `ledger.upgrade`; the audit
  actions named under "Audit actions".

#### Documentation

Steps 5 and 6 of the plan (the collector, the chain logs, the aggregate and the publication) implement `getLedgerPublication`, `getLedgerAggregate` and
`listLedgerAggregates` **without a change of the contract**: the schemas were written with 0.11.0. `generateLedgerDigest` reads every shard group of the database
(a group that cannot be read is named in `uncoveredShardGroupIds` and the digest is `complete: false`; `503 service_unavailable` when no group answers),
`LedgerDigest.aggregateHash` is the hex of the root of the aggregate log and `aggregateSize` its size (both null while publication is off or no aggregate exists), and
`listLedgerDigests` lists the digests of every group (`id` is the identifier of that digest, not the one of a digest of a single chain). `LedgerAggregateMember.flags`
holds `stale`, `diverged` or `retired`; `LedgerAggregate.complete` is false and `uncoveredShardGroupIds` names the groups whose member is `stale` or `diverged`.
The three reads are answered by the manager leader (a follower forwards them). The files of a publication are not part of this contract: they are served by the
separate listener of `kingresd` in the layout of the C2SP tlog-tiles.

Implemented by `kingresd` with revision 0.11.0 first: `getLedgerSettings`, `updateLedgerSettings`, `getLedgerSigning`, `createLedgerSigningKey`,
`retireLedgerSigningKey`, `revokeLedgerSigningKey` and `getLedgerTrustFile` (the signing keys, step 4 of the plan); of the other 21 operations three are implemented by steps 5 and 6 (above) and the rest answer 422
`unsupported_operation` until their step is built. `getLedgerTrustFile` through a follower keeps `Content-Disposition`. The key tasks have the
subject `ledgerKey` with the id `signing`, and their task error codes are not an enum (clients tolerate codes they do not know): `key_set_damaged`,
`clock`, `term_over`, `not_leader`, `last_signing_key`, `key_files_remain`, `key_file_missing`, `signer_unavailable`, `cannot_sign`, `cannot_activate`,
`cannot_retire`, `cannot_revoke`, `trust_file`, `key_id_collision`.

Step 10 of the plan adds, **without a change of the contract**, `listLedgerAnchorTargets`, `createLedgerAnchorTarget`, `getLedgerAnchorTarget`, `updateLedgerAnchorTarget`,
`deleteLedgerAnchorTarget`, `testLedgerAnchorTarget`, `listLedgerAnchors`, `anchorLedgerNow`, `retryLedgerAnchor` and `downloadLedgerAnchor` (the WORM target; the
formats `ots` and `tsr` of the download answer 422 `unprocessable` until their targets are built). Decisions where the contract is silent: a target is created
disabled unless `enabled` is true, and enabling a target of a kind that needs credentials without them is 400 `validation_failed`; `credentials` is read once and never
returned (`credentialsSet` says whether they are stored; an empty object removes them, `null` or an absent member changes nothing); `config.credentialsPath` names the
operator's own credentials file instead; the state `claimed` of an OpenTimestamps record is shown as `submitted` in `LedgerAnchor.state` and never counts as anchored;
a record of a deleted target has `targetId: null` and keeps `targetName`; `retryLedgerAnchor` answers 409 `conflict` for a record that is not `failed` or `expired`;
a follower forwards all ten to the manager leader, which holds the term (503 with `Retry-After` while a new leader has none).

What is secret and what is not: a private key, a seed, a passphrase and a credential of an anchor target are never part of an answer, a task,
an audit entry or an error; the public key, the fingerprint and the trust file are public and the trust file is not a source of first trust
(an auditor compares the fingerprint with one obtained out of band). The signing keys are one set per cluster and live on the manager
leader and on its candidates; `getLedgerSigning.holders` names them. A key task is one at a time (409 `operation_in_progress`).

### 0.10.0

Revision written with high availability, part 2, the failover of an ordinary group driven by `kingresd` (increment 3 of
`kingres/docs/design/ha-phase5-part2.md`; the switchover, the map group, automatic failover and the old primary's return are
later increments and answer `unsupported_operation`). Summary for the panel: 4 operations added (104 operations, 86 paths):
`getFailoverStatus`, `listFailoverReports`, `getFailoverReport`, `resetAutoFailoverCounter`; `failoverServer` is implemented
for `hard` on ordinary groups; 2 problem codes, 7 alert kinds, 5 audit actions, **1 change that is not additive**.

#### Breaking

1. **`ClusterSettings.autoFailover.timeoutSeconds` has the minimum 30** (it was 1; the design always said 30, and a shorter value
   cannot tell a failure from a pause). Nothing was released.

#### Additive

- `FailoverRequest` gains `shardGroupIds`, `targets` (`FailoverTarget`), `allowDataLoss`, `dryRun` and `comment`; `failoverServer`
  and `restorePreferredPrimaries` answer 200 with a `FailoverPlan` for `dryRun`; `restorePreferredPrimaries` accepts an optional body.
- The schemas of the status and the report: `FailoverStatus`, `FailoverReport`, `FailoverReportSummary`, `FailoverGroupReport`,
  `DataLossAssessment`, `FailoverCandidate`, `FailoverIncident`, `OldPrimaryReport`, `FailoverEvent`.
- `ShardGroup.failover` (`FailoverReadiness`), `TaskStep.shardGroupId`, `ClusterSettings.autoFailover.lastEventAt`,
  `ClusterOverview.autoFailover.limitReached` and `lastEventAt`, `ClusterOverview.failover`.
- Alert kinds `failoverNeedsDecision`, `failoverBlocked`, `failoverDataLoss`, `splitPromotion`, `oldPrimaryRunning`,
  `oldPrimaryNotStopped`, `oldPrimaryNotRebuilt`; problem codes `failover_needs_decision` and
  `lease_settings_differ` (the existing `quorum_unavailable`, 503, is used too); audit actions `resetAutoFailoverCounter`, `failoverGroupStarted`, `failoverGroupPromoted`,
  `failoverGroupFailed`, `oldPrimaryRebuilt`.

#### Documentation

The meaning of `graceful` (the planned switchover), of `Task.cancellable` (false from the moment the task starts to stop the old primary of a group), of the counter's reset and
of the task steps of `server.failover` (one block per group, `TaskStep.shardGroupId`). The task error codes of the failover are
not an enum of the contract (clients tolerate codes they do not know): `superseded`, `lease_still_held`, `lease_held_elsewhere`, `lease_unavailable`,
`lease_lost`, `quorum_unavailable`, `no_candidate`, `target_not_available`, `split_promotion`, `promote_timeout`,
`promote_incomplete`, `bad_promote_target`, `standby_behind`, `prepared_transactions_pending`, `cancelled`. The failover
statuses in `FailoverReportSummary.outcome` add `paused` (a run that waits for an operator).

### 0.9.0

Revision written with phase 4 of the control plane, rebalancing driven by `kingresd`, and the defects that earlier revisions
and the console's adoption of 0.7.0 recorded. Summary for the panel: 0 operations added (100 operations, 82 paths), the six
rebalance operations that answered `unsupported_operation` are implemented, **4 changes that are not additive** (listed below,
acceptable because nothing has been released), 8 new problem codes, additive members listed below. Design:
`kingres/docs/design/shard-phase10.md` (first increment only: the strategy "by bucket count", one move at a time).

#### Breaking

Nothing was released, so these are corrections of the contract's own contradictions; a typed client must adapt:

1. **`GroupLease.holder` is nullable** (it stays required): it is `null` when `state` is `none`. It was a required string, which the
   server could not fill for a group that has no lease.
2. **`Server.lastHeartbeatAt`, `Bucket.bucket`, `ClusterSettings.defaultReplicaCount`, `ServerStatus` and the text of
   `updateServer` and `removeServer` change meaning in their descriptions** to what `kingresd` does. The ones a client can see:
   `draining` now means "should not hold shards and still runs the primary of a group with buckets" (it also was set for a server
   that only hosted standbys), and `decommissioning` is now set (while the removal task runs; it was never set).
3. **`TableDistribution.colocationId` and `bucketCount` are nullable** (they stay required): a reference table is in no colocation
   group. They were required integers, and a reference table could not be made before 0.9.0.
4. **`removeServer` and `updateServer` no longer count a stopped rebalance as running** (`rebalance_in_progress` only while a run is
   pending or running), and `server_owns_buckets` no longer counts standbys the server hosts. A client that waited for a stopped rebalance
   to end before it removed a server no longer has to.

#### Additive

1. **Rebalance** (`getRebalanceStatus`, `startRebalance`, `previewRebalancePlan`, `stopRebalance`, `listRebalanceReports`,
   `getRebalanceReport`): implemented. `RebalanceStatus.stoppedBy` and `pausedReason`, `RebalanceProgress.movesSkipped`,
   `RebalanceReportSummary.stoppedBy`, `error` and `totals.movesSkipped`, `RebalanceReport.placementBefore` and `placementAfter`
   (`PlacementEntry`), `PlannedMove`, `BucketMove` and the moves of a report gain `fromServerId` and `toServerId`, the moves of a report
   gain `attempts` and `skipReason`. Task kind `rebalance` has subject `cluster`/`cluster` (the table said `rebalance`/task id).
2. **`ProblemCode`** gains `nothing_to_rebalance`, `rebalance_not_running`, `cluster_inconsistent`, `version_mismatch`,
   `failover_in_progress`, `group_degraded`, `insufficient_disk` and `no_receiving_server`. `Problem.serverIds` (optional) names, for
   `leader_unavailable`, servers to open instead.
3. **`updateClusterSettings`** answers 200 as before, and 202 with the `Task` and `Location` when the update started
   `standby.reconcile` **and the request carries `Prefer: respond-async`**; a client that does not send it is not affected.
4. **Step state `skipped`** is now what `kingresd` records for a step that skipped itself (`standby.register_in_catalog`; it recorded
   `done` and put `skipped: ...` into the task detail). The text names `kingres_shard 0.5`, the version that provides the registration.
5. **`Database.ledgerSummary`** gains the optional `complete` and `uncoveredShardGroupIds` (the coverage the 0.7.0 changelog announced);
   **`AlertSubject.taskId`** (optional, nullable; `taskFailed` alerts about a failed rebalance); the format of `statementId` and the
   answer to a malformed one (400 `validation_failed`); what `queryMetrics` answers for a metric nobody samples (200, null points).
6. **`distributeTable`**: `method: reference` works (`kingres.create_reference_table`); the text says what the extension needs (an
   empty table for `hash`, no ledger table, the table restrictions) and the refusals are 422 `unprocessable` before the task starts.
7. **`Server.status`** `decommissioning` is set while `server.remove` runs, the dashboard's `ServerCounts.decommissioning` counts it,
   and `ClusterOverview.rebalance.running` and `taskId` are set.

   Review of the rebalancing work (additive, still 0.9.0): **`RebalanceReportSummary.outcome`** gains `cancelled` (a person cancelled the
   task of a stopped or running rebalance; `stoppedBy` is `operator`; no `taskFailed` alert), `Task.cancellable` is true for a `paused`
   task and `cancelTask` ends it at once, starting a stopped rebalance again begins a new round (attempts and skips do not carry over,
   the options of the request replace the old ones), `maxConcurrentMoves` defaults to 1, and a rebalance and a server add, remove, leave
   or failover are excluded atomically (409 `rebalance_in_progress`, `operation_in_progress` or `failover_in_progress` also when the other
   task is created at the same moment). Clients must tolerate an outcome they do not know.

#### Documentation

The README row of the task kind `rebalance`, the step state `skipped` and the extension version in the text of the standby task are
corrected. `Server.lastHeartbeatAt` says who heard the heartbeat (the answering server, not the manager). This version runs one
move at a time (`maxConcurrentMoves` is accepted and recorded); the strategies, weights, automatic mode, draining a server and splitting
a bucket of the design are later increments.

### 0.8.0

Revision written with phase 13, configuration from the console (PostgreSQL parameters at the cluster, server group, server and
database level, the clocks and time zones). Summary for the panel: 11 operations added (100 operations, 82 paths), **0 breaking
changes**, additive changes listed below, 8 new problem codes, 1 new alert kind, 2 new task kinds, 3 new audit actions. No property
was removed, renamed or made required. Design: `kingres/docs/design/config-phase13.md`.

#### Breaking

None.

#### Additive

1. **Operations** (tag `Configuration`): `listConfigParameters`, `getConfigParameter`, `listConfigChanges`, `listConfigServers`,
   `getConfigSummary`, `getClusterTime`, `listTimeZones` (`kingres_readonly`); `previewConfigChange`, `applyConfigChange`,
   `revertConfigChange`, `restartPendingInstances` (`kingres_admin`). The three that start a task answer 202 with the `Task` and a
   `Location`. `previewConfigChange` is a POST that changes nothing and is not audited.
2. **`TaskKind`** gains `config.apply` and `config.restart` (subject type `config`, see the table "Task kinds and subjects").
3. **`ProblemCode`** gains `config_parameter_unknown`, `config_parameter_managed`, `config_parameter_refused`,
   `config_level_not_allowed`, `config_value_below_floor`, `config_change_superseded`, `config_restart_order_conflict` and
   `nothing_pending`.
4. **`AlertKind`** gains `clockDifference`; **`AuditAction`** gains `applyConfigChange`, `revertConfigChange` and
   `restartPendingInstances`.
5. **`ClusterSettings.clock`** (optional) and `ClusterSettingsUpdateRequest.clock`: `maxDifferenceMs` (10 to 600000, default 1000).
   Changing it starts no task, so `updateClusterSettings` keeps answering 200 for it.
7. **`NodeStateInfo.commit`** (optional, nullable): the source commit of the build, 7 to 64 lower-case hexadecimal characters; the panel links the
   running version's source to it (AGPL-3.0-only, section 13).
6. A value that PostgreSQL hides from an ordinary database user (`hidden: true`) is never returned to any role, and values of
   `refused` parameters cannot be stored; nothing in the audit log can be a secret of this feature.

#### Documentation

The README has the two task rows. `kingresd` does not set the system clock of a server (that needs the operating system
administrator and is the job of NTP or chrony); the contract reports clocks and says so in `getClusterTime`.

### 0.7.0

Revision written with high availability, part 1 (heartbeats, group leases, standbys, the client entry point) and the three
gaps the panel reported against 0.6.0. Summary for the panel: 1 operations added (89 operations, 72 paths), **0 breaking
changes**, additive changes listed below, 1 new problem code (`workbench_busy`, which replaces a guess), 3 new alert kinds,
documentation corrections. No property was removed, renamed or made required.

#### Breaking

None. One status changes for a case that had no code of its own: the refusal of a workbench statement because the role or
the server has its slots full was 503 `service_unavailable` (a statement about the server's health, and what the panel
had to guess); it is now 429 `workbench_busy` (see Additive 3). A client that treated every 503 of `executeQuery` as
"retry later" should treat 429 `workbench_busy` the same way, with `Retry-After`.

#### Additive

1. **`Alert.subject`** (the gap in 0.6.0 that kept the panel from naming the server that is behind). A typed object
   `AlertSubject` with `serverId`, `behindServerId`, `shardGroupId`, `databaseName` and `aspect`, each null when
   it does not apply. For `replicationPending`, `serverId` is the leader that keeps the change waiting and
   `behindServerId` the server that is behind. `Alert.serverId` and `Alert.databaseName` stay and equal the subject's.
   The description of `AlertSubject` lists, for every kind, which members it sets.
2. **`LedgerStatus.complete` and `LedgerStatus.uncoveredShardGroupIds`.** The chains of a status are those of the shard
   group of the answering server; the other groups are listed, with the same meaning as on `LedgerDigest`. The
   database summary can state its coverage. (`LedgerChainStatus` is one chain and needs no such member.)
3. **`workbench_busy`** (429, with `Retry-After`), new `ProblemCode`, and `429` and `409` on `executeQuery`: a
   dedicated code for "this role already runs its two statements here, or the server runs four".
4. **`cancelStatement`** (`POST /query/statements/{statementId}/cancel`, role `kingres_readonly`) and
   `QueryRequest.statementId`: cancel one's own running statement. The server cancels the backend it tracks for that
   id; a client never names a process id. 204 on request, 404 when no such statement of the caller runs on this
   server. The cancelled `executeQuery` ends with 422 `sql_error` SQLSTATE `57014`. Not a task (the effect is immediate);
   audited as `cancelStatement`. New `AuditAction` values: `cancelStatement`, `leaseLost`, `leaseFenced`, `leaseAcquired`.
5. **Liveness.** `ServerStatus` text states `suspect` (silent for the suspect timeout, 5 s) and `dead` (the failure
   timeout, 10 s) and that the status returns when the server is heard again. `ServerCounts.suspect` is counted, the counts
   and the list come from one snapshot, `Server.lastHeartbeatAt` is set. The text of the status no longer says that every
   server answers the same: `suspect` and `dead` are the answering server's view. `leader_unavailable` (503) is now also
   the answer of a follower that has not heard from the leader for the leader-loss bound (30 s) to a request that needs a
   session check.
6. **Leases.** `ShardGroup.lease` (optional `GroupLease`: `holder`, `state` held/lost/granted/none, `remainingMillis`,
   `enforced`), the answering server's knowledge. New `AlertKind` values `leaseLost`, `groupWithoutSynchronousStandby`
   and `groupUnderReplicated`; `serverSuspect` and `serverDown` are now raised from heartbeats.
7. **Client entry point metrics**: `MetricName` values `clientConnectionsAccepted`, `clientConnectionsActive`,
   `clientConnectionsRefused`, `clientConnectFailures`, `clientConnectionsMoved`, `clientConnectionsIdleClosed`,
   `clientBytesIn`, `clientBytesOut` and the same with `clientStandby`.
8. **Standbys.** `TaskKind` `standby.reconcile`; `AuditAction` values `standbyCreated`, `standbyRemoved`, `standbyRebuilt`,
   `standbyInstanceStarted`, `standbyInstanceRemoved`, `standbyInstanceRebuilt`, `synchronousStandbyNamesChanged`,
   `replicationSlotDropped`; the text of `updateClusterSettings` (`defaultReplicaCount` starts the task, it does not only
   make a rebalance necessary) and of `ReplicationMember.instanceId` (1048576 plus the standby id while a standby is
   not in the sharding catalog). `replicationLagHigh` also covers a standby slot that retains too much WAL.

#### Documentation

- `autoFailover.timeoutSeconds` now has a real heartbeat source (automatic failover itself comes with the promotion
  in part 2; `failoverServer` and `restorePreferredPrimaries` still answer `unsupported_operation`).
- Deferred to a later revision: `LedgerChainStatus` coverage inside one chain, a cluster-wide view of leases.

### 0.6.0

Revision written with the fix round for the second independent review of `kingresd` and the defects the other engineers
reported. Summary for the panel: 0 operations added (88 operations, 71 paths), 2 breaking changes (both for security),
additive changes listed below, 1 new problem code, 1 new alert kind, documentation corrections. Everything else is additive: new optional
members of responses and requests, new members of enums that the contract already says clients must tolerate unknown
members of (`ProblemCode`, `AlertKind`). No property was removed, renamed or made required.

#### Breaking

1. **`addServer` needs `kingres_admin`** (0.5.0: `kingres_ops`). With `kingres_ops` an operator could make the cluster
   sign a certificate for a server the operator runs and hand it every role's password verifier, which is the way to
   `kingres_admin` (review CP2-02). **A client must:** show and call `addServer` only for administrators; an ops account
   now gets 403 `forbidden`. `joinCluster` was already administrator-only.
2. **`addServer` and `joinCluster` need a pin.** A request without `expectedFingerprint` (body) or the
   `X-Kingres-Pin-Sha256` header and without `allowUnpinned: true` is `400 validation_failed` with `errors[].field`
   `/expectedFingerprint` and code `required` (0.5.0 accepted it and trusted whoever answered first, which for a join
   sent the administrator's password to that peer: CP2-05). A malformed pin is `400` on every server (through a
   follower it used to become trust on first use, CP2-03). **A client must:** send the fingerprint (it can read the
   fingerprint of the server to add from that server's own panel, see additive 4 and 5) or offer an explicit "trust
   whatever answers" choice that sends `allowUnpinned: true`. Colons and upper case are accepted in the fingerprint,
   anything else that is not 64 hexadecimal digits is refused.

Behaviour that is not in the schema: a request that a follower forwards answers `401 unauthenticated` ("sign in again")
when the session can no longer prove itself to the leader (the role's password changed, or the role has no
SCRAM-SHA-256 password).

#### Additive

1. `AddServerRequest.allowUnpinned`, `JoinClusterRequest.allowUnpinned` (boolean, default false), see breaking 2.
2. `SetupTaskSummary.detail` (string or null, optional): the same text as `Task.detail`; for a join or an add it says
   whether a pin was checked and which fingerprint.
3. `ProblemCode` `internal_api_disabled` (409): a server that runs without `-internal-listen` is a configuration state,
   not a missing feature; `addServer`, `removeServer`, `leaveCluster`, `renewServerCertificates` and
   `revokeServerCertificates` answer it (0.5.0: 422 `unsupported_operation`, which the panel showed as "not
   implemented in this version").
4. `NodeStateInfo.internalFingerprint` (hex or null, optional): the fingerprint of the certificate of the internal API
   of an uninitialized server (its bootstrap certificate). It is answered only to a loopback caller while the panel is
   loopback-only, or to a request with a valid `X-Setup-Token`; null for everyone else.
5. `LocalServerInfo.internalFingerprint` (hex or null, optional): the certificate the internal API presents now,
   readable by any signed-in role.
6. `LedgerDigest.complete`, `LedgerVerification.complete` (boolean) and `uncoveredShardGroupIds` (int32 list), optional
   in the schema, always sent by 0.6.0: the shard groups whose ledger chain the digest or the verification did not
   cover. **A client must not show a `passed` verification with `complete: false` as proof for the whole database.**
   `aggregateHash` stays null for an incomplete digest.
7. `AuditEvent.serverId`, `AuditPage.partial`, `AuditPage.missingServers` (optional). `listAuditEvents` answers for the
   whole cluster from any server, like `listLogs`; event ids are unique in the cluster (an opaque number below 2^53,
   no sequence); an audit cursor of 0.5.0 is refused with 400 (cursors are not valid across revisions); an audited
   mutation answers 503 `service_unavailable` before anything is done when the audit log cannot be written.
8. `AlertKind` `replicationPending`: a change of roles (or other cluster state) has not reached a server that the leader
   still waits for. Subject `server:<leader>|behind:<server>`.
9. New schema `LedgerProofBlock` (allOf of `LedgerProofBlockHeader` and `block_hash`); `InclusionProof.block` refers to it.
   The wire format is unchanged; generators now produce a usable type instead of an intersection with an empty object.
10. `LocalSettings.dataPaths.walDirectory` and `logDirectory` are always present in the answer, `null` when they are the
    default (0.5.0 left them out); the `required` list is unchanged (`dataDirectory`).
11. **`getSession` and `listThisServerInstances` work while the system database is stopped** (they answered 503
    `system_database_stopped`; `startThisServerInstance` was the only exception). They answer for a session this
    process has already validated, with the roles of the last successful role check (at most one hour old), and
    never for a session or role this process has not checked, after any role change on the cluster, or past that
    age. `Session` gains optional `degraded` (boolean), `degradedReason` and `clientAddress`; `getSession` marks the
    answer `degraded: true` in that state. `listThisServerInstances` answers from the instance manager's memory
    (state from the manager; size and lag null; 503 if this process never read the list). The operations that work
    in the stopped state are exactly `startThisServerInstance`, `getSession` and `listThisServerInstances`; the state
    begins when the stop or restart is accepted. A client can drop the copy of the session JSON and CSRF token it
    kept in browser storage for this case, and the guess of the instance id before a start.
12. `Session.clientAddress` (optional): the TCP peer address of the request that made or read the session (behind a
    reverse proxy it is the proxy's address).
13. `replaceNetworkAccess` accepts the query parameter `dryRun=true` (any value other than true or false is 400): the
    same validation, 409 and 422 as a real change, answered 200 `NetworkAccessCheck {valid, revision}` without a task
    and without an audit event. A client can drop its own pre-check against locking itself out.

#### Documentation

1. Sessions and bearer tokens are per server: a token from server 1 gives 401 on server 2 (`login`, the two
   security schemes).
2. `LedgerDigest.chains[].document` must be kept byte-exact by clients: the verifier needs the exact bytes.
3. `Server.joinedAt` and `uptimeSeconds` are set for servers that joined (0.5.0 answered null). `ServerStatus.pendingRebalance`
   is "the server should hold shards, is the primary of no bucket and buckets exist"; it no longer depends on how far the
   copy of a neighbouring group's buckets has come, so `live` and `pendingRebalance` are deterministic.
4. `getDatabase` on a follower answers the same `sharding.bucketCount`, `ledger.mode` and `digestIntervalSeconds` as the
   leader (0.5.0 answered null on a follower; the contract text did not change).
5. `executeQuery`: a cut result of a statement that changes data is committed and reports its real command tag and
   `truncated: true` (0.5.0 rolled it back and answered a `SELECT n` tag); `timeoutMs` ends as 422 `sql_error` with
   SQLSTATE 57014 and never as 503; a role runs at most two statements at once; a value above 1 MiB or a row above 16 MiB
   is 422. `LedgerDigest.generatedBy` is the requesting role or `system` as the text always said (0.5.0 returned the
   service role).
6. While an instance is stopping or restarting, the only answer of the operations that need the system database is
   `system_database_stopped`.

### 0.5.0

Revision written with the fifth increment of `kingresd` (certificate renewal and revocation, cluster-wide logs, alerts
and metrics, the alert kinds that nothing raised). Summary for the panel: 2 operations added (88 operations, 71 paths), 0 breaking
changes, 16 additive changes, 2 new problem codes, 5 corrections of text. **Every change of the schema is additive**: new
operations, new optional response properties, new members of enums that the contract already says clients must
tolerate unknown members of (`TaskKind`, `AlertKind`, `AuditAction`, `ProblemCode`); no property was removed, renamed,
made required or given another meaning, and no operation changed its path, method or required role. A client generated
from 0.4.0 keeps working; it simply does not know the new members.

#### Breaking

None. (Three behaviours of the server changed to what 0.4.0 already said or implied; see "Documentation", 1 to 3.
A client that sent an alert cursor or a log cursor taken from a 0.4.0 server must start the list again: cursors are
opaque and are not valid across revisions, as the conventions always said.)

#### Additive

1. **`renewServerCertificates`** (`POST /servers/{serverId}/certificates/renewals`, `kingres_admin`, 202 + task
   `certificate.renew`): gives a server a new certificate now. **`revokeServerCertificates`**
   (`POST /servers/{serverId}/certificates/revocations`, `kingres_admin`, 202 + task `certificate.revoke`): revokes
   every certificate of the server and sends the revocation list to every server and instance. Both are described
   with what stops working and how a revoked server gets back in. The renewal job of the servers (a server renews
   its own certificate when less than a configurable part of its lifetime is left) has no operation: it is not
   controlled through the API.
2. **`TaskKind`** gains `certificate.renew` and `certificate.revoke` (subject type `server`, the server id; see the table
   "Task kinds and subjects").
3. **`ProblemCode`** gains `certificate_revoked` (409: `renewServerCertificates` and `revokeServerCertificates` for a
   server whose certificates are revoked) and `certificate_authority_unavailable` (503: the operation needs the
   certificate authority key and the manager leader does not hold it; also `addServer`, `joinCluster`, `removeServer`
   and `leaveCluster`, which need it too). The `Conflict` response lists the first.
4. **`MissingServer`** (new schema) and the optional properties **`partial`** (boolean) and **`missingServers`**
   (array of `MissingServer`) of `LogPage`, `AlertPage` and `MetricQueryResult`. A cluster-wide answer is built
   from the parts of every server; a server that did not answer within its deadline, could not be reached, refused
   or answered something invalid is named with its `reason` (`timeout`, `unreachable`, `refused`,
   `invalidAnswer`) and `partial` is true; the page holds what the others know. This is how a partial answer looks
   (0.4.0 had no way to say it, and the server answered for one server only).
5. **`listLogs`, `listAlerts` and `queryMetrics` answer for the whole cluster from any server**, as their summaries
   always said. `listLogs` now also applies `level` as "this level or more severe" and `q` (they were ignored or
   exact), orders by time, then server id, with a cursor that is a position in that order. `listAlerts` lists the
   alerts that every server keeps about itself and the cluster alerts of the manager leader. `queryMetrics`
   combines the samples of every server (a sum or an average by metric, as for one server).
6. **Alert ids** are unique in the cluster and name the server that holds the alert (the high bits are a number that
   the manager leader gave the server); ids stay below 2^53. `acknowledgeAlert` can be sent to any server.
7. **`AlertKind`** gains `certificateRenewalFailed` (the renewal job of a server failed three times in a row). The kinds
   `ledgerPendingTooOld`, `versionMismatch` and `certificateExpiring` were listed in 0.4.0 and are raised now, each with a
   condition, a clearing condition and one open alert per subject: see the README of `kingresd`, "Alerts raised since
   0.5.0".
8. **`AuditAction`** gains `renewServerCertificates`, `revokeServerCertificates` (operations) and the events that are not
   operations `certificateRenewed` and `certificateRenewalFailed` (actor `system`).
9. **`Server.certificateRevokedAt`** (optional, nullable date-time): when the certificates of the server were revoked.
10. `info.version` is 0.5.0.
11. The description of `Alert.id` says what the number means; the description of the three list operations and
    `queryMetrics` say what a cluster-wide answer is.
12. `listTables`, `listRoles` and `listGrants` page with a keyset in SQL (a hard cap on what one request reads); the
    wording of the cursor is unchanged (opaque), only a cursor of 0.4.0 is no longer valid.
13. The 503 problem `certificate_authority_unavailable` carries `Retry-After: 60`.
14. The `BadRequest` response states when an unknown member of a request body is `bad_request` and when it is
    `validation_failed` (see "Documentation", 3).
15. `renewServerCertificates` and `revokeServerCertificates` answer 404 for an unknown server, 409
    `operation_in_progress` while another task of the server runs, 409 `conflict` for a server that is not an active
    member; `revokeServerCertificates` refuses the manager leader's own server with 409 `server_hosts_map_group`.
16. The task table lists the two new kinds with their subject.

#### Documentation

1. **`leaveCluster` returns the server to `uninitialized`**, not `standalone` (0.4.0 said `standalone`; the server
   never did): its instance, key and certificates are deleted and it gets a new setup token.
2. **A forced leave without a reachable manager leader** answers 202 with a `Task` of `id` 0 (`state` `done`, one
   step) that cannot be fetched (`GET /tasks/0` is 404): no task can exist on a cluster that cannot be reached. The
   same holds when the leader refuses the revoked certificate of the server. Without `force` this is 503
   `service_unavailable`. The cluster keeps listing the server until `removeServer`.
3. **Unknown members of a request body.** For the requests the contract declares closed (`ServerUpdateRequest`,
   `LocalSettingsUpdate`, `InclusionProofRequest`) the answer is 400 `validation_failed` with `errors[].field` naming
   the member and `code` `unknown_property` (the server answered `bad_request` for `InclusionProofRequest`; fixed).
   For every other request body an unknown member is 400 `bad_request`, as before.
4. `listLogs` and `listThisServerLogs` order, filter and page as described above; a `partial` answer is still 200.
5. The revocation text states that a revoked server is still reachable by the leader for the revocation list and for
   its own removal, and that a server that owns buckets has no way back before a rebalance exists.

### 0.4.0

Revision written with the fourth increment of `kingresd` (design: `docs/design/control-plane-3.md`) and the fixes of
the security review of 2026-11-14. Summary for the panel: 0 operations added (86 operations, 69 paths), 7 breaking
changes (1 required role, 4 response schemas with new required properties or a new shape, 2 changes of behaviour that were
only described), 12 additive changes, 8 new problem codes. The revision number stays
0.4.0. Not in this revision: the operations to revoke and renew a certificate.

#### Breaking

1. **`listLogs` and `listThisServerLogs` now need `kingres_ops`** (was `kingres_readonly`). The log of a PostgreSQL
   instance can contain data values of statements of other roles (finding CP-03 of the review); the panel must hide
   the Logs page from `kingres_readonly` and `kingres_stats` accounts. The text of statements itself is no
   longer written to the log of managed instances.
2. **`Task.detail` is a new required response property** (string or `null`): free text the running step recorded,
   for example `Waiting for server db3, which cannot be reached (Create the database on server db3).` or the
   certificate fingerprint seen when a server was added. Existing clients that ignore unknown properties are
   unaffected; a client that validates strictly must accept it.
3. **`Server` has three new required response properties** (`GET /servers`, `GET /servers/{id}`,
   `PATCH /servers/{id}`): `certificateExpiresAt` (date-time or `null`: not available), `seenFingerprint` (64
   lower-case hex characters or `null`: no first contact recorded, for example the server that created the cluster)
   and `fingerprintPinned` (boolean; false whenever `seenFingerprint` is null). Clients that ignore unknown
   properties are unaffected.
4. **`InclusionProof` has a new shape** (nothing served it before: `createInclusionProof` answered 422
   `unsupported_operation`, so no client can depend on the 0.3.0 shape). The old camelCase members `leafHash`,
   `leafIndex`, `merklePath[] {hash, position}`, `transactionMerkleRoot`, `block` (`LedgerBlock`), `shardHeadPath`,
   `aggregateHash`, `digestId`, `hashVersion`, `shardGroupId`, `ledgerTxId`, `primaryKey`, `schema`, `table` are
   **removed**, with the schema `MerkleStep`: the extension's proof carries no leaf hash and no left/right positions
   (the side follows from the index) and no aggregate path. The body is now exactly the document of
   `kingres.ledger_inclusion_proof` with its snake_case members (`format`, `chain_id`, `relation`, `table_id`,
   `ledger_txid`, `seq`, `op`, `row_hash`, `entry_index`, `entry_count`, `entry_path`, `tx_root`, `user_name`, `tx_index`,
   `tx_path`, `block`, `chain`) plus one member `shard_group_id`; see "Inclusion proofs and `kingres-verify`" below.
   New schema `LedgerProofBlockHeader`. The rule "`InclusionProof.op` is required and is `I` or `D`" still holds.
5. **`LedgerDigest.chains[].document` is a new required response property**: the digest of that chain exactly as the
   extension returned it (`chain_id`, `height`, `block_hash`, ...), which `kingres-verify --digest` needs and the
   camelCase members do not hold.
6. **`removeServer` no longer drains.** The 0.3.0 text said that the task marks the server `draining`, rebalances and
   removes it. A server is removed only when it holds no bucket copy; otherwise 409 `server_owns_buckets`. To empty
   a server: `PATCH` `shouldHaveShards: false`, `POST /rebalance`, then `DELETE`. (This is what the server did; the old
   text was never implemented.) A `dead` server: 422 `node_state_invalid`.
7. **`leaveCluster` refuses a server that holds any bucket copy** (was: only the sole holder of a bucket), the same
   rule as `removeServer`; `force` no longer skips the three conflict checks, only the requirement that the rest of
   the cluster is reachable.

#### Additive

1. **`JoinClusterRequest.expectedFingerprint` and `AddServerRequest.expectedFingerprint`** (optional string, SHA-256
   hex, colons allowed): pins the certificate of the other server on first contact. The header
   `X-Kingres-Pin-Sha256` of 0.3.0 still works; if both are given they must agree (400 otherwise). The seen
   fingerprint is in `Task.detail` of `server.add`, in the audit event (`fingerprintPinned`) and now in
   `Server.seenFingerprint`.
2. **Internal address convention** (stated in the descriptions of both requests): the internal API of a server is at
   its REST host and the port above its REST port. There is no `internalAddress` field.
3. **`TaskKind`** gains `replicate.apply` (see "Task kinds and subjects"; it was already used in 0.3.0 but hidden
   from the task list). Every kind the server uses is in the table, each with one subject type.
4. **`TaskStep.detail`** is now filled: for the running step it repeats `Task.detail`.
5. **`AlertKind`** gains `ledgerPendingTooOld`, `versionMismatch` and `certificateExpiring`
   (`ledgerVerificationFailed` existed).
6. **`LedgerVerification.taskId`** is nullable (a verification recorded by the extension without a task).
7. **`QueryResult.truncated`** is also `true` when the byte budget of the result (16 MiB) is reached, not only
   when `rowLimit` is; a single value larger than 1 MiB makes the statement fail with 422 `unprocessable`.
8. **`ProblemCode`** gains `instance_already_running`, `instance_already_stopped`, `server_owns_buckets`,
   `server_hosts_map_group`, `last_server`, `server_group_not_empty`, `ledger_entry_pending` (all 409) and
   `system_database_stopped` (503). The enum description and the `Conflict` response list which operation answers
   which.
9. **409 `Conflict` is now listed by `updateServer` and `createInclusionProof`** (the other operations of the
   conflict list had it already).
10. **`LedgerInconsistency.kind`** gains `other` (a check of the extension with no kind of its own; `detail` starts
    with the check name).
11. **`ServerUpdateRequest`, `LocalSettingsUpdate` and `InclusionProofRequest` are closed**
    (`additionalProperties: false`): a member that is not listed is 400 `validation_failed`. Stated so that the
    server's refusal is specified; no client could send another member meaningfully.
12. **`InclusionProofRequest`**: `ledgerTxId` now means the transaction that removed a version (required for
    `op: D`), and `schema`, `table` have length limits. The member names are those of 0.3.0.

#### Documentation

1. `info.version` 0.4.0.
2. `TableClass`: **`plain` is never combined with another class** (a plain table with a ledger is `[ledger]`).
3. Role changes (`createRole`, `updateRole`, `deleteRole`, `setRoleMemberships`, `setRoleClusterRoles`) end the
   sessions and tokens of the changed role on every server at once; a role that is dropped, disabled or expired is
   refused on its next request (401); cluster roles are re-derived on every request (cache of 3 seconds).
   Membership in `pg_*` roles other than the harmless monitoring ones, and in roles with the SUPERUSER,
   REPLICATION or BYPASSRLS attribute, is refused with 400 `validation_failed`; the query workbench answers 403 for
   a role that has such an attribute or a membership giving access to server files, programs or logs.
   User names with control characters are refused by `login` with 400.
4. **Stopping the instance that hosts the system database** (decision: allowed, no flag). `stopThisServerInstance`
   accepts it; the API keeps answering from the process; every authenticated operation except
   `startThisServerInstance`, and `login`, answers 503 `system_database_stopped` until the instance is started;
   `startThisServerInstance` works from the in-memory session with the roles of the last successful check;
   `getHealth`, `getReadiness`, `getNodeState` keep answering; the stop task is recorded `done` just before the
   shutdown. Also stated: 409 `instance_already_stopped`, `instance_already_running`, `operation_in_progress` and
   `no_replica_available` (`force` overrides only the last one) on start, stop and restart.
5. **`leaveCluster` and `removeServer` conflicts** (409, checked in this order): `last_server`,
   `server_hosts_map_group` (an instance of shard group 0 on the server), `server_owns_buckets`, then
   `rebalance_in_progress` and `operation_in_progress`; `removeServer` answers 404 for an unknown server and 422
   `node_state_invalid` for a `dead` one.
6. **`updateServer`**: only `serverGroup` and `shouldHaveShards` can change; everything else is read-only (400);
   an empty body is 400; an equal value is a no-op 200; an unknown group is 422 `unprocessable` (`/serverGroup`);
   409 `operation_in_progress` while the server is being added, removed or left; 409 `rebalance_in_progress` while
   a rebalance runs.
7. **Server groups.** `createServerGroup`: duplicate name 409 `already_exists` (case-sensitive), pattern or length
   violation 400 `validation_failed`. `deleteServerGroup`: unknown group 404, group with servers 409
   `server_group_not_empty` (`detail` lists the ids); nothing changes on a refusal.
8. **Local settings.** `getThisServerSettings`: `restartRequired` is a persistent state until the instances are
   restarted. `updateThisServerSettings`: partial update of `memoryQuota`, `logLevel`, `logDirectory`; `logLevel`
   never needs a restart, the other two do (`restartRequired: true` in the response); an unknown or immutable
   member is 400; a quota the machine cannot hold or a log directory that is not an absolute existing writable
   directory is 422 `unprocessable`; the operation is local.
9. **Ledger verifications.** `listLedgerVerifications`: newest first, cursor paging as for every large list, bad
   cursor 400, `items: []` for a database without verifications; only finished runs have an id (a run in progress
   is followed through its task). `getLedgerVerification`: at most 100 inconsistencies, 404 for another
   database's run. `LedgerVerification`: the id is the control plane's; the extension's `clean`, `problems` and
   `failed` map to `passed`, `failed` and `failed`; `scope` is derived from the start height; `taskId` is the
   `ledger.verify` task that recorded the run and is never null for a run started with `startLedgerVerification`.
10. **`createInclusionProof`**: how the row is found (as the signed-in role, by full primary key; removed versions
    by the history row's `ledger_txid`, readable by the table owner only), the refusals (404, 403, 422, 409
    `ledger_entry_pending`) and the `kingres-verify` recipe; see "Inclusion proofs and `kingres-verify`".
11. `NodeStateInfo.setupTask` and `SetupTaskSummary` were specified in 0.2.0 and 0.3.0 and are unchanged; the server
    must emit them (see "Setup flow"). The check script now guards that `setupTask` is required.
12. The items that an earlier draft of this revision listed as "not in this revision" (`removeServer`,
    `createInclusionProof`, server groups) are specified now. Still not in this revision: the operations to revoke
    and renew a certificate; they do not exist in the contract.

### 0.3.0

Revision written together with the second increment of `kingresd` (design: `docs/design/control-plane-2.md`).
Notation as in 0.2.0. Summary for the panel: 2 new operations (86 operations, 69 paths), 8 response properties
became nullable, 5 response properties are new and required, 1 request property is new and optional.

#### Breaking

1. **Response properties became nullable** (accept `null` = "not available"):
   - `Server.version` (the version of a remote server is unknown until it reports it);
   - `Database.createdAt`, `Database.createdBy` (databases created outside the control plane have no record);
   - `ClusterOverview.clusterId`, `ClusterOverview.name` (node state without cluster identity);
   - `LedgerStatus.mode`, `LedgerStatus.digestIntervalSeconds` (now consistent with `Database.ledger.*`: no catalog
     stores either, so the server answers `null` instead of an invented `optIn`/3600);
   - `LocalServerInfo.postgresVersion` (no instance is running).
2. **New required response properties** (the server must emit them; clients may rely on them):
   - `SetupTaskSummary.steps[]` (`name`, `state` in `pending|running|done|failed`), `createdAt`, `updatedAt`;
   - `TableColumn.blockingKeys[]` (index names of the primary and unique keys that lack the column; non-empty
     exactly when `distributionBlockedReason` is `notInUniqueKey`);
   - `InclusionProof.op` (`I` or `D`).
3. **`DistributionBlockedReason.notInUniqueKey` changed meaning** (clarified, previously ambiguous): the table has
   at least one primary or unique key that does not contain the column. A table without any unique key never
   has this reason, and a column that is part of every unique key can be distributed.

#### Additive

1. **`getClusterSummary`** (`GET /cluster/summary`, role `kingres_stats`): `ClusterSummary` (`clusterId`, `name`,
   `health`, `serverCount`, `databaseCount`, `openAlerts`), so that a statistics-only account has a cluster view.
2. **`enableTableLedger`** (`PUT /databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/ledger`, role
   `kingres_admin`): body `EnableTableLedgerRequest` (`mode` `appendOnly|updatable`), answers 200 with the `Table`;
   one-way. New `AuditAction` value `enableTableLedger`.
3. **`InclusionProofRequest.op`** (`I` default, or `D`): which ledger entry of the row to prove; `D` proves a removal
   (updatable ledger tables).
4. Examples of `SetupTaskSummary` and `TableColumn` updated.

#### Documentation

1. `info.version` 0.3.0.
2. `Forbidden` response: the permitted addresses while `localhostOnly` are `127.0.0.0/8` and `::1`; every address
   otherwise.
3. `TableColumn.type` is the text of `format_type(atttypid, atttypmod)`, for display only.
4. `DatabaseCreateOptions.collations[].encodings`: `null` means every encoding, an empty array means none.
5. The meaning of `null` for the setup, ledger and table fields above is stated in each description.

### 0.2.0

Notation: `Schema.property` names a property in `components/schemas`; "server must emit" means that a response
schema now requires a property the 0.1.0 server did not send.

#### Breaking

1. **Server ids are strings.** New schema `ServerId` (`type: string`, 1 to 255 characters; the host of the server's
   instances in `kingres.node`). Changed from integer (int32) to `ServerId`:
   - path parameter `serverId` of `getServer`, `updateServer`, `removeServer`, `failoverServer`
     (`/servers/{serverId}`, `/servers/{serverId}/failover`); the component parameter `ServerId`;
   - query parameter `serverId` of `listBuckets`, `listLogs`, `queryMetrics`;
   - properties `Session.serverId`, `NodeStateInfo.serverId`, `LocalServerInfo.serverId`, `Server.id`,
     `Instance.serverId`, `ServerGroup.serverIds[]`, `ClusterOverview.managerLeader.serverId`,
     `Bucket.primaryServerId`, `Bucket.replicaServerIds[]`, `ServerBucketCount.serverId`,
     `ReplicationMember.serverId`, `ShardGroup.preferredPrimaryServerId`,
     `RebalancePlan.serverImpacts[].serverId`, `NetworkAccess.applyStatus[].serverId`,
     `ClusterSettings.restart.serverIds[]`, `LogEntry.serverId`, `Alert.serverId`,
     `MetricSeries.labels.serverId`;
   - `TaskSubject.id` for server subjects is the `ServerId`.
   The backend's "smallest `node_id` on the host" is replaced by the host string itself.
2. **Shard group ids are `group_id`.** The map group is group 0 (`ShardGroup.id: 0`, `Instance.shardGroupId: 0`),
   no longer 1; every other id is the catalog `group_id`, no more `group_id + 1`. `Instance.id` and
   `ReplicationMember.instanceId` stay `node_id`. Affects `Instance.shardGroupId`, `ShardGroup.id`,
   `Table.homeShardGroupId` (default home is the map group, 0), and every other `shardGroupId` field, which
   all use the same numbering.
3. **Request and response schemas are split** (item 7 of the review). New request schemas:
   `ShardingCreateSettings`, `ReplicationCreateSettings` (only `durability`), `LedgerCreateSettings`.
   `DatabaseCreateRequest.sharding|replication|ledger` now reference them. `ShardingSettings`,
   `ReplicationSettings`, `LedgerSettings` are response-only now; `ReplicationSettings.replicaCount` is a plain
   required response property (no longer `readOnly`) and appears in no request schema. A whole-file check found no
   other response-only field in a schema reused by a request (`ClusterSettings.autoFailover.eventsSinceReset`
   is `readOnly` but `ClusterSettings` is response-only; the update request is `ClusterSettingsUpdateRequest`).
4. **`GET /tasks/{taskId}` no longer accepts the setup token** (the `setupToken` security alternative is removed).
   Follow setup tasks with `GET /setup/state` (`setupTask`).
5. **Server must emit new required response properties**: `NodeStateInfo.setupTask` (null or `SetupTaskSummary`),
   `Session.clusterId` and `Session.clusterName` (nullable, but present), `RebalanceStatus.lastReport` (nullable,
   present), `Server.lastHeartbeatAt` (now required, nullable), and `columns` in the response of `getTable`.
6. **`getTable` returns `TableDetail`** (`Table` plus required `columns[]`) instead of `Table`. `listTables` still
   returns `Table` items without columns.
7. **Response properties became nullable** (clients must accept `null` = "not available"; servers return `null`
   instead of 0 or invented values):
   - `Server`: `uptimeSeconds`, `joinedAt`, `lastHeartbeatAt`, `sizeBytes`;
   - `ServerResourceSummary`: `cpuUsagePercent`, `memoryUsedBytes`, `memoryTotalBytes`, `diskUsedBytes`,
     `diskTotalBytes`; `CpuUsage`: `cores`, `usagePercent`, `loadAverage1m`; `MemoryUsage`: `totalBytes`,
     `usedBytes`, `quotaBytes`; `DiskUsage`: `totalBytes`, `usedBytes`;
   - `Instance.sizeBytes`;
   - bucket and table sizes: `DatabaseBucketCount.primarySizeBytes|replicaSizeBytes`,
     `ServerBucketCount.primarySizeBytes|replicaSizeBytes`, `ColocationGroup.sizeBytes`,
     `PlannedMove.estimatedSizeBytes`, `RebalancePlan.totals.totalBytes|estimatedDurationSeconds`,
     `BucketMove.sizeBytes`, `Table.sizeBytes`, `Table.estimatedRows` (`Bucket.sizeBytes` already was);
   - per-database settings: `DatabaseGeneral.owner|encoding|lcCollate|lcCtype|connectionLimit`,
     `ShardingSettings.bucketCount`, `ReplicationSettings.durability`, `LedgerSettings.mode|digestIntervalSeconds`;
   - per-database statistics: `DatabaseStats.sizeBytes|tableCount|activeConnections|transactionsPerSecond`,
     `DatabaseHealth.underReplicatedBuckets|unavailableBuckets`, `Database.ledgerSummary.verificationState`;
   - ledger: `LedgerChainStatus.verificationState`, `LedgerStatus.verificationState|ledgerTableCount`,
     `LedgerDigest.generatedBy`, `LedgerVerification.startedBy|blocksChecked|rowsChecked`.
   The request schemas keep non-null types.
8. **`AuditEvent.action` values** are `operationId`s (and `loginFailed`, `setupTokenRejected`, `autoFailover`), not
   dotted names; the type is the closed enum `AuditAction`, also for the `action` query parameter of `listAuditEvents`.
9. **`NodeAddress` validation tightened**: the port must be 1 to 65535 (the 0.1.0 pattern accepted 99999).
10. No `operationId` was renamed or removed. Schema names changed or added: see items 3 and 6 and "Additive".

#### Additive

1. **New operations** (84 operations, 67 paths now): `checkSetupToken` (`POST /setup/token-check`, scheme
   `setupToken`, rate limited, responses 204/401/403/422/429/503, no body) and `getDatabaseCreateOptions`
   (`GET /database-create-options`, role `kingres_readonly`, returns `DatabaseCreateOptions`: `encodings[]`,
   `collations[]`, `bucketCount {default 128, minimum 1, maximum 4096}`, `replicaCount`, `defaultDurability`,
   `ledgerDigestIntervalSeconds`). New schemas `DatabaseCreateOptions`, `IntegerRange`.
2. **Shared responses added to existing operations**:
   - 422 on 54 operations: `logout`, `getSession`, `getThisServer`, `getThisServerResources`,
     `listThisServerInstances`, `getThisServerInstance`, `restartThisServerInstance`, `stopThisServerInstance`,
     `startThisServerInstance`, `getThisServerSettings`, `leaveCluster`, `listThisServerLogs`, `getCluster`,
     `listServers`, `getServer`, `removeServer`, `failoverServer`, `listServerGroups`, `createServerGroup`,
     `deleteServerGroup`, `listDatabases`, `getDatabase`, `listTables`, `getTable`, `listBuckets`,
     `getBucketDistribution`, `getReplicationTopology`, `restorePreferredPrimaries`, `getRebalanceStatus`,
     `previewRebalancePlan`, `stopRebalance`, `listRebalanceReports`, `getRebalanceReport`, `listTasks`, `getTask`,
     `cancelTask`, `listClusterRoles`, `listRoles`, `getRole`, `deleteRole`, `setRoleClusterRoles`, `listGrants`,
     `applyGrantTemplate`, `getNetworkAccess`, `listAuditEvents`, `getClusterSettings`, `listLedgerStatus`,
     `listLedgerBlocks`, `listLedgerDigests`, `listLedgerVerifications`, `getLedgerVerification`, `listAlerts`,
     `acknowledgeAlert`, `listLogs` (meaning `unsupported_operation` among the other 422 codes; the backend's 29
     "not yet" operations are among them);
   - 429 on `login`, `initCluster`, `joinCluster`;
   - 503 on `logout`, `getSession`, `listClusterRoles`;
   - 403 on `logout`, `getSession` (CSRF, role) and on `initCluster`, `joinCluster` (non-permitted address while
     `localhostOnly`);
   - 400 on `restartThisServerInstance`, `stopThisServerInstance`, `leaveCluster` (optional body), `listServers`,
     `dropDatabase`, `getBucketDistribution` (query parameters);
   - 405 on every operation, via the new `components/responses/MethodNotAllowed` (`Allow` header, `Problem` body).
3. **`ProblemCode`** gains `method_not_allowed`.
4. **Setup**: `SetupTaskSummary` (`id`, `kind` `cluster.init|cluster.join`, `state`, `progressPercent`, `error`) and
   `NodeStateInfo.setupTask`; examples `initRunning`, `initDone`, `initFailed` of `getNodeState`.
5. **Session**: `Session.clusterId` and `Session.clusterName` in the login and `getSession` responses.
6. **Tables**: `TableDetail`, `TableColumn` (`name`, `type`, `nullable`, `canBeDistributionColumn`,
   `distributionBlockedReason`) and `DistributionBlockedReason` (`shardingDisabled`, `tableNotPlain`,
   `unsupportedType`, `notInUniqueKey`).
7. **Rebalance**: `RebalanceStatus.lastReport` (nullable `RebalanceReportSummary`); `progress` stays null while idle.
8. **Audit**: schema `AuditAction` (operation ids of all mutating operations except `previewRebalancePlan`,
   `createInclusionProof`, `checkSetupToken`, plus `login`, `logout`, `executeQuery`, and the events
   `loginFailed`, `setupTokenRejected`, `autoFailover`).
9. Script `scripts/check-contract.mjs` with `package.json` (dependency `yaml`).

#### Documentation

1. `info.version` 0.2.0; `info.description` states the uniform response rule, the identifier mapping and the
   meaning of `null`.
2. README: shared-response table with the exceptions; "Transport-level responses" (405, unknown path 404, 500);
   identifier table (`node_id`, `group_id`, string server id); "Task kinds and subjects" table; "Setup flow";
   "Audit actions"; durability to `synchronous_commit` table (`async`=`local`, `sync`=`on`, `syncApply`=`remote_apply`);
   default bucket count 128 (1 to 4096); design notes 2, 3, 5, 8, 15, 17 and 18 revised; how to run the check.
3. `GET /auth/session`: returns the session's current CSRF token and never rotates it; the security scheme text no
   longer says "login or `GET /auth/session`" issues it.
4. Descriptions of `login`, `getSession`, `getNodeState`, `initCluster`, `joinCluster`, `getTask`, `getRebalanceStatus`,
   `getTable`, `listAuditEvents` (`action` filter) and of the responses `UnprocessableEntity`, `TooManyRequests`,
   `Forbidden`, `AcceptedTask`; `TaskKind` and `TaskSubject.id` point to the mapping table; "the map group has id 1"
   removed everywhere (`Instance.shardGroupId`, examples now use 0).
5. Examples updated: server ids are host strings (`10.0.0.11`), the map group is group 0 in server, topology and
   slot examples (`kg_g0_i4`), audit `action: createDatabase`, rebalance status (`lastReport`, idle), table detail with
   columns, session with cluster identity.
6. Verified that the decisions "default bucket count 128, range 1 to 4096" and "`async`=`local`, `sync`=`on`,
   `syncApply`=`remote_apply`" hold everywhere in `openapi.yaml` (schema defaults, ranges, descriptions and
   examples); no leftover value was found in the YAML, the missing mapping in the README was added and the check
   script now guards both.

## The command-line client

`kingres-cli` (`kingres/control-plane/cmd/kingres-cli`) calls this contract through the generated operation table
`internal/contract`, so a request is never built from a copy of a path. Every change of the contract also gets its
command: add the operation to `internal/cli/commands.go` (or list it in `internal/cli/coverage.go` with a reason),
and run `go test ./internal/cli`; `TestEveryOperationIsCoveredOrListed` and `TestSpecsMatchTheContract` fail for an
operation without a command and for a command whose arguments, flags or columns no longer match the schemas. The
steps are in [../control-plane/cmd/kingres-cli/README.md](../control-plane/cmd/kingres-cli/README.md).
