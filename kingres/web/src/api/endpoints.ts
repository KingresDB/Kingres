// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// One function per REST operation the panel calls. This is the only module (besides the
// client) that touches `api`; components and composables use these functions or the hooks in
// queries.ts. Names follow the operationId in the contract.
import { api, unwrap } from './client'
import type {
  ClusterSettingsUpdateRequest,
  AdoptDatabaseRequest,
  DatabaseCreateRequest,
  DatabaseUpdateRequest,
  GrantRequest,
  InitClusterRequest,
  JoinClusterRequest,
  LogComponent,
  LogLevel,
  MetricName,
  NetworkAccess,
  RoleCreateRequest,
  RoleUpdateRequest,
  ClusterRoleName,
  AlertSeverity,
  AuditAction,
  ServerId,
  TaskKind,
  TaskState,
  Task,
  BucketState,
  ConfigChangeRequest,
  ConfigLevel,
  ConfigParameterKind,
  ConfigServerState,
  RestartPendingRequest,
  RecoveryObservationRequest,
} from './types'
import type { components } from './schema'
import { parseProof, withRawDocuments, type RawDigest, type RawProof } from '@/lib/ledger-proof'

type S = components['schemas']
const j = unwrap

/** The counterpart of `startedTask` for a request that says `dryRun`: the task cannot come back. */
async function plan(answer: Promise<Task | S['FailoverPlan']>): Promise<S['FailoverPlan']> {
  const result = await answer
  if (!('generatedAt' in result)) throw new Error('The server answered with a task, not a plan.')
  // The contract says arrays; a Go server that has nothing to list may send null (0.4.0 did for the groups).
  return { ...result, groups: result.groups ?? [], blockers: result.blockers ?? [] }
}

/**
 * Since 0.10.0 a failover request answers 202 with a task, or 200 with a plan when it says `dryRun`.
 * The panel's requests never say it, so the plan cannot come back; a server that sends one anyway is
 * a server that broke the contract, and the caller gets an error instead of a plan read as a task.
 */
async function startedTask(answer: Promise<Task | S['FailoverPlan']>): Promise<Task> {
  const result = await answer
  if ('generatedAt' in result) throw new Error('The server answered with a plan, not a task.')
  return result
}

/** A storage change without `dryRun` answers a task; a preview can not come back (the panel never asks for it there). */
async function storageTask(answer: Promise<unknown>): Promise<Task> {
  const r = await unwrap(answer as never)
  if (!('id' in (r as object))) throw new Error('The server answered with a preview, not a task.')
  return r as Task
}
/** A storage change with `dryRun` answers the preview; a task can not come back. */
async function storagePreview(answer: Promise<unknown>): Promise<S['TableStoragePreview']> {
  const r = await unwrap(answer as never)
  if (!('willConvert' in (r as object)))
    throw new Error('The server answered with a task, not a preview.')
  return r as S['TableStoragePreview']
}
/** What a download answered: the stream, and the headers a resumed download is checked against. */
export interface ExportStream {
  status: number
  body: ReadableStream<Uint8Array> | null
  contentLength: number | null
  contentRange: string | null
  etag: string | null
}

/** A whole number of bytes from a header, or null when it is absent or is not one. */
function parseOffset(value: string | null): number | null {
  if (value === null || !/^\d{1,15}$/.test(value.trim())) return null
  return Number(value.trim())
}

/**
 * The answer to one chunk of an upload (a data upload or a release file). A 409 says where the server is. So does a 400 that
 * carries `Upload-Offset`: the body was cut and the server kept what it had read (whole segments). Both are answers about the
 * offset, not refusals of the upload; any other refusal is thrown.
 */
async function chunkAnswer(result: {
  response: Response
  error?: unknown
  data?: unknown
}): Promise<{ offset: number; conflict: boolean }> {
  const held = parseOffset(result.response.headers.get('Upload-Offset'))
  const status = result.response.status
  if ((status === 409 || status === 400) && held !== null) return { offset: held, conflict: true }
  await j(Promise.resolve(result as never), { keepSession: true })
  if (held === null) throw new Error('The server did not say where the upload is.')
  return { offset: held, conflict: false }
}

export interface Page {
  limit?: number
  cursor?: string
}

export const endpoints = {
  // --- auth and setup
  login: (body: S['LoginRequest']) => j(api.POST('/auth/login', { body })),
  logout: () => j(api.POST('/auth/logout')),
  getSession: () => j(api.GET('/auth/session')),
  getNodeState: () => j(api.GET('/setup/state')),
  checkSetupToken: () => j(api.POST('/setup/token-check')),
  initCluster: (body: InitClusterRequest) => j(api.POST('/setup/init-cluster', { body })),
  joinCluster: (body: JoinClusterRequest) => j(api.POST('/setup/join-cluster', { body })),

  // --- this server
  getThisServer: () => j(api.GET('/this-server')),
  getThisServerResources: () => j(api.GET('/this-server/resources')),
  listThisServerInstances: () => j(api.GET('/this-server/instances')),
  instanceAction: (id: number, action: 'restart' | 'stop' | 'start', force = false) => {
    const params = { path: { instanceId: id } }
    if (action === 'start')
      return j(api.POST('/this-server/instances/{instanceId}/start', { params }))
    const path =
      action === 'stop'
        ? '/this-server/instances/{instanceId}/stop'
        : '/this-server/instances/{instanceId}/restart'
    return j(api.POST(path, { params, body: { force } }))
  },
  getThisServerSettings: () => j(api.GET('/this-server/settings')),
  updateThisServerSettings: (body: S['LocalSettingsUpdate']) =>
    j(api.PATCH('/this-server/settings', { body })),
  leaveCluster: (force: boolean) => j(api.POST('/this-server/leave-cluster', { body: { force } })),
  listThisServerLogs: (q: Page & { level?: LogLevel; component?: LogComponent; q?: string }) =>
    j(api.GET('/this-server/logs', { params: { query: q } })),

  // --- cluster and servers
  getCluster: () => j(api.GET('/cluster')),
  getClusterSummary: () => j(api.GET('/cluster/summary')),
  enableTableLedger: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    mode: 'appendOnly' | 'updatable',
  ) =>
    j(
      api.PUT('/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/ledger', {
        params: { path: { databaseName, schemaName, tableName } },
        body: { mode },
      }),
    ),
  listServers: () => j(api.GET('/servers')),
  getServer: (serverId: ServerId) =>
    j(api.GET('/servers/{serverId}', { params: { path: { serverId } } })),
  addServer: (body: S['AddServerRequest']) => j(api.POST('/servers', { body })),
  updateServer: (serverId: ServerId, body: S['ServerUpdateRequest']) =>
    j(api.PATCH('/servers/{serverId}', { params: { path: { serverId } }, body })),
  previewServerDrain: (serverId: ServerId) =>
    j(api.GET('/servers/{serverId}/drain-preview', { params: { path: { serverId } } })),
  drainServer: (serverId: ServerId, body: S['DrainRequest']) =>
    j(api.POST('/servers/{serverId}/drain', { params: { path: { serverId } }, body })),
  removeServer: (serverId: ServerId) =>
    j(api.DELETE('/servers/{serverId}', { params: { path: { serverId } } })),
  /**
   * Starts a failover (202 + task). The second argument is a mode, or the whole request: the groups, the standby per
   * group and `allowDataLoss` (a repeat of the request for a paused task resumes it). It never asks for a plan.
   */
  failoverServer: (
    serverId: ServerId,
    request: 'hard' | 'graceful' | Omit<S['FailoverRequest'], 'dryRun'>,
  ) =>
    startedTask(
      j(
        api.POST('/servers/{serverId}/failover', {
          params: { path: { serverId } },
          body: typeof request === 'string' ? { mode: request } : { ...request },
        }),
      ),
    ),
  /** Gives the server a new certificate now (202 + task `certificate.renew`). */
  renewServerCertificates: (serverId: ServerId) =>
    j(
      api.POST('/servers/{serverId}/certificates/renewals', {
        params: { path: { serverId } },
      }),
    ),
  /** Revokes every certificate of the server (202 + task `certificate.revoke`). Cannot be undone. */
  revokeServerCertificates: (serverId: ServerId) =>
    j(
      api.POST('/servers/{serverId}/certificates/revocations', {
        params: { path: { serverId } },
      }),
    ),
  listServerGroups: () => j(api.GET('/server-groups')),

  // --- live transfer (0.52.0)
  listTransferConnections: () => j(api.GET('/transfer-connections')),
  createTransferConnection: (body: S['TransferConnectionCreate']) =>
    j(api.POST('/transfer-connections', { body })),
  /** A change of the host, the port or the user needs the password (or the client certificate) again: 422 `reenter_secret`. */
  updateTransferConnection: (connectionId: number, body: S['TransferConnectionUpdate']) =>
    j(
      api.PUT('/transfer-connections/{connectionId}', { params: { path: { connectionId } }, body }),
    ),
  deleteTransferConnection: (connectionId: number) =>
    j(api.DELETE('/transfer-connections/{connectionId}', { params: { path: { connectionId } } })),
  testTransferConnection: (connectionId: number) =>
    j(
      api.POST('/transfer-connections/{connectionId}/test', { params: { path: { connectionId } } }),
    ),
  listLiveTransfers: () => j(api.GET('/live-transfers')),
  previewIncomingTransfer: (body: S['LiveTransferIncomingStart']) =>
    j(api.POST('/live-transfers/incoming/preview', { body })),
  startIncomingTransfer: (body: S['LiveTransferIncomingStart']) =>
    j(api.POST('/live-transfers/incoming', { body })),
  getIncomingTransferReport: (transferId: number) =>
    j(api.GET('/live-transfers/{transferId}/report', { params: { path: { transferId } } })),
  cutoverIncomingTransfer: (transferId: number, body: S['LiveTransferIncomingCutover']) =>
    j(
      api.POST('/live-transfers/{transferId}/cutover', {
        params: { path: { transferId } },
        body,
      }),
    ),
  pauseLiveTransfer: (transferId: number) =>
    j(api.POST('/live-transfers/{transferId}/pause', { params: { path: { transferId } } })),
  resumeLiveTransfer: (transferId: number) =>
    j(api.POST('/live-transfers/{transferId}/resume', { params: { path: { transferId } } })),
  startLiveTransfer: (body: S['LiveTransferStart']) => j(api.POST('/live-transfers', { body })),
  /** Moves the transfer to a new replication role and password (200 with the transfer; the password is never returned). */
  rotateLiveTransferSecret: (transferId: number) =>
    j(
      api.POST('/live-transfers/{transferId}/secret-rotations', {
        params: { path: { transferId } },
      }),
    ),
  /** Sets the sequences of the target above what any group handed out: after the application stops, before the switch. */
  setLiveTransferSequences: (transferId: number) =>
    j(
      api.POST('/live-transfers/{transferId}/sequence-settings', {
        params: { path: { transferId } },
      }),
    ),
  abandonLiveTransfer: (transferId: number, body: S['LiveTransferAbandon']) =>
    j(
      api.POST('/live-transfers/{transferId}/abandon', {
        params: { path: { transferId } },
        body,
      }),
    ),

  // --- mirrors (0.55.0, phase 25)
  listCdcSources: () => j(api.GET('/cdc/sources')),
  createCdcSource: (body: S['CdcSourceCreate']) => j(api.POST('/cdc/sources', { body })),
  updateCdcSource: (sourceId: number, body: S['CdcSourceUpdate']) =>
    j(api.PUT('/cdc/sources/{sourceId}', { params: { path: { sourceId } }, body })),
  deleteCdcSource: (sourceId: number) =>
    j(api.DELETE('/cdc/sources/{sourceId}', { params: { path: { sourceId } } })),
  testCdcSource: (sourceId: number) =>
    j(api.POST('/cdc/sources/{sourceId}/test', { params: { path: { sourceId } } })),
  listCdcMirrors: () => j(api.GET('/cdc/mirrors')),
  getCdcMirror: (mirrorId: number) =>
    j(api.GET('/cdc/mirrors/{mirrorId}', { params: { path: { mirrorId } } })),
  createCdcMirror: (body: S['CdcMirrorCreate']) => j(api.POST('/cdc/mirrors', { body })),
  /** Changes a draft, ready or paused mirror (409 `mirror_active` otherwise). `options` replaces the whole object. */
  updateCdcMirror: (mirrorId: number, body: S['CdcMirrorUpdate']) =>
    j(api.PUT('/cdc/mirrors/{mirrorId}', { params: { path: { mirrorId } }, body })),
  deleteCdcMirror: (mirrorId: number) =>
    j(api.DELETE('/cdc/mirrors/{mirrorId}', { params: { path: { mirrorId } } })),
  updateCdcMirrorSettings: (mirrorId: number, body: S['CdcMirrorSettingsUpdate']) =>
    j(api.PATCH('/cdc/mirrors/{mirrorId}/settings', { params: { path: { mirrorId } }, body })),
  preflightCdcMirror: (mirrorId: number) =>
    j(api.POST('/cdc/mirrors/{mirrorId}/preflight', { params: { path: { mirrorId } } })),
  startCdcMirror: (mirrorId: number, body: S['CdcMirrorStart']) =>
    j(api.POST('/cdc/mirrors/{mirrorId}/start', { params: { path: { mirrorId } }, body })),
  pauseCdcMirror: (mirrorId: number) =>
    j(api.POST('/cdc/mirrors/{mirrorId}/pause', { params: { path: { mirrorId } } })),
  resumeCdcMirror: (mirrorId: number) =>
    j(api.POST('/cdc/mirrors/{mirrorId}/resume', { params: { path: { mirrorId } } })),
  /** 202 + task `cdc.resumeAfterRestore`: continues from the restored position (not for PostgreSQL, 409 `restore_unsafe`). */
  resumeCdcMirrorAfterRestore: async (mirrorId: number): Promise<Task> =>
    (await j(
      api.POST('/cdc/mirrors/{mirrorId}/resume-after-restore', { params: { path: { mirrorId } } }),
    )) as Task,
  /** Records the acknowledgement of a driver whose digest changed (`driver_changed`). */
  confirmCdcDriver: (mirrorId: number, body: S['CdcDriverConfirm']) =>
    j(
      api.POST('/cdc/mirrors/{mirrorId}/drivers/confirm', { params: { path: { mirrorId } }, body }),
    ),
  stopCdcMirror: (mirrorId: number, body: S['CdcMirrorStop']) =>
    j(api.POST('/cdc/mirrors/{mirrorId}/stop', { params: { path: { mirrorId } }, body })),
  resnapshotCdcMirror: (mirrorId: number, body: S['CdcMirrorResnapshot']) =>
    j(api.POST('/cdc/mirrors/{mirrorId}/resnapshot', { params: { path: { mirrorId } }, body })),
  listCdcMirrorTables: (mirrorId: number) =>
    j(api.GET('/cdc/mirrors/{mirrorId}/tables', { params: { path: { mirrorId } } })),
  retryCdcTable: (mirrorId: number, schemaName: string, tableName: string) =>
    j(
      api.POST('/cdc/mirrors/{mirrorId}/tables/{schemaName}/{tableName}/retry', {
        params: { path: { mirrorId, schemaName, tableName } },
      }),
    ),
  excludeCdcTable: (mirrorId: number, schemaName: string, tableName: string) =>
    j(
      api.POST('/cdc/mirrors/{mirrorId}/tables/{schemaName}/{tableName}/exclude', {
        params: { path: { mirrorId, schemaName, tableName } },
      }),
    ),
  applyCdcTruncate: (mirrorId: number, schemaName: string, tableName: string) =>
    j(
      api.POST('/cdc/mirrors/{mirrorId}/tables/{schemaName}/{tableName}/apply-truncate', {
        params: { path: { mirrorId, schemaName, tableName } },
      }),
    ),
  listCdcMirrorEvents: (mirrorId: number, query: { limit?: number; cursor?: string } = {}) =>
    j(
      api.GET('/cdc/mirrors/{mirrorId}/events', {
        params: { path: { mirrorId }, query },
      }),
    ),
  repairCdcMirrorGuard: (mirrorId: number, body: S['CdcConfirm']) =>
    j(api.POST('/cdc/mirrors/{mirrorId}/guard/repair', { params: { path: { mirrorId } }, body })),
  releaseCdcMirrorTables: (body: S['CdcRelease']) => j(api.POST('/cdc/release', { body })),
  listCdcServers: () => j(api.GET('/cdc/servers')),
  planCdcCutover: (mirrorId: number) =>
    j(api.POST('/cdc/mirrors/{mirrorId}/cutover/plan', { params: { path: { mirrorId } } })),
  getCdcCutover: (mirrorId: number) =>
    j(api.GET('/cdc/mirrors/{mirrorId}/cutover', { params: { path: { mirrorId } } })),
  cutoverCdcMirror: (mirrorId: number, body: S['CdcCutoverRequest']) =>
    j(api.POST('/cdc/mirrors/{mirrorId}/cutover', { params: { path: { mirrorId } }, body })),
  finishCdcMirror: (mirrorId: number, body: S['CdcFinishRequest']) =>
    j(api.POST('/cdc/mirrors/{mirrorId}/finish', { params: { path: { mirrorId } }, body })),
  cancelCdcCutover: (mirrorId: number) =>
    j(api.POST('/cdc/mirrors/{mirrorId}/cutover/cancel', { params: { path: { mirrorId } } })),

  // --- databases
  listDatabases: () => j(api.GET('/databases')),
  getDatabase: (databaseName: string) =>
    j(api.GET('/databases/{databaseName}', { params: { path: { databaseName } } })),
  getDatabaseCreateOptions: () => j(api.GET('/database-create-options')),
  getTable: (databaseName: string, schemaName: string, tableName: string) =>
    j(
      api.GET('/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}', {
        params: { path: { databaseName, schemaName, tableName } },
      }),
    ),
  createServerGroup: (body: S['ServerGroupCreateRequest']) =>
    j(api.POST('/server-groups', { body })),
  deleteServerGroup: (serverGroupName: string) =>
    j(
      api.DELETE('/server-groups/{serverGroupName}', {
        params: { path: { serverGroupName } },
      }),
    ),
  createDatabase: (body: DatabaseCreateRequest) => j(api.POST('/databases', { body })),
  updateDatabase: (databaseName: string, body: DatabaseUpdateRequest) =>
    j(api.PATCH('/databases/{databaseName}', { params: { path: { databaseName } }, body })),
  listUnmanagedDatabases: () => j(api.GET('/unmanaged-databases')),
  getDatabaseAdoption: (databaseName: string) =>
    j(api.GET('/databases/{databaseName}/adoption', { params: { path: { databaseName } } })),
  adoptDatabase: (databaseName: string, body: AdoptDatabaseRequest) =>
    j(api.POST('/databases/{databaseName}/adopt', { params: { path: { databaseName } }, body })),
  dropDatabase: (databaseName: string) =>
    j(
      api.DELETE('/databases/{databaseName}', {
        params: { path: { databaseName }, query: { confirm: databaseName } },
      }),
    ),
  listTables: (databaseName: string, q: Page = {}) =>
    j(
      api.GET('/databases/{databaseName}/tables', {
        params: { path: { databaseName }, query: { limit: 500, ...q } },
      }),
    ),
  distributeTable: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    body: S['DistributeTableRequest'],
  ) =>
    j(
      api.PUT('/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/distribution', {
        params: { path: { databaseName, schemaName, tableName } },
        body,
      }),
    ),
  // --- the table lifecycle of contract 0.14.0 (increment 9.7)
  /** Turns a distributed or reference table back into a plain table; the options are query parameters. */
  undistributeTable: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    query: {
      cascadeViaForeignKeys?: boolean
      targetGroupId?: number
      mode?: S['TableChangeMode']
      dependentViews?: S['DependentViews']
    } = {},
  ) =>
    j(
      api.DELETE('/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/distribution', {
        params: { path: { databaseName, schemaName, tableName }, query },
      }),
    ),
  alterTableDistribution: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    body: S['AlterTableDistributionRequest'],
  ) =>
    j(
      api.PATCH('/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/distribution', {
        params: { path: { databaseName, schemaName, tableName } },
        body,
      }),
    ),
  /** The tables linked to a plain table by foreign keys, with the column each would get (distribute with related tables, contract 0.32.0). */
  listRelatedTables: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    distributionColumn?: string,
  ) =>
    j(
      api.GET('/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/related-tables', {
        params: {
          path: { databaseName, schemaName, tableName },
          query: distributionColumn ? { distributionColumn } : {},
        },
      }),
    ),
  /** One read-only report for a whole migration: the proposed keys, the blockers by table and object, what each fix gives up, the planned statements (issue 115). */
  assessDistribution: (databaseName: string, body: S['DistributionAssessmentRequest']) =>
    j(
      api.POST('/databases/{databaseName}/distribution/assessment', {
        params: { path: { databaseName } },
        body,
      }),
    ),
  /** What a change would do, without doing it (blockers, warnings, notes, the tables it touches, an estimate). */
  previewTableChange: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    body: S['TableChangeRequest'],
  ) =>
    j(
      api.POST(
        '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/distribution/preview',
        { params: { path: { databaseName, schemaName, tableName } }, body },
      ),
    ),
  listTablePartitions: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    q: Page = {},
  ) =>
    j(
      api.GET('/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/partitions', {
        params: { path: { databaseName, schemaName, tableName }, query: { limit: 200, ...q } },
      }),
    ),
  createTablePartition: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    body: S['CreateTablePartitionRequest'],
  ) =>
    j(
      api.POST('/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/partitions', {
        params: { path: { databaseName, schemaName, tableName } },
        body,
      }),
    ),
  attachTablePartition: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    body: S['AttachTablePartitionRequest'],
  ) =>
    j(
      api.POST(
        '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/partitions/attach',
        { params: { path: { databaseName, schemaName, tableName } }, body },
      ),
    ),
  detachTablePartition: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    partitionName: string,
  ) =>
    j(
      api.POST(
        '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/partitions/{partitionName}/detach',
        { params: { path: { databaseName, schemaName, tableName, partitionName } } },
      ),
    ),
  dropTablePartition: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    partitionName: string,
  ) =>
    j(
      api.DELETE(
        '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/partitions/{partitionName}',
        { params: { path: { databaseName, schemaName, tableName, partitionName } } },
      ),
    ),
  // --- analytics: approximate aggregates, storage format, time partitioning (contract 0.18.0)
  getApproximateAggregates: (databaseName: string) =>
    j(
      api.GET('/databases/{databaseName}/approximate-aggregates', {
        params: { path: { databaseName } },
      }),
    ),
  configureApproximateAggregates: (databaseName: string, body: S['ApproximateAggregatesRequest']) =>
    j(
      api.PUT('/databases/{databaseName}/approximate-aggregates', {
        params: { path: { databaseName } },
        body,
      }),
    ),
  // --- atomic visibility of distributed transactions (contract 0.51.0, phase 8, not released)
  getAtomicVisibility: (databaseName: string) =>
    j(
      api.GET('/databases/{databaseName}/atomic-visibility', {
        params: { path: { databaseName } },
      }),
    ),
  setAtomicVisibility: (databaseName: string, body: S['SetAtomicVisibilityRequest']) =>
    j(
      api.PUT('/databases/{databaseName}/atomic-visibility', {
        params: { path: { databaseName } },
        body,
      }),
    ),
  killAtomicVisibility: () => j(api.POST('/atomic-visibility/kill')),
  unkillAtomicVisibility: () => j(api.DELETE('/atomic-visibility/kill')),
  setTableStorage: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    body: S['TableStorageRequest'],
  ) =>
    storageTask(
      api.PUT('/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/storage', {
        params: { path: { databaseName, schemaName, tableName } },
        body,
      }),
    ),
  setPartitionStorage: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    partitionName: string,
    body: S['PartitionStorageRequest'],
  ) =>
    storageTask(
      api.PUT(
        '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/partitions/{partitionName}/storage',
        { params: { path: { databaseName, schemaName, tableName, partitionName } }, body },
      ),
    ),
  /** What a storage change of a table would do (`dryRun=true`): the blockers and notes, no task. */
  previewTableStorage: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    body: S['TableStorageRequest'],
  ) =>
    storagePreview(
      api.PUT('/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/storage', {
        params: { path: { databaseName, schemaName, tableName }, query: { dryRun: true } },
        body,
      }),
    ),
  previewPartitionStorage: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    partitionName: string,
    body: S['PartitionStorageRequest'],
  ) =>
    storagePreview(
      api.PUT(
        '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/partitions/{partitionName}/storage',
        {
          params: {
            path: { databaseName, schemaName, tableName, partitionName },
            query: { dryRun: true },
          },
          body,
        },
      ),
    ),
  getPartitionPolicy: (databaseName: string, schemaName: string, tableName: string) =>
    j(
      api.GET(
        '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/partition-policy',
        {
          params: { path: { databaseName, schemaName, tableName } },
        },
      ),
    ),
  putPartitionPolicy: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    body: S['PartitionPolicyRequest'],
  ) =>
    j(
      api.PUT(
        '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/partition-policy',
        {
          params: { path: { databaseName, schemaName, tableName } },
          body,
        },
      ),
    ),
  deletePartitionPolicy: (databaseName: string, schemaName: string, tableName: string) =>
    j(
      api.DELETE(
        '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/partition-policy',
        { params: { path: { databaseName, schemaName, tableName } } },
      ),
    ),
  /** `asOf` is for tests and dry replays: within five minutes of the time of the instance. The panel never sends it. */
  runPartitionPolicy: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    body: S['RunPartitionPolicyRequest'] = {},
  ) =>
    j(
      api.POST(
        '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/partition-policy/runs',
        { params: { path: { databaseName, schemaName, tableName } }, body },
      ),
    ),
  listPartitionPolicyRuns: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    q: Page & { state?: S['PartitionRunState'] } = {},
  ) =>
    j(
      api.GET(
        '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/partition-policy/runs',
        {
          params: {
            path: { databaseName, schemaName, tableName },
            query: { limit: 50, ...q },
          },
        },
      ),
    ),
  getPartitionPolicyRun: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    runId: number,
  ) =>
    j(
      api.GET(
        '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/partition-policy/runs/{runId}',
        { params: { path: { databaseName, schemaName, tableName, runId } } },
      ),
    ),
  /** A dry run: what a run would do now, with the stored policy or with the policy in the request. Nothing changes. */
  planPartitionPolicy: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    policy?: S['PartitionPolicyRequest'],
  ) =>
    j(
      api.POST(
        '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/partition-policy/plan',
        {
          params: { path: { databaseName, schemaName, tableName } },
          body: policy ? { policy } : {},
        },
      ),
    ),
  listColocationGroups: (databaseName: string) =>
    j(
      api.GET('/databases/{databaseName}/colocation-groups', {
        params: { path: { databaseName } },
      }),
    ),
  listBuckets: (
    databaseName: string,
    colocationId: number,
    q: Page & { shardGroupId?: number; serverId?: ServerId; state?: BucketState } = {},
  ) =>
    j(
      api.GET('/databases/{databaseName}/colocation-groups/{colocationId}/buckets', {
        params: { path: { databaseName, colocationId }, query: { limit: 500, ...q } },
      }),
    ),
  previewBucketSplit: (
    databaseName: string,
    colocationId: number,
    bucket: number,
    body: S['BucketSplitRequest'],
  ) =>
    j(
      api.POST(
        '/databases/{databaseName}/colocation-groups/{colocationId}/buckets/{bucket}/split-preview',
        {
          params: { path: { databaseName, colocationId, bucket } },
          body,
        },
      ),
    ),
  splitBucket: (
    databaseName: string,
    colocationId: number,
    bucket: number,
    body: S['BucketSplitRequest'],
  ) =>
    j(
      api.POST(
        '/databases/{databaseName}/colocation-groups/{colocationId}/buckets/{bucket}/split',
        {
          params: { path: { databaseName, colocationId, bucket } },
          body,
        },
      ),
    ),
  listSchemas: (
    databaseName: string,
    q: Page & { distributed?: boolean; shardGroupId?: number; state?: 'active' | 'moving' } = {},
  ) =>
    j(
      api.GET('/databases/{databaseName}/schemas', {
        params: { path: { databaseName }, query: { limit: 500, ...q } },
      }),
    ),
  getSchema: (databaseName: string, schemaName: string) =>
    j(
      api.GET('/databases/{databaseName}/schemas/{schemaName}', {
        params: { path: { databaseName, schemaName } },
      }),
    ),
  distributeSchema: (
    databaseName: string,
    schemaName: string,
    body: S['DistributeSchemaRequest'],
  ) =>
    j(
      api.PUT('/databases/{databaseName}/schemas/{schemaName}/distribution', {
        params: { path: { databaseName, schemaName } },
        body,
      }),
    ),
  undistributeSchema: (databaseName: string, schemaName: string, shardGroupId?: number) =>
    j(
      api.DELETE('/databases/{databaseName}/schemas/{schemaName}/distribution', {
        params: { path: { databaseName, schemaName }, query: { shardGroupId } },
      }),
    ),
  moveSchema: (databaseName: string, schemaName: string, body: S['MoveSchemaRequest']) =>
    j(
      api.POST('/databases/{databaseName}/schemas/{schemaName}/moves', {
        params: { path: { databaseName, schemaName } },
        body,
      }),
    ),
  getBucketDistribution: (databaseName: string, colocationId?: number) =>
    j(
      api.GET('/databases/{databaseName}/bucket-distribution', {
        params: { path: { databaseName }, query: { colocationId } },
      }),
    ),

  // --- replication and rebalance
  getReplicationTopology: () => j(api.GET('/replication/topology')),
  restorePreferredPrimaries: (
    request: Omit<S['RestorePreferredPrimariesRequest'], 'dryRun'> = {},
  ) =>
    startedTask(j(api.POST('/replication/restore-preferred-primaries', { body: { ...request } }))),
  /** The plan of a restore (a dry run: 200 `FailoverPlan`, nothing is changed). */
  previewRestore: (request: Omit<S['RestorePreferredPrimariesRequest'], 'dryRun'> = {}) =>
    plan(
      j(
        api.POST('/replication/restore-preferred-primaries', {
          body: { ...request, dryRun: true },
        }),
      ),
    ),
  getRebalanceStatus: () => j(api.GET('/rebalance')),
  startRebalance: (body: S['RebalanceOptions']) => j(api.POST('/rebalance', { body })),
  previewRebalancePlan: (body: S['RebalancePlanRequest']) =>
    j(api.POST('/rebalance/plan', { body })),
  stopRebalance: () => j(api.POST('/rebalance/stop')),
  listRebalanceReports: (q: Page = {}) =>
    j(api.GET('/rebalance/reports', { params: { query: q } })),
  getRebalanceReport: (reportId: number) =>
    j(api.GET('/rebalance/reports/{reportId}', { params: { path: { reportId } } })),

  // --- failover (0.10.0)
  /** The plan of a failover (200, nothing changes): the request says `dryRun`. */
  previewFailover: (serverId: ServerId, body: Omit<S['FailoverRequest'], 'dryRun'>) =>
    plan(
      j(
        api.POST('/servers/{serverId}/failover', {
          params: { path: { serverId } },
          body: { ...body, dryRun: true },
        }),
      ),
    ),
  getFailoverStatus: async () => {
    const status = await j(api.GET('/failover'))
    // The contract says arrays; the server sent null for the groups once a restore had finished (0.4.0, C05).
    return {
      ...status,
      groups: status.groups ?? [],
      needsDecision: status.needsDecision ?? [],
    }
  },
  listFailoverReports: (q: Page = {}) => j(api.GET('/failover/reports', { params: { query: q } })),
  getFailoverReport: (reportId: number) =>
    j(api.GET('/failover/reports/{reportId}', { params: { path: { reportId } } })),
  resetAutoFailoverCounter: () => j(api.POST('/settings/cluster/auto-failover/reset')),
  abandonMapGroupBootstrap: (reason: string, lostServerId?: string) =>
    j(
      api.POST('/failover/map/abandon', {
        body: lostServerId ? { reason, lostServerId } : { reason },
      }),
    ),

  // --- tasks
  listTasks: (q: Page & { state?: TaskState; kind?: TaskKind } = {}) =>
    j(api.GET('/tasks', { params: { query: q } })),
  getTask: (taskId: number) => j(api.GET('/tasks/{taskId}', { params: { path: { taskId } } })),
  resumeTask: (taskId: number) =>
    j(api.POST('/tasks/{taskId}/resume', { params: { path: { taskId } } })),
  cancelTask: (taskId: number) =>
    j(api.POST('/tasks/{taskId}/cancel', { params: { path: { taskId } } })),

  // --- security
  listClusterRoles: () => j(api.GET('/cluster-roles')),
  listRoles: (q: Page & { search?: string; canLogin?: boolean } = {}) =>
    j(api.GET('/roles', { params: { query: q } })),
  createRole: (body: RoleCreateRequest) => j(api.POST('/roles', { body })),
  updateRole: (roleName: string, body: RoleUpdateRequest) =>
    j(api.PATCH('/roles/{roleName}', { params: { path: { roleName } }, body })),
  deleteRole: (roleName: string) =>
    j(api.DELETE('/roles/{roleName}', { params: { path: { roleName } } })),
  setRoleMemberships: (roleName: string, memberOf: string[]) =>
    j(
      api.PUT('/roles/{roleName}/memberships', {
        params: { path: { roleName } },
        body: { memberOf },
      }),
    ),
  setRoleClusterRoles: (roleName: string, clusterRoles: ClusterRoleName[]) =>
    j(
      api.PUT('/roles/{roleName}/cluster-roles', {
        params: { path: { roleName } },
        body: { clusterRoles },
      }),
    ),
  listGrants: (q: Page & { grantee?: string; database?: string } = {}) =>
    j(api.GET('/grants', { params: { query: { limit: 500, ...q } } })),
  createGrant: (body: GrantRequest) => j(api.POST('/grants', { body })),
  revokeGrants: (body: GrantRequest) => j(api.POST('/grants/revocations', { body })),
  applyGrantTemplate: (body: S['GrantTemplateRequest']) =>
    j(api.POST('/grants/template-applications', { body })),
  getNetworkAccess: () => j(api.GET('/settings/network-access')),
  // --- escrow of the certificate authority key (0.26.0)
  getCaEscrow: () => j(api.GET('/certificate-authority/escrow')),
  setCaEscrow: (enabled: boolean) =>
    j(api.PUT('/certificate-authority/escrow', { body: { enabled } })),
  rotateCaEscrow: () => j(api.POST('/certificate-authority/escrow/rotations')),
  /** Replaces the rules: 202 + task (the answer of the real change). */
  replaceNetworkAccess: async (body: Omit<NetworkAccess, 'applyStatus'>): Promise<Task> =>
    (await j(api.PUT('/settings/network-access', { body }))) as Task,
  /**
   * The same request as a dry run (contract 0.6.0): validation, the revision check (409) and the lock-out
   * rule (422) as for a real change, but nothing is changed, no task is made and nothing is audited.
   * A change that would be refused is answered with a problem; the 200 answer is always `valid: true`.
   */
  checkNetworkAccess: async (
    body: Omit<NetworkAccess, 'applyStatus'>,
  ): Promise<S['NetworkAccessCheck']> =>
    (await j(
      api.PUT('/settings/network-access', { body, params: { query: { dryRun: true } } }),
    )) as S['NetworkAccessCheck'],
  listAuditEvents: (
    q: Page & { actor?: string; action?: AuditAction; outcome?: S['AuditOutcome'] } = {},
  ) => j(api.GET('/audit', { params: { query: q } })),

  // --- settings
  getClusterSettings: () => j(api.GET('/settings/cluster')),
  reopenDatabase: (databaseName: string) =>
    j(api.POST('/databases/{databaseName}/reopen', { params: { path: { databaseName } } })),
  cloneDatabase: (databaseName: string, body: S['CloneDatabaseRequest']) =>
    j(api.POST('/databases/{databaseName}/clone', { params: { path: { databaseName } }, body })),
  getDatabaseClonePlan: (
    databaseName: string,
    query: {
      mode?: 'data' | 'structure'
      from?: string
      strategy?: 'auto' | 'fileCopy' | 'walLog'
      for?: 'clone' | 'snapshot'
    } = {},
  ) =>
    j(
      api.GET('/databases/{databaseName}/clone-plan', {
        params: { path: { databaseName }, query },
      }),
    ) as Promise<S['ClonePlan']>,
  listDatabaseSnapshots: (databaseName: string) =>
    j(
      api.GET('/databases/{databaseName}/snapshots', { params: { path: { databaseName } } }),
    ) as Promise<S['DatabaseSnapshotList']>,
  listOrphanDatabaseSnapshots: () =>
    j(api.GET('/orphan-snapshots')) as Promise<S['OrphanSnapshotList']>,
  getDatabaseSnapshot: (databaseName: string, snapshotId: number) =>
    j(
      api.GET('/databases/{databaseName}/snapshots/{snapshotId}', {
        params: { path: { databaseName, snapshotId } },
      }),
    ) as Promise<S['DatabaseSnapshot']>,
  createDatabaseSnapshot: (databaseName: string, body: S['DatabaseSnapshotRequest']) =>
    j(
      api.POST('/databases/{databaseName}/snapshots', { params: { path: { databaseName } }, body }),
    ),
  updateDatabaseSnapshot: (
    databaseName: string,
    snapshotId: number,
    body: S['DatabaseSnapshotUpdate'],
  ) =>
    j(
      api.PATCH('/databases/{databaseName}/snapshots/{snapshotId}', {
        params: { path: { databaseName, snapshotId } },
        body,
      }),
    ) as Promise<S['DatabaseSnapshot']>,
  deleteDatabaseSnapshot: (databaseName: string, snapshotId: number, confirm: string) =>
    j(
      api.DELETE('/databases/{databaseName}/snapshots/{snapshotId}', {
        params: { path: { databaseName, snapshotId }, query: { confirm } },
      }),
    ),
  listTableSnapshots: (databaseName: string, schemaName: string, tableName: string) =>
    j(
      api.GET('/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/snapshots', {
        params: { path: { databaseName, schemaName, tableName } },
      }),
    ),
  getTableSnapshotPlan: (databaseName: string, schemaName: string, tableName: string) =>
    j(
      api.GET('/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/snapshots/plan', {
        params: { path: { databaseName, schemaName, tableName } },
      }),
    ),
  createTableSnapshot: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    body: S['TableSnapshotRequest'],
  ) =>
    j(
      api.POST('/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/snapshots', {
        params: { path: { databaseName, schemaName, tableName } },
        body,
      }),
    ),
  getTableSnapshot: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    snapshotId: number,
  ) =>
    j(
      api.GET(
        '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/snapshots/{snapshotId}',
        { params: { path: { databaseName, schemaName, tableName, snapshotId } } },
      ),
    ),
  updateTableSnapshot: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    snapshotId: number,
    body: S['TableSnapshotUpdate'],
  ) =>
    j(
      api.PATCH(
        '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/snapshots/{snapshotId}',
        { params: { path: { databaseName, schemaName, tableName, snapshotId } }, body },
      ),
    ),
  deleteTableSnapshot: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    snapshotId: number,
    confirm: string,
  ) =>
    j(
      api.DELETE(
        '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/snapshots/{snapshotId}',
        {
          params: {
            path: { databaseName, schemaName, tableName, snapshotId },
            query: { confirm },
          },
        },
      ),
    ),
  getTableSnapshotGoBackPlan: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    snapshotId: number,
    keepBefore = true,
  ) =>
    j(
      api.GET(
        '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/snapshots/{snapshotId}/go-back-plan',
        {
          params: {
            path: { databaseName, schemaName, tableName, snapshotId },
            query: { keepBefore },
          },
        },
      ),
    ),
  revertTableToSnapshot: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    snapshotId: number,
    body: S['TableGoBackRequest'],
  ) =>
    j(
      api.POST(
        '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/snapshots/{snapshotId}/go-back',
        { params: { path: { databaseName, schemaName, tableName, snapshotId } }, body },
      ),
    ),
  cloneDatabaseFromSnapshot: (
    databaseName: string,
    snapshotId: number,
    body: S['CloneFromSnapshotRequest'],
  ) =>
    j(
      api.POST('/databases/{databaseName}/snapshots/{snapshotId}/clone', {
        params: { path: { databaseName, snapshotId } },
        body,
      }),
    ),
  getDatabaseSnapshotGoBackPlan: (databaseName: string, snapshotId: number) =>
    j(
      api.GET('/databases/{databaseName}/snapshots/{snapshotId}/go-back-plan', {
        params: { path: { databaseName, snapshotId } },
      }),
    ) as Promise<S['GoBackPlan']>,
  revertDatabaseToSnapshot: (databaseName: string, snapshotId: number, body: S['GoBackRequest']) =>
    j(
      api.POST('/databases/{databaseName}/snapshots/{snapshotId}/go-back', {
        params: { path: { databaseName, snapshotId } },
        body,
      }),
    ),
  getCloneSnapshotSettings: () =>
    j(api.GET('/settings/clone-snapshot')) as Promise<S['CloneSnapshotSettings']>,
  updateCloneSnapshotSettings: (body: S['CloneSnapshotSettingsUpdate']) =>
    j(api.PUT('/settings/clone-snapshot', { body })) as Promise<S['CloneSnapshotSettings']>,
  updateClusterSettings: (body: ClusterSettingsUpdateRequest) =>
    j(api.PATCH('/settings/cluster', { body })) as Promise<S['ClusterSettings']>,
  /**
   * 0.9.0: the same update, asking for the task it starts (`Prefer: respond-async`). The answer is the task (202)
   * when the update started one, the settings (200) when it did not.
   */
  updateClusterSettingsAsync: async (
    body: ClusterSettingsUpdateRequest,
  ): Promise<{ task: S['Task'] | null; settings: S['ClusterSettings'] | null }> => {
    const r = (await j(
      api.PATCH('/settings/cluster', { body, headers: { Prefer: 'respond-async' } }),
    )) as S['Task'] | S['ClusterSettings']
    return 'kind' in r && 'progress' in r
      ? { task: r, settings: null }
      : { task: null, settings: r as S['ClusterSettings'] }
  },

  // --- ledger
  listLedgerStatus: () => j(api.GET('/ledger/status')),
  getLedgerStatus: (databaseName: string) =>
    j(api.GET('/databases/{databaseName}/ledger', { params: { path: { databaseName } } })),
  listLedgerBlocks: (databaseName: string, q: Page & { shardGroupId?: number } = {}) =>
    j(
      api.GET('/databases/{databaseName}/ledger/blocks', {
        params: { path: { databaseName }, query: q },
      }),
    ),
  /** Digest page; every chain also carries `rawDocument`, the document's exact text (see ledger-proof.ts). */
  listLedgerDigests: async (
    databaseName: string,
    q: Page = {},
  ): Promise<{ items: RawDigest[]; nextCursor: string | null }> => {
    const text = await j(
      api.GET('/databases/{databaseName}/ledger/digests', {
        params: { path: { databaseName }, query: q },
        parseAs: 'text',
      }),
    )
    const page = JSON.parse(text) as { items: S['LedgerDigest'][]; nextCursor: string | null }
    withRawDocuments(page, text)
    return page as { items: RawDigest[]; nextCursor: string | null }
  },
  generateLedgerDigest: async (databaseName: string): Promise<RawDigest> => {
    const text = await j(
      api.POST('/databases/{databaseName}/ledger/digests', {
        params: { path: { databaseName } },
        parseAs: 'text',
      }),
    )
    const digest = JSON.parse(text) as S['LedgerDigest']
    withRawDocuments(digest, text)
    return digest as RawDigest
  },
  listLedgerVerifications: (databaseName: string, q: Page = {}) =>
    j(
      api.GET('/databases/{databaseName}/ledger/verifications', {
        params: { path: { databaseName }, query: q },
      }),
    ),
  startLedgerVerification: (databaseName: string, body: S['LedgerVerifyRequest']) =>
    j(
      api.POST('/databases/{databaseName}/ledger/verifications', {
        params: { path: { databaseName } },
        body,
      }),
    ),
  getLedgerVerification: (databaseName: string, verificationId: number) =>
    j(
      api.GET('/databases/{databaseName}/ledger/verifications/{verificationId}', {
        params: { path: { databaseName, verificationId } },
      }),
    ),
  /** The proof as the server sent it: `raw` is what is saved for `kingres-verify`, unchanged. */
  createInclusionProof: async (
    databaseName: string,
    body: S['InclusionProofRequest'],
  ): Promise<RawProof> =>
    parseProof(
      await j(
        api.POST('/databases/{databaseName}/ledger/inclusion-proofs', {
          params: { path: { databaseName } },
          body,
          parseAs: 'text',
        }),
      ),
    ),

  // --- ledger of phase 7 (0.11.0): settings, signing, publication, anchoring, aggregates, bundles, client keys
  getLedgerSettings: () => j(api.GET('/ledger/settings')),
  updateLedgerSettings: (body: S['LedgerSettingsUpdate']) =>
    j(api.PUT('/ledger/settings', { body })),
  getLedgerSigning: () => j(api.GET('/ledger/signing')),
  /** 202 + task `ledger.key.create` (the first key) or `ledger.key.rotate`. */
  createLedgerSigningKey: async (body: S['CreateLedgerSigningKeyRequest'] = {}): Promise<Task> =>
    (await j(api.POST('/ledger/signing/keys', { body }))) as Task,
  /** 202 + task `ledger.key.retire`. */
  retireLedgerSigningKey: async (fingerprint: string): Promise<Task> =>
    (await j(
      api.POST('/ledger/signing/keys/{fingerprint}/retire', {
        params: { path: { fingerprint } },
        body: {},
      }),
    )) as Task,
  /** 202 + task `ledger.key.revoke`. */
  revokeLedgerSigningKey: async (
    fingerprint: string,
    body: S['RevokeLedgerSigningKeyRequest'],
  ): Promise<Task> =>
    (await j(
      api.POST('/ledger/signing/keys/{fingerprint}/revoke', {
        params: { path: { fingerprint } },
        body,
      }),
    )) as Task,
  /** The trust file exactly as the server sent it (the bytes are saved unchanged; it is a download, not something to edit). */
  getLedgerTrustFile: (
    opts: { witnessPolicy?: boolean; notaryPolicy?: boolean } = {},
  ): Promise<string> =>
    j(
      api.GET('/ledger/signing/trust-file', {
        params: {
          query: {
            ...(opts.witnessPolicy ? { witnessPolicy: true } : {}),
            ...(opts.notaryPolicy ? { notaryPolicy: true } : {}),
          },
        },
        parseAs: 'text',
      }),
    ) as Promise<string>,
  getLedgerPublication: () => j(api.GET('/ledger/publication')),
  // --- the check anchors and the audit of the publication (0.36.0, phase 18)
  getLedgerPublicationAudit: () => j(api.GET('/ledger/publication/audit')),
  updateLedgerPublicationAudit: (body: S['LedgerPublicationAuditUpdate']) =>
    j(api.PATCH('/ledger/publication/audit', { body })),
  runLedgerPublicationAudit: () => j(api.POST('/ledger/publication/audit/runs', { body: {} })),
  acknowledgeLedgerPublicationAlteration: (
    databaseName: string,
    body: S['LedgerPublicationAcknowledge'],
  ) =>
    j(
      api.POST('/databases/{databaseName}/ledger/publication/audit/acknowledge', {
        params: { path: { databaseName } },
        body,
      }),
    ),
  listLedgerCheckReports: (
    databaseName: string,
    q: Page & { kind?: 'anchors' | 'publication'; taskId?: number } = {},
  ) =>
    j(
      api.GET('/databases/{databaseName}/ledger/check-reports', {
        params: { path: { databaseName }, query: q },
      }),
    ),
  getLedgerCheckReport: (databaseName: string, reportId: number) =>
    j(
      api.GET('/databases/{databaseName}/ledger/check-reports/{reportId}', {
        params: { path: { databaseName, reportId } },
      }),
    ),
  listLedgerAnchorTargets: () => j(api.GET('/ledger/anchor-targets')),
  createLedgerAnchorTarget: (body: S['LedgerAnchorTargetCreate']) =>
    j(api.POST('/ledger/anchor-targets', { body })),
  getLedgerAnchorTarget: (targetId: number) =>
    j(api.GET('/ledger/anchor-targets/{targetId}', { params: { path: { targetId } } })),
  updateLedgerAnchorTarget: (targetId: number, body: S['LedgerAnchorTargetUpdate']) =>
    j(api.PATCH('/ledger/anchor-targets/{targetId}', { params: { path: { targetId } }, body })),
  deleteLedgerAnchorTarget: (targetId: number) =>
    j(api.DELETE('/ledger/anchor-targets/{targetId}', { params: { path: { targetId } } })),
  testLedgerAnchorTarget: (targetId: number) =>
    j(
      api.POST('/ledger/anchor-targets/{targetId}/test', {
        params: { path: { targetId } },
        body: {},
      }),
    ),
  /** 0.51.0: the witnesses, the settings of their policy and the summary. */
  listLedgerWitnesses: () => j(api.GET('/ledger/witnesses')),
  addLedgerWitness: (body: S['LedgerWitnessCreate']) => j(api.POST('/ledger/witnesses', { body })),
  updateLedgerWitness: (witnessId: number, body: S['LedgerWitnessUpdate']) =>
    j(api.PATCH('/ledger/witnesses/{witnessId}', { params: { path: { witnessId } }, body })),
  removeLedgerWitness: (witnessId: number) =>
    j(api.DELETE('/ledger/witnesses/{witnessId}', { params: { path: { witnessId } } })),
  updateLedgerWitnessSettings: (body: S['LedgerWitnessSettingsUpdate']) =>
    j(api.PUT('/ledger/witness-settings', { body })),
  getLedgerWitnessPolicy: () => j(api.GET('/ledger/witness-policy')),
  getLedgerNotary: () => j(api.GET('/ledger/notary')),
  updateLedgerNotarySettings: (body: S['LedgerNotarySettingsUpdate']) =>
    j(api.PUT('/ledger/notary-settings', { body })),
  /** 0.51.0: the origins of the next epoch of the aggregate log of a database, and whether a start froze it. */
  getLedgerAggregateEpoch: (databaseName: string) =>
    j(
      api.GET('/databases/{databaseName}/ledger/aggregate-epoch', {
        params: { path: { databaseName } },
      }),
    ),
  /** 0.51.0: ends the aggregate log and begins the next epoch (200 with the epoch and the witnesses that recorded the closing statement; not a task). */
  startLedgerAggregateEpoch: (databaseName: string, body: S['LedgerAggregateEpochRequest']) =>
    j(
      api.POST('/databases/{databaseName}/ledger/aggregate-epoch', {
        params: { path: { databaseName } },
        body,
      }),
    ),
  abandonLedgerAggregateEpochStart: (
    databaseName: string,
    body: S['LedgerAggregateEpochAbandonRequest'],
  ) =>
    j(
      api.POST('/databases/{databaseName}/ledger/aggregate-epoch/abandon', {
        params: { path: { databaseName } },
        body,
      }),
    ),
  resendLedgerAggregateEpochClosing: (databaseName: string) =>
    j(
      api.POST('/databases/{databaseName}/ledger/aggregate-epoch/resend', {
        params: { path: { databaseName } },
        body: {} as never,
      }),
    ),
  getLedgerAggregate: (databaseName: string, size?: number) =>
    j(
      api.GET('/databases/{databaseName}/ledger/aggregate', {
        params: { path: { databaseName }, query: size === undefined ? {} : { size } },
      }),
    ),
  listLedgerAggregates: (databaseName: string, q: Page = {}) =>
    j(
      api.GET('/databases/{databaseName}/ledger/aggregates', {
        params: { path: { databaseName }, query: q },
      }),
    ),
  listLedgerAnchors: (
    databaseName: string,
    q: Page & { targetId?: number; state?: S['LedgerAnchorState'] } = {},
  ) =>
    j(
      api.GET('/databases/{databaseName}/ledger/anchors', {
        params: { path: { databaseName }, query: q },
      }),
    ),
  /** 201 with the records that were created (no task). */
  anchorLedgerNow: (databaseName: string) =>
    j(
      api.POST('/databases/{databaseName}/ledger/anchors', {
        params: { path: { databaseName } },
        body: {},
      }),
    ),
  retryLedgerAnchor: (databaseName: string, anchorId: number) =>
    j(
      api.POST('/databases/{databaseName}/ledger/anchors/{anchorId}/retry', {
        params: { path: { databaseName, anchorId } },
        body: {},
      }),
    ),
  downloadLedgerAnchor: (databaseName: string, anchorId: number, format: 'json' | 'ots' | 'tsr') =>
    j(
      api.GET('/databases/{databaseName}/ledger/anchors/{anchorId}/evidence', {
        params: { path: { databaseName, anchorId }, query: { format } },
        parseAs: 'blob',
      }),
    ) as Promise<Blob>,
  /** 202 + task `ledger.bundle.create`. */
  createLedgerBundle: async (databaseName: string, body: S['LedgerBundleRequest']): Promise<Task> =>
    (await j(
      api.POST('/databases/{databaseName}/ledger/bundles', {
        params: { path: { databaseName } },
        body,
      }),
    )) as Task,
  getLedgerBundle: (databaseName: string, bundleId: number) =>
    j(
      api.GET('/databases/{databaseName}/ledger/bundles/{bundleId}', {
        params: { path: { databaseName, bundleId } },
        parseAs: 'blob',
      }),
    ) as Promise<Blob>,
  listLedgerClientKeys: (databaseName: string) =>
    j(
      api.GET('/databases/{databaseName}/ledger/client-keys', {
        params: { path: { databaseName } },
      }),
    ),
  registerLedgerClientKey: (databaseName: string, body: S['RegisterLedgerClientKeyRequest']) =>
    j(
      api.POST('/databases/{databaseName}/ledger/client-keys', {
        params: { path: { databaseName } },
        body,
      }),
    ),
  revokeLedgerClientKey: (databaseName: string, keyId: string, reason: string) =>
    j(
      api.POST('/databases/{databaseName}/ledger/client-keys/{keyId}/revoke', {
        params: { path: { databaseName, keyId } },
        body: { reason },
      }),
    ),
  setTableSignaturePolicy: (databaseName: string, schemaName: string, tableName: string) =>
    j(
      api.PUT(
        '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/ledger/signature-policy',
        {
          params: { path: { databaseName, schemaName, tableName } },
          body: { policy: 'required' },
        },
      ),
    ),
  /** 202 + task `ledger.upgrade`. */
  upgradeLedgerExtension: async (databaseName: string): Promise<Task> =>
    (await j(
      api.POST('/databases/{databaseName}/ledger/upgrade', {
        params: { path: { databaseName } },
        body: {},
      }),
    )) as Task,
  /** 202 + task `ledger.epoch.start`. */
  acknowledgeLedgerDivergence: async (
    databaseName: string,
    shardGroupId: number,
    body: S['AcknowledgeLedgerDivergenceRequest'],
  ): Promise<Task> =>
    (await j(
      api.POST('/databases/{databaseName}/ledger/chains/{shardGroupId}/acknowledge', {
        params: { path: { databaseName, shardGroupId } },
        body,
      }),
    )) as Task,

  // --- configuration (0.8.0)
  listConfigParameters: (
    q: Page & {
      q?: string
      category?: string
      changed?: boolean
      differing?: boolean
      pendingRestart?: boolean
      state?: ConfigServerState
      kind?: ConfigParameterKind
    } = {},
  ) => j(api.GET('/config/parameters', { params: { query: q } })),
  getConfigParameter: (name: string) =>
    j(api.GET('/config/parameters/{name}', { params: { path: { name } } })),
  /** A question, not a request: answers 200 also when the change would be refused (`valid: false`). */
  previewConfigChange: (body: ConfigChangeRequest) =>
    j(api.POST('/config/changes/preview', { body })),
  /** 202 + task `config.apply`. */
  applyConfigChange: async (body: ConfigChangeRequest): Promise<Task> =>
    (await j(api.POST('/config/changes', { body }))) as Task,
  listConfigChanges: (q: Page & { name?: string; level?: ConfigLevel; scopeId?: string } = {}) =>
    j(api.GET('/config/changes', { params: { query: q } })),
  /** 202 + task `config.apply`: a new change that puts the earlier value back. */
  revertConfigChange: async (changeId: number): Promise<Task> =>
    (await j(
      api.POST('/config/changes/{changeId}/revert', { params: { path: { changeId } } }),
    )) as Task,
  listConfigServers: () => j(api.GET('/config/servers')),
  /** Read-only: whether a change is effective on every server it concerns (issue 117). Exactly one of the three selectors. */
  getConfigReadiness: (q: {
    changeId?: number
    revision?: number
    taskId?: number
    serverIds?: string
    database?: string
  }) => j(api.GET('/config/readiness', { params: { query: q } })),
  /** Read-only (issue 118): service, redundancy and observations of each group of a failover, apart. */
  getFailoverRecoveryReport: (reportId: number) =>
    j(api.GET('/failover/reports/{reportId}/recovery', { params: { path: { reportId } } })),
  /** Read-only (issue 118): the drill report of a restore. */
  getRestoreDrill: (restoreId: number) =>
    j(api.GET('/backup/restores/{restoreId}/drill', { params: { path: { restoreId } } })),
  /** Adds one external observation to a failover report or a restore (role operations). */
  recordRecoveryObservation: (body: RecoveryObservationRequest) =>
    j(api.POST('/recovery/observations', { body })),
  getConfigSummary: () => j(api.GET('/config/summary')),
  getClusterTime: () => j(api.GET('/config/time')),
  listTimeZones: () => j(api.GET('/config/time-zones')),
  /** 202 + task `config.restart`. */
  restartPendingInstances: async (body: RestartPendingRequest): Promise<Task> =>
    (await j(api.POST('/config/restarts', { body }))) as Task,

  // --- extension management (0.35.0, phase 15)
  listExtensionCatalog: () => j(api.GET('/extensions')),
  getExtensionCatalogEntry: (extensionName: string) =>
    j(api.GET('/extensions/{extensionName}', { params: { path: { extensionName } } })),
  getExtensionPackages: () => j(api.GET('/extensions/packages')),
  getServerPackages: () => j(api.GET('/servers/packages')),
  // --- the stored LDAP bind password (0.40.0). The password is in setLdapBindSecret only and is never returned.
  listLdapBindSecrets: () => j(api.GET('/settings/ldap-bind-secrets')),
  getLdapBindSecretStatus: (secretId: string) =>
    j(api.GET('/settings/ldap-bind-secrets/{secretId}', { params: { path: { secretId } } })),
  setLdapBindSecret: async (
    secretId: string,
    body: S['LdapBindSecretWriteRequest'],
  ): Promise<Task> =>
    (await j(
      api.PUT('/settings/ldap-bind-secrets/{secretId}', { params: { path: { secretId } }, body }),
    )) as Task,
  activateLdapBindSecret: async (secretId: string, generation: number): Promise<Task> =>
    (await j(
      api.POST('/settings/ldap-bind-secrets/{secretId}/activation', {
        params: { path: { secretId } },
        body: { generation },
      }),
    )) as Task,
  deleteLdapBindSecret: async (secretId: string): Promise<Task> =>
    (await j(
      api.DELETE('/settings/ldap-bind-secrets/{secretId}', { params: { path: { secretId } } }),
    )) as Task,
  confirmLdapBindPasswordChanged: (secretId: string, serverId?: string) =>
    j(
      api.POST('/settings/ldap-bind-secrets/{secretId}/directory-confirmation', {
        params: { path: { secretId } },
        body: serverId ? { serverId } : {},
      }),
    ),
  // --- the shared credential store (0.43.0). Metadata only: no operation returns or accepts a secret.
  listSecrets: () => j(api.GET('/secrets')),
  getSecret: (secretId: string) =>
    j(api.GET('/secrets/{secretId}', { params: { path: { secretId } } })),
  discardStagedSecret: (secretId: string, generation?: number) =>
    j(
      api.DELETE('/secrets/{secretId}/staged', {
        params: { path: { secretId }, query: generation ? { generation } : {} },
      }),
    ),
  confirmSecretRotated: (secretId: string, serverId?: string) =>
    j(
      api.POST('/secrets/{secretId}/rotation-confirmation', {
        params: { path: { secretId } },
        body: serverId ? { serverId } : {},
      }),
    ),
  rekeyServerStore: async (serverId: string): Promise<Task> =>
    (await j(
      api.POST('/servers/{serverId}/secret-store/rekey', { params: { path: { serverId } } }),
    )) as Task,
  listDatabaseExtensions: (databaseName: string) =>
    j(api.GET('/databases/{databaseName}/extensions', { params: { path: { databaseName } } })),
  getDatabaseExtensionCatalogue: (databaseName: string) =>
    j(
      api.GET('/databases/{databaseName}/extensions/catalogue', {
        params: { path: { databaseName } },
      }),
    ),
  getDatabaseFeatureSet: (databaseName: string) =>
    j(api.GET('/databases/{databaseName}/features', { params: { path: { databaseName } } })),
  /** Read-only (a POST because it carries a body): what turning the extension on or off would do now. */
  planDatabaseExtensionSwitch: (
    databaseName: string,
    extensionName: string,
    body: S['ExtensionSwitchPlanRequest'],
  ) =>
    j(
      api.POST('/databases/{databaseName}/extensions/{extensionName}/switch-plan', {
        params: { path: { databaseName, extensionName } },
        body,
      }),
    ),
  installDatabaseExtension: async (
    databaseName: string,
    body: S['InstallExtensionRequest'],
  ): Promise<Task> =>
    (await j(
      api.POST('/databases/{databaseName}/extensions', {
        params: { path: { databaseName } },
        body,
      }),
    )) as Task,
  updateDatabaseExtension: async (
    databaseName: string,
    extensionName: string,
    body: S['UpdateExtensionRequest'],
  ): Promise<Task> =>
    (await j(
      api.PUT('/databases/{databaseName}/extensions/{extensionName}', {
        params: { path: { databaseName, extensionName } },
        body,
      }),
    )) as Task,
  /** Without `dryRun` the answer is the task; the dependents list comes from `planDatabaseExtensionRemoval`. */
  removeDatabaseExtension: async (databaseName: string, extensionName: string): Promise<Task> =>
    (await j(
      api.DELETE('/databases/{databaseName}/extensions/{extensionName}', {
        params: { path: { databaseName, extensionName } },
      }),
    )) as Task,
  /** The dependents of an extension (`dryRun=true`): 200 with the list, nothing is started. */
  planDatabaseExtensionRemoval: async (
    databaseName: string,
    extensionName: string,
  ): Promise<S['ExtensionRemovalPlan']> =>
    (await j(
      api.DELETE('/databases/{databaseName}/extensions/{extensionName}', {
        params: { path: { databaseName, extensionName }, query: { dryRun: true } },
      }),
    )) as S['ExtensionRemovalPlan'],
  getPreloadLibraries: () => j(api.GET('/cluster/preload')),
  setPreloadLibraries: async (body: S['PreloadUpdateRequest']): Promise<Task> =>
    (await j(api.PUT('/cluster/preload', { body }))) as Task,
  /** Read-only: what a new list of extra libraries would do (direction, blockers, restart order). */
  planPreloadLibraries: (body: S['PreloadCheckRequest']) =>
    j(api.POST('/cluster/preload/plan', { body })),
  checkPreloadLibraries: async (body: S['PreloadCheckRequest']): Promise<Task> =>
    (await j(api.POST('/cluster/preload/check', { body }))) as Task,

  // --- Warm-up (0.41.0, phase 20): off until an administrator switches it on; a part that is off answers 409 warmup_disabled
  getWarmup: () => j(api.GET('/warmup')),
  getWarmupSettings: () => j(api.GET('/warmup/settings')),
  updateWarmupSettings: (body: S['WarmupSettingsUpdate']) =>
    j(api.PATCH('/warmup/settings', { body })),
  pauseAllWarming: (body: S['PauseAllWarmingRequest']) =>
    j(api.POST('/warmup/pause-all', { body })),
  setServerWarmupSettings: (serverId: string, body: S['ServerWarmupSettingsRequest']) =>
    j(api.PUT('/warmup/servers/{serverId}/settings', { params: { path: { serverId } }, body })),
  getWarmupReport: () => j(api.GET('/warmup/report')),
  refreshWarmupReport: (body: S['WarmupReportRequest'] = {}) =>
    j(api.POST('/warmup/report', { body })),
  listWarmupDatabases: (q: Page = {}) => j(api.GET('/warmup/databases', { params: { query: q } })),
  /** 200 for `enabled: false`, 202 + task `warmup.install` for `true`. */
  setWarmupDatabase: (databaseName: string, body: S['WarmupDatabaseRequest']) =>
    j(api.PUT('/warmup/databases/{databaseName}', { params: { path: { databaseName } }, body })),
  listWarmTables: (
    q: Page & {
      database?: string
      state?: S['WarmInstanceStateName']
      binding?: S['WarmBindingState']
    } = {},
  ) => j(api.GET('/warmup/tables', { params: { query: q } })),
  getWarmPolicy: (databaseName: string, schemaName: string, tableName: string) =>
    j(
      api.GET('/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/warm-policy', {
        params: { path: { databaseName, schemaName, tableName } },
      }),
    ),
  putWarmPolicy: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    body: S['WarmPolicyRequest'],
  ) =>
    j(
      api.PUT('/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/warm-policy', {
        params: { path: { databaseName, schemaName, tableName } },
        body,
      }),
    ),
  deleteWarmPolicy: (databaseName: string, schemaName: string, tableName: string) =>
    j(
      api.DELETE('/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/warm-policy', {
        params: { path: { databaseName, schemaName, tableName } },
      }),
    ),
  previewWarmPolicy: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    body: S['WarmPolicyRequest'],
  ) =>
    j(
      api.POST(
        '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/warm-policy/preview',
        {
          params: { path: { databaseName, schemaName, tableName } },
          body,
        },
      ),
    ),
  adoptWarmPolicy: (
    databaseName: string,
    schemaName: string,
    tableName: string,
    body: S['AdoptWarmPolicyRequest'],
  ) =>
    j(
      api.POST(
        '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/warm-policy/adopt',
        {
          params: { path: { databaseName, schemaName, tableName } },
          body,
        },
      ),
    ),
  startWarmupRun: async (body: S['WarmupRunRequest']): Promise<Task> =>
    (await j(api.POST('/warmup/runs', { body }))) as Task,
  listWarmupRuns: (q: Page & { state?: S['WarmupRun']['state'] } = {}) =>
    j(api.GET('/warmup/runs', { params: { query: q } })),
  getWarmupRun: (runId: number) =>
    j(api.GET('/warmup/runs/{runId}', { params: { path: { runId } } })),
  pauseWarmupRun: (runId: number) =>
    j(api.POST('/warmup/runs/{runId}/pause', { params: { path: { runId } } })),
  resumeWarmupRun: (runId: number) =>
    j(api.POST('/warmup/runs/{runId}/resume', { params: { path: { runId } } })),
  computeMemoryAdvice: (body: S['MemoryAdviceRequest'] = {}) =>
    j(api.POST('/warmup/advice', { body })),
  calculateMemory: (body: S['MemoryCalculationRequest'] = {}) =>
    j(api.POST('/warmup/memory/calculate', { body })),
  applyMemoryAdvice: async (body: S['ApplyMemoryAdviceRequest']): Promise<Task> =>
    (await j(api.POST('/warmup/advice/apply', { body }))) as Task,
  revertStagedMemory: async (body: S['RevertStagedMemoryRequest'] = {}): Promise<Task> =>
    (await j(api.POST('/warmup/memory/revert', { body }))) as Task,
  getAutoPrewarm: () => j(api.GET('/warmup/autoprewarm')),
  stopAutoPrewarm: (body: S['StopAutoPrewarmRequest']) =>
    j(api.POST('/warmup/autoprewarm/stop', { body })),
  getHostReport: () => j(api.GET('/warmup/hosts')),
  refreshHostReport: () => j(api.POST('/warmup/hosts')),
  getWalDirectory: (serverId: string) =>
    j(api.GET('/servers/{serverId}/wal-directory', { params: { path: { serverId } } })),
  moveWalDirectory: async (serverId: string, body: S['MoveWalDirectoryRequest']): Promise<Task> =>
    (await j(
      api.POST('/servers/{serverId}/wal-directory/move', { params: { path: { serverId } }, body }),
    )) as Task,
  checkSetupMemory: (body: S['SetupMemoryCheckRequest']) =>
    j(api.POST('/setup/memory-check', { body })),

  // --- data transfer (0.19.0): table export and import, resumable uploads, downloads
  /** 202 + task `table.export`; when it is done its `detail` is `transfer <id>`, the id of the export file. */
  exportTable: async (
    databaseName: string,
    schemaName: string,
    tableName: string,
    body: S['ExportTableRequest'] = {},
  ): Promise<Task> =>
    (await j(
      api.POST('/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/export', {
        params: { path: { databaseName, schemaName, tableName } },
        body,
      }),
    )) as Task,
  /** 202 + task `table.import`. */
  importTable: async (
    databaseName: string,
    schemaName: string,
    tableName: string,
    body: S['ImportTableRequest'],
  ): Promise<Task> =>
    (await j(
      api.POST('/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/import', {
        params: { path: { databaseName, schemaName, tableName } },
        body,
      }),
    )) as Task,
  // --- database archives (0.29.0): export a database, validate an uploaded archive
  /** 202 + task `database.export` (subject type `database`); when it is done its `detail` is `transfer <id>`. */
  exportDatabase: async (
    databaseName: string,
    body: S['ExportDatabaseRequest'] = {},
  ): Promise<Task> =>
    (await j(
      api.POST('/databases/{databaseName}/export', {
        params: { path: { databaseName } },
        body,
      }),
    )) as Task,
  /** 202 + task `archive.validate` (subject type `upload`); the report is then `getDataUpload(id).report`. */
  validateDatabaseArchive: async (uploadId: string): Promise<Task> =>
    (await j(
      api.POST('/data-uploads/{uploadId}/validation', { params: { path: { uploadId } } }),
    )) as Task,
  // The calls of an upload keep the session in place when the answer is 401: the uploader asks for the password and goes on.
  /** 202 + task `database.import` (subject type `database`, id the new name); contract 0.30.0. */
  importDatabase: async (body: S['ImportDatabaseRequest']): Promise<Task> =>
    (await j(api.POST('/database-imports', { body }))) as Task,
  createDataUpload: (body: S['CreateDataUploadRequest']) =>
    j(api.POST('/data-uploads', { body }), { keepSession: true }),
  getDataUpload: (uploadId: string) =>
    j(api.GET('/data-uploads/{uploadId}', { params: { path: { uploadId } } }), {
      keepSession: true,
    }),
  /**
   * Sends one chunk at `offset`. The answer is the offset the server holds afterwards. A 409
   * `upload_offset_mismatch` is not an error here: it says where the server is (`conflict: true`), and the caller
   * continues from that offset (also for a 400 that carries `Upload-Offset`). Any other refusal is thrown.
   */
  uploadDataChunk: async (
    uploadId: string,
    offset: number,
    chunk: Blob,
    signal?: AbortSignal,
  ): Promise<{ offset: number; conflict: boolean }> => {
    const result = await api.PATCH('/data-uploads/{uploadId}', {
      params: { path: { uploadId }, header: { 'Upload-Offset': offset } },
      body: chunk as unknown as string,
      bodySerializer: (body: unknown) => body as BodyInit,
      headers: { 'Content-Type': 'application/octet-stream' },
      signal,
    })
    return chunkAnswer(result)
  },
  /** Asks whether the session is alive without sending the person away when it is not (the uploader asks between chunks). */
  refreshSession: () => j(api.GET('/auth/session'), { keepSession: true }),
  deleteDataUpload: (uploadId: string) =>
    j(api.DELETE('/data-uploads/{uploadId}', { params: { path: { uploadId } } }), {
      keepSession: true,
    }),
  listDataExports: (q: Page = {}) => j(api.GET('/data-exports', { params: { query: q } })),
  getDataExport: (exportId: string) =>
    j(api.GET('/data-exports/{exportId}', { params: { path: { exportId } } })),
  deleteDataExport: (exportId: string) =>
    j(api.DELETE('/data-exports/{exportId}', { params: { path: { exportId } } })),
  /**
   * Opens the file from byte `from` (a `Range` request when `from` is above 0). The answer is the stream and what the
   * server said about it; the caller checks the status (200 or 206), `Content-Range` and `Content-Length`.
   */
  downloadDataExport: async (
    exportId: string,
    from = 0,
    signal?: AbortSignal,
  ): Promise<ExportStream> => {
    const result = await api.GET('/data-exports/{exportId}/content', {
      params: {
        path: { exportId },
        header: from > 0 ? { Range: `bytes=${from}-` } : {},
      },
      parseAs: 'stream',
      signal,
    })
    await j(Promise.resolve(result), { keepSession: true })
    const { response } = result
    return {
      status: response.status,
      body: response.body,
      contentLength: parseOffset(response.headers.get('Content-Length')),
      contentRange: response.headers.get('Content-Range'),
      etag: response.headers.get('ETag'),
    }
  },

  // --- upgrade of the cluster from the console (0.39.0, phase 19)
  getUpgradeStatus: () => j(api.GET('/upgrade')),
  getUpgradeSettings: () => j(api.GET('/upgrade/settings')),
  updateUpgradeSettings: (body: S['UpgradeSettings']) => j(api.PUT('/upgrade/settings', { body })),
  checkUpgrade: () => j(api.POST('/upgrade/check')),
  listUpgradeReleases: () => j(api.GET('/upgrade/releases')),
  fetchUpgradeRelease: async (version: string): Promise<Task> =>
    (await j(
      api.POST('/upgrade/releases/{version}/fetch', { params: { path: { version } } }),
    )) as Task,
  getUpgradePreflight: (version: string) =>
    j(api.POST('/upgrade/preflight', { body: { version } })),
  startUpgrade: async (body: S['StartUpgradeRequest']): Promise<Task> =>
    (await j(api.POST('/upgrade/runs', { body }))) as Task,
  pauseUpgrade: (taskId: number) =>
    j(api.POST('/upgrade/runs/{taskId}/pause', { params: { path: { taskId } } })),
  resumeUpgrade: (taskId: number) =>
    j(api.POST('/upgrade/runs/{taskId}/resume', { params: { path: { taskId } } })),
  cancelUpgrade: (taskId: number, confirm: string) =>
    j(
      api.POST('/upgrade/runs/{taskId}/cancel', {
        params: { path: { taskId } },
        body: { confirm },
      }),
    ),
  declareUpgradeConsistent: (body: S['DeclareUpgradeConsistentRequest'] = {}) =>
    j(api.POST('/upgrade/state/clear', { body })),
  /** 202 + task `replication.restorePreferredPrimaries`, allowed while the state is `mixed` (the groups that failed over during a cancelled run). */
  restoreUpgradePrimaries: async (): Promise<Task> =>
    (await j(api.POST('/upgrade/state/restore-primaries'))) as Task,
  // The upload of the files of a release for a cluster that cannot reach GitHub: the shape and the rules of the data uploads.
  createUpgradeUpload: (body: S['CreateUpgradeUploadRequest']) =>
    j(api.POST('/upgrade/uploads', { body }), { keepSession: true }),
  getUpgradeUpload: (uploadId: string) =>
    j(api.GET('/upgrade/uploads/{uploadId}', { params: { path: { uploadId } } }), {
      keepSession: true,
    }),
  /** One chunk of a release file at `offset`; the answer is read as for `uploadDataChunk`. */
  uploadUpgradeChunk: async (
    uploadId: string,
    offset: number,
    chunk: Blob,
    signal?: AbortSignal,
  ): Promise<{ offset: number; conflict: boolean }> => {
    const result = await api.PATCH('/upgrade/uploads/{uploadId}', {
      params: { path: { uploadId }, header: { 'Upload-Offset': offset } },
      body: chunk as unknown as string,
      bodySerializer: (body: unknown) => body as BodyInit,
      headers: { 'Content-Type': 'application/octet-stream' },
      signal,
    })
    return chunkAnswer(result)
  },
  deleteUpgradeUpload: (uploadId: string) =>
    j(api.DELETE('/upgrade/uploads/{uploadId}', { params: { path: { uploadId } } }), {
      keepSession: true,
    }),
  listUpgradeKeys: () => j(api.GET('/upgrade/keys')),
  addUpgradeKey: (body: S['AddUpgradeKeyRequest']) => j(api.POST('/upgrade/keys', { body })),
  retireUpgradeKey: (fingerprint: string, statement: string) =>
    j(
      api.POST('/upgrade/keys/{fingerprint}/retire', {
        params: { path: { fingerprint } },
        body: { statement },
      }),
    ),

  // --- workbench, alerts, logs, metrics
  executeQuery: (body: S['QueryRequest'], signal?: AbortSignal) =>
    j(api.POST('/query', { body, signal })),
  /** Cancels a statement of the signed-in role that runs now on this server (204; 404 when none has this id). */
  cancelStatement: (statementId: string) =>
    j(api.POST('/query/statements/{statementId}/cancel', { params: { path: { statementId } } })),
  listAlerts: (q: Page & { state?: S['AlertState']; severity?: AlertSeverity } = {}) =>
    j(api.GET('/alerts', { params: { query: q } })),
  acknowledgeAlert: (alertId: number) =>
    j(api.PUT('/alerts/{alertId}/acknowledgement', { params: { path: { alertId } } })),
  listLogs: (
    q: Page & { level?: LogLevel; component?: LogComponent; q?: string; serverId?: ServerId },
  ) => j(api.GET('/logs', { params: { query: q } })),
  queryMetrics: (q: {
    metric: MetricName
    from: string
    to: string
    step: number
    serverId?: ServerId
    databaseName?: string
    groupBy?: 'server' | 'database'
  }) => j(api.GET('/metrics/query', { params: { query: q } })),
  // --- backup and restore of phase 22 (0.49.0)
  getBackupOverview: () => j(api.GET('/backup')),
  getBackupSettings: () => j(api.GET('/backup/settings')),
  updateBackupSettings: (body: S['BackupSettings'] | Record<string, unknown>) =>
    j(api.PATCH('/backup/settings', { body: body as never })),
  listBackupRepositories: (q: Page = {}) =>
    j(api.GET('/backup/repositories', { params: { query: q } })),
  createBackupRepository: (body: S['BackupRepositoryCreateRequest']) =>
    j(api.POST('/backup/repositories', { body })),
  /** 202 + task `backup.repository.credentials`: write-only keys, sealed on the server and sent to every server; nothing of them comes back. */
  setBackupRepositoryCredentials: async (
    repositoryId: number,
    body: S['BackupCredentialsRequest'],
  ): Promise<Task> =>
    (await j(
      api.PUT('/backup/repositories/{repositoryId}/credentials', {
        params: { path: { repositoryId } },
        body,
      }),
    )) as Task,
  /** The key as written on the recovery sheet opens the canary and one object of the archive (200), or is 422 `key_check_failed`. */
  checkBackupKey: (repositoryId: number, key: string) =>
    j(
      api.POST('/backup/repositories/{repositoryId}/check-key', {
        params: { path: { repositoryId } },
        body: { key },
      }),
    ),
  /** The retention policy of a repository: the five numbers it owns and the two cluster settings that are shown beside them (contract 0.49.0). */
  getBackupRetention: (repositoryId: number): Promise<S['BackupRetention']> =>
    j(
      api.GET('/backup/repositories/{repositoryId}/retention', {
        params: { path: { repositoryId } },
      }),
    ) as Promise<S['BackupRetention']>,
  /** Replaces the five numbers (all of them); nothing is deleted until the next expiry. */
  setBackupRetention: (
    repositoryId: number,
    body: S['BackupRetentionRequest'],
  ): Promise<S['BackupRetention']> =>
    j(
      api.PUT('/backup/repositories/{repositoryId}/retention', {
        params: { path: { repositoryId } },
        body,
      }),
    ) as Promise<S['BackupRetention']>,
  /** The overrides that one server has of the backup settings and the values it runs with (contract 0.49.0). */
  getServerBackupSettings: (serverId: string): Promise<S['BackupServerSettings']> =>
    j(
      api.GET('/backup/servers/{serverId}/settings', { params: { path: { serverId } } }),
    ) as Promise<S['BackupServerSettings']>,
  /** A number sets a value for the server, null removes it; a name that is left out stays. */
  setServerBackupSettings: (
    serverId: string,
    body: S['BackupServerSettingsRequest'],
  ): Promise<S['BackupServerSettings']> =>
    j(
      api.PUT('/backup/servers/{serverId}/settings', { params: { path: { serverId } }, body }),
    ) as Promise<S['BackupServerSettings']>,
  /** 202 + task `backup.repository.probe`. */
  deleteBackupRepository: (repositoryId: number) =>
    j(api.DELETE('/backup/repositories/{repositoryId}', { params: { path: { repositoryId } } })),
  probeBackupRepository: async (repositoryId: number): Promise<Task> =>
    (await j(
      api.POST('/backup/repositories/{repositoryId}/probe', { params: { path: { repositoryId } } }),
    )) as Task,
  /** The plan of the retention policy (200); a real expiry is `expireBackups`. */
  expireBackupsDryRun: async (repositoryId: number): Promise<S['BackupExpirePlan']> =>
    (await j(
      api.POST('/backup/repositories/{repositoryId}/expire', {
        params: { path: { repositoryId }, query: { dryRun: true } },
      }),
    )) as S['BackupExpirePlan'],
  /** 202 + task `backup.expire`. */
  expireBackups: async (repositoryId: number): Promise<Task> =>
    (await j(
      api.POST('/backup/repositories/{repositoryId}/expire', {
        params: { path: { repositoryId } },
      }),
    )) as Task,
  getBackupArchive: () => j(api.GET('/backup/archive')),
  listBackupLineages: (q: Page = {}) => j(api.GET('/backup/lineages', { params: { query: q } })),
  listBackups: (
    q: Page & { lineageId?: number; kind?: S['BackupKind']; state?: S['BackupState'] } = {},
  ) => j(api.GET('/backup/backups', { params: { query: q } })),
  /** 202 + task `backup.enable`: stages the archive on every server; the restart it needs is offered, not taken. */
  enableBackup: async (body: S['BackupEnableRequest']): Promise<Task> =>
    (await j(api.POST('/backup/enable', { body }))) as Task,
  /** 202 + task `backup.disable`. */
  disableBackup: async (body: S['BackupDisableRequest']): Promise<Task> =>
    (await j(api.POST('/backup/disable', { body }))) as Task,
  /** 202 + task `backup.run`. */
  startBackupRun: async (body: S['BackupRunRequest']): Promise<Task> =>
    (await j(api.POST('/backup/runs', { body }))) as Task,
  listBackupRuns: (q: Page = {}) => j(api.GET('/backup/runs', { params: { query: q } })),
  /** 202 + task `backup.verify`. */
  verifyBackup: async (backupId: number, level: S['BackupVerifyRequest']['level']): Promise<Task> =>
    (await j(
      api.POST('/backup/backups/{backupId}/verify', {
        params: { path: { backupId } },
        body: { level },
      }),
    )) as Task,
  listBackupSchedules: (q: Page = {}) => j(api.GET('/backup/schedules', { params: { query: q } })),
  createBackupSchedule: (body: S['BackupScheduleRequest']) =>
    j(api.POST('/backup/schedules', { body })),
  updateBackupSchedule: (scheduleId: number, body: S['BackupScheduleRequest']) =>
    j(api.PUT('/backup/schedules/{scheduleId}', { params: { path: { scheduleId } }, body })),
  deleteBackupSchedule: (scheduleId: number) =>
    j(api.DELETE('/backup/schedules/{scheduleId}', { params: { path: { scheduleId } } })),
  listRestorePoints: (q: Page = {}) =>
    j(api.GET('/backup/restore-points', { params: { query: q } })),
  /** 202 + task `backup.restorepoint`. */
  createRestorePoint: async (body: S['BackupRestorePointRequest'] = {}): Promise<Task> =>
    (await j(api.POST('/backup/restore-points', { body }))) as Task,
  /** A read: the plan of a restore, with its digest. */
  planRestore: (body: S['BackupRestoreRequest']) => j(api.POST('/backup/restores/plan', { body })),
  /** 202 + task `backup.restore.table` or `backup.restore.database`. */
  startRestore: async (body: S['BackupRestoreStartRequest']): Promise<Task> =>
    (await j(api.POST('/backup/restores', { body }))) as Task,
  listRestores: (q: Page = {}) => j(api.GET('/backup/restores', { params: { query: q } })),
  /** 202 + the paused task of the restore, resumed. */
  resumeRestore: async (restoreId: number): Promise<Task> =>
    (await j(
      api.POST('/backup/restores/{restoreId}/resume', { params: { path: { restoreId } } }),
    )) as Task,
  /** 202 + task `backup.restore.rollback`: the old data directories come back (valid until the restored instance was promoted). */
  rollbackRestore: async (restoreId: number): Promise<Task> =>
    (await j(
      api.POST('/backup/restores/{restoreId}/rollback', {
        params: { path: { restoreId } },
        body: { confirm: 'rollback' },
      }),
    )) as Task,
  /** 202 + the task of the restore, continued on the server that answers. */
  takeOverRestore: async (restoreId: number): Promise<Task> =>
    (await j(
      api.POST('/backup/restores/{restoreId}/takeover', {
        params: { path: { restoreId } },
        body: { confirm: 'takeover' },
      }),
    )) as Task,
  /** 202 + task `backup.restore.cleanup`: the old data directories of a finished restore are removed. */
  cleanupRestore: async (restoreId: number): Promise<Task> =>
    (await j(
      api.POST('/backup/restores/{restoreId}/cleanup', {
        params: { path: { restoreId } },
        body: { confirm: 'cleanup' },
      }),
    )) as Task,
  /** 202 + task `backup.catalog.rebuild`. */
  rebuildBackupCatalog: async (body: S['BackupRestorePointRequest'] = {}): Promise<Task> =>
    (await j(api.POST('/backup/catalog/rebuild', { body }))) as Task,
} as const
