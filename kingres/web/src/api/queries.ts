// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Server state: TanStack Query hooks over the endpoint functions. Query keys are defined once in
// `keys` so that mutations can invalidate them precisely. Polling intervals are chosen per
// resource: fast-changing state is refreshed while the tab is visible, the rest on demand.
import { computed, ref, toValue, watch, type MaybeRefOrGetter } from 'vue'
import {
  MutationCache,
  QueryClient,
  QueryCache,
  useInfiniteQuery,
  useQuery,
  useQueryClient,
  type QueryKey,
} from '@tanstack/vue-query'
import { endpoints } from './endpoints'
import {
  ApiError,
  isInsecureTransport,
  isRejectedCursor,
  isSessionLost,
  isUnsupported,
  shouldRetry,
} from './problem'
import type { MetricName, MissingServer, TableChangeRequest } from './types'
import { useAnnounce } from '@/composables/useAnnounce'
import { mergeCompleteness } from '@/lib/partial'
import { isAskableDatabase } from '@/lib/databaseNames'

/**
 * How many pages a "load everything" query follows. A server that keeps answering with a cursor
 * must not keep the browser busy for ever; what is left over is reported (`moreNotShown`).
 */
export const paging = { maxPages: 20 }

interface CursorPage<T> {
  items: T[]
  nextCursor?: string | null
  /** Contract 0.5.0, cluster-wide lists only: some servers did not answer. */
  partial?: boolean
  missingServers?: MissingServer[]
}

export interface AllPages<T> {
  items: T[]
  /** True when the server still had more pages after the bound. */
  moreNotShown: boolean
  /** True when the server refused a cursor (400) and the list was read again from the first page. */
  restarted?: boolean
}

/**
 * Follows `nextCursor` until the list ends or `paging.maxPages` pages were read. A cursor the server
 * refuses (400: a cursor is valid only for the revision and the moment that made it) is not a dead
 * end: the list is read again from the first page, once.
 */
export async function fetchAllPages<T>(
  fetchPage: (cursor: string | undefined) => Promise<CursorPage<T>>,
): Promise<AllPages<T>> {
  let items: T[] = []
  let cursor: string | undefined
  let restarted = false
  for (let page = 0; page < paging.maxPages; page += 1) {
    let result: CursorPage<T>
    try {
      result = await fetchPage(cursor)
    } catch (error) {
      if (cursor === undefined || restarted || !isRejectedCursor(error)) throw error
      restarted = true
      items = []
      cursor = undefined
      page = -1
      continue
    }
    items.push(...(result.items ?? []))
    cursor = result.nextCursor ?? undefined
    if (!cursor) return { items, moreNotShown: false, ...(restarted ? { restarted } : {}) }
  }
  return { items, moreNotShown: true, ...(restarted ? { restarted } : {}) }
}

/** Poll intervals in milliseconds. Background tabs are not polled (library default). */
export const POLL = { fast: 3_000, normal: 10_000, slow: 30_000 } as const

/**
 * Polling interval that stops once the server has said "not supported yet": asking again every few
 * seconds would only repeat the same answer.
 */
export const every =
  (ms: number) =>
  (query: {
    state: { error: unknown; status?: string; errorUpdateCount?: number }
  }): number | false =>
    isUnsupported(query.state.error) ||
    isServerUnreachable(query.state.error) ||
    isInsecureTransport(query.state.error)
      ? false
      : query.state.status === 'error'
        ? backedOff(ms, query.state.errorUpdateCount ?? 1)
        : ms

/**
 * `every` for an interval the data of the query decides: that interval, but stopped and backed off as `every` does when
 * the server is unreachable, says it does not know the operation, or fails.
 */
export function gated(
  query: { state: { error: unknown; status?: string; errorUpdateCount?: number } },
  interval: number | false,
): number | false {
  return interval === false ? false : every(interval)(query)
}

/** A read of a dead server answers 409 server_unreachable after a few seconds; asking again does not change the answer, so polling stops (the person reloads when the server is back). */
function isServerUnreachable(error: unknown): boolean {
  return error instanceof ApiError && error.status === 409 && error.code === 'server_unreachable'
}

/** The interval after a failed read: twice as long for each failure, at most one minute (a dead server is not asked every few seconds). */
export function backedOff(ms: number, failures: number): number {
  return Math.max(ms, Math.min(60_000, ms * 2 ** Math.min(Math.max(failures, 0), 6)))
}

export const keys = {
  nodeState: ['nodeState'] as const,
  cluster: ['cluster'] as const,
  clusterSummary: ['clusterSummary'] as const,
  servers: ['servers'] as const,
  server: (id: string) => ['server', id] as const,
  serverGroups: ['serverGroups'] as const,
  transferConnections: ['transferConnections'] as const,
  liveTransfers: ['liveTransfers'] as const,
  cdcSources: ['cdcSources'] as const,
  cdcMirrors: ['cdcMirrors'] as const,
  cdcMirror: (id: number) => ['cdcMirror', id] as const,
  cdcTables: (id: number) => ['cdcMirror', id, 'tables'] as const,
  cdcEvents: (id: number) => ['cdcMirror', id, 'events'] as const,
  cdcCutover: (id: number) => ['cdcMirror', id, 'cutover'] as const,
  cdcServers: ['cdcServers'] as const,
  incomingReport: (id: number) => ['liveTransferReport', id] as const,
  databases: ['databases'] as const,
  unmanagedDatabases: ['unmanagedDatabases'] as const,
  adoption: (name: string) => ['adoption', name] as const,
  createOptions: ['databaseCreateOptions'] as const,
  table: (db: string, schema: string, table: string) => ['table', db, schema, table] as const,
  database: (name: string) => ['database', name] as const,
  tables: (name: string) => ['tables', name] as const,
  tablePartitions: (db: string, schema: string, table: string) =>
    ['tablePartitions', db, schema, table] as const,
  tableChange: (db: string, schema: string, table: string, request: string) =>
    ['tableChange', db, schema, table, request] as const,
  relatedTables: (db: string, schema: string, table: string, column: string) =>
    ['relatedTables', db, schema, table, column] as const,
  approximateAggregates: (name: string) => ['approximateAggregates', name] as const,
  atomicVisibility: (name: string) => ['atomicVisibility', name] as const,
  partitionPolicy: (db: string, schema: string, table: string) =>
    ['partitionPolicy', db, schema, table] as const,
  partitionRuns: (db: string, schema: string, table: string) =>
    ['partitionRuns', db, schema, table] as const,
  partitionRun: (db: string, schema: string, table: string, id: number) =>
    ['partitionRun', db, schema, table, id] as const,
  colocation: (name: string) => ['colocation', name] as const,
  buckets: (name: string, colocationId: number) => ['buckets', name, colocationId] as const,
  bucketDistribution: (name: string, colocationId?: number) =>
    ['bucketDistribution', name, colocationId ?? null] as const,
  topology: ['topology'] as const,
  rebalance: ['rebalance'] as const,
  schemas: (name: string) => ['schemas', name] as const,
  schema: (name: string, schema: string) => ['schema', name, schema] as const,
  drainPreview: (id: string) => ['drainPreview', id] as const,
  rebalanceReports: ['rebalanceReports'] as const,
  failover: ['failover'] as const,
  failoverReport: (id: number) => ['failoverReport', id] as const,
  failoverReports: ['failoverReports'] as const,
  tasks: ['tasks'] as const,
  backup: ['backup'] as const,
  task: (id: number) => ['task', id] as const,
  roles: ['roles'] as const,
  clusterRoles: ['clusterRoles'] as const,
  grants: ['grants'] as const,
  networkAccess: ['networkAccess'] as const,
  caEscrow: ['caEscrow'] as const,
  audit: ['audit'] as const,
  clusterSettings: ['clusterSettings'] as const,
  dataExports: ['dataExports'] as const,
  dataExport: (id: string) => ['dataExport', id] as const,
  ledgerStatus: ['ledgerStatus'] as const,
  ledger: (name: string) => ['ledger', name] as const,
  ledgerSettings: ['ledgerSettings'] as const,
  cloneSnapshotSettings: ['cloneSnapshotSettings'] as const,
  databaseSnapshots: (name: string) => ['databaseSnapshots', name] as const,
  tableSnapshots: (db: string, schema: string, table: string) =>
    ['tableSnapshots', db, schema, table] as const,
  orphanSnapshots: ['orphanSnapshots'] as const,
  ledgerSigning: ['ledgerSigning'] as const,
  ledgerPublication: ['ledgerPublication'] as const,
  ledgerAudit: ['ledgerAudit'] as const,
  ledgerAnchorTargets: ['ledgerAnchorTargets'] as const,
  ledgerWitnesses: ['ledgerWitnesses'] as const,
  ledgerNotary: ['ledgerNotary'] as const,
  ledgerEpoch: (name: string) => ['ledger', name, 'epoch'] as const,
  ledgerClientKeys: (name: string) => ['ledger', name, 'clientKeys'] as const,
  alerts: ['alerts'] as const,
  logs: ['logs'] as const,
  metrics: ['metrics'] as const,
  thisServer: ['thisServer'] as const,
  config: ['config'] as const,
  configServers: ['config', 'servers'] as const,
  configSummary: ['config', 'summary'] as const,
  configTime: ['config', 'time'] as const,
  configChanges: ['config', 'changes'] as const,
  timeZones: ['config', 'timeZones'] as const,
  extensionCatalog: ['extensions', 'catalog'] as const,
  serverPackages: ['servers', 'packages'] as const,
  ldapSecrets: ['ldapBindSecrets'] as const,
  storedSecrets: ['storedSecrets'] as const,
  extensionPackages: ['extensions', 'packages'] as const,
  extensionCatalogue: (name: string) => ['extensions', 'catalogue', name] as const,
  featureSet: (name: string) => ['extensions', 'features', name] as const,
  preload: ['extensions', 'preload'] as const,
} satisfies Record<string, QueryKey | ((...args: never[]) => QueryKey)>

/**
 * Creates the application query client.
 * @param onSessionLost called once for every request that fails with an expired session.
 */
export function createAppQueryClient(onSessionLost: () => void = () => {}): QueryClient {
  return new QueryClient({
    queryCache: new QueryCache({
      onError: (error) => {
        if (isSessionLost(error)) onSessionLost()
      },
    }),
    // A mutation that meets an expired session ends the session just like a query does.
    mutationCache: new MutationCache({
      onError: (error) => {
        if (isSessionLost(error)) onSessionLost()
      },
    }),
    defaultOptions: {
      queries: {
        staleTime: 5_000,
        gcTime: 5 * 60_000,
        retry: shouldRetry,
        refetchOnWindowFocus: true,
      },
      // Mutations are never retried automatically: they may not be idempotent.
      mutations: { retry: false },
    },
  })
}

// --- cluster ---------------------------------------------------------------------------------

/** `enabled` is false for accounts that may not read the cluster (kingres_stats only). */
export const useCluster = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: keys.cluster,
    queryFn: endpoints.getCluster,
    refetchInterval: every(POLL.fast),
    enabled: computed(() => toValue(enabled)),
  })

/** The stats-level view of the cluster (needs only kingres_stats). */
export const useClusterSummary = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: keys.clusterSummary,
    queryFn: endpoints.getClusterSummary,
    refetchInterval: every(POLL.fast),
    enabled: computed(() => toValue(enabled)),
  })

export const useServers = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: keys.servers,
    queryFn: endpoints.listServers,
    refetchInterval: every(POLL.fast),
    enabled: computed(() => toValue(enabled)),
  })

export const useServer = (id: MaybeRefOrGetter<string>) =>
  useQuery({
    queryKey: computed(() => keys.server(toValue(id))),
    queryFn: () => endpoints.getServer(toValue(id)),
    refetchInterval: every(POLL.fast),
  })

export const useServerGroups = () =>
  useQuery({ queryKey: keys.serverGroups, queryFn: endpoints.listServerGroups })

/** 0.50.0: the settings of clone and snapshot (the three parts are off until an administrator turns them on). */
export const useCloneSnapshotSettings = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: keys.cloneSnapshotSettings,
    queryFn: endpoints.getCloneSnapshotSettings,
    enabled: computed(() => toValue(enabled)),
  })

/** 0.50.0: the snapshots of a database, with the limits against what it holds. */
export const useDatabaseSnapshots = (name: MaybeRefOrGetter<string>) =>
  useQuery({
    queryKey: computed(() => keys.databaseSnapshots(toValue(name))),
    queryFn: () => endpoints.listDatabaseSnapshots(toValue(name)),
    // A snapshot is made and deleted by a task that the tab does not follow: the list is read again every few seconds while the tab is open.
    refetchInterval: every(3000),
  })

/** 0.50.0: the snapshots of a table, with the limits against what it holds. */
export const useTableSnapshots = (
  db: MaybeRefOrGetter<string>,
  schema: MaybeRefOrGetter<string>,
  table: MaybeRefOrGetter<string>,
) =>
  useQuery({
    queryKey: computed(() => keys.tableSnapshots(toValue(db), toValue(schema), toValue(table))),
    queryFn: () => endpoints.listTableSnapshots(toValue(db), toValue(schema), toValue(table)),
    // A snapshot is made and deleted by a task that the panel does not follow: the list is read again every few seconds while the panel is open.
    refetchInterval: every(3000),
  })

/** 0.50.0: the snapshots of databases that no longer exist (they can only be deleted). */
export const useOrphanSnapshots = () =>
  useQuery({
    queryKey: keys.orphanSnapshots,
    queryFn: endpoints.listOrphanDatabaseSnapshots,
    refetchInterval: every(10_000),
  })

/** True once the settings are read and mirroring is not off: the mirror pages ask the server for sources and servers only then (off answers 403 cdc_disabled). */
export function useCdcAsk() {
  const settings = useClusterSettings()
  return computed(() => settings.isSuccess.value && settings.data.value?.cdc?.enabled !== false)
}

export const useClusterSettings = () =>
  useQuery({ queryKey: keys.clusterSettings, queryFn: endpoints.getClusterSettings })

/** The staged exports of the signed-in role (contract 0.19.0), newest first; polled while one is being built. */
export const useDataExports = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: keys.dataExports,
    queryFn: () => fetchAllPages((cursor) => endpoints.listDataExports(cursor ? { cursor } : {})),
    enabled,
    refetchInterval: (query) =>
      gated(
        query,
        isUnsupported(query.state.error)
          ? false
          : query.state.data?.items.some((e) => e.state === 'building')
            ? POLL.fast
            : POLL.slow,
      ),
  })

/** One export file, for the dialog that has just made it. */
export const useDataExport = (id: MaybeRefOrGetter<string | null>) =>
  useQuery({
    queryKey: computed(() => keys.dataExport(toValue(id) ?? '')),
    queryFn: () => endpoints.getDataExport(toValue(id) ?? ''),
    enabled: computed(() => !!toValue(id)),
  })

// --- databases and shards ---------------------------------------------------------------------

export const useDatabases = () =>
  useQuery({
    queryKey: keys.databases,
    queryFn: endpoints.listDatabases,
    refetchInterval: every(POLL.normal),
  })

/** The databases that SQL made and the control plane does not manage (issue 59); an admin reads them, the page asks only for an admin. */
export const useUnmanagedDatabases = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: keys.unmanagedDatabases,
    queryFn: endpoints.listUnmanagedDatabases,
    // every database in the list is checked on every server, so the list is read slowly (and again when an adoption ends)
    refetchInterval: every(POLL.slow),
    enabled: computed(() => toValue(enabled)),
  })

/** The preflight of an adoption: read-only, read again each time the dialog opens. */
export const useDatabaseAdoption = (name: MaybeRefOrGetter<string>) =>
  useQuery({
    queryKey: computed(() => keys.adoption(toValue(name))),
    queryFn: () => endpoints.getDatabaseAdoption(toValue(name)),
    staleTime: 0,
    gcTime: 0,
    retry: false,
  })

export const useDatabaseCreateOptions = () =>
  useQuery({
    queryKey: keys.createOptions,
    queryFn: endpoints.getDatabaseCreateOptions,
    staleTime: 60_000,
  })

export const useTableDetail = (db: string, schema: string, table: string) =>
  useQuery({
    queryKey: keys.table(db, schema, table),
    queryFn: () => endpoints.getTable(db, schema, table),
  })

/** The table with its columns, read again while a change of it may be running. */
export const useTable = (
  db: MaybeRefOrGetter<string>,
  schema: MaybeRefOrGetter<string>,
  table: MaybeRefOrGetter<string>,
) =>
  useQuery({
    queryKey: computed(() => keys.table(toValue(db), toValue(schema), toValue(table))),
    queryFn: () => endpoints.getTable(toValue(db), toValue(schema), toValue(table)),
    refetchInterval: every(POLL.normal),
  })

/** The user partitions of a table (every page; an empty list for a table that is not user-partitioned). */
export const useTablePartitions = (
  db: MaybeRefOrGetter<string>,
  schema: MaybeRefOrGetter<string>,
  table: MaybeRefOrGetter<string>,
  enabled: MaybeRefOrGetter<boolean> = true,
) =>
  useQuery({
    queryKey: computed(() => keys.tablePartitions(toValue(db), toValue(schema), toValue(table))),
    queryFn: () =>
      fetchAllPages((cursor) =>
        endpoints.listTablePartitions(
          toValue(db),
          toValue(schema),
          toValue(table),
          cursor ? { cursor } : {},
        ),
      ),
    enabled: computed(() => toValue(enabled)),
    refetchInterval: every(POLL.normal),
  })

/**
 * The tables linked to a plain table by foreign keys (`listRelatedTables`, contract 0.32.0), read again when the distribution column changes.
 */
export const useRelatedTables = (
  db: MaybeRefOrGetter<string>,
  schema: MaybeRefOrGetter<string>,
  table: MaybeRefOrGetter<string>,
  column: MaybeRefOrGetter<string>,
  enabled: MaybeRefOrGetter<boolean> = true,
) =>
  useQuery({
    enabled: computed(() => toValue(enabled)),
    queryKey: computed(() =>
      keys.relatedTables(toValue(db), toValue(schema), toValue(table), toValue(column)),
    ),
    queryFn: () =>
      endpoints.listRelatedTables(toValue(db), toValue(schema), toValue(table), toValue(column)),
    retry: false,
    staleTime: 0,
    gcTime: 0,
  })

/**
 * What a change of a table would do (`previewTableChange`), read again whenever the request changes. It reads only; a request that is
 * not complete yet (`null`) is not sent.
 */
export const useTableChangePreview = (
  db: MaybeRefOrGetter<string>,
  schema: MaybeRefOrGetter<string>,
  table: MaybeRefOrGetter<string>,
  request: MaybeRefOrGetter<TableChangeRequest | null>,
) =>
  useQuery({
    queryKey: computed(() =>
      keys.tableChange(
        toValue(db),
        toValue(schema),
        toValue(table),
        JSON.stringify(toValue(request)),
      ),
    ),
    queryFn: () =>
      endpoints.previewTableChange(
        toValue(db),
        toValue(schema),
        toValue(table),
        toValue(request) as TableChangeRequest,
      ),
    enabled: computed(() => toValue(request) !== null),
    retry: false,
    staleTime: 0,
    gcTime: 0,
  })

/** The approximate-aggregates setting of a database and the state of the extension on every server (contract 0.18.0). */
export const useApproximateAggregates = (
  name: MaybeRefOrGetter<string>,
  enabled: MaybeRefOrGetter<boolean> = true,
) =>
  useQuery({
    queryKey: computed(() => keys.approximateAggregates(toValue(name))),
    queryFn: () => endpoints.getApproximateAggregates(toValue(name)),
    enabled: computed(() => toValue(enabled)),
    refetchInterval: every(POLL.normal),
  })

/** The atomic visibility state of a database: mode, readiness per node, what blocks, metrics, the kill switch (contract 0.51.0, phase 8, not released). */
export const useAtomicVisibility = (name: MaybeRefOrGetter<string>) =>
  useQuery({
    queryKey: computed(() => keys.atomicVisibility(toValue(name))),
    queryFn: () => endpoints.getAtomicVisibility(toValue(name)),
    refetchInterval: every(POLL.normal),
  })

/**
 * The time-partitioning policy of a table. A table with no policy answers 404; that is an answer (null), not a failure.
 * Any other problem, and 422 unsupported_operation of an older server, stay errors.
 */
export const usePartitionPolicy = (
  db: MaybeRefOrGetter<string>,
  schema: MaybeRefOrGetter<string>,
  table: MaybeRefOrGetter<string>,
  enabled: MaybeRefOrGetter<boolean> = true,
) =>
  useQuery({
    queryKey: computed(() => keys.partitionPolicy(toValue(db), toValue(schema), toValue(table))),
    queryFn: async () => {
      try {
        return await endpoints.getPartitionPolicy(toValue(db), toValue(schema), toValue(table))
      } catch (e) {
        // A 404 for "no policy" is an answer; a 404 that says the table is not on the instance of the manager leader (another
        // shard group) is not: the panel then shows the error and offers no "Set a policy" that would fail the same way.
        if (
          e instanceof ApiError &&
          e.status === 404 &&
          !/another shard group|instance of the manager leader|not on this instance/i.test(
            e.problem.detail ?? '',
          )
        )
          return null
        throw e
      }
    },
    enabled: computed(() => toValue(enabled)),
    refetchInterval: every(POLL.normal),
  })

/** The runs of the policy of a table, newest first (the actions of a listed run are empty: read the run for them). */
export const usePartitionRuns = (
  db: MaybeRefOrGetter<string>,
  schema: MaybeRefOrGetter<string>,
  table: MaybeRefOrGetter<string>,
  enabled: MaybeRefOrGetter<boolean> = true,
) =>
  useQuery({
    queryKey: computed(() => keys.partitionRuns(toValue(db), toValue(schema), toValue(table))),
    queryFn: () =>
      fetchAllPages((cursor) =>
        endpoints.listPartitionPolicyRuns(
          toValue(db),
          toValue(schema),
          toValue(table),
          cursor ? { cursor } : {},
        ),
      ),
    enabled: computed(() => toValue(enabled)),
    refetchInterval: every(POLL.normal),
  })

/** One run with its actions. */
export const usePartitionRun = (
  db: MaybeRefOrGetter<string>,
  schema: MaybeRefOrGetter<string>,
  table: MaybeRefOrGetter<string>,
  id: MaybeRefOrGetter<number | null>,
) =>
  useQuery({
    queryKey: computed(() =>
      keys.partitionRun(toValue(db), toValue(schema), toValue(table), toValue(id) ?? -1),
    ),
    queryFn: () =>
      endpoints.getPartitionPolicyRun(
        toValue(db),
        toValue(schema),
        toValue(table),
        toValue(id) as number,
      ),
    enabled: computed(() => toValue(id) !== null),
    refetchInterval: every(POLL.normal),
  })

export const useDatabase = (name: MaybeRefOrGetter<string>) =>
  useQuery({
    queryKey: computed(() => keys.database(toValue(name))),
    queryFn: () => endpoints.getDatabase(toValue(name)),
    refetchInterval: every(POLL.normal),
  })

export const useTables = (name: MaybeRefOrGetter<string>) =>
  useQuery({
    queryKey: computed(() => keys.tables(toValue(name))),
    queryFn: () =>
      fetchAllPages((cursor) => endpoints.listTables(toValue(name), cursor ? { cursor } : {})),
  })

/** All schemas of a database (follows cursors). */
export const useSchemas = (name: MaybeRefOrGetter<string>) =>
  useQuery({
    queryKey: computed(() => keys.schemas(toValue(name))),
    queryFn: async () => {
      const out: Awaited<ReturnType<typeof endpoints.listSchemas>>['items'] = []
      let cursor: string | undefined
      do {
        const page = await endpoints.listSchemas(toValue(name), cursor ? { cursor } : {})
        out.push(...page.items)
        cursor = page.nextCursor ?? undefined
      } while (cursor)
      return out
    },
    refetchInterval: every(15_000),
  })

export const useSchemaDetail = (name: MaybeRefOrGetter<string>, schema: MaybeRefOrGetter<string>) =>
  useQuery({
    queryKey: computed(() => keys.schema(toValue(name), toValue(schema))),
    queryFn: () => endpoints.getSchema(toValue(name), toValue(schema)),
  })

export const useDrainPreview = (id: MaybeRefOrGetter<string>) =>
  useQuery({
    queryKey: computed(() => keys.drainPreview(toValue(id))),
    queryFn: () => endpoints.previewServerDrain(toValue(id)),
  })

export const useColocationGroups = (name: MaybeRefOrGetter<string | null>) =>
  useQuery({
    queryKey: computed(() => keys.colocation(toValue(name) ?? '')),
    queryFn: () => endpoints.listColocationGroups(toValue(name) ?? ''),
    enabled: computed(() => toValue(name) !== null && toValue(name) !== ''),
  })

/** All buckets of one colocation group (follows cursors until the list ends). */
export const useAllBuckets = (
  name: MaybeRefOrGetter<string | null>,
  colocationId: MaybeRefOrGetter<number | null>,
) =>
  useQuery({
    queryKey: computed(() => keys.buckets(toValue(name) ?? '', toValue(colocationId) ?? -1)),
    enabled: computed(() => !!toValue(name) && toValue(colocationId) !== null),
    refetchInterval: every(POLL.normal),
    queryFn: async () => {
      const db = toValue(name) ?? ''
      const colocation = toValue(colocationId) ?? 0
      let mapVersion = 0
      const all = await fetchAllPages(async (cursor) => {
        const page = await endpoints.listBuckets(db, colocation, { cursor })
        mapVersion = page.mapVersion
        return page
      })
      return { mapVersion, ...all }
    },
  })

export const useBucketDistribution = (
  name: MaybeRefOrGetter<string | null>,
  colocationId: MaybeRefOrGetter<number | undefined>,
) =>
  useQuery({
    queryKey: computed(() => keys.bucketDistribution(toValue(name) ?? '', toValue(colocationId))),
    queryFn: () => endpoints.getBucketDistribution(toValue(name) ?? '', toValue(colocationId)),
    enabled: computed(() => !!toValue(name)),
    refetchInterval: every(POLL.normal),
  })

// --- replication and rebalance ----------------------------------------------------------------

export const useTopology = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: keys.topology,
    queryFn: endpoints.getReplicationTopology,
    refetchInterval: every(POLL.fast),
    enabled: computed(() => toValue(enabled)),
  })

export const useRebalanceStatus = () =>
  useQuery({
    queryKey: keys.rebalance,
    queryFn: endpoints.getRebalanceStatus,
    refetchInterval: (q) =>
      gated(
        q,
        isUnsupported(q.state.error)
          ? false
          : q.state.data?.state === 'running'
            ? 1_500
            : POLL.fast,
      ),
  })

export const useRebalanceReports = () =>
  useQuery({
    queryKey: keys.rebalanceReports,
    queryFn: async () => {
      const page = await endpoints.listRebalanceReports({ limit: 20 })
      return { items: page.items, moreNotShown: !!page.nextCursor }
    },
  })

/**
 * The failover status (contract 0.10.0), fast while a run goes on. It is read only when the role may call it
 * (kingres_stats may not) and not again when the server says it does not know the operation yet.
 */
export const useFailoverStatus = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: keys.failover,
    queryFn: endpoints.getFailoverStatus,
    enabled: computed(() => toValue(enabled)),
    refetchInterval: (q) =>
      gated(
        q,
        isUnsupported(q.state.error)
          ? false
          : q.state.data?.state === 'running'
            ? 1_500
            : POLL.fast,
      ),
  })

/** The past failovers, newest first (the first 20; `moreNotShown` says the server has more). Read only when the role may call it. */
export const useFailoverReports = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: keys.failoverReports,
    queryFn: async () => {
      const page = await endpoints.listFailoverReports({ limit: 20 })
      return { items: page.items, moreNotShown: !!page.nextCursor }
    },
    enabled: computed(() => toValue(enabled)),
    refetchInterval: (q) => gated(q, isUnsupported(q.state.error) ? false : POLL.normal),
  })

/** The extensions installed in a database, as the servers report them (version, schema, state). */
export const useDatabaseExtensions = (name: MaybeRefOrGetter<string>) =>
  useQuery({
    queryKey: computed(() => ['extensions', 'installed', toValue(name)] as const),
    queryFn: () => endpoints.listDatabaseExtensions(toValue(name)),
    refetchInterval: every(POLL.normal),
  })

/** One failover report (a run that is paused or finished). */
export const useFailoverReport = (id: MaybeRefOrGetter<number | null>, poll = false) =>
  useQuery({
    queryKey: computed(() => keys.failoverReport(toValue(id) ?? -1)),
    queryFn: () => endpoints.getFailoverReport(toValue(id) as number),
    enabled: computed(() => toValue(id) !== null),
    refetchInterval: poll ? POLL.fast : false,
  })

// --- tasks, alerts, logs ----------------------------------------------------------------------

export const useTasks = (limit = 50, enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    enabled: computed(() => toValue(enabled)),
    queryKey: [...keys.tasks, limit],
    queryFn: () => endpoints.listTasks({ limit }),
    refetchInterval: every(POLL.fast),
  })

export const useAlerts = (
  state?: 'open' | 'acknowledged' | 'resolved',
  enabled: MaybeRefOrGetter<boolean> = true,
) =>
  useQuery({
    enabled: computed(() => toValue(enabled)),
    queryKey: [...keys.alerts, state ?? 'all'],
    queryFn: () => endpoints.listAlerts({ limit: 100, state }),
    refetchInterval: every(POLL.normal),
  })

/** The latest task that added or removed standbys (0.7.0), newest first; one at most. */
export const useStandbyTask = () =>
  useQuery({
    queryKey: [...keys.tasks, 'standby'],
    queryFn: () => endpoints.listTasks({ kind: 'standby.reconcile', limit: 1 }),
    refetchInterval: every(POLL.fast),
  })

export const useMetric = (metric: MetricName, rangeMinutes = 60, groupBy?: 'server' | 'database') =>
  useQuery({
    queryKey: [...keys.metrics, metric, rangeMinutes, groupBy ?? null],
    queryFn: () => {
      const to = new Date()
      const from = new Date(to.getTime() - rangeMinutes * 60_000)
      return endpoints.queryMetrics({
        metric,
        from: from.toISOString(),
        to: to.toISOString(),
        step: Math.max(15, Math.floor((rangeMinutes * 60) / 120)),
        groupBy,
      })
    },
    refetchInterval: every(POLL.normal),
    staleTime: 10_000,
  })

// --- security, ledger -------------------------------------------------------------------------

export const useRoles = (search?: MaybeRefOrGetter<string>) =>
  useQuery({
    queryKey: computed(() => [...keys.roles, toValue(search) ?? '']),
    queryFn: () =>
      fetchAllPages((cursor) =>
        endpoints.listRoles({ limit: 500, search: toValue(search) || undefined, cursor }),
      ),
  })

export const useClusterRoles = () =>
  useQuery({ queryKey: keys.clusterRoles, queryFn: endpoints.listClusterRoles, staleTime: 60_000 })

/**
 * Ledger status of every database that has a ledger. The contract has no 404 for GET /ledger/status,
 * but kingresd 0.2.0-dev answers 404 not_found for it (a known deviation, listed in the README). So
 * that the page still works against it, a 404 is answered by asking each database with a ledger for
 * its own status, which that server does implement.
 */
async function ledgerStatusList() {
  /** Databases whose ledger status could not be read; they are reported, never left out. */
  const unreadable: { databaseName: string; error: unknown }[] = []
  try {
    return { ...(await endpoints.listLedgerStatus()), unreadable }
  } catch (error) {
    if (!(error instanceof ApiError) || error.code !== 'not_found') throw error
    const databases = await endpoints.listDatabases()
    const items = []
    for (const d of databases.items) {
      if (d.ledger.mode === 'off') continue
      try {
        items.push(await endpoints.getLedgerStatus(d.name))
      } catch (e) {
        if (e instanceof ApiError && isSessionLost(e)) throw e
        unreadable.push({ databaseName: d.name, error: e })
      }
    }
    return { items, unreadable }
  }
}

export const useLedgerStatusList = () =>
  useQuery({
    queryKey: keys.ledgerStatus,
    queryFn: ledgerStatusList,
    refetchInterval: every(POLL.normal),
  })

/** 0.11.0: the settings of publication and anchoring (cluster-wide). */
export const useLedgerSettings = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: keys.ledgerSettings,
    queryFn: endpoints.getLedgerSettings,
    refetchInterval: every(POLL.slow),
    enabled: computed(() => toValue(enabled)),
  })

/** 0.11.0: the signing keys of the ledger, their events and the servers that hold them. Public information only. */
export const useLedgerSigning = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: keys.ledgerSigning,
    queryFn: endpoints.getLedgerSigning,
    refetchInterval: every(POLL.normal),
    enabled: computed(() => toValue(enabled)),
  })

/** 0.11.0: the listener and the logs of the publication (a server may answer 422 `unsupported_operation` for now). */
export const useLedgerPublication = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: keys.ledgerPublication,
    queryFn: endpoints.getLedgerPublication,
    refetchInterval: every(POLL.normal),
    enabled: computed(() => toValue(enabled)),
  })

/** 0.36.0: the scheduled audit of the publication (settings and the state of every database; 422 on a server without a publication). */
export const useLedgerPublicationAudit = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: keys.ledgerAudit,
    queryFn: endpoints.getLedgerPublicationAudit,
    refetchInterval: every(POLL.normal),
    enabled: computed(() => toValue(enabled)),
  })

/** 0.11.0: the anchor targets of the cluster (a server may answer 422 `unsupported_operation` for now). */
export const useLedgerAnchorTargets = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: keys.ledgerAnchorTargets,
    queryFn: endpoints.listLedgerAnchorTargets,
    refetchInterval: every(POLL.normal),
    enabled: computed(() => toValue(enabled)),
  })

/** 0.51.0: the witnesses of the ledger with the settings of their policy. */
export const useLedgerWitnesses = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: keys.ledgerWitnesses,
    queryFn: endpoints.listLedgerWitnesses,
    refetchInterval: every(POLL.normal),
    enabled: computed(() => toValue(enabled)),
  })

/** 0.51.0: the notary of the ledger (the switch, the node, every aggregate log with its phase). */
export const useLedgerNotary = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: keys.ledgerNotary,
    queryFn: endpoints.getLedgerNotary,
    refetchInterval: every(POLL.normal),
    enabled: computed(() => toValue(enabled)),
  })

/** 0.51.0: the epoch of the aggregate log of a database (frozen or not). */
export const useLedgerAggregateEpoch = (
  name: MaybeRefOrGetter<string>,
  enabled: MaybeRefOrGetter<boolean> = true,
) =>
  useQuery({
    queryKey: computed(() => keys.ledgerEpoch(toValue(name))),
    queryFn: () => endpoints.getLedgerAggregateEpoch(toValue(name)),
    refetchInterval: every(POLL.normal),
    enabled: computed(() => toValue(name) !== '' && toValue(enabled)),
  })

/** 0.11.0: the client keys of a database (a server may answer 422 `unsupported_operation`: extension older than 0.3, or not built). */
export const useLedgerClientKeys = (name: MaybeRefOrGetter<string>) =>
  useQuery({
    queryKey: computed(() => keys.ledgerClientKeys(toValue(name))),
    queryFn: () => endpoints.listLedgerClientKeys(toValue(name)),
    refetchInterval: every(POLL.normal),
    enabled: computed(() => toValue(name) !== ''),
  })

// --- this server ------------------------------------------------------------------------------

/** The instances of this server; the shell reads it so that the host of the system database is known. */
export const useThisServerInstances = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: [...keys.thisServer, 'instances'],
    queryFn: endpoints.listThisServerInstances,
    refetchInterval: every(POLL.fast),
    enabled: computed(() => toValue(enabled)),
  })

export const useThisServer = () =>
  useQuery({
    queryKey: keys.thisServer,
    queryFn: endpoints.getThisServer,
    refetchInterval: every(POLL.normal),
  })

// --- generic cursor-paged lists ---------------------------------------------------------------

/** A page the list put in its cache in place of one whose cursor the server refused (see below). */
type PagedPage<T> = CursorPage<T> & { cursorRejected?: boolean }

/**
 * A cursor-paged list with "load more". `fetchPage` receives the cursor of the page to load.
 *
 * - A cursor is never stored anywhere but in this query's memory: not in the address, not in
 *   browser storage. A reload or a new session starts at the first page.
 * - A cursor the server refuses (400; since 0.5.0 an old revision's cursor does) is not an error
 *   dead end: the list starts again from the first page and `cursorReset` tells the view to say so.
 * - `completeness` says whether the latest answers were partial (contract 0.5.0).
 */
export function usePagedQuery<T>(
  key: MaybeRefOrGetter<QueryKey>,
  fetchPage: (cursor: string | undefined) => Promise<CursorPage<T>>,
  refetchInterval?: number,
  enabled: MaybeRefOrGetter<boolean> = true,
) {
  const client = useQueryClient()
  const announce = useAnnounce()
  const query = useInfiniteQuery({
    queryKey: computed(() => toValue(key)),
    queryFn: async ({ pageParam }): Promise<PagedPage<T>> => {
      try {
        return await fetchPage(pageParam)
      } catch (error) {
        if (pageParam !== undefined && isRejectedCursor(error))
          return { items: [], nextCursor: null, cursorRejected: true }
        throw error
      }
    },
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.nextCursor ?? undefined,
    refetchInterval: refetchInterval === undefined ? undefined : every(refetchInterval),
    enabled: computed(() => toValue(enabled)),
  })
  // A server may send `items: null` for an empty list (Go nil slice, 0.4.0 check reports): flatMap would make one null item of it (C04).
  const items = computed(() => query.data.value?.pages.flatMap((p) => p.items ?? []) ?? [])
  const completeness = computed(() => mergeCompleteness(query.data.value?.pages ?? []))

  /** True after a refused cursor sent the list back to its first page. */
  const cursorReset = ref(false)
  watch(
    () => query.data.value?.pages.some((p) => p.cursorRejected) ?? false,
    (rejected) => {
      if (!rejected) return
      cursorReset.value = true
      announce('The list started again from the first page.')
      void client.resetQueries({ queryKey: toValue(key), exact: true })
    },
  )
  // Another list (a changed filter) is a new start anyway.
  watch(
    () => toValue(key),
    () => {
      cursorReset.value = false
    },
    { deep: true },
  )
  return {
    query,
    items,
    completeness,
    cursorReset,
    dismissCursorReset: () => {
      cursorReset.value = false
    },
  }
}

// --- configuration (0.8.0) ----------------------------------------------------------------------------

export const useConfigServers = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: keys.configServers,
    queryFn: endpoints.listConfigServers,
    refetchInterval: every(POLL.fast),
    enabled: computed(() => toValue(enabled)),
  })

/** The recovery of each group of one failover (issue 118). */
export const useFailoverRecovery = (id: MaybeRefOrGetter<number>) =>
  useQuery({
    queryKey: computed(() => ['failoverRecovery', toValue(id)] as const),
    queryFn: () => endpoints.getFailoverRecoveryReport(toValue(id)),
  })

/** The drill report of one restore (issue 118). */
export const useRestoreDrill = (id: MaybeRefOrGetter<number>) =>
  useQuery({
    queryKey: computed(() => ['restoreDrill', toValue(id)] as const),
    queryFn: () => endpoints.getRestoreDrill(toValue(id)),
  })

/** The readiness of one configuration change; it is asked again every few seconds until the answer is final (`ready`, `blocked`, `superseded`). */
export const useConfigReadiness = (changeId: MaybeRefOrGetter<number>) =>
  useQuery({
    queryKey: computed(() => ['config', 'readiness', toValue(changeId)] as const),
    queryFn: () => endpoints.getConfigReadiness({ changeId: toValue(changeId) }),
    refetchInterval: (query) => {
      const r = query.state.data?.result
      return r === 'ready' || r === 'blocked' || r === 'superseded' ? false : 3000
    },
  })

/** The numbers of the dashboard card. `enabled` is false for accounts that may not read them. */
export const useConfigSummary = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: keys.configSummary,
    queryFn: endpoints.getConfigSummary,
    refetchInterval: every(POLL.normal),
    enabled: computed(() => toValue(enabled)),
  })

/** Clocks and zones. The Time tab refreshes every 10 seconds and shows when the last measurement was made. */
export const useClusterTime = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: keys.configTime,
    queryFn: endpoints.getClusterTime,
    refetchInterval: every(POLL.normal),
    enabled: computed(() => toValue(enabled)),
  })

/** About 600 names, not paginated; the list changes only with the PostgreSQL build. */
export const useTimeZones = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: keys.timeZones,
    queryFn: endpoints.listTimeZones,
    staleTime: 600_000,
    enabled: computed(() => toValue(enabled)),
  })

export interface ConfigFilters {
  q: string
  category: string
  changed: boolean
  differing: boolean
  pendingRestart: boolean
  state: string
  kind: string
}

/** The parameters, filtered by the server and paged by cursor ("Load more"). */
export const useConfigParameters = (filters: MaybeRefOrGetter<ConfigFilters>) =>
  usePagedQuery(
    () => [...keys.config, 'parameters', toValue(filters)],
    (cursor) => {
      const f = toValue(filters)
      return endpoints.listConfigParameters({
        limit: 50,
        cursor,
        ...(f.q ? { q: f.q } : {}),
        ...(f.category ? { category: f.category } : {}),
        ...(f.changed ? { changed: true } : {}),
        ...(f.differing ? { differing: true } : {}),
        ...(f.pendingRestart ? { pendingRestart: true } : {}),
        ...(f.state ? { state: f.state as 'failed' } : {}),
        ...(f.kind ? { kind: f.kind as 'settable' } : {}),
      })
    },
    POLL.normal,
  )

/** The history of changes, newest first, optionally of one parameter. */
export const useConfigChanges = (name: MaybeRefOrGetter<string>) =>
  usePagedQuery(
    () => [...keys.configChanges, toValue(name)],
    (cursor) =>
      endpoints.listConfigChanges({
        limit: 25,
        cursor,
        ...(toValue(name) ? { name: toValue(name) } : {}),
      }),
    POLL.normal,
  )

// --- extension management (0.35.0, phase 15) -----------------------------------------------------------------------

/** The registry of the extensions this cluster knows (the same for every database). */
export const useExtensionCatalog = () =>
  useQuery({
    queryKey: keys.extensionCatalog,
    queryFn: endpoints.listExtensionCatalog,
    staleTime: 60_000,
  })

/** The extension files of every server, with the digest check. */
export const useExtensionPackages = () =>
  useQuery({
    queryKey: keys.extensionPackages,
    queryFn: endpoints.getExtensionPackages,
    refetchInterval: every(POLL.slow),
  })

/** The catalogue of switches of a database: every registry entry with its blockers. */
export const useExtensionCatalogue = (name: MaybeRefOrGetter<string>) =>
  useQuery({
    queryKey: computed(() => keys.extensionCatalogue(toValue(name))),
    queryFn: () => endpoints.getDatabaseExtensionCatalogue(toValue(name)),
    refetchInterval: every(POLL.normal),
  })

/**
 * The feature set of a database: what is free, in use or locked by an extension. The console uses it only to disable
 * actions with a reason (the SQL level is the guard), so a server that cannot answer (422 unsupported_operation, an older
 * server) or a failed read means "no lock known" for the page that asks, never an error on that page.
 */
export const useFeatureSet = (name: MaybeRefOrGetter<string>) =>
  useQuery({
    queryKey: computed(() => keys.featureSet(toValue(name))),
    queryFn: () => endpoints.getDatabaseFeatureSet(toValue(name)),
    // The server answers 404 for a system database (postgres, the templates), and the browser logs it (issue 82).
    enabled: computed(() => isAskableDatabase(toValue(name))),
    refetchInterval: every(POLL.normal),
    retry: false,
  })

/** The cluster-wide preload list and what each server runs. */
export const usePreloadLibraries = () =>
  useQuery({
    queryKey: keys.preload,
    queryFn: endpoints.getPreloadLibraries,
    refetchInterval: every(POLL.normal),
  })

// --- backup and restore of phase 22 (0.49.0). While the feature is off every one of these but the overview and the settings answers 409
// backup_disabled, so the tabs read the overview first and ask for nothing else until it says `enabled`.

/** The overview: while the feature is off it is `{enabled: false, paused: false}` and nothing else. */
export const useBackupOverview = () =>
  useQuery({
    queryKey: [...keys.backup, 'overview'],
    queryFn: endpoints.getBackupOverview,
    refetchInterval: every(POLL.normal),
  })

export const useBackupSettings = () =>
  useQuery({
    queryKey: [...keys.backup, 'settings'],
    queryFn: endpoints.getBackupSettings,
    refetchInterval: every(POLL.slow),
  })

export const useBackupRepositories = (enabled: MaybeRefOrGetter<boolean> = true) =>
  usePagedQuery(
    () => [...keys.backup, 'repositories'],
    (cursor) => endpoints.listBackupRepositories({ limit: 50, cursor }),
    POLL.normal,
    enabled,
  )

export const useBackupArchive = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    queryKey: [...keys.backup, 'archive'],
    queryFn: endpoints.getBackupArchive,
    refetchInterval: every(POLL.normal),
    enabled: computed(() => toValue(enabled)),
  })

export const useBackupList = (enabled: MaybeRefOrGetter<boolean> = true) =>
  usePagedQuery(
    () => [...keys.backup, 'backups'],
    (cursor) => endpoints.listBackups({ limit: 50, cursor }),
    POLL.normal,
    enabled,
  )

export const useBackupSchedules = (enabled: MaybeRefOrGetter<boolean> = true) =>
  usePagedQuery(
    () => [...keys.backup, 'schedules'],
    (cursor) => endpoints.listBackupSchedules({ limit: 50, cursor }),
    POLL.normal,
    enabled,
  )

export const useRestorePoints = (enabled: MaybeRefOrGetter<boolean> = true) =>
  usePagedQuery(
    () => [...keys.backup, 'points'],
    (cursor) => endpoints.listRestorePoints({ limit: 50, cursor }),
    POLL.normal,
    enabled,
  )

export const useRestores = (enabled: MaybeRefOrGetter<boolean> = true) =>
  usePagedQuery(
    () => [...keys.backup, 'restores'],
    (cursor) => endpoints.listRestores({ limit: 20, cursor }),
    POLL.normal,
    enabled,
  )

/** The lineages: one per shard group, system identifier and repository; an instance made again starts a new one. */
export const useBackupLineages = (enabled: MaybeRefOrGetter<boolean> = true) =>
  usePagedQuery(
    () => [...keys.backup, 'lineages'],
    (cursor) => endpoints.listBackupLineages({ limit: 50, cursor }),
    POLL.slow,
    enabled,
  )

export const useBackupRuns = (enabled: MaybeRefOrGetter<boolean> = true) =>
  usePagedQuery(
    () => [...keys.backup, 'runs'],
    (cursor) => endpoints.listBackupRuns({ limit: 20, cursor }),
    POLL.normal,
    enabled,
  )

// --- upgrade of the cluster from the console (0.39.0, phase 19) ---------------------------------

const upgradeKeys = {
  status: ['upgrade', 'status'] as const,
  settings: ['upgrade', 'settings'] as const,
  releases: ['upgrade', 'releases'] as const,
  keys: ['upgrade', 'keys'] as const,
}
export { upgradeKeys }

/** The state of the upgrade: the state of the cluster (none or mixed), the servers with their versions, the newer release, the run. */
export const useUpgradeStatus = (enabled: MaybeRefOrGetter<boolean> = true) =>
  useQuery({
    enabled: computed(() => toValue(enabled)),
    queryKey: upgradeKeys.status,
    queryFn: endpoints.getUpgradeStatus,
    refetchInterval: every(POLL.normal),
  })

export const useUpgradeSettings = () =>
  useQuery({ queryKey: upgradeKeys.settings, queryFn: endpoints.getUpgradeSettings })

export const useUpgradeReleases = () =>
  useQuery({ queryKey: upgradeKeys.releases, queryFn: endpoints.listUpgradeReleases })

export const useUpgradeKeys = () =>
  useQuery({ queryKey: upgradeKeys.keys, queryFn: endpoints.listUpgradeKeys })
