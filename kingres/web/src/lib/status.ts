// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// How each status in the API looks: a tone (colour), an icon glyph and a text label. Status is never
// shown by colour alone; the badge always renders icon and label.
import type {
  AlertKind,
  AlertSeverity,
  AuditAction,
  GroupLease,
  TaskKind,
  ServerStatus,
  TaskState,
  Instance,
  LedgerVerification,
  ShardGroup,
  ReplicationMember,
  Database,
  ClusterOverview,
  DataExport,
  DataUpload,
  CdcMirror,
  CdcMirrorTable,
} from '@/api/types'

type CdcMirrorState = CdcMirror['state']
import { safeText } from './safe-text'

/**
 * A status map that does not break on a value the panel does not know (a newer server can add one:
 * 0.5.0 added members to enums). An unknown value gets a neutral badge that says so and shows the
 * value, with hidden characters made visible.
 */
export function tolerant<T extends Record<string, StatusMeta>>(map: T): T {
  return new Proxy(map, {
    get(target, key, receiver) {
      if (typeof key !== 'string') return Reflect.get(target, key, receiver)
      const known = (target as Record<string, StatusMeta | undefined>)[key]
      if (known) return known
      // Names of Object.prototype members (toString, ...) are not statuses either.
      return {
        tone: 'neutral',
        icon: '?',
        label: `Unknown (${safeText(key, 40)})`,
      } satisfies StatusMeta
    },
  })
}

export type Tone = 'ok' | 'warn' | 'danger' | 'info' | 'neutral'

export interface StatusMeta {
  tone: Tone
  icon: string
  label: string
  /** Longer explanation, shown as the tooltip of the badge (and in the text near it where there is room). */
  hint?: string
}

const OK = '✓' // check
const WARN = '▲' // triangle
const BAD = '✖' // heavy x
const INFO = 'ⓘ' // circled i
const DOT = '●' // filled circle
const RING = '○' // empty circle
const HALF = '◐' // half circle
const CLOCK = '⏳' // hourglass

export const SERVER_STATUS: Record<ServerStatus, StatusMeta> = tolerant({
  live: { tone: 'ok', icon: OK, label: 'LIVE' },
  suspect: {
    tone: 'warn',
    icon: WARN,
    label: 'SUSPECT',
    hint: 'The server that answered has heard no heartbeat from this server for the suspect timeout (5 seconds by default). It is live again as soon as it is heard.',
  },
  draining: { tone: 'info', icon: HALF, label: 'DRAINING' },
  decommissioning: { tone: 'info', icon: HALF, label: 'DECOMMISSIONING' },
  dead: {
    tone: 'danger',
    icon: BAD,
    label: 'DEAD',
    hint: 'No heartbeat for the failure timeout (10 seconds by default), as the server that answered sees it. It is live again as soon as it is heard.',
  },
  pendingRebalance: {
    tone: 'info',
    icon: CLOCK,
    label: 'PENDING REBALANCE',
    hint: 'The server should hold shards, is the primary of no bucket yet, and buckets exist: a rebalance has to give it data.',
  },
})

export const TASK_STATE: Record<TaskState, StatusMeta> = tolerant({
  pending: { tone: 'neutral', icon: RING, label: 'Pending' },
  running: { tone: 'info', icon: HALF, label: 'Running' },
  paused: { tone: 'warn', icon: WARN, label: 'Paused' },
  failed: { tone: 'danger', icon: BAD, label: 'Failed' },
  done: { tone: 'ok', icon: OK, label: 'Done' },
})

/** The state of a staged export file (contract 0.19.0). */
export const EXPORT_STATE: Record<DataExport['state'], StatusMeta> = tolerant({
  building: { tone: 'info', icon: HALF, label: 'Being written' },
  ready: { tone: 'ok', icon: OK, label: 'Ready' },
  failed: {
    tone: 'danger',
    icon: BAD,
    label: 'Failed',
    hint: 'The task failed and the partial file was removed.',
  },
  expired: {
    tone: 'neutral',
    icon: RING,
    label: 'Expired',
    hint: 'The retention time has passed; the file is deleted.',
  },
  lost: {
    tone: 'warn',
    icon: WARN,
    label: 'Lost',
    hint: 'The file or its key is gone from the server.',
  },
  deleted: { tone: 'neutral', icon: RING, label: 'Deleted' },
})

/** The state of an upload (contract 0.19.0). */
export const UPLOAD_STATE: Record<DataUpload['state'], StatusMeta> = tolerant({
  receiving: { tone: 'info', icon: HALF, label: 'Receiving' },
  complete: { tone: 'ok', icon: OK, label: 'Complete' },
  validating: { tone: 'info', icon: HALF, label: 'Being validated' },
  valid: { tone: 'ok', icon: OK, label: 'Valid archive' },
  invalid: { tone: 'danger', icon: BAD, label: 'Invalid archive' },
  lost: {
    tone: 'warn',
    icon: WARN,
    label: 'Lost',
    hint: 'The staged file is gone; start a new upload.',
  },
  deleted: { tone: 'neutral', icon: RING, label: 'Deleted' },
})

export const SEVERITY: Record<AlertSeverity, StatusMeta> = tolerant({
  info: { tone: 'info', icon: INFO, label: 'Info' },
  warning: { tone: 'warn', icon: WARN, label: 'Warning' },
  critical: { tone: 'danger', icon: BAD, label: 'Critical' },
})

export const HEALTH: Record<ClusterOverview['health'], StatusMeta> = tolerant({
  healthy: { tone: 'ok', icon: OK, label: 'Healthy' },
  degraded: { tone: 'warn', icon: WARN, label: 'Degraded' },
  critical: { tone: 'danger', icon: BAD, label: 'Critical' },
})

export const GROUP_HEALTH: Record<ShardGroup['health'], StatusMeta> = tolerant({
  healthy: { tone: 'ok', icon: OK, label: 'Healthy' },
  degraded: { tone: 'warn', icon: WARN, label: 'Degraded' },
  unavailable: { tone: 'danger', icon: BAD, label: 'Unavailable' },
})

export const INSTANCE_STATE: Record<Instance['state'], StatusMeta> = tolerant({
  running: { tone: 'ok', icon: DOT, label: 'Running' },
  starting: { tone: 'info', icon: HALF, label: 'Starting' },
  stopping: { tone: 'info', icon: HALF, label: 'Stopping' },
  restarting: { tone: 'info', icon: HALF, label: 'Restarting' },
  stopped: { tone: 'neutral', icon: RING, label: 'Stopped' },
  failed: { tone: 'danger', icon: BAD, label: 'Failed' },
})

export const SERVICE_STATE: Record<'running' | 'stopped' | 'degraded' | 'disabled', StatusMeta> =
  tolerant({
    running: { tone: 'ok', icon: DOT, label: 'Running' },
    stopped: { tone: 'danger', icon: BAD, label: 'Stopped' },
    degraded: { tone: 'warn', icon: WARN, label: 'Degraded' },
    disabled: { tone: 'neutral', icon: RING, label: 'Disabled' },
  })

export const SYNC_STATE: Record<NonNullable<ReplicationMember['syncState']>, StatusMeta> = tolerant(
  {
    sync: { tone: 'ok', icon: OK, label: 'Sync' },
    quorum: { tone: 'ok', icon: OK, label: 'Quorum' },
    potential: { tone: 'info', icon: HALF, label: 'Potential' },
    async: { tone: 'neutral', icon: RING, label: 'Async' },
  },
)

export const DATABASE_STATUS: Record<Database['status'], StatusMeta> = tolerant({
  ready: { tone: 'ok', icon: OK, label: 'Ready' },
  creating: { tone: 'info', icon: HALF, label: 'Creating' },
  dropping: { tone: 'info', icon: HALF, label: 'Dropping' },
  failed: { tone: 'danger', icon: BAD, label: 'Failed' },
  closed: { tone: 'warn', icon: HALF, label: 'Closed for a clone' },
})

export const LEDGER_STATE: Record<LedgerVerification['state'], StatusMeta> = tolerant({
  never: { tone: 'neutral', icon: RING, label: 'Never verified' },
  running: { tone: 'info', icon: HALF, label: 'Verifying' },
  // A summary (database list, status) does not say which shard groups the last check covered, so it never claims
  // a verified database: the verification itself says (see lib/ledger-coverage.ts).
  passed: { tone: 'info', icon: OK, label: 'Last check passed' },
  failed: { tone: 'danger', icon: BAD, label: 'Inconsistent' },
})

export const DURABILITY_LABEL = {
  async: 'Asynchronous',
  sync: 'Synchronous (quorum)',
  syncApply: 'Synchronous with apply',
} as const

export const LEDGER_MODE_LABEL = {
  off: 'Off',
  optIn: 'Opt-in per table',
  appendOnly: 'On by default, append-only',
  updatable: 'On by default, updatable',
} as const

export const REBALANCE_REASON_LABEL = {
  serverAdded: 'A server was added',
  serverRemoved: 'A server was removed',
  replicaCountChanged: 'The replica count changed',
  replicasMissing: 'Some replicas are missing',
  skewed: 'Buckets are unevenly spread',
  serverGroupChanged: 'A server group changed',
} as const

/** What each kind of alert means, in plain words. One entry per `AlertKind` of the contract. */
export const ALERT_KIND_LABEL: Record<AlertKind, string> = {
  serverDown: 'Server down',
  serverSuspect: 'Server not answering',
  underReplicatedBuckets: 'Buckets with too few copies',
  unavailableBuckets: 'Buckets unavailable',
  replicationLagHigh: 'Replication lag high',
  diskSpaceLow: 'Disk space low',
  memoryPressure: 'Memory pressure',
  rebalanceNeeded: 'Rebalance needed',
  autoFailoverTriggered: 'Automatic failover happened',
  autoFailoverLimitReached: 'Automatic failover limit reached',
  mapGroupUnavailable: 'Map group unavailable',
  ledgerVerificationFailed: 'Ledger verification failed',
  ledgerPendingTooOld: 'Ledger entries waiting too long for a block',
  versionMismatch: 'Servers run different versions',
  certificateExpiring: 'Server certificate expiring',
  certificateRenewalFailed: 'Certificate renewal failed',
  replicationPending: 'A change has not reached a server yet',
  taskFailed: 'Task failed',
  rebalanceFailed: 'Automatic rebalance failed',
  leaseLost: 'Primary lost its lease',
  groupWithoutSynchronousStandby: 'Commits no longer wait for a standby',
  groupUnderReplicated: 'Shard group has too few standbys',
  clockDifference: 'Server clock differs from the leader',
  failoverNeedsDecision: 'A failover waits for a decision',
  failoverBlocked: 'A failover is blocked',
  failoverDataLoss: 'A failover may have lost data',
  splitPromotion: 'A shard group was promoted on more than one server',
  oldPrimaryRunning: 'The old primary is running again',
  oldPrimaryNotStopped: 'The old primary could not be stopped',
  oldPrimaryNotRebuilt: 'The old primary was not rebuilt as a standby',
  primaryHeldBack: 'A primary is held back by the epoch of its group',
  ledgerNotAnchored: 'Ledger not anchored',
  ledgerAnchorBehind: 'Ledger anchoring is behind',
  ledgerAnchorFailed: 'Ledger anchoring failed',
  ledgerAnchorConflict: 'An anchor store holds a different object',
  ledgerChainDiverged: 'A ledger chain no longer matches its published log',
  ledgerGroupUnread: 'A ledger chain could not be read',
  ledgerPublicationBehind: 'Ledger publication is behind',
  ledgerPublicationAltered: 'The published ledger was altered',
  ledgerPublicationUnreadable: 'The audit of the ledger publication cannot read it',
  ledgerSignerUnavailable: 'Ledger checkpoints cannot be signed',
  ledgerDigestOverdue: 'No ledger digest for too long',
  ledgerWitnessRefused: 'A ledger witness refused a checkpoint',
  ledgerWitnessBelowThreshold: 'A ledger checkpoint has too few witness cosignatures',
  ledgerWitnessStale: 'The witness cosignatures of the ledger are getting old',
  ledgerNotaryStalled: 'The notary of the ledger has stopped',
  ledgerNotaryEquivocation: 'The notary and the ledger disagree',
  ledgerNotaryRefused: 'The notary does not take the checkpoints of a ledger',
  ledgerEpochStartFrozen: 'A new epoch of the ledger is half started and the log is frozen',
  certificateAuthorityUnavailable: 'The certificate authority is unavailable',
  certificateAuthorityNotEscrowed: 'No copy of the CA key outside the manager leader',
  partitionsAheadLow: 'Partitions ahead are running low',
  partitionPolicyFailed: 'A partitioning policy failed',
  transferStagingLow: 'The staging area of the data transfer is nearly full',
  extensionSchemaUntrusted: 'The schema of a KingresDB extension cannot be trusted',
  extensionSkipped: 'An extension was not installed in a database on a server',
  extensionDiffers: 'An extension differs between servers',
  extensionUnmanaged: 'An extension was installed outside KingresDB',
  preloadDiffers: 'The preload list differs between servers',
  databaseClosedStale: 'A database was left closed by a clone or a snapshot',
  cloneOverDeadline: 'A database has been closed for most of the time that is allowed',
  snapshotIncomplete: 'A snapshot of a database could not be removed from every server',
  snapshotExpiring: 'A snapshot of a database will be deleted soon',
  snapshotSpaceHigh:
    'The snapshots of a shard group hold most of the share they may take of the disk',
  snapshotKeptStateOld: 'A state kept before a going back is more than 90 days old',
  archiveBehind: 'The WAL archive is behind',
  archiveBehindCritical: 'The WAL archive is far behind',
  archiveFailing: 'The WAL archiver is failing',
  archiveWalDiskLow: 'The WAL disk is filling because the archive does not drain',
  archiveStuck: 'An archive helper does not finish',
  archiveAwaitingGroup: 'The archive waits for the group of its instance',
  summarizerBehind: 'The WAL summarizer is behind',
  summarizerBehindCritical: 'The WAL summarizer is far behind',
  summarizerOnStandby: 'The WAL summarizer was on in a standby and was switched off',
  summarizerStopped: 'The WAL summaries were switched off: the next backup is a full one',
  archiveAbandoned: 'The archive was abandoned: a new full backup is required',
  backupRestartPending: 'Archiving waits for a restart of an instance',
  restorePointFailing: 'Restore points keep failing',
  keySheetUnchecked: 'The recovery sheet of a repository was not checked',
  backupOverdue: 'A schedule of backups has no complete run in time',
  repositoryFull: 'A repository is full: no new backup starts',
  restoreNeedsAttention: 'A restore stopped and waits for a decision',
  restoreRunning: 'A restore is under way',
  noVerifiedBackup: 'No backup was verified in time',
  dtxMemberBacklog: 'The evidence table of distributed transactions is growing',
  atomicVisibilityWaitHigh: 'Reads wait long for distributed transactions',
  inDoubtDecidedTransaction: 'A decided distributed transaction is not complete everywhere',
  atomicVisibilityErrorsHigh: 'Atomic visibility fails many statements',
  atomicVisibilityGroupNotReady: 'Atomic visibility cannot read a group',
  dtxWindowOverrun: 'A prepare phase was longer than the window',
  dtxIncident: 'A distributed transaction lost a part',
  monotonicClockAnomaly: 'The monotonic clock of a node is not steady',
  warmTableBelowTarget: 'A warm table is below its target',
  warmBudgetExceeded: 'The warm tables do not fit the budget',
  warmupFailing: 'Warming keeps failing',
  walMoveIncomplete: 'A move of the WAL is not finished',
  liveTransferBehind: 'A live transfer lags',
  liveTransferSlotBehind: 'A slot of a live transfer holds back WAL',
  liveTransferBroken: 'A live transfer is broken',
  liveTransferWaiting: 'The target of a live transfer has not connected',
  liveTransferCleanupLeft: 'A live transfer left objects behind',
  liveTransferSequencesFailed: 'The sequences of a live transfer target could not be set',
  liveTransferExpiring: 'A live transfer is running out of time',
  liveTransferUnusedLogin: 'A target connection is not used',
  clusterSlotMissing: 'A slot that the cluster needs is missing',
  slotHeadroomLow: 'A server is short of replication slots',
  foreignSlotRetainsWal: 'A slot of another user holds back WAL',
  transferSlotUntracked: 'A slot looks like one of a transfer but belongs to none',
  liveTransferStructureChanged: 'A published table of a transfer changed',
  liveTransferConnectionHint: 'A transfer needs its connection updated',
  liveTransferSecretUnsealed: 'A server cannot hold a secret of the live transfer',
  cdcBehind: 'A mirror lags behind its source',
  cdcRetentionRisk: 'A mirror may lose its position at the source',
  cdcRetentionLost: 'A mirror lost its position at the source',
  cdcBroken: 'A mirror is broken',
  cdcStructureChanged: 'A table of the source changed its structure',
  cdcTableBlocked: 'A table of a mirror is blocked',
  cdcCutoverBlocked: 'A cutover of a mirror cannot go on',
  mirrorGuardBroken: 'The write guard of a mirror is broken',
  cdcRunnerFailing: 'The runner of a mirror keeps failing',
  cdcPackageMissing: 'A server lacks the package a mirror needs',
  cdcSlotBehind: 'The slot of a mirror holds back WAL at the source',
  cdcSecretUnsealed: 'A server cannot hold the secret of a mirror source',
  cdcConnectionHint: 'A mirror needs its source connection updated',
  cdcReferenceWritable: 'A mirrored reference table can be written by a role',
  systemMigrationPending: 'The system database of a server has migrations that are not applied',
  walDirectoryUnrecognised: 'The WAL directory is not recognised',
  trustedOwnerMissing: 'A trusted table owner is no longer the role that was listed',
  packageSetDiffers: 'The servers do not have the same optional packages',
  authMethodUnavailable: 'A server was built without an authentication method that a rule uses',
  kerberosKeytabMissing: 'A server has no usable Kerberos keytab',
  ldapBindSecretStale: 'A server holds an old LDAP bind password',
  ldapTlsUnverified: 'LDAP over TLS does not verify the directory certificate',
  ldapBindPasswordChangeDue: 'Change the password of the LDAP service account in the directory',
  ldapRoleNameUnsafe: 'A role name could change an LDAP request',
  secretMissing: 'No server holds a stored secret: enter it again',
  secretBehind: 'A server holds an old generation of a stored secret',
  secretUnreadable: 'A server cannot open its file of a stored secret',
  secretBindingMismatch: 'A stored secret was refused for a place other than its binding',
  secretReadableByDbRole: 'A database role can read the stored secrets',
  secretRotationDue: 'Change a secret at the external system after a server was removed',
  secretKeyLocationWarning: 'The key of the secrets lies beside the files that a backup carries',
  secretSurroundingsUnsafe: 'The store of the secrets is not as it must be',
  serverFactsUnreadable: 'The facts of a server cannot be read',
  upgradeAvailable: 'A newer release is available',
  upgradeStopped: 'An upgrade of the cluster has stopped',
  releaseKeyPending: 'A release key waits for a server',
  upgradeHelperMissing: 'A server has no upgrade helper',
  clusterMixed: 'The servers run different versions',
}

/** The label of an alert kind; a kind from a newer server is shown as sent (through SafeName). */
export function alertKindLabel(kind: string): string {
  return (ALERT_KIND_LABEL as Record<string, string>)[kind] ?? kind
}

/**
 * The title of an alert for a person. The server sends a human title; a few kinds arrived with the kind itself as the title
 * (`secretKeyLocationWarning`, 0.4.0): that is replaced by the label of the kind, and a kind without a label by its words
 * (`secretKeyLocationWarning` becomes "Secret key location warning").
 */
export function alertTitle(alert: { title: string; kind: string }): string {
  const title = alert.title.trim()
  if (title !== '' && title !== alert.kind && !/^[a-z]+(?:[A-Z][a-z0-9]*)+$/.test(title))
    return alert.title
  const label = (ALERT_KIND_LABEL as Record<string, string>)[alert.kind]
  if (label) return label
  const words = alert.kind.replace(/([a-z0-9])([A-Z])/g, '$1 $2').toLowerCase()
  return words.charAt(0).toUpperCase() + words.slice(1)
}

/** What each task kind does, in plain words. One entry per `TaskKind` of the contract. */
export const TASK_KIND_LABEL: Record<TaskKind, string> = {
  'cluster.init': 'Create the cluster',
  'cluster.join': 'Join a cluster',
  'server.add': 'Add a server',
  'server.remove': 'Remove a server',
  'server.failover': 'Fail over a server',
  'server.leave': 'Leave the cluster',
  'instance.start': 'Start an instance',
  'instance.stop': 'Stop an instance',
  'instance.restart': 'Restart an instance',
  'database.create': 'Create a database',
  'database.update': 'Change a database',
  'database.drop': 'Drop a database',
  'table.distribute': 'Distribute a table',
  'table.undistribute': 'Undistribute a table',
  'table.alter': 'Change the distribution of a table',
  'table.partition': 'Change the partitions of a table',
  'bucket.split': 'Split a bucket',
  'schema.distribute': 'Distribute a schema',
  'schema.move': 'Move a schema',
  'schema.undistribute': 'Make a schema local',

  'database.approximateAggregates': 'Change approximate aggregates',
  'atomicVisibility.setMode': 'Change the atomic visibility stage of a database',
  'table.setStorage': 'Change the storage of a table',
  'partition.maintain': 'Maintain the partitions of a table',
  'table.export': 'Export a table as CSV',
  'table.import': 'Import a CSV file into a table',
  'database.export': 'Export a database to an archive',
  'archive.validate': 'Validate a database archive',
  'database.import': 'Import a database from an archive',
  'database.adopt': 'Adopt a database into the control plane',
  'database.reopen': 'Reopen a closed database',
  'database.clone': 'Clone a database',
  'database.snapshot.create': 'Take a snapshot of a database',
  'database.snapshot.delete': 'Delete a snapshot of a database',
  'database.snapshot.revert': 'Go back to a snapshot of a database',
  'table.snapshot.create': 'Take a snapshot of a table',
  'table.snapshot.delete': 'Delete a snapshot of a table',
  'table.snapshot.revert': 'Go back to a snapshot of a table',
  rebalance: 'Rebalance',
  'replication.restorePreferredPrimaries': 'Restore preferred primaries',
  'ledger.verify': 'Verify the ledger',
  'networkAccess.apply': 'Apply network rules',
  'replicate.apply': 'Bring a server up to date (roles, grants)',
  'certificate.renew': 'Renew server certificates',
  'certificate.revoke': 'Revoke server certificates',
  'standby.reconcile': 'Add or remove standbys',
  'config.apply': 'Apply a configuration change',
  'config.restart': 'Restart instances for a configuration change',
  'ledger.key.create': 'Create the first ledger signing key',
  'ledger.key.rotate': 'Rotate the ledger signing key',
  'ledger.key.retire': 'Retire a ledger signing key',
  'ledger.key.revoke': 'Revoke a ledger signing key',
  'ledger.key.distribute': 'Bring the holders of the ledger signing key up to date',
  'ledger.bundle.create': 'Create a ledger bundle',
  'ledger.epoch.start': 'Start a new ledger epoch',
  'ledger.upgrade': 'Upgrade the ledger extension',
  'extension.install': 'Install an extension in a database',
  'extension.update': 'Update an extension in a database',
  'extension.remove': 'Remove an extension from a database',
  'preload.update': 'Change the preload libraries of the cluster',
  'preload.check': 'Check the preload libraries on every server',
  'backup.run': 'Back up the cluster',
  'backup.expire': 'Expire old backups of a repository',
  'backup.repository.probe': 'Probe a repository of backups',
  'backup.verify': 'Verify a backup by a test restore',
  'backup.enable': 'Switch backup on',
  'backup.disable': 'Switch backup off',
  'backup.restorepoint': 'Take a restore point',
  'backup.catalog.rebuild': 'Rebuild the catalogue of backups from a repository',
  'backup.restore.table': 'Restore a table from a backup under a new name',
  'backup.restore.database': 'Restore a database from a backup under a new name',
  'backup.restore.instance': 'Restore the instance of a group that lost every copy',
  'backup.restore.cluster': 'Restore the cluster to a restore point',
  'backup.restore.rollback': 'Roll a restore back',
  'backup.restore.cleanup': 'Remove the old data directories of a restore',
  'backup.repository.credentials': 'Send the keys of a repository to every server',
  'memory.run': 'Warm tables into memory',
  'memory.apply': 'Stage the memory settings',
  'warmup.install': 'Install the Warm-up extensions in a database',
  'transfer.preflight': 'Check a live transfer',
  'transfer.out.prepare': 'Prepare a push',
  'transfer.out.cutover': 'Cut over a push',
  'transfer.out.finish': 'Finish a push',
  'transfer.abandon': 'Abandon a live transfer',
  'cdc.preflight': 'Check a mirror',
  'cdc.prepare': 'Prepare a mirror',
  'cdc.snapshot.table': 'Copy a table of a mirror',
  'cdc.stop': 'Stop a mirror',
  'cdc.guard.repair': 'Repair the write guard of a mirror',
  'cdc.resumeAfterRestore': 'Continue a mirror after a restore',
  'cdc.release': 'Release the tables of a mirror',
  'cdc.abandon': 'Abandon a mirror',
  'cdc.cutover.plan': 'Plan a cutover',
  'cdc.cutover': 'Cut over a mirror',
  'cdc.cutover.cancel': 'Cancel a cutover',
  'cdc.finish': 'Finish a mirror',
  'transfer.failoverslots.apply': 'Apply the settings of the slots that follow a failover',
  'wal.move': 'Move the WAL of a server to its own device',
  'ldapSecret.stage': 'Store a new LDAP bind password on every server',
  'ldapSecret.activate': 'Use the new LDAP bind password on every server',
  'ldapSecret.delete': 'Delete a stored LDAP bind password',
  'secret.rekey': 'Move the secrets of a server to a new root key',
  'cluster.upgrade': 'Upgrade the cluster',
  'cluster.upgrade.image': 'Upgrade the cluster (image run)',
  'upgrade.fetch': 'Fetch a release',
}

/**
 * What a task is about, in words, for the subjects the panel can explain (contract 0.11.0: `ledgerKey` with the id
 * `signing`: the signing keys of the ledger, one key task at a time in the cluster). Any other subject is shown as
 * sent: its type and id.
 */
export function taskSubjectText(subject: { type: string; id: string }): string {
  if (subject.type === 'ledgerKey' && subject.id === 'signing') return 'Signing keys of the ledger'
  // The type and the id are the same word for a task of the whole cluster ('cluster cluster'): say it once.
  if (subject.id === subject.type) return subject.type
  return `${subject.type} ${subject.id}`
}

/** The label of a task kind; a kind from a newer server is shown as sent (through SafeName). */
export function taskKindLabel(kind: string): string {
  return (TASK_KIND_LABEL as Record<string, string>)[kind] ?? kind
}

/**
 * A sentence for the kinds that need one beyond their label. `replicationPending` (0.6.0): until the change
 * reaches the server, an account that was disabled, changed or dropped may still work there.
 */
const ALERT_KIND_HINT: Partial<Record<AlertKind, string>> = {
  extensionSkipped:
    'A role of the database made a schema of an extension its own on this server, so its owner here differs from the owner on the leader, and the extension was left out of this database here. The operation that found it went on. Make the owner of the schema the same as on the leader, then apply the database to the server again; the alert clears when the extension is installed, or when the database is dropped.',
  leaseLost:
    'The server that runs the primary of this shard group could not renew the lease of the group in time. If the group has a standby, the primary was stopped on purpose, so that two primaries can never run for one group; it starts again when the lease is obtained again. If the group has no standby, the primary keeps running and this alert is the only effect.',
  groupWithoutSynchronousStandby:
    'The standby of this shard group has been unreachable for longer than the grace period, so the primary no longer waits for it: a commit is acknowledged by one server only and is lost if that server is lost. The wait comes back as soon as a standby streams again.',
  groupUnderReplicated:
    'Fewer standbys stream for this shard group than the cluster replica count asks for. Standbys are added by the standby check; a group never has two instances on one server, so a small cluster allows fewer.',
  serverSuspect:
    'The manager leader has heard no heartbeat from this server for the suspect timeout (5 seconds by default). The alert clears when the server is heard again.',
  serverDown:
    'No heartbeat from this server for the failure timeout (10 seconds by default), or its instance does not run. A server that is heard again is live again.',
  clockDifference:
    'The clock of this server differs from the clock of the manager leader by more than the cluster threshold, less the uncertainty of the measurement. KingresDB does not set the system clock: run time synchronization (NTP or chrony) on every server.',
  replicationPending:
    'The leader is still waiting to hand a change of roles, grants or settings to a server it could not reach. Until it arrives, a role that was disabled, changed or dropped may still work on that server.',
  ledgerNotAnchored:
    'This database has ledger tables and no anchor target is enabled, so the ledger can be rewritten undetected by anyone who controls this cluster and its backups. Nothing is blocked. Add a target on the Anchoring tab of the Ledger page.',
  ledgerAnchorBehind:
    'The newest checkpoint of the ledger has not reached this anchor target for longer than the anchoring interval allows. Records are retried by the server.',
  ledgerAnchorFailed:
    'An anchor record at this target failed or expired. Look at the last error of the record, fix the target, then retry the record.',
  ledgerAnchorConflict:
    'The store holds a different object under the name of an anchor. Do not overwrite it: someone else wrote it, or the cluster was restored from an older state.',
  ledgerChainDiverged:
    'The chain of this shard group no longer extends the log that was published for it (a restore, a lost tail of blocks, or a changed block). The server stopped publishing this log and never overwrites what it published. The way out is the explicit procedure for a restore, not a repair.',
  ledgerGroupUnread:
    'The chain of this shard group could not be read in the last rounds, so the aggregate repeats its last good state for it.',
  ledgerPublicationBehind:
    'The newest signed checkpoint of this chain is older than five publication intervals although its head has advanced, as the scheduled audit of the publication found.',
  ledgerPublicationAltered:
    'The scheduled audit found that a published log is not what its checkpoint, its signature or the database own chain says (a changed tile, a changed block, a rolled back chain). Do not trust the publication until the cause is known; the report of the audit says which log and what was compared.',
  ledgerPublicationUnreadable:
    'The scheduled audit could not read the publication, the key set or a shard group, so it could not say whether the publication is intact. It turns critical when this lasts for three audits in a row.',
  ledgerSignerUnavailable:
    'No checkpoint could be signed: the key set is damaged, a key file is missing on the leader, or the signer does not answer. Published history is not harmed, but nothing new is signed until this is fixed. See the Signing tab of the Ledger page.',
  ledgerDigestOverdue: 'No digest was made within twice the digest interval of this database.',
  ledgerWitnessRefused:
    'A witness refused the newest checkpoint of the aggregate log as not extending the one it cosigned: the log was forked, rolled back or restored from an old backup, or the witness was replaced. The witness keeps what it cosigned, so an auditor who requires its cosignature will not accept this history. The way out is a new epoch of the log with a closing statement, not a repair.',
  ledgerWitnessBelowThreshold:
    'The newest aggregate checkpoint has fewer valid cosignatures than the threshold of the witness policy, so an auditor who requires that many will refuse it. Look at which witness does not answer.',
  ledgerWitnessStale:
    'The newest witness cosignature is at 80 percent of the maximum age of the policy. After that an auditor refuses the checkpoint as stale; the server asks the witnesses again every few minutes.',
  ledgerNotaryStalled:
    'The notary node of this cluster has been unreachable, catching up or without a new block for five minutes. New checkpoints are not recorded there; the ledger keeps building and the clusters keep working. Look at the Notary tab of the Ledger page, and at the process and the network of the validators.',
  ledgerNotaryEquivocation:
    'The notary and the aggregate log of this database disagree: the notary recorded two checkpoints of one size signed with the key of the log, holds another root for the same size, or holds a larger tree than this cluster. The cluster state may have been restored from an old backup, or the log forked. Nothing is overwritten from here; the Notary tab says which.',
  ledgerNotaryRefused:
    'The notary has not taken the checkpoints of the aggregate log of this database for ten minutes: the log is not registered there (the members of the notary must register it) or the notary refused the submission. The Notary tab shows the reason it gave.',
  ledgerEpochStartFrozen:
    'A start of a new epoch of the aggregate log froze the log at the head the witnesses hold and has not finished: nothing new is published for this database until it does. Finish it by starting the epoch again once the new origin is declared as a successor at enough witnesses, resend the closing statement to witnesses that are behind, or give the start up - which is only possible while no witness recorded the closing statement. All three are on the Witnesses tab of the Ledger page.',
}

/** The extra sentence for an alert kind, or null. */
export function alertKindHint(kind: string): string | null {
  return (ALERT_KIND_HINT as Record<string, string | undefined>)[kind] ?? null
}

/** How the state of a shard group lease looks (contract 0.7.0). */
export const LEASE_STATE: Record<GroupLease['state'], StatusMeta> = tolerant({
  held: { tone: 'ok', icon: OK, label: 'Lease held' },
  granted: { tone: 'info', icon: INFO, label: 'Lease granted' },
  lost: { tone: 'danger', icon: BAD, label: 'Lease lost' },
  none: { tone: 'neutral', icon: RING, label: 'No lease' },
})

/** What each audit action means, in plain words. One entry per `AuditAction` of the contract. */
export const AUDIT_ACTION_LABEL: Record<AuditAction, string> = {
  login: 'Sign in',
  logout: 'Sign out',
  loginFailed: 'Failed sign-in',
  setupTokenRejected: 'Setup token rejected',
  initCluster: 'Create the cluster',
  joinCluster: 'Join a cluster',
  updateThisServerSettings: 'Change the settings of a server',
  restartThisServerInstance: 'Restart an instance',
  stopThisServerInstance: 'Stop an instance',
  startThisServerInstance: 'Start an instance',
  leaveCluster: 'Leave the cluster',
  addServer: 'Add a server',
  updateServer: 'Change a server',
  removeServer: 'Remove a server',
  failoverServer: 'Fail over a server',
  abandonMapGroupBootstrap: 'Give up the bootstrap of the map group',
  recordRecoveryObservation: 'Record what a client observed in a recovery drill',
  releaseMapGroupHold: 'Release the hold of the map group (local command)',
  takeGroupEpoch: 'Take a new epoch for a shard group (local command)',
  setAtomicVisibility: 'Change the atomic visibility stage of a database',
  killAtomicVisibility: 'Switch atomic visibility off everywhere (kill switch)',
  unkillAtomicVisibility: 'Take the atomic visibility kill switch off',
  atomicVisibilityNotReady: 'The cluster was marked not ready for atomic visibility',
  atomicVisibilityReady: 'The cluster is ready for atomic visibility again',
  atomicVisibilityModeChanged: 'A stage of atomic visibility was reached',
  atomicVisibilityKillApplied: 'The kill switch was applied to the nodes',
  atomicVisibilityPromotion: 'A shard group was promoted (atomic visibility)',
  autoFailover: 'Automatic failover',
  createServerGroup: 'Create a server group',
  createTransferConnection: 'Save a connection to another server',
  updateTransferConnection: 'Change a connection to another server',
  deleteTransferConnection: 'Delete a connection to another server',
  testTransferConnection: 'Test a connection to another server',
  startLiveTransfer: 'Start an outgoing push of a database',
  previewIncomingTransfer: 'Read the source of an incoming transfer',
  startIncomingTransfer: 'Start an incoming transfer',
  cutoverIncomingTransfer: 'Cut an incoming transfer over',
  pauseLiveTransfer: 'Pause an incoming transfer',
  resumeLiveTransfer: 'Resume an incoming transfer',
  abandonLiveTransfer: 'Abandon a live transfer',
  rotateLiveTransferSecret: 'Rotate the replication password of a live transfer',
  setLiveTransferSequences: 'Set the sequences of the target of a live transfer',
  createCdcSource: 'Save a source of a mirror',
  updateCdcSource: 'Change a source of a mirror',
  deleteCdcSource: 'Delete a source of a mirror',
  testCdcSource: 'Test a source of a mirror',
  createCdcMirror: 'Create a mirror',
  updateCdcMirror: 'Change a mirror',
  deleteCdcMirror: 'Delete a mirror',
  updateCdcMirrorSettings: 'Change the settings of a mirror',
  preflightCdcMirror: 'Check a mirror',
  startCdcMirror: 'Start a mirror',
  pauseCdcMirror: 'Pause a mirror',
  resumeCdcMirror: 'Resume a mirror',
  stopCdcMirror: 'Stop a mirror',
  resnapshotCdcMirror: 'Copy the tables of a mirror again',
  retryCdcTable: 'Retry a table of a mirror',
  excludeCdcTable: 'Leave a table out of a mirror',
  applyCdcTruncate: 'Apply a truncate to a mirror table',
  repairCdcMirrorGuard: 'Repair the write guard of a mirror',
  resumeCdcMirrorAfterRestore: 'Continue a mirror after a restore',
  releaseCdcMirrorTables: 'Release the tables of a mirror',
  confirmCdcDriver: 'Confirm the driver of a mirror',
  planCdcCutover: 'Plan a cutover',
  cutoverCdcMirror: 'Cut over a mirror',
  finishCdcMirror: 'Finish a mirror',
  cancelCdcCutover: 'Cancel a cutover',
  deleteServerGroup: 'Delete a server group',
  createDatabase: 'Create a database',
  updateDatabase: 'Change a database',
  dropDatabase: 'Drop a database',
  distributeTable: 'Distribute a table',
  previewTableChange: 'Preview a change of a table',
  assessDistribution: 'Assess a migration to distributed tables',
  undistributeTable: 'Undistribute a table',
  alterTableDistribution: 'Change the distribution of a table',
  createTablePartition: 'Create a partition',
  attachTablePartition: 'Attach a partition',
  detachTablePartition: 'Detach a partition',
  dropTablePartition: 'Drop a partition',
  drainServer: 'Drain a server',
  splitBucket: 'Split a bucket',
  previewBucketSplit: 'Preview the split of a bucket',
  distributeSchema: 'Distribute a schema',
  undistributeSchema: 'Make a schema local',
  moveSchema: 'Move a schema',

  configureApproximateAggregates: 'Change approximate aggregates',
  setTableStorage: 'Change the storage of a table',
  setPartitionStorage: 'Change the storage of a partition',
  putPartitionPolicy: 'Set a partitioning policy',
  deletePartitionPolicy: 'Remove a partitioning policy',
  runPartitionPolicy: 'Run a partitioning policy',
  setCaEscrow: 'Switch the escrow of the certificate authority key on or off',
  rotateCaEscrow: 'Rotate the escrow of the certificate authority key',
  enableTableLedger: 'Enable the ledger of a table',
  repairRestoredTableLedger: 'Repair the ledger of a restored table',
  restorePreferredPrimaries: 'Restore preferred primaries',
  startRebalance: 'Start a rebalance',
  stopRebalance: 'Stop a rebalance',
  cancelTask: 'Cancel a task',
  resumeTask: 'Resume a task',
  updateBackupSettings: 'Change the settings of backup and restore',
  createBackupRepository: 'Add a repository of backups',
  probeBackupRepository: 'Probe a repository of backups',
  deleteBackupRepository: 'Delete a repository of backups',
  setBackupRepositoryCredentials: 'Set the keys of a repository in a bucket',
  checkBackupKey: 'Check the key of a repository against the recovery sheet',
  setBackupRetention: 'Change the retention policy of a repository',
  setServerBackupSettings: 'Change the backup settings of one server',
  expireBackups: 'Expire old backups',
  startBackupRun: 'Start a backup run',
  enableBackup: 'Switch backup on',
  disableBackup: 'Switch backup off',
  planRestore: 'Plan a restore',
  startRestore: 'Start a restore',
  resumeRestore: 'Resume a restore',
  rollbackRestore: 'Roll a restore back',
  takeOverRestore: 'Continue a restore on this server',
  cleanupRestore: 'Remove the old data directories of a restore',
  verifyBackup: 'Verify a backup by a test restore',
  createBackupSchedule: 'Add a schedule of backups',
  updateBackupSchedule: 'Change a schedule of backups',
  deleteBackupSchedule: 'Remove a schedule of backups',
  createRestorePoint: 'Take a restore point',
  rebuildBackupCatalog: 'Rebuild the catalogue of backups',
  createRole: 'Create a role',
  updateRole: 'Change a role',
  deleteRole: 'Delete a role',
  setRoleMemberships: 'Set role memberships',
  setRoleClusterRoles: 'Set cluster roles of a role',
  createGrant: 'Grant privileges',
  revokeGrants: 'Revoke privileges',
  applyGrantTemplate: 'Apply a grant template',
  replaceNetworkAccess: 'Replace the network rules',
  updateClusterSettings: 'Change the cluster settings',
  updateCloneSnapshotSettings: 'Change the clone and snapshot settings',
  reopenDatabase: 'Reopen a closed database',
  cloneDatabase: 'Clone a database',
  createDatabaseSnapshot: 'Take a snapshot of a database',
  updateDatabaseSnapshot: 'Change a snapshot of a database',
  deleteDatabaseSnapshot: 'Delete a snapshot of a database',
  revertDatabaseToSnapshot: 'Go back to a snapshot of a database',
  cloneDatabaseFromSnapshot: 'Clone a database from a snapshot',
  createTableSnapshot: 'Take a snapshot of a table',
  updateTableSnapshot: 'Change a snapshot of a table',
  deleteTableSnapshot: 'Delete a snapshot of a table',
  revertTableToSnapshot: 'Go back to a snapshot of a table',
  generateLedgerDigest: 'Generate a ledger digest',
  startLedgerVerification: 'Start a ledger verification',
  updateLedgerPublicationAudit: 'Change the audit of the ledger publication',
  runLedgerPublicationAudit: 'Audit the ledger publication now',
  acknowledgeLedgerPublicationAlteration: 'Acknowledge an altered finding of the ledger audit',
  executeQuery: 'Run a workbench statement',
  acknowledgeAlert: 'Acknowledge an alert',
  renewServerCertificates: 'Renew server certificates',
  revokeServerCertificates: 'Revoke server certificates',
  certificateRenewed: 'Certificates renewed by the server',
  certificateRenewalFailed: 'Certificate renewal failed',
  cancelStatement: 'Cancel a workbench statement',
  leaseLost: 'Shard group lease lost',
  leaseFenced: 'Primary stopped because its lease was lost',
  leaseAcquired: 'Shard group lease obtained',
  standbyCreated: 'Standby created',
  standbyRemoved: 'Standby removed',
  standbyRebuilt: 'Standby rebuilt',
  standbyInstanceStarted: 'Standby instance started',
  standbyInstanceRemoved: 'Standby instance removed',
  standbyInstanceRebuilt: 'Standby instance rebuilt',
  synchronousStandbyNamesChanged: 'Synchronous standby list changed',
  replicationSlotDropped: 'Replication slot dropped',
  applyConfigChange: 'Change PostgreSQL parameters',
  revertConfigChange: 'Revert a configuration change',
  restartPendingInstances: 'Restart instances that wait for a restart',
  resetAutoFailoverCounter: 'Reset the counter of automatic failovers',
  failoverGroupStarted: 'Failover of a shard group started',
  failoverGroupPromoted: 'A standby was promoted to primary',
  failoverGroupFailed: 'Failover of a shard group failed',
  oldPrimaryRebuilt: 'Old primary rebuilt as a standby',
  updateLedgerSettings: 'Change the ledger publication and anchoring settings',
  createLedgerSigningKey: 'Create or rotate a ledger signing key',
  retireLedgerSigningKey: 'Retire a ledger signing key',
  revokeLedgerSigningKey: 'Revoke a ledger signing key',
  createLedgerAnchorTarget: 'Add a ledger anchor target',
  updateLedgerAnchorTarget: 'Change a ledger anchor target',
  deleteLedgerAnchorTarget: 'Delete a ledger anchor target',
  addLedgerWitness: 'Add a ledger witness',
  updateLedgerWitness: 'Change a ledger witness',
  removeLedgerWitness: 'Remove a ledger witness',
  updateLedgerWitnessSettings: 'Change the ledger witness policy settings',
  updateLedgerNotarySettings: 'Turn the submission of checkpoints to the notary on or off',
  startLedgerAggregateEpoch: 'Start a new epoch of the aggregate log',
  abandonLedgerAggregateEpochStart: 'Give up a started epoch of the aggregate log',
  resendLedgerAggregateEpochClosing: 'Send the closing statement of the epoch again',
  testLedgerAnchorTarget: 'Test a ledger anchor target',
  anchorLedgerNow: 'Anchor the ledger now',
  retryLedgerAnchor: 'Retry a ledger anchor',
  createLedgerBundle: 'Create a ledger bundle',
  registerLedgerClientKey: 'Register a ledger client key',
  revokeLedgerClientKey: 'Revoke a ledger client key',
  setTableSignaturePolicy: 'Set the signature policy of a ledger table',
  upgradeLedgerExtension: 'Upgrade the ledger extension',
  acknowledgeLedgerDivergence: 'Acknowledge a diverged ledger chain',
  exportTable: 'Export a table as CSV',
  importTable: 'Import a CSV file into a table',
  exportDatabase: 'Export a database to an archive',
  validateDatabaseArchive: 'Validate a database archive',
  importDatabase: 'Import a database from an archive',
  adoptDatabase: 'Adopt a database into the control plane',
  createDataUpload: 'Start an upload',
  deleteDataUpload: 'Delete an upload',
  downloadDataExport: 'Download an export file',
  deleteDataExport: 'Delete an export file',
  'dataTransfer.completed': 'A data transfer ended',
  'dataTransfer.purged': 'Staged transfer files were removed',
  'liveTransfer.slotDropped': 'A slot of a live transfer was dropped',
  'liveTransfer.broken': 'A live transfer was broken',
  'liveTransfer.cleanup': 'A pass cleaned up after a live transfer',
  'cdc.broken': 'A mirror was broken',
  'cdc.positionLost': 'A mirror lost its position at the source',
  'cdc.tableBlocked': 'A table of a mirror was blocked',
  'cdc.truncateApplied': 'A truncate was applied to a mirror',
  'cdc.guardBroken': 'The write guard of a mirror was found broken',
  'cdc.cutoverLevel': 'A mirror became level with its source',
  'cdc.cutoverVerified': 'A cutover was verified',
  'cdc.finished': 'A mirror was finished',
  installDatabaseExtension: 'Install an extension',
  updateDatabaseExtension: 'Update an extension',
  removeDatabaseExtension: 'Remove an extension',
  planDatabaseExtensionSwitch: 'Plan an extension switch',
  setPreloadLibraries: 'Change the preload libraries',
  checkPreloadLibraries: 'Check the preload libraries',
  planPreloadLibraries: 'Plan a preload change',
  updateWarmupSettings: 'Change the Warm-up settings',
  setServerWarmupSettings: 'Set the Warm-up overrides of a server',
  setWarmupDatabase: 'Switch Warm-up for a database',
  putWarmPolicy: 'Mark a table warm',
  deleteWarmPolicy: 'Remove a warm policy',
  adoptWarmPolicy: 'Adopt a table for a warm policy',
  startWarmupRun: 'Start a warm-up run',
  pauseWarmupRun: 'Pause a warm-up run',
  resumeWarmupRun: 'Resume a warm-up run',
  applyMemoryAdvice: 'Stage the memory advice',
  revertStagedMemory: 'Take back staged memory settings',
  pauseAllWarming: 'Stop all warming for a time',
  moveWalDirectory: 'Move the WAL of a server',
  refreshWarmupReport: 'Read the servers for a Warm-up report',
  refreshHostReport: 'Read the host memory settings',
  stopAutoPrewarm: 'Stop the automatic prewarm',
  warmupKeeperPass: 'A pass of the Warm-up keeper',
  walMoveLocalRecovery: 'A server ended a WAL move by itself',
  warmupExtensionInstalled: 'A Warm-up extension was installed',
  warmupExtensionRemoved: 'A Warm-up extension was removed',
  addServerDone: 'A server was added to the cluster',
  joinClusterDone: 'This server joined the cluster',
  removeServerDone: 'A server was removed from the cluster',
  cleanupMovedBucketsForced: 'The cleanup of moved buckets was forced',
  'rebalance.started': 'A rebalance started',
  'rebalance.resumed': 'A rebalance was resumed',
  'rebalance.completed': 'A rebalance completed',
  'rebalance.stopped': 'A rebalance was stopped',
  'rebalance.cancelled': 'A rebalance was cancelled',
  'rebalance.failed': 'A rebalance failed',
  'rebalance.mapGroupHandover': 'The map group was handed over during a rebalance',
  'upgrade.start': 'The upgrade of the cluster started',
  'language.untrusted.enable': 'Switch on an untrusted language',
  'language.untrusted.disable': 'Switch off an untrusted language',
  'package.set.changed': 'The packages of a server changed',
  setLdapBindSecret: 'Stored a new LDAP bind password (staged)',
  activateLdapBindSecret: 'Activated a stored LDAP bind password',
  deleteLdapBindSecret: 'Deleted a stored LDAP bind password',
  confirmLdapBindPasswordChanged: 'Confirmed that the directory password was changed',
  discardStagedSecret: 'Discarded a staged generation of a secret',
  confirmSecretRotated: 'Confirmed that a secret was changed at the external system',
  rekeyServerStore: 'Moved the secrets of a server to a new root key',
  'secret.stage': 'Staged a new generation of a secret',
  'secret.activate': 'Activated a generation of a secret',
  'secret.discard': 'Discarded a staged generation of a secret',
  'secret.delete': 'Deleted a secret',
  'secret.rekey': 'Moved the secrets of a server to a new root key',
  'secret.use': 'A task used secrets',
  'secret.unreadable': 'A server could not open a secret',
  'secret.bindingMismatch': 'A secret was refused for a place other than its binding',
  'secret.pushRefused': 'A server refused a secret that the leader pushed',
  updateUpgradeSettings: 'Change the upgrade settings',
  checkUpgrade: 'Check for a newer release',
  fetchUpgradeRelease: 'Fetch a release',
  getUpgradePreflight: 'Run the preflight of an upgrade',
  startUpgrade: 'Start an upgrade',
  pauseUpgrade: 'Pause an upgrade',
  resumeUpgrade: 'Resume an upgrade',
  cancelUpgrade: 'Cancel an upgrade',
  declareUpgradeConsistent: 'Clear the mixed state of the cluster',
  restoreUpgradePrimaries: 'Restore the preferred primaries after an upgrade',
  addUpgradeKey: 'Add a release key',
  retireUpgradeKey: 'Retire a release key',
  createUpgradeUpload: 'Upload a release file',
  deleteUpgradeUpload: 'Delete an upload of a release file',
}

/** The words for an audit action; an action from a newer server is shown as sent. */
export function auditActionLabel(action: string): string {
  return (AUDIT_ACTION_LABEL as Record<string, string>)[action] ?? action
}

/** The state of a mirror (phase 25, contract 0.55.0). A state that a newer server adds gets the neutral badge. */
export const CDC_MIRROR_STATE: Record<CdcMirrorState, StatusMeta> = tolerant({
  draft: { tone: 'neutral', icon: RING, label: 'Draft' },
  preflight: { tone: 'info', icon: HALF, label: 'Being checked' },
  ready: { tone: 'info', icon: DOT, label: 'Ready to start' },
  preparing: { tone: 'info', icon: HALF, label: 'Preparing' },
  snapshotting: { tone: 'info', icon: HALF, label: 'Copying tables' },
  streaming: { tone: 'ok', icon: OK, label: 'Streaming' },
  degraded: { tone: 'warn', icon: WARN, label: 'Degraded' },
  paused: { tone: 'warn', icon: WARN, label: 'Paused' },
  stopping: { tone: 'info', icon: HALF, label: 'Stopping' },
  stopped: { tone: 'neutral', icon: RING, label: 'Stopped' },
  cutover: { tone: 'info', icon: CLOCK, label: 'Cutover' },
  finishing: { tone: 'info', icon: HALF, label: 'Finishing' },
  finished: { tone: 'ok', icon: OK, label: 'Finished' },
  broken: { tone: 'danger', icon: BAD, label: 'Broken' },
  failed: { tone: 'danger', icon: BAD, label: 'Failed' },
})

/** The state of one table of a mirror. */
export const CDC_TABLE_STATE: Record<CdcMirrorTable['state'], StatusMeta> = tolerant({
  pending: { tone: 'neutral', icon: RING, label: 'Waiting' },
  snapshotting: { tone: 'info', icon: HALF, label: 'Being copied' },
  mirrored: { tone: 'ok', icon: OK, label: 'Mirrored' },
  blocked: { tone: 'warn', icon: WARN, label: 'Blocked' },
  failed: { tone: 'danger', icon: BAD, label: 'Failed' },
  excluded: { tone: 'neutral', icon: RING, label: 'Left out' },
  released: { tone: 'neutral', icon: RING, label: 'Released' },
})
