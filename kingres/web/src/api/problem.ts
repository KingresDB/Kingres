// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The one place that turns API errors (RFC 9457 `Problem`) into text for people.
// Clients branch on `Problem.code`, never on the HTTP status or the English `title`.
import type { Problem, ProblemCode } from './types'
import { plainRepositoryText } from '@/lib/backup-text'

/** An error response from the API, or a failure to reach it. */
export class ApiError extends Error {
  readonly problem: Problem
  /**
   * True when the panel made this error up (no answer arrived, or a proxy answered with something that
   * is not a problem document). The code is then a guess from the status, not the server's own word.
   */
  readonly synthetic: boolean
  /** Whole seconds from the `Retry-After` header of the answer, when it had one. */
  readonly retryAfterSeconds: number | null
  /** The HTTP method of the request that failed, when the client knows it (set by `unwrap`). */
  method: string | null = null

  constructor(problem: Problem, synthetic = false, retryAfterSeconds: number | null = null) {
    super(problem.detail ?? problem.title)
    this.name = 'ApiError'
    this.problem = problem
    this.synthetic = synthetic
    this.retryAfterSeconds = retryAfterSeconds
  }

  get code(): ProblemCode {
    return this.problem.code
  }

  get status(): number {
    return this.problem.status
  }
}

/** Builds the error for a request that never got an HTTP response (network down, CORS, abort). */
export function networkError(cause: unknown): ApiError {
  const detail =
    cause instanceof Error && cause.name === 'AbortError'
      ? 'The request was cancelled.'
      : cause instanceof Error
        ? cause.message
        : String(cause)
  return new ApiError(
    {
      type: 'about:blank',
      title: 'Cannot reach the server',
      status: 503,
      code: 'service_unavailable',
      detail,
    },
    true,
  )
}

/** Narrows a response body to Problem (a proxy may answer with an HTML error page instead). */
export function isProblem(value: unknown): value is Problem {
  if (typeof value !== 'object' || value === null) return false
  const v = value as Record<string, unknown>
  return typeof v.code === 'string' && typeof v.status === 'number' && typeof v.title === 'string'
}

/** How the UI presents an error: drives colour, icon and whether retry is offered. */
export type ProblemTone = 'info' | 'warning' | 'danger'

export interface ProblemView {
  code: ProblemCode
  tone: ProblemTone
  /** Short heading, for example "Not available on this server version yet". */
  heading: string
  /** One or two sentences that say what happened and what to do. */
  message: string
  /** Field-level problems from `validation_failed`, keyed by the API field path. */
  fieldErrors: Record<string, string>
  sqlState?: string
  requestId?: string
  /** True when trying again later may help without any change by the user. */
  retryable: boolean
  /** Seconds the server asked to wait (`Retry-After`), when it did. */
  retryAfterSeconds: number | null
}

interface Entry {
  tone: ProblemTone
  heading: string
  message: string
  retryable?: boolean
  /** Append the server's `detail` text to the message when it is present. */
  withDetail?: boolean
}

/**
 * One entry per ProblemCode. `Record<ProblemCode, ...>` makes the compiler fail when the contract
 * adds a code that has no message, so a new code cannot ship without user-facing text.
 */
const entries: Record<ProblemCode, Entry> = {
  bad_request: {
    tone: 'danger',
    heading: 'Request rejected',
    message: 'The server could not understand the request.',
    withDetail: true,
  },
  validation_failed: {
    tone: 'warning',
    heading: 'Check the highlighted fields',
    message: 'Some values are not valid.',
  },
  unauthenticated: {
    tone: 'warning',
    heading: 'Sign in required',
    message: 'Your session has ended. Sign in again to continue.',
  },
  invalid_credentials: {
    tone: 'warning',
    heading: 'Sign-in failed',
    message: 'The user name or password is not correct.',
  },
  session_expired: {
    tone: 'warning',
    heading: 'Session expired',
    message: 'Your session has expired. Sign in again to continue.',
  },
  csrf_token_invalid: {
    tone: 'warning',
    heading: 'Session check failed',
    message: 'The request was rejected by the security check. Reload the page or sign in again.',
  },
  forbidden: {
    tone: 'warning',
    heading: 'Not allowed',
    message: 'Your account does not have the cluster role needed for this action.',
  },
  setup_token_invalid: {
    tone: 'warning',
    heading: 'Setup token rejected',
    message: 'The setup token is not valid. Use the token from the file written at install time.',
  },
  not_found: {
    tone: 'warning',
    heading: 'Not found',
    message: 'This item does not exist or was removed.',
  },
  method_not_allowed: {
    tone: 'danger',
    heading: 'Request not allowed',
    message:
      'The server does not accept this kind of request here. Reload the page; if it persists, the panel and the server versions do not match.',
  },
  conflict: {
    tone: 'warning',
    heading: 'Conflict',
    message: 'The current state of the cluster does not allow this change.',
    withDetail: true,
  },
  already_exists: {
    tone: 'warning',
    heading: 'Already exists',
    message: 'An item with this name already exists.',
  },
  immutable_field: {
    tone: 'warning',
    heading: 'Cannot be changed',
    message: 'This setting is fixed after creation.',
    withDetail: true,
  },
  rebalance_in_progress: {
    tone: 'warning',
    heading: 'Rebalance in progress',
    message: 'A rebalance is running. Wait until it finishes or stop it first.',
    retryable: true,
  },
  operation_in_progress: {
    tone: 'warning',
    heading: 'Operation in progress',
    message: 'Another operation is already running on this item. Wait for it to finish.',
    retryable: true,
  },
  task_not_cancellable: {
    tone: 'warning',
    heading: 'Cannot cancel',
    message: 'This task cannot be cancelled in its current state.',
  },
  last_admin: {
    tone: 'warning',
    heading: 'Last administrator',
    message:
      'The cluster needs at least one kingres_admin. Assign the role to another account first.',
  },
  role_in_use: {
    tone: 'warning',
    heading: 'Role in use',
    message: 'The role still owns objects or is referenced elsewhere. Reassign them first.',
    withDetail: true,
  },
  optimistic_lock_failed: {
    tone: 'warning',
    heading: 'Changed by someone else',
    message: 'This data changed while you were editing. Reload it and apply your change again.',
    retryable: true,
  },
  no_replica_available: {
    tone: 'warning',
    heading: 'No replica available',
    message:
      'A graceful operation needs a healthy replica and none is available. Use a hard failover only if you accept the risk.',
  },
  instance_already_running: {
    tone: 'info',
    heading: 'Instance already running',
    message: 'The instance is already running or starting, so there is nothing to start.',
  },
  instance_already_stopped: {
    tone: 'info',
    heading: 'Instance already stopped',
    message: 'The instance is already stopped or stopping, so there is nothing to stop or restart.',
  },
  server_owns_buckets: {
    tone: 'warning',
    heading: 'Server still holds data',
    message:
      'The server still holds a copy of at least one bucket. Move the data away first: turn off "should hold buckets" for it, run a rebalance, then try again.',
    withDetail: true,
  },
  server_hosts_map_group: {
    tone: 'warning',
    heading: 'Server hosts the cluster metadata',
    message:
      'The server runs an instance of the map group (shard group 0), which holds the cluster metadata, or it is the manager leader. It cannot leave or be removed while it does.',
    withDetail: true,
  },
  last_server: {
    tone: 'warning',
    heading: 'Last server of the cluster',
    message:
      'This is the only server of the cluster. A cluster cannot be left or emptied this way; keep the server or reset it by hand.',
  },
  server_group_not_empty: {
    tone: 'warning',
    heading: 'Server group still has servers',
    message:
      'Servers are still assigned to this group. Move each of them to another group (or to no group) first, then delete the group.',
    withDetail: true,
  },
  ledger_entry_pending: {
    tone: 'info',
    heading: 'Row not in a block yet',
    message:
      'The ledger has not put this row into a block yet, so it cannot be proven yet. Generate a digest (or wait for the next block) and ask again.',
    retryable: true,
  },
  system_database_stopped: {
    tone: 'warning',
    heading: 'The system database is stopped',
    message:
      'The instance that hosts the cluster system database was stopped on purpose. Every operation except starting the instance is paused until it runs again.',
    retryable: true,
  },
  certificate_revoked: {
    tone: 'warning',
    heading: 'Certificates revoked',
    message:
      'The certificates of this server were revoked, so it gets no new certificate. Remove the server (or let it leave) and join it again with a new setup token.',
    withDetail: true,
  },
  certificate_authority_unavailable: {
    tone: 'danger',
    heading: 'Certificate authority not available',
    message:
      'The manager leader does not hold the key of the certificate authority, so it cannot issue or revoke certificates, or add or remove a server, right now. Nothing was changed. Try again when the server that holds the key is the leader; the cluster keeps running on its current certificates until they expire.',
    retryable: true,
  },
  internal_api_disabled: {
    tone: 'warning',
    heading: 'Internal API switched off on this server',
    message:
      'This server was started without its internal API (no internal listen address), so it cannot take part in a cluster: it cannot add or remove servers, leave the cluster, or renew or revoke certificates. This is a setting of the server, not a missing feature. Nothing was changed. Start kingresd with an internal listen address (the option -internal-listen) and try again.',
  },
  config_parameter_unknown: {
    tone: 'warning',
    heading: 'Unknown parameter',
    message: 'The running PostgreSQL version and its extensions have no parameter with this name.',
  },
  config_parameter_managed: {
    tone: 'warning',
    heading: 'Managed by KingresDB',
    message:
      'KingresDB needs the value of this parameter itself (for example the port, the TLS files or the replication settings), so it cannot be changed from the console.',
    withDetail: true,
  },
  config_parameter_refused: {
    tone: 'warning',
    heading: 'Not settable from the console',
    message:
      'This parameter runs a command, loads code or names a file as the operating system user of the database, or is unsafe for the cluster. The console never sets it; the administrator of the server does, in postgresql.conf.',
    withDetail: true,
  },
  config_level_not_allowed: {
    tone: 'warning',
    heading: 'Level not allowed',
    message:
      'This parameter cannot be set at this level: it must be equal on every server, or PostgreSQL has no database level for it.',
    withDetail: true,
  },
  config_value_below_floor: {
    tone: 'warning',
    heading: 'Value too low',
    message: 'The value is below what KingresDB itself needs for this parameter.',
    withDetail: true,
  },
  config_change_superseded: {
    tone: 'warning',
    heading: 'A later change exists',
    message:
      'A later change touched the same parameter at the same level and scope. Revert the later change first.',
  },
  config_restart_order_conflict: {
    tone: 'warning',
    heading: 'No safe restart order',
    message:
      'One pair of instances has a setting that goes up and another pair one that goes down, so no order keeps every standby at or above its primary. Change one direction at a time.',
    withDetail: true,
  },
  nothing_pending: {
    tone: 'info',
    heading: 'Nothing waits for a restart',
    message: 'No instance waits for a restart because of a configuration change.',
  },
  nothing_to_rebalance: {
    tone: 'info',
    heading: 'Nothing to rebalance',
    message: 'The buckets are already placed as the plan would place them.',
  },
  rebalance_not_running: {
    tone: 'info',
    heading: 'No rebalance is running',
    message: 'There is no rebalance to stop, or it is stopped already.',
  },
  cluster_inconsistent: {
    tone: 'danger',
    heading: 'The cluster is not consistent',
    message:
      'A check of the sharding catalog found something that makes moving buckets unsafe. Resolve it, then start again.',
    withDetail: true,
  },
  version_mismatch: {
    tone: 'danger',
    heading: 'The servers run different versions',
    message:
      'Buckets move only between servers that run the same version of the sharding extension and the same PostgreSQL major.',
    withDetail: true,
  },
  failover_in_progress: {
    tone: 'warning',
    heading: 'A failover is in progress',
    message:
      'A failover or a restore of the preferred primaries is running, and the cluster does not change its databases or its servers while it does. Nothing was changed. Wait until it has finished, then try again.',
    withDetail: true,
    retryable: true,
  },
  failover_needs_decision: {
    tone: 'warning',
    heading: 'The failover needs your decision',
    message:
      'Promoting a standby could lose writes that it has not received. Read the plan, and repeat the request with data loss accepted if you want to go on.',
    withDetail: true,
  },
  lease_settings_differ: {
    tone: 'warning',
    heading: 'The servers use different lease settings',
    message:
      'A failover needs every server to use the same lease duration and margin. Make the settings equal, then try again.',
    withDetail: true,
  },
  ledger_not_published: {
    tone: 'info',
    heading: 'The ledger is not published yet',
    message:
      'This database has no published aggregate yet. Turn publication on under Publication on the Ledger page and wait for the first checkpoint, then try again.',
    withDetail: true,
    retryable: true,
  },
  origin_prefix_locked: {
    tone: 'warning',
    heading: 'The origin prefix can no longer be changed',
    message:
      'Every signature of the cluster is made under the origin prefix, so it is fixed once a signing key or a checkpoint exists. Another prefix needs a new cluster generation, not a setting.',
    withDetail: true,
  },
  signing_key_missing: {
    tone: 'warning',
    heading: 'There is no signing key',
    message:
      'This needs an active signing key of the ledger. Create the first key under Signing on the Ledger page.',
    withDetail: true,
  },
  last_signing_key: {
    tone: 'warning',
    heading: 'This is the last signing key in force',
    message:
      'No other key is active, so ending this one would leave the ledger without a signer and no key would authorise the next. Add a new key first (a rotation), then end this one.',
    withDetail: true,
  },
  table_not_eligible: {
    tone: 'warning',
    heading: 'This table cannot take the change',
    message:
      'The report of the sharding extension lists what stops it (a trigger, a key to an ordinary table, a view that depends on the table, ...). Remove the cause, or ask for the views to be recreated, and try again.',
    withDetail: true,
  },
  extension_unavailable: {
    tone: 'warning',
    heading: 'The extension is not available on a server',
    message:
      'A server has no package for the extension, or the database lacks it. Install the package on that server and try again.',
    withDetail: true,
  },
  extension_version_mismatch: {
    tone: 'warning',
    heading: 'The servers run different versions of the extension',
    message:
      'Every server of the database must run the same version. Update the extension on the servers named below, then try again.',
    withDetail: true,
  },
  sketch_hash_mismatch: {
    tone: 'danger',
    heading: 'The servers disagree on the sketch hash',
    message:
      'The known-answer values hash differently on the servers named below, so sketches built on them would not merge. Check that they run the same build.',
    withDetail: true,
  },
  extension_missing: {
    tone: 'warning',
    heading: 'An extension is missing',
    message:
      'The extension is not installed in the database, or its library is not preloaded on a server. The detail names the extension and the servers.',
    withDetail: true,
  },
  conversion_refused: {
    tone: 'warning',
    heading: 'The storage format cannot be changed',
    message:
      'The detail lists the reasons (a ledger table, indexes, triggers, a publication, a default partition). Remove them and try again.',
    withDetail: true,
  },
  partition_policy_conflict: {
    tone: 'warning',
    heading: 'This table cannot have a partitioning policy',
    message: 'A policy needs a table that is range-partitioned on a date or timestamp column.',
    withDetail: true,
  },
  data_transfer_disabled: {
    tone: 'warning',
    heading: 'Data transfer is turned off',
    message:
      'An administrator has not turned on table export and import for this cluster. It is a cluster setting (Settings, Data transfer). Nothing was changed.',
  },
  insecure_transport: {
    tone: 'warning',
    heading: 'The connection is not encrypted',
    message:
      'Data is transferred only over HTTPS, and this request did not arrive over it. Open the console through an address that ends TLS at the server.',
  },
  extension_not_listed: {
    tone: 'warning',
    heading: 'The extension is not in the registry',
    message: 'KingresDB only installs extensions, and versions, that its registry lists.',
    withDetail: true,
  },
  extension_refused: {
    tone: 'warning',
    heading: 'The registry refuses this extension',
    message: 'The registry does not allow this extension on a KingresDB cluster.',
    withDetail: true,
  },
  server_requirement_missing: {
    tone: 'warning',
    heading: 'A server lacks what the extension needs',
    message: 'A library, a file or a setting is missing on a server. Fix it there and try again.',
    withDetail: true,
  },
  extension_has_dependents: {
    tone: 'warning',
    heading: 'Other objects depend on this extension',
    message:
      'Objects of the database use it, and there is no cascade. Remove or change the dependents first.',
    withDetail: true,
  },
  feature_locked: {
    tone: 'warning',
    heading: 'A conflicting feature is in use or locked',
    message:
      'This database uses a feature that the extension cannot live next to, or the feature is locked by an extension that is on.',
    withDetail: true,
  },
  backup_disabled: {
    tone: 'warning',
    heading: 'Backup is switched off',
    message:
      'Backup and restore is not switched on for this cluster, so this operation is not available.',
  },
  backup_setting_conflict: {
    tone: 'danger',
    heading: 'The stored backup settings are not valid',
    message:
      'The stored settings of backup and restore no longer pass their checks. Change them to valid values.',
    withDetail: true,
  },
  repository_belongs_to_another_cluster: {
    tone: 'danger',
    heading: 'The repository belongs to another cluster',
    message:
      'The identity file of this repository names another cluster. Use an empty directory, or the directory of this cluster.',
  },
  repository_unreachable: {
    tone: 'danger',
    heading: 'The repository cannot be reached',
    message: 'A server could not use the repository. Probe it to see which step failed.',
    withDetail: true,
  },
  repository_on_data_disk: {
    tone: 'warning',
    heading: 'The repository is on the disk of the instances',
    message:
      'A copy beside the original is no protection against the loss of the disk or of the server. Confirm that the directory is a plain directory, or use a mounted disk or share.',
  },
  older_generation: {
    tone: 'warning',
    heading: 'A server holds newer keys',
    message:
      'A server of the cluster already holds the keys of this repository at a later generation. Read the repository again and set the keys once more.',
  },
  credentials_missing: {
    tone: 'warning',
    heading: 'A server holds no keys of the repository',
    message:
      'A server cannot reach the repository until it holds its keys. Set the keys again: the task sends them to every server.',
    withDetail: true,
  },
  key_check_failed: {
    tone: 'danger',
    heading: 'The key does not open the repository',
    message:
      'The key that was typed does not open the key canary or an object of the archive. Compare it with the recovery sheet, character by character, and check that the sheet is the one of this repository.',
  },
  key_sheet_unchecked: {
    tone: 'warning',
    heading: 'The recovery sheet was never checked',
    message:
      'After the loss of the cluster the printed sheet is the only copy of the key of an encrypted repository. Check it against the key as printed (Backup, Repositories, Check the key sheet), then switch backup on.',
  },
  backup_archive_waiting: {
    tone: 'warning',
    heading: 'WAL archiving is waiting for a restart',
    message:
      'A backup needs the archive, and archive_mode is read only at a restart. Restart the instances that wait (Backup, Overview, Archiving), then take the backup again. Nothing is queued: a run asked for now is not started.',
  },
  repository_full: {
    tone: 'warning',
    heading: 'The repository is full',
    message:
      'The repository has less free room than the setting repository.fullPercentFree, so no new backup starts. The archive of the WAL is not refused. Make room (expire old backups, or free the disk), then start the backup again.',
  },
  engine_major_mismatch: {
    tone: 'danger',
    heading: 'The backup is of another PostgreSQL major',
    message:
      'A backup is restored by the PostgreSQL major that made it, and there is no move between majors. Choose a backup that the major of this cluster made, or restore it on a cluster of the major that made it.',
  },
  schedule_interval_too_short: {
    tone: 'warning',
    heading: 'The schedule runs too often',
    message:
      'A restore point may be taken every 5 minutes at the most and a backup or an expiry every 15 minutes. Choose a longer interval.',
    withDetail: true,
  },
  wal_device_choice_required: {
    tone: 'warning',
    heading: 'A choice is needed for the shared WAL device',
    message:
      'The WAL of a server is on the shared WAL device, which a repository outage can fill. Choose an automatic exit level or acknowledge the risk for each server named.',
    withDetail: true,
  },
  wal_device_too_small: {
    tone: 'danger',
    heading: 'The shared WAL device is too small',
    message:
      'The WAL device of a server has not the room for the WAL of its instances plus the archive backlog that backup allows (the setting archive.walAllowanceSegments for each instance). The text gives the sizes. Make the device larger, or lower the allowance.',
    withDetail: true,
  },
  target_not_allowed: {
    tone: 'warning',
    heading: 'The restore cannot go to that target',
    message:
      'A cluster is restored to a restore point, an instance to the end of its archive, and a table or a database to a restore point (or to a time when the cluster has one group). Choose a target the plan allows.',
    withDetail: true,
  },
  archive_gap: {
    tone: 'danger',
    heading: 'The archive has a gap',
    message:
      'A segment of the WAL that the restore needs is not in the repository. The text names it. A restore to this point is not possible; choose an earlier point or another backup.',
    withDetail: true,
  },
  plan_stale: {
    tone: 'warning',
    heading: 'The plan is stale',
    message:
      'A backup, a restore point or the topology changed since the plan was made. Plan the restore again and read the new plan.',
    withDetail: true,
  },
  restore_in_progress: {
    tone: 'warning',
    heading: 'A restore is under way',
    message: 'One restore runs at a time. Wait for it to end, or look at it under Restore.',
    withDetail: true,
  },
  new_name_exists: {
    tone: 'warning',
    heading: 'The new name is taken',
    message: 'A restore never overwrites an object. Choose a name that does not exist.',
    withDetail: true,
  },
  repository_in_use: {
    tone: 'warning',
    heading: 'The repository is still in use',
    message:
      'Something still needs this repository. The details name each reason; remove or expire it first, then delete the repository.',
    withDetail: true,
  },
  scratch_no_room: {
    tone: 'danger',
    heading: 'There is no room for the scratch restore',
    message:
      'The server has not the disk that the restore needs and the reserve. The text gives the sizes. Free space or restore a smaller object.',
    withDetail: true,
  },
  restore_promoted: {
    tone: 'danger',
    heading: 'The restored instance was promoted',
    message:
      'The restored instance of the group is already the primary, so the old data is an alternate history and cannot be put back by a rollback. A way back is a new restore.',
    withDetail: true,
  },
  warmup_disabled: {
    tone: 'warning',
    heading: 'Warm-up is switched off',
    message:
      'Warm-up, or the part that this needs, is switched off. An administrator switches it on in the Warm-up settings.',
    withDetail: true,
  },
  warmup_setting_conflict: {
    tone: 'warning',
    heading: 'The settings disagree',
    message: 'Two of the settings cannot hold together. Change one of them.',
    withDetail: true,
  },
  warm_budget_exceeded: {
    tone: 'warning',
    heading: 'The warm tables do not fit',
    message:
      'The tables would take more of the shared buffers than the budget allows. Mark fewer tables, or raise the memory or the budget.',
    withDetail: true,
  },
  table_not_warmable: {
    tone: 'warning',
    heading: 'This table cannot be warmed',
    message:
      'Views, foreign, temporary and unlogged tables, system tables and single partitions are not warmed.',
    withDetail: true,
  },
  newest_not_supported: {
    tone: 'warning',
    heading: 'The newest partitions cannot be chosen',
    message:
      'Only a table that is range-partitioned on one column can be limited to its newest partitions.',
    withDetail: true,
  },
  policy_binding_ok: {
    tone: 'info',
    heading: 'Nothing to adopt',
    message: 'The policy still belongs to the table at its name.',
  },
  adopt_stale: {
    tone: 'warning',
    heading: 'The table changed again',
    message: 'The table at the name is not the one that was shown. Look at it again and confirm.',
  },
  table_not_found: {
    tone: 'warning',
    heading: 'The table is missing',
    message: 'There is no table at that name now, so there is nothing to adopt.',
  },
  revision_conflict: {
    tone: 'warning',
    heading: 'Changed by someone else',
    message: 'It was changed after you read it. Read it again and repeat the change.',
  },
  warmup_run_in_progress: {
    tone: 'warning',
    heading: 'A warm-up run is going',
    message: 'Only one manual run goes at a time. Wait for it, or cancel it.',
    withDetail: true,
  },
  warmup_run_finished: {
    tone: 'info',
    heading: 'The run is finished',
    message: 'A finished run cannot be paused or resumed.',
  },
  warmup_no_target: {
    tone: 'warning',
    heading: 'Nothing to warm',
    message: 'No policy is enabled and no table was named.',
  },
  extension_untrusted: {
    tone: 'danger',
    heading: 'The extension is not trusted',
    message:
      'An extension or its schema fails the trust check, so it is not used. Look at the reasons.',
    withDetail: true,
  },
  warmup_busy: {
    tone: 'warning',
    heading: 'Warm-up is busy',
    message:
      'Another reading is going, or the sessions of an instance are all taken. Try again in a moment.',
  },
  advice_stale: {
    tone: 'warning',
    heading: 'The advice is out of date',
    message: 'Something changed after the advice was made. Make it again.',
  },
  advice_cannot_fit: {
    tone: 'warning',
    heading: 'The advice cannot fit a server',
    message: 'The advice marked a server that cannot take it. Leave that server out.',
    withDetail: true,
  },
  memory_lowering_not_acknowledged: {
    tone: 'warning',
    heading: 'Confirm the smaller buffers',
    message:
      'The advice makes the shared buffers of an instance smaller. Confirm that you want this.',
  },
  memory_override_present: {
    tone: 'warning',
    heading: 'A memory setting is overridden',
    message: 'The Configuration page holds an override of a memory setting. Remove it first.',
    withDetail: true,
  },
  memory_shares_present: {
    tone: 'warning',
    heading: 'The instances have memory shares',
    message: 'Remove the shares of the instances before you change the quota of the server.',
  },
  memory_change_staged: {
    tone: 'warning',
    heading: 'A memory change is waiting',
    message: 'A staged memory change has not been taken up. Restart, or take it back, first.',
  },
  nothing_staged: {
    tone: 'info',
    heading: 'Nothing is staged',
    message: 'There is no staged memory change to take back.',
  },
  preload_worker_slots: {
    tone: 'warning',
    heading: 'Not enough worker slots',
    message:
      'The library needs background worker slots that the server does not have. Raise the slots with the same restart.',
    withDetail: true,
  },
  wal_directory_unusable: {
    tone: 'danger',
    heading: 'The WAL directory cannot be used',
    message: 'The directory fails a check. Look at the reasons.',
    withDetail: true,
  },
  wal_move_system_database: {
    tone: 'warning',
    heading: 'The system database is here',
    message:
      'An instance of this server holds the system database of the control plane, so its WAL is not moved in place.',
  },
  wal_move_switchover_required: {
    tone: 'warning',
    heading: 'Switch over first',
    message:
      'An instance of this server is the primary of a group that has a ready standby. Switch over, then move.',
  },
  wal_move_in_progress: {
    tone: 'warning',
    heading: 'The WAL is being moved',
    message: 'The WAL of an instance of this server is being moved. Wait until it ends.',
  },
  warmup_database_off: {
    tone: 'warning',
    heading: 'Warm-up is off for this database',
    message: 'Switch Warm-up on for the database first.',
  },
  memory_ceiling_exceeded: {
    tone: 'warning',
    heading: 'Over the memory ceiling',
    message: 'The change would take more shared buffers than the ceiling of this server allows.',
    withDetail: true,
  },
  memory_overcommitted: {
    tone: 'warning',
    heading: 'The memory would be overcommitted',
    message:
      'After the change the shared buffers, the connections and the reserve would be more than the memory of the server.',
    withDetail: true,
  },
  autoprewarm_not_available: {
    tone: 'warning',
    heading: 'The automatic prewarm is not available',
    message: 'The library is not in the preload list of any instance.',
  },
  preload_rolled_back: {
    tone: 'danger',
    heading: 'The preload change was rolled back',
    message:
      'An instance did not come back with the new preload list and got the previous one again.',
    withDetail: true,
  },
  clone_snapshot_disabled: {
    tone: 'warning',
    heading: 'Clone and snapshot are turned off',
    message:
      'An administrator has not turned this part on (Settings, Clone and snapshots). Nothing was changed.',
  },
  source_busy: {
    tone: 'warning',
    heading: 'The database has a layout task',
    message:
      'A task that changes where the database lives is unfinished. Wait for it to end, then try again.',
    withDetail: true,
  },
  database_task_running: {
    tone: 'warning',
    heading: 'Another task is running on the database',
    message: 'Wait for it to finish, or cancel it, and try again.',
    withDetail: true,
  },
  database_closed: {
    tone: 'warning',
    heading: 'The database is closed',
    message:
      'It is closed for a clone or a snapshot. Reopen it, or wait for the task that closed it.',
    withDetail: true,
  },
  closure_task_running: {
    tone: 'warning',
    heading: 'The task that closed the database is still running',
    message: 'Wait for it, or cancel it and then reopen the database.',
    withDetail: true,
  },
  closure_deadline: {
    tone: 'danger',
    heading: 'The closed time passed its limit',
    message:
      'The copy took longer than the setting allows, so it was cancelled and the database was opened again.',
    withDetail: true,
  },
  plan_changed: {
    tone: 'warning',
    heading: 'The plan changed',
    message:
      'The estimated closed time is now more than twice what the request confirmed. Read the plan again.',
    withDetail: true,
  },
  shared_blocks_required: {
    tone: 'warning',
    heading: 'Shared blocks are required',
    message: 'The settings require a file system that shares blocks, and an instance would copy.',
    withDetail: true,
  },
  servers_mixed_versions: {
    tone: 'warning',
    heading: 'The servers run different versions',
    message: 'Finish the upgrade on every server before this.',
    withDetail: true,
  },
  in_doubt_transactions: {
    tone: 'warning',
    heading: 'There are prepared transactions in doubt',
    message: 'The detail names them. Commit or roll them back, then try again.',
    withDetail: true,
  },
  layout_changed: {
    tone: 'danger',
    heading: 'The layout changed during the task',
    message:
      'A server joined, left or moved a group while the task ran. Nothing was kept; try again.',
    withDetail: true,
  },
  server_unreachable: {
    tone: 'warning',
    heading: 'A server cannot be reached',
    message: 'Every server must answer before a copy is made. The detail names it.',
    withDetail: true,
  },
  sync_apply_in_use: {
    tone: 'warning',
    heading: 'A database uses synchronous apply',
    message:
      'Going back by copying while open cannot be used while it does. The detail names the databases.',
    withDetail: true,
  },
  ledger_in_use: {
    tone: 'warning',
    heading: 'The database has the ledger',
    message:
      'A database with the ledger cannot be cloned or gone back, because a copy would break its chain.',
    withDetail: true,
  },
  extension_version_required: {
    tone: 'warning',
    heading: 'A newer extension version is required',
    message: 'Update the sharding extension of the database on every server first.',
    withDetail: true,
  },
  standby_replay_too_long: {
    tone: 'warning',
    heading: 'A standby would replay the copy for too long',
    message:
      'The standby replays the copy after the primary, and a failover waits for it. The detail names the standby.',
    withDetail: true,
  },
  copy_speed_not_measured: {
    tone: 'warning',
    heading: 'The copy speed is not measured yet',
    message:
      'The speed of the disk of a standby is measured when a plan is asked for, and the measurement did not finish in time. Ask for the plan again in a minute: the result of the measurement is kept for ten minutes. The detail names the standby.',
    withDetail: true,
  },
  tablespace_in_use: {
    tone: 'warning',
    heading: 'The database has objects in a tablespace',
    message:
      'A copy would also copy the tablespace files. Move the objects to the default tablespace first.',
    withDetail: true,
  },
  truncate_trigger_present: {
    tone: 'warning',
    heading: 'A table has a truncate trigger',
    message: 'A structure-only clone empties tables by truncating them, and the trigger would run.',
    withDetail: true,
  },
  snapshot_limit: {
    tone: 'warning',
    heading: 'The snapshot limit is reached',
    message: 'Delete a snapshot, or raise the limit in the settings.',
    withDetail: true,
  },
  snapshot_not_ready: {
    tone: 'warning',
    heading: 'The snapshot is not ready',
    message: 'It is still being made, or it did not finish.',
    withDetail: true,
  },
  topology_changed: {
    tone: 'warning',
    heading: 'The servers are not the ones of the snapshot or the restore point',
    message:
      'The number of groups or their servers is not what it was, or a group of the restore point has no server now. The text names the group.',
    withDetail: true,
  },
  settings_changed: {
    tone: 'warning',
    heading: 'The settings changed since the snapshot',
    message: 'A setting that the database depends on is not what it was.',
    withDetail: true,
  },
  logical_slots_present: {
    tone: 'warning',
    heading: 'Logical replication ties the database',
    message: 'A slot or a subscription names it. Remove it first, or the going back cannot run.',
    withDetail: true,
  },
  table_is_ledger: {
    tone: 'warning',
    heading: 'The table is a ledger table',
    message: 'A ledger table cannot be snapshotted or gone back.',
    withDetail: true,
  },
  table_not_supported: {
    tone: 'warning',
    heading: 'The table is not supported',
    message: 'The detail says why this table cannot be snapshotted or gone back to.',
    withDetail: true,
  },
  table_has_code: {
    tone: 'warning',
    heading: 'The table has code that would run',
    message: 'Triggers or rules would run during the reload. The detail lists them.',
    withDetail: true,
  },
  table_referenced: {
    tone: 'warning',
    heading: 'The table is referenced',
    message: 'Another table has a foreign key to it.',
    withDetail: true,
  },
  table_changed: {
    tone: 'warning',
    heading: 'The table changed since the snapshot',
    message: 'Its columns or its distribution are not what they were.',
    withDetail: true,
  },
  table_has_snapshots: {
    tone: 'warning',
    heading: 'The table has snapshots',
    message: 'Delete them, or send the option that deletes them with the change.',
    withDetail: true,
  },
  restore_violates_constraints: {
    tone: 'danger',
    heading: 'The snapshot violates the constraints',
    message: 'The reload was stopped before it was kept.',
    withDetail: true,
  },
  restore_count_mismatch: {
    tone: 'danger',
    heading: 'The restored count does not match',
    message: 'The reload was stopped before it was kept.',
    withDetail: true,
  },
  secret_generation_mismatch: {
    tone: 'warning',
    heading: 'The staged generation is another one',
    message:
      'The generation that was named is not the one that every server holds as staged. Read the reference again and name the staged generation.',
    withDetail: true,
  },
  secret_in_use: {
    tone: 'warning',
    heading: 'A rule still uses this password',
    message: 'Change the rules of the network access that name this reference first.',
    withDetail: true,
  },
  secret_servers_unavailable: {
    tone: 'warning',
    heading: 'A server cannot take part',
    message:
      'A server is down, lacks the staged generation or joined meanwhile. The servers are named below.',
    withDetail: true,
  },
  cluster_upgrade_in_progress: {
    tone: 'warning',
    heading: 'The cluster is being upgraded',
    message:
      'The servers run different versions until the upgrade ends. This operation waits until it has.',
    withDetail: true,
  },
  upgrade_in_progress: {
    tone: 'warning',
    heading: 'An upgrade is unfinished',
    message: 'Finish or cancel the run that is on before you start another.',
    withDetail: true,
  },
  upgrade_blocked: {
    tone: 'danger',
    heading: 'The preflight blocks the upgrade',
    message: 'At least one check of the preflight is blocked. The detail lists them.',
    withDetail: true,
  },
  upgrade_check_unavailable: {
    tone: 'warning',
    heading: 'The check for a release is unavailable',
    message: 'The manager leader cannot reach GitHub. Upload the files of the release instead.',
    withDetail: true,
  },
  upgrade_fetch_unavailable: {
    tone: 'warning',
    heading: 'The release cannot be fetched',
    message: 'The manager leader cannot reach GitHub. Upload the files of the release instead.',
    withDetail: true,
  },
  upgrade_not_consistent: {
    tone: 'warning',
    heading: 'The servers do not run one version',
    message: 'The state cannot be cleared while a server differs. The detail names the servers.',
    withDetail: true,
  },
  key_withdrawn: {
    tone: 'danger',
    heading: 'The release key was withdrawn',
    message: 'This key was retired or shipped once and cannot be added again.',
    withDetail: true,
  },
  statement_invalid: {
    tone: 'danger',
    heading: 'The statement is not valid',
    message: 'The statement is not signed by a trusted key, is out of date, or names another key.',
    withDetail: true,
  },
  use_cancel_upgrade: {
    tone: 'warning',
    heading: 'Use the Upgrade page to cancel',
    message:
      'An upgrade is ended with the cancel of the upgrade, which asks for the version to be typed.',
    withDetail: false,
  },
  adoption_refused: {
    tone: 'danger',
    heading: 'The database cannot be adopted',
    message:
      'A check of the adoption refuses it. The checks name what is in the way and what to do; nothing was changed.',
    withDetail: true,
  },
  no_cluster_role: {
    tone: 'warning',
    heading: 'This role has no cluster role',
    message:
      'The password is correct, but the PostgreSQL role is not a member of kingres_admin, kingres_ops, kingres_readonly or kingres_stats. Ask a cluster administrator to grant one of them.',
  },
  upgrade_upload_order: {
    tone: 'warning',
    heading: 'Upload the sums and the note first',
    message:
      'The sums file and its signed note come first, so that the server can tell which files belong to the release.',
    withDetail: false,
  },
  transfer_quota_exceeded: {
    tone: 'warning',
    heading: 'The staging area is full',
    message:
      'Files that are staged for transfer use all the space the cluster allows, or the limit of transfers that run at once is reached. Delete exports or uploads you no longer need, or try again later.',
    retryable: true,
  },
  upload_incomplete: {
    tone: 'warning',
    heading: 'The upload is not complete',
    message: 'The file has not been sent to the end yet. Finish the upload, then start the import.',
  },
  upload_offset_mismatch: {
    tone: 'warning',
    heading: 'The upload is at another place',
    message:
      'The server holds a different number of bytes than the console expected. The console asks the server where it is and continues from there.',
  },
  chunk_too_large: {
    tone: 'danger',
    heading: 'A part of the file was too large',
    message:
      'The server refused a part that is larger than it accepts, or one that reaches past the declared size of the file. Start the upload again.',
  },
  upload_checksum_mismatch: {
    tone: 'danger',
    heading: 'The file arrived changed',
    message:
      'The SHA-256 of the file the server received is not the one that was declared. The upload was deleted. Send the file again.',
  },
  import_header_mismatch: {
    tone: 'warning',
    heading: 'The header of the file does not match',
    message:
      'The column names in the first row of the file are not the columns you chose, in that order. Change the columns or the header option.',
    withDetail: true,
  },
  import_ledger_policy: {
    tone: 'warning',
    heading: 'This ledger table requires signed rows',
    message:
      'The signature policy of this ledger table is required, so rows cannot be loaded from a file.',
  },
  import_too_large: {
    tone: 'warning',
    heading: 'The file is too large for one import',
    message:
      'An import is all or nothing and is limited in the size of its data: 2 GiB, and 256 MiB for a reference table. Split the file into smaller parts and import them one after the other.',
    withDetail: true,
  },
  import_end_marker: {
    tone: 'warning',
    heading: 'The file has a line that only ends a copy',
    message:
      'A line that holds only a backslash and a dot ends a copy in some situations, so the file is refused. Remove or quote that line.',
    withDetail: true,
  },
  export_untrusted_code: {
    tone: 'warning',
    heading: 'The export would run code of another role',
    message:
      'The table is owned by another role, and reading it runs an expression (a generated column or a row-level security policy) that calls a function owned by a role that is neither you nor a superuser. Export only if you trust that code.',
    withDetail: true,
  },
  export_not_readable: {
    tone: 'warning',
    heading: 'The role cannot read the whole database',
    message:
      'An archive holds every table, so the signed-in role needs USAGE on every schema and SELECT on every table. The detail names the first objects it cannot read. Nothing was written. Ask the owner for the privileges, or sign in as a role that has them.',
    withDetail: true,
  },
  large_objects_present: {
    tone: 'warning',
    heading: 'The database has large objects',
    message:
      'Large objects, and columns of the types oid and reg*, are not carried by an archive: their numbers do not mean anything in another database. Export anyway only if you accept that they are lost; the archive will say so in its warnings.',
    withDetail: true,
  },
  schema_unrecognised: {
    tone: 'warning',
    heading: 'The schema has something an archive does not carry',
    message:
      'The database uses an object kind that an archive does not hold (a function, a trigger, a policy, a rule, an unlogged table and others). The detail names the kind. Such a database is a job for pg_dump and pg_restore.',
    withDetail: true,
  },
  archive_invalid: {
    tone: 'danger',
    heading: 'The archive is not valid',
    message:
      'The file is not an archive this version made, or it was damaged or changed. The report of the validation says what is wrong.',
    withDetail: true,
  },
  archive_incompatible: {
    tone: 'warning',
    heading: 'The archive does not fit this cluster',
    message:
      'The versions, the locale or the extensions of the archive cannot be used here. The reasons are listed.',
    withDetail: true,
  },
  archive_statement_refused: {
    tone: 'danger',
    heading: 'The archive has a statement that is not allowed',
    message:
      'The import runs only the statements that pg_dump writes for schemas, tables, sequences, types, domains, indexes, constraints, views and comments. Code in a schema (functions, triggers, policies, rules), grants and settings are refused. The text of a statement is never shown: the reasons give its kind, its position and a fingerprint. Such a database is a job for pg_dump and pg_restore.',
    withDetail: true,
  },
  ledger_restart_not_acknowledged: {
    tone: 'warning',
    heading: 'The ledger restart is not acknowledged',
    message:
      'The archive has ledger tables, and an import starts a new chain for them. Tick the acknowledgement and try again.',
  },
  ledger_epoch_refused: {
    tone: 'warning',
    heading: 'A new epoch of the aggregate log was not started',
    message:
      'Nothing was changed. Check that at least one witness is enabled, that every witness lists the new origin as a successor of the log, and that the witnesses hold the same checkpoint.',
    withDetail: true,
  },
  ledger_witness_policy_invalid: {
    tone: 'warning',
    heading: 'The witness policy would not be valid',
    message:
      'The threshold must be more than half of the enabled witnesses (and, with an assumed number of colluding witnesses, 2k - n must be above it). Change the threshold or the witnesses.',
    withDetail: true,
  },
  av_objects_missing: {
    tone: 'warning',
    heading: 'A node lacks objects of atomic visibility',
    message:
      'Atomic visibility needs the sharding extension to have its functions and tables on every primary. Update the extension on the nodes that are listed, then try again.',
    withDetail: true,
  },
  av_node_unreachable: {
    tone: 'warning',
    heading: 'A node did not answer',
    message:
      'The change needs every node to answer. Nothing was changed. Bring the node back, or lower the stage first if you only want to go down.',
    withDetail: true,
    retryable: true,
  },
  av_cluster_not_ready: {
    tone: 'warning',
    heading: 'The cluster is not ready for this stage',
    message:
      'A group or the cluster is not ready, a node has not taken the cluster state, a node is young or reports a clock anomaly, or recording has not run long enough. The reasons are listed. Nothing was changed.',
    withDetail: true,
    retryable: true,
  },
  av_settings_differ: {
    tone: 'warning',
    heading: 'The settings of the nodes differ',
    message:
      'A node runs other settings than the cluster expects, or the settings are not valid together. The reasons are listed. Nothing was changed.',
    withDetail: true,
  },
  av_window_action: {
    tone: 'warning',
    heading: 'The prepare window does not roll back on every node',
    message:
      'Enforce needs the action on a prepare overrun to be rollback on every node, standbys included. The mode stays at observe and the action goes back to count.',
    withDetail: true,
  },
  av_overrun_recent: {
    tone: 'warning',
    heading: 'A prepare phase overran the window recently',
    message:
      'Enforce waits for a window without an overrun. Overruns kept coming. Find out why distributed commits take so long, then try again. The mode stays at observe.',
    withDetail: true,
    retryable: true,
  },
  av_prepared_too_old: {
    tone: 'warning',
    heading: 'A prepared transaction is too old',
    message:
      'A prepared transaction older than the window or the gap exists on a node. It must end first. The mode did not change.',
    withDetail: true,
    retryable: true,
  },
  av_invalid_transition: {
    tone: 'warning',
    heading: 'That is not a stage change',
    message:
      'Go up one stage at a time (off, record, observe, enforce). Going down may skip stages. The scope statements is for enforce only.',
    withDetail: true,
  },
  av_ack_timeout: {
    tone: 'warning',
    heading: 'A node did not acknowledge the cluster state',
    message:
      'The change waits for every primary to take the new cluster state before it acts. One did not within the time limit. Nothing risky was done; the cluster stays not ready until it is restored.',
    withDetail: true,
    retryable: true,
  },
  cdc_disabled: {
    tone: 'warning',
    heading: 'Mirroring is turned off',
    message:
      'An administrator has not turned on the mirroring of other databases for this cluster. It is a cluster setting (Settings, Mirroring). Nothing was changed.',
    withDetail: true,
  },
  mirror_active: {
    tone: 'warning',
    heading: 'The mirror is active',
    message: 'A running mirror blocks this change. Stop the mirror first.',
    withDetail: true,
  },
  mirror_targets_database: {
    tone: 'warning',
    heading: 'A mirror targets this database',
    message: 'A mirror writes into this database. Stop the mirror and delete it, then drop the database.',
    withDetail: true,
  },
  source_in_use: {
    tone: 'warning',
    heading: 'The source is in use',
    message: 'A mirror uses this source. Delete or finish the mirror first.',
    withDetail: true,
  },
  cutover_not_ready: {
    tone: 'warning',
    heading: 'The cutover is not ready',
    message: 'The mirror has not reached the state in which a cutover can go on.',
    withDetail: true,
  },
  cutover_open: {
    tone: 'warning',
    heading: 'A cutover is open',
    message: 'A cutover of this mirror is not finished. Finish or cancel it first.',
    withDetail: true,
  },
  settings_not_applicable: {
    tone: 'warning',
    heading: 'The setting cannot be changed now',
    message: 'This setting cannot be changed in the present state of the mirror.',
    withDetail: true,
  },
  cutover_not_level: {
    tone: 'warning',
    heading: 'Not level with the source',
    message:
      'The cutover needs every change of the source to be applied. Make sure the writers of the source are stopped and ask again in a moment.',
    withDetail: true,
  },
  finish_committed: {
    tone: 'warning',
    heading: 'The finish is committed',
    message:
      'The finish of this mirror already went past the point of no return and cannot be changed.',
    withDetail: true,
  },
  not_blocked_by_truncate: {
    tone: 'warning',
    heading: 'The table is not blocked by a truncate',
    message: 'Only a table that waits for a truncate of the source can be released this way.',
    withDetail: true,
  },
  resnapshot_required: {
    tone: 'warning',
    heading: 'The table must be copied again',
    message: 'The table can only go on after it is copied again from the source.',
    withDetail: true,
  },
  driver_changed: {
    tone: 'warning',
    heading: 'The driver of the source is not the one this mirror was started with',
    message:
      'A server holds another driver file than the one the mirror was started with, so the mirror was not started. Open the mirror, check the driver under "Driver and restore", and press "Acknowledge this driver" if you trust it. Then try again.',
    withDetail: false,
  },
  position_lost: {
    tone: 'danger',
    heading: 'The source no longer has the position',
    message:
      'The source has removed the log that the mirror needs. The tables have to be copied again.',
    withDetail: true,
  },
  restore_unsafe: {
    tone: 'danger',
    heading: 'The mirror cannot continue after a restore',
    message:
      'The restored data is older than the position of the mirror. The tables have to be copied again.',
    withDetail: true,
  },
  verification_failed: {
    tone: 'danger',
    heading: 'The verification failed',
    message: 'The mirror and the source differ. Nothing was changed.',
    withDetail: true,
  },
  fk_unresolved: {
    tone: 'warning',
    heading: 'A foreign key cannot be made',
    message: 'A foreign key of the source points to a table that the mirror does not have.',
    withDetail: true,
  },
  owner_role_invalid: {
    tone: 'warning',
    heading: 'The owner role is not valid',
    message: 'The role chosen to own the mirrored tables cannot be used.',
    withDetail: true,
  },
  secret_rebind_required: {
    tone: 'warning',
    heading: 'The secret must be given again',
    message: 'The connection of the source changed, so its secret has to be given again.',
    withDetail: true,
  },
  durability_async: {
    tone: 'warning',
    heading: 'The database has asynchronous durability',
    message:
      'A mirror needs a target database whose commits are durable before they are acknowledged.',
    withDetail: true,
  },
  ack_required: {
    tone: 'warning',
    heading: 'An acknowledgement is required',
    message: 'This change needs an explicit acknowledgement of its consequence.',
    withDetail: true,
  },
  package_missing: {
    tone: 'warning',
    heading: 'A server lacks the package',
    message: 'A server of the cluster does not have the package the mirror needs.',
    withDetail: true,
  },
  driver_missing: {
    tone: 'warning',
    heading: 'A server lacks the driver',
    message: 'A server of the cluster does not have the driver the mirror needs.',
    withDetail: true,
  },
  runner_incompatible: {
    tone: 'warning',
    heading: 'The runner is not compatible',
    message: 'The runner and the control plane do not agree on a version.',
    withDetail: true,
  },
  source_not_ready: {
    tone: 'warning',
    heading: 'The source is not set up for a mirror',
    message:
      'The source needs a setting or a right that the mirror depends on. The detail names it.',
    withDetail: true,
  },
  source_version_unsupported: {
    tone: 'warning',
    heading: 'The source version is not supported',
    message: 'This version of the source cannot be mirrored.',
    withDetail: true,
  },
  type_refused: {
    tone: 'warning',
    heading: 'A column type is refused',
    message: 'A column of the source has a type that cannot be mirrored.',
    withDetail: true,
  },
  tables_without_key: {
    tone: 'warning',
    heading: 'A table has no key',
    message: 'A table without a primary key cannot be mirrored (a unique index counts only as the replica identity, and then only as append-only).',
    withDetail: true,
  },
  name_collision: {
    tone: 'warning',
    heading: 'A target name is taken',
    message: 'A table of the target database already has the name of a mirrored table.',
    withDetail: true,
  },
  snapshot_too_long: {
    tone: 'warning',
    heading: 'The snapshot would take longer than the log is kept',
    message: 'The source would remove its log before the copy ends.',
    withDetail: true,
  },
  not_available_in_container: {
    tone: 'warning',
    heading: 'Not available in this container',
    message: 'This operation is not available when the server runs in a container.',
    withDetail: true,
  },
  runner_unavailable: {
    tone: 'danger',
    heading: 'The runner is not available',
    message: 'The runner of mirrors is not available on this server. Nothing was changed.',
    withDetail: true,
  },
  runner_memory_unavailable: {
    tone: 'danger',
    heading: 'There is not enough memory for the runner',
    message: 'The runner needs more memory than is free. Nothing was changed.',
    withDetail: true,
  },
  live_transfer_disabled: {
    tone: 'warning',
    heading: 'Live transfer is turned off',
    message:
      'An administrator has not turned on the live transfer of databases for this cluster. It is a cluster setting (Settings, Live transfer). Nothing was changed.',
  },
  transfer_in_progress: {
    tone: 'warning',
    heading: 'A transfer is in progress',
    message:
      'An active transfer of a database blocks this change. Finish or abandon the transfer first.',
    withDetail: true,
  },
  credential_seal_unavailable: {
    tone: 'warning',
    heading: 'A server cannot seal a secret',
    message:
      'Every server of the cluster needs a passphrase file before a login for another server can be stored. Without one the secret would be written in clear on that server. Nothing was saved.',
    withDetail: true,
  },
  address_refused: {
    tone: 'danger',
    heading: 'The address is refused',
    message:
      'The cluster does not connect to a loopback, link-local, unspecified or multicast address, nor to a server of this cluster, whether the address was typed or came from a name.',
  },
  connection_in_use: {
    tone: 'warning',
    heading: 'The connection is in use',
    message: 'An active transfer uses this connection. End the transfer first.',
    withDetail: true,
  },
  transfer_connection_failed: {
    tone: 'warning',
    heading: 'The connection to the other server failed',
    message:
      'The detail names the first check that failed. The text of the other server is never shown.',
    withDetail: true,
  },
  preflight_failed: {
    tone: 'danger',
    heading: 'The transfer cannot start',
    message:
      'The preflight found a blocker or an acknowledgement that was not given. Each item is listed below; nothing was started.',
    withDetail: true,
  },
  preflight_stale: {
    tone: 'warning',
    heading: 'The preflight is out of date',
    message: 'The cluster or the target changed since the report was read. Read the report again.',
  },
  transfer_not_ready: {
    tone: 'warning',
    heading: 'The transfer is not ready for this',
    message:
      'The state of the transfer does not allow this operation now. Read its state and try again when it is streaming.',
  },
  acknowledgement_missing: {
    tone: 'warning',
    heading: 'An acknowledgement is missing',
    message:
      'The text that confirms the cutover is not the one asked for, or an acknowledgement was not given.',
  },
  target_unreachable: {
    tone: 'warning',
    heading: 'The target does not answer',
    message:
      'The other server could not be reached, so the password was not rotated and nothing was changed. Try again when it is up.',
  },
  chain_not_diverged: {
    tone: 'info',
    heading: 'This chain has not diverged',
    message:
      'Only a chain that no longer extends its published log can be acknowledged. Read the state of the chain again.',
    withDetail: true,
  },
  group_degraded: {
    tone: 'warning',
    heading: 'A shard group is degraded',
    message: 'A group that a move would touch has no healthy standby.',
    withDetail: true,
  },
  insufficient_disk: {
    tone: 'warning',
    heading: 'Not enough disk space',
    message: 'The target server does not have the free disk space the move needs.',
    withDetail: true,
  },
  replicas_cannot_be_kept: {
    tone: 'warning',
    heading: 'The replica count cannot be kept',
    message:
      'Fewer servers would remain than the replica count needs. Lower the replica count first, or accept fewer copies.',
    withDetail: true,
  },
  bucket_busy: {
    tone: 'warning',
    heading: 'The bucket is busy',
    message: 'The bucket is being moved or split. Try again when that has ended.',
    withDetail: true,
  },
  split_unsupported: {
    tone: 'warning',
    heading: 'This bucket cannot be split',
    message:
      'A table of the colocation group, or the size of the bucket number, does not allow a split.',
    withDetail: true,
  },
  sharding_mode_in_use: {
    tone: 'warning',
    heading: 'The sharding mode is in use',
    message:
      'The database has schemas or tables of the other kind, so the mode cannot be changed this way.',
    withDetail: true,
  },
  schema_not_distributable: {
    tone: 'warning',
    heading: 'This schema cannot be distributed',
    message: 'The schema holds objects that a distributed schema does not support yet.',
    withDetail: true,
  },
  schema_pinned: {
    tone: 'warning',
    heading: 'The schema is pinned',
    message:
      'The schema holds a table that keeps it on its shard group (for example a ledger table).',
    withDetail: true,
  },
  schema_move_in_progress: {
    tone: 'warning',
    heading: 'The schema is being moved',
    message: 'Wait until the move has ended.',
    withDetail: true,
  },
  no_receiving_server: {
    tone: 'warning',
    heading: 'No server can receive buckets',
    message: 'No server should hold shards. Allow at least one server to hold shards first.',
    withDetail: true,
  },
  quorum_unavailable: {
    tone: 'danger',
    heading: 'No quorum',
    message: 'Too few servers are reachable to make this change safely.',
    retryable: true,
  },
  unprocessable: {
    tone: 'warning',
    heading: 'Cannot be done',
    message: 'The request is valid but cannot be carried out.',
    withDetail: true,
  },
  sql_error: { tone: 'danger', heading: 'SQL error', message: 'The statement failed.' },
  unsupported_operation: {
    tone: 'info',
    heading: 'Not available on this server version yet',
    message:
      'This server version does not implement this feature yet. It will appear after an upgrade.',
    // The server often names a plain reason (a table a push does not carry yet): it is shown under the general text.
    withDetail: true,
  },
  node_state_invalid: {
    tone: 'warning',
    heading: 'Not possible in this server state',
    message: 'The server is in a state where this action is not allowed.',
    withDetail: true,
  },
  node_uninitialized: {
    tone: 'info',
    heading: 'Server not set up',
    message: 'This server has not been initialized yet. Complete the setup wizard first.',
  },
  map_group_unavailable: {
    tone: 'danger',
    heading: 'Map group unavailable',
    message:
      'The group that holds the cluster metadata is not reachable. Changes are paused until it recovers.',
    retryable: true,
  },
  leader_unavailable: {
    tone: 'danger',
    heading: 'No manager leader',
    message:
      'This server has not heard from the cluster manager leader for about half a minute (or the leader cannot be reached), so it does not check sessions or make changes right now. Nothing was changed. Open the console on another server of the cluster, or try again in a moment: this server serves again as soon as it hears the leader.',
    retryable: true,
  },
  workbench_busy: {
    tone: 'warning',
    heading: 'The workbench is busy',
    message:
      'Your role already runs its two workbench statements on this server, or this server runs four in all. The statement was not started. Cancel a running statement or wait for one to finish, then run it again.',
    retryable: true,
  },
  rate_limited: {
    tone: 'warning',
    heading: 'Too many attempts',
    message: 'Wait a moment and try again.',
    retryable: true,
  },
  service_unavailable: {
    tone: 'danger',
    heading: 'Service unavailable',
    message:
      'The server cannot answer right now. Try again; if it persists, look at the state of the server and its log.',
    retryable: true,
    withDetail: true,
  },
  internal_error: {
    tone: 'danger',
    heading: 'Unexpected server error',
    message: 'Something went wrong on the server. Quote the request id when you report it.',
    retryable: true,
  },
}

const unknownEntry: Entry = {
  tone: 'danger',
  heading: 'Something went wrong',
  message: 'An unexpected error occurred in the panel.',
}

const isWrite = (method: string): boolean =>
  !['GET', 'HEAD', 'OPTIONS'].includes(method.toUpperCase())

/** Turns any thrown value into text the UI can show. */
export function describeProblem(error: unknown): ProblemView {
  if (!(error instanceof ApiError)) {
    const extra = error instanceof Error ? ` (${error.message})` : ''
    return {
      code: 'internal_error',
      tone: unknownEntry.tone,
      heading: unknownEntry.heading,
      message: unknownEntry.message + extra,
      fieldErrors: {},
      retryable: false,
      retryAfterSeconds: null,
    }
  }
  const p = error.problem
  // A code this panel does not know (a newer server) still shows the server's own explanation.
  const known = entries[p.code]
  // A check of a backup repository that this panel has no words for: its code is turned into a sentence.
  const repositoryCode = !known && String(p.code).startsWith('repository_')
  const entry: Entry =
    known ??
    (repositoryCode
      ? {
          tone: 'warning',
          heading: 'The repository cannot be used',
          message: plainRepositoryText(
            p.detail?.startsWith(String(p.code)) ? p.detail : `${p.code}: ${p.detail ?? ''}`,
          ),
        }
      : { ...unknownEntry, withDetail: true })
  const fieldErrors: Record<string, string> = {}
  for (const issue of p.errors ?? []) {
    if (!(issue.field in fieldErrors)) {
      // the code of a repository check travels as the code of the field error; the sentence is made from it
      const lead = issue.code && issue.code.startsWith('repository_') ? `${issue.code}: ` : ''
      fieldErrors[issue.field] = plainRepositoryText(lead + issue.message)
    }
  }
  let message = entry.message
  // For SQL errors the server's text is the useful part; elsewhere it is an addition.
  if (p.code === 'sql_error' && p.detail) message = p.detail
  else if (entry.withDetail && p.detail)
    message = `${entry.message} ${plainRepositoryText(p.detail)}`
  // A change that is refused with 503 has one more known cause, which a read does not have.
  if (p.code === 'service_unavailable' && error.method !== null && isWrite(error.method))
    message = `${message} For a change, one cause is that the audit log cannot be written: the server then refuses the change before it does anything, so nothing was changed.`
  return {
    code: p.code,
    tone: entry.tone,
    heading: entry.heading,
    message,
    fieldErrors,
    sqlState: p.sqlState,
    requestId: p.requestId,
    retryable: entry.retryable ?? false,
    retryAfterSeconds: error.retryAfterSeconds,
  }
}

/** The backend answers with this code for operations it has not implemented yet. */
export function isUnsupported(error: unknown): boolean {
  return error instanceof ApiError && error.code === 'unsupported_operation'
}

/**
 * The operations that move data (export, import, live transfer, mirrors) are refused with 403 `insecure_transport` for a
 * request that did not reach the server over TLS. The refusal does not change by asking again, so the page asks once.
 */
export function isInsecureTransport(error: unknown): boolean {
  return error instanceof ApiError && error.code === 'insecure_transport'
}

/**
 * A 400 for a request that carried a cursor. Since 0.5.0 a cursor of an earlier revision (and one
 * the server cannot place any more) answers 400; the panel then starts the list again.
 */
export function isRejectedCursor(error: unknown): boolean {
  return error instanceof ApiError && error.status === 400
}

/** Codes that mean the browser session is no longer valid. */
export function isSessionLost(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    (error.code === 'unauthenticated' || error.code === 'session_expired')
  )
}

/** Retry policy for queries: transient server-side failures only, and only a couple of times. */
export function shouldRetry(failureCount: number, error: unknown): boolean {
  if (failureCount >= 2) return false
  if (!(error instanceof ApiError)) return false
  return (
    error.status >= 500 &&
    error.code !== 'node_uninitialized' &&
    // The server says it is stopped on purpose: asking again changes nothing until it is started.
    error.code !== 'system_database_stopped' &&
    error.code !== 'unsupported_operation'
  )
}
