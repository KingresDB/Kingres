// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Plumbing for the mock API: the state singleton, problem responses, pagination, and the wrapper
// that applies the same rules the real server has (setup state, session, CSRF, role from the
// contract, "not implemented" answers) before an operation handler runs.
import { http, HttpResponse, delay, type HttpHandler } from 'msw'
import { API_BASE_PATH } from '@/api/client'
import { auditActions, operations, type OperationId } from '@/api/operations.generated'
import { canCall } from '@/api/roles'
import type { AuditAction, Problem, ProblemCode, Task } from '@/api/types'
import { syncLedgerAlerts } from './ledger-view'
import { createMockState, mockConfig, tickTasks, tickHa, findTask, type MockState } from './state'
import { resetTransferSwitches } from './transfer-data'
import { resetBackupMock } from './backup'
import { cdcSwitches, cdcTest } from './cdc-data'
import { requestValidation, validateRequest } from './validate'

let state: MockState = createMockState()

export function getState(): MockState {
  return state
}

/** Replaces the mock cluster with a fresh one (tests call this before each case). */
export function resetMockState(options: { uninitialized?: boolean } = {}): MockState {
  state = createMockState(options)
  mockConfig.unsupported.clear()
  requestValidation.enabled = true
  mockConfig.commit = '0123456789abcdef0123456789abcdef01234567'
  mockConfig.partial = null
  mockConfig.rejectCursors = false
  mockConfig.caUnavailable = false
  mockConfig.preloadVisible = false
  mockConfig.caEscrow = { enabled: false, generation: 0, scenario: null }
  mockConfig.internalApiDisabled = false
  mockConfig.setupFingerprintVisible = true
  mockConfig.hostileSetupText = null
  mockConfig.omitSetupDetail = false
  mockConfig.auditUnwritable = false
  mockConfig.incompleteLedger = false
  mockConfig.ledgerStatusCoverage = 'local'
  mockConfig.clientAddress = '203.0.113.7'
  resetBackupMock()
  mockConfig.workbenchBusy = false
  mockConfig.leaderLost = false
  mockConfig.leaseAbsent = false
  mockConfig.failoverDataLoss = false
  mockConfig.failoverNeedsDecision = false
  mockConfig.failoverBlock = null
  mockConfig.failoverFailStep = null
  mockConfig.failoverSlow = false
  mockConfig.failoverMap = false
  mockConfig.failoverGraceful = false
  mockConfig.failoverOld = null
  mockConfig.failoverSwitchoverBehind = false
  mockConfig.failoverWarnings = false
  mockConfig.tableFail = null
  mockConfig.tableSlow = false
  mockConfig.tableBusy = false
  mockConfig.tableBlocked = false
  mockConfig.tableVerifyFails = false
  mockConfig.tablePending = false
  mockConfig.tableUndoMs = 1500
  mockConfig.tableUndoFails = false
  mockConfig.tableForeignKeys = []
  mockConfig.failoverNoPlan = false
  mockConfig.failoverReadiness = {}
  mockConfig.anchorTest = null
  mockConfig.anchorRefuse = null
  mockConfig.clientLegacy = false
  mockConfig.clientNoSsl = false
  mockConfig.clientRefuse = null
  mockConfig.bundleExpired = false
  mockConfig.opsRefuse = null
  mockConfig.clientEntryPoint = false
  mockConfig.suspectMs = 5000
  mockConfig.failureMs = 10000
  mockConfig.syncGraceMs = 30000
  mockConfig.leaseDurationMs = 10000
  mockConfig.defaultStatementTimeoutMs = 30000
  resetTransferSwitches()
  cdcSwitches.sealed = true
  cdcSwitches.packageMissing = false
  cdcTest.code = 'ok'
  return state
}

const STATUS: Record<ProblemCode, number> = {
  cdc_disabled: 403,
  mirror_active: 409,
  source_in_use: 409,
  mirror_targets_database: 409,
  cutover_not_ready: 409,
  cutover_open: 409,
  settings_not_applicable: 409,
  cutover_not_level: 409,
  finish_committed: 409,
  not_blocked_by_truncate: 409,
  resnapshot_required: 409,
  driver_changed: 409,
  position_lost: 409,
  restore_unsafe: 409,
  verification_failed: 422,
  fk_unresolved: 422,
  owner_role_invalid: 422,
  secret_rebind_required: 422,
  durability_async: 422,
  ack_required: 422,
  package_missing: 422,
  driver_missing: 422,
  runner_incompatible: 422,
  source_not_ready: 422,
  source_version_unsupported: 422,
  type_refused: 422,
  tables_without_key: 422,
  name_collision: 422,
  snapshot_too_long: 422,
  not_available_in_container: 422,
  runner_unavailable: 503,
  runner_memory_unavailable: 503,
  bad_request: 400,
  validation_failed: 400,
  unauthenticated: 401,
  invalid_credentials: 401,
  session_expired: 401,
  setup_token_invalid: 401,
  csrf_token_invalid: 403,
  forbidden: 403,
  not_found: 404,
  method_not_allowed: 405,
  conflict: 409,
  already_exists: 409,
  immutable_field: 409,
  rebalance_in_progress: 409,
  operation_in_progress: 409,
  task_not_cancellable: 409,
  last_admin: 409,
  role_in_use: 409,
  optimistic_lock_failed: 409,
  no_replica_available: 409,
  instance_already_running: 409,
  instance_already_stopped: 409,
  server_owns_buckets: 409,
  server_hosts_map_group: 409,
  last_server: 409,
  server_group_not_empty: 409,
  ledger_entry_pending: 409,
  system_database_stopped: 503,
  certificate_revoked: 409,
  certificate_authority_unavailable: 503,
  internal_api_disabled: 409,
  config_parameter_unknown: 404,
  config_parameter_managed: 422,
  config_parameter_refused: 422,
  config_level_not_allowed: 422,
  config_value_below_floor: 422,
  config_change_superseded: 409,
  config_restart_order_conflict: 409,
  nothing_pending: 409,
  nothing_to_rebalance: 409,
  rebalance_not_running: 409,
  cluster_inconsistent: 409,
  version_mismatch: 409,
  failover_in_progress: 409,
  group_degraded: 409,
  failover_needs_decision: 409,
  lease_settings_differ: 409,
  ledger_not_published: 409,
  origin_prefix_locked: 409,
  signing_key_missing: 409,
  last_signing_key: 409,
  chain_not_diverged: 409,
  ledger_witness_policy_invalid: 422,
  ledger_epoch_refused: 409,
  table_not_eligible: 422,
  extension_unavailable: 422,
  extension_version_mismatch: 409,
  sketch_hash_mismatch: 409,
  extension_missing: 409,
  conversion_refused: 409,
  partition_policy_conflict: 409,
  extension_not_listed: 422,
  extension_refused: 422,
  server_requirement_missing: 409,
  extension_has_dependents: 409,
  feature_locked: 409,
  preload_rolled_back: 409,
  clone_snapshot_disabled: 403,
  source_busy: 409,
  database_task_running: 409,
  database_closed: 409,
  closure_task_running: 409,
  closure_deadline: 409,
  plan_changed: 409,
  shared_blocks_required: 409,
  servers_mixed_versions: 409,
  in_doubt_transactions: 409,
  layout_changed: 409,
  server_unreachable: 409,
  sync_apply_in_use: 409,
  ledger_in_use: 409,
  extension_version_required: 409,
  standby_replay_too_long: 409,
  copy_speed_not_measured: 409,
  tablespace_in_use: 409,
  truncate_trigger_present: 409,
  snapshot_limit: 409,
  snapshot_not_ready: 409,
  topology_changed: 409,
  settings_changed: 409,
  logical_slots_present: 409,
  table_is_ledger: 409,
  table_not_supported: 409,
  table_has_code: 409,
  table_referenced: 409,
  table_changed: 409,
  table_has_snapshots: 409,
  restore_violates_constraints: 409,
  restore_count_mismatch: 409,
  backup_disabled: 409,
  backup_setting_conflict: 422,
  repository_belongs_to_another_cluster: 409,
  repository_unreachable: 409,
  repository_on_data_disk: 409,
  schedule_interval_too_short: 422,
  wal_device_choice_required: 409,
  wal_device_too_small: 409,
  target_not_allowed: 422,
  archive_gap: 409,
  plan_stale: 409,
  restore_in_progress: 409,
  new_name_exists: 409,
  repository_in_use: 409,
  scratch_no_room: 409,
  restore_promoted: 409,
  older_generation: 409,
  credentials_missing: 409,
  key_check_failed: 422,
  key_sheet_unchecked: 409,
  backup_archive_waiting: 409,
  repository_full: 409,
  engine_major_mismatch: 409,
  warmup_disabled: 409,
  warmup_setting_conflict: 422,
  warm_budget_exceeded: 409,
  table_not_warmable: 409,
  newest_not_supported: 409,
  policy_binding_ok: 409,
  adopt_stale: 409,
  table_not_found: 409,
  revision_conflict: 409,
  warmup_run_in_progress: 409,
  warmup_run_finished: 409,
  warmup_no_target: 409,
  extension_untrusted: 409,
  warmup_busy: 503,
  advice_stale: 409,
  advice_cannot_fit: 409,
  memory_lowering_not_acknowledged: 409,
  memory_override_present: 409,
  memory_shares_present: 409,
  memory_change_staged: 409,
  nothing_staged: 409,
  preload_worker_slots: 409,
  wal_directory_unusable: 409,
  wal_move_system_database: 409,
  wal_move_switchover_required: 409,
  wal_move_in_progress: 409,
  warmup_database_off: 409,
  memory_ceiling_exceeded: 409,
  memory_overcommitted: 409,
  autoprewarm_not_available: 409,
  secret_generation_mismatch: 409,
  secret_in_use: 409,
  secret_servers_unavailable: 409,
  cluster_upgrade_in_progress: 409,
  upgrade_in_progress: 409,
  upgrade_blocked: 409,
  upgrade_check_unavailable: 409,
  upgrade_fetch_unavailable: 409,
  upgrade_not_consistent: 409,
  key_withdrawn: 409,
  statement_invalid: 422,
  use_cancel_upgrade: 422,
  upgrade_upload_order: 409,
  adoption_refused: 409,
  no_cluster_role: 403,
  data_transfer_disabled: 403,
  insecure_transport: 403,
  transfer_quota_exceeded: 409,
  upload_incomplete: 409,
  upload_offset_mismatch: 409,
  chunk_too_large: 413,
  upload_checksum_mismatch: 422,
  import_header_mismatch: 422,
  import_ledger_policy: 422,
  import_too_large: 422,
  import_end_marker: 422,
  export_untrusted_code: 422,
  export_not_readable: 422,
  large_objects_present: 422,
  schema_unrecognised: 422,
  archive_invalid: 422,
  archive_incompatible: 422,
  archive_statement_refused: 422,
  ledger_restart_not_acknowledged: 422,
  av_objects_missing: 422,
  av_node_unreachable: 409,
  av_cluster_not_ready: 409,
  av_settings_differ: 409,
  av_window_action: 409,
  av_overrun_recent: 409,
  av_prepared_too_old: 409,
  av_invalid_transition: 409,
  av_ack_timeout: 409,
  live_transfer_disabled: 403,
  transfer_in_progress: 409,
  credential_seal_unavailable: 422,
  address_refused: 422,
  connection_in_use: 409,
  transfer_connection_failed: 422,
  preflight_failed: 422,
  preflight_stale: 409,
  transfer_not_ready: 409,
  acknowledgement_missing: 422,
  target_unreachable: 409,
  insufficient_disk: 409,
  no_receiving_server: 409,
  replicas_cannot_be_kept: 409,
  bucket_busy: 409,
  split_unsupported: 422,
  sharding_mode_in_use: 409,
  schema_not_distributable: 422,
  schema_pinned: 409,
  schema_move_in_progress: 409,
  unprocessable: 422,
  sql_error: 422,
  unsupported_operation: 422,
  node_state_invalid: 422,
  rate_limited: 429,
  workbench_busy: 429,
  node_uninitialized: 503,
  map_group_unavailable: 503,
  leader_unavailable: 503,
  quorum_unavailable: 503,
  service_unavailable: 503,
  internal_error: 500,
}

const TITLES: Partial<Record<ProblemCode, string>> = {
  validation_failed: 'Validation failed',
  not_found: 'Not found',
  unsupported_operation: 'Operation not supported',
}

/** Thrown by handlers to answer with a Problem. */
export class MockProblem extends Error {
  constructor(
    readonly code: ProblemCode,
    detail?: string,
    readonly extra: Partial<Problem> = {},
  ) {
    super(detail ?? code)
  }

  toProblem(requestId: string): Problem {
    return {
      type: `https://kingresdb.example/problems/${this.code.replace(/_/g, '-')}`,
      title: TITLES[this.code] ?? this.code.replace(/_/g, ' '),
      status: STATUS[this.code],
      code: this.code,
      detail: this.message === this.code ? undefined : this.message,
      requestId,
      ...this.extra,
    }
  }
}

export const problem = (
  code: ProblemCode,
  detail?: string,
  extra?: Partial<Problem>,
): MockProblem => new MockProblem(code, detail, extra)

export const validationFailed = (
  errors: { field: string; message: string; code?: string }[],
): MockProblem =>
  new MockProblem('validation_failed', 'One or more fields are not valid.', { errors })

export interface Reply {
  status: number
  body?: unknown
  /** A JSON text sent byte for byte (a document that a verifier reads must not be re-serialized). */
  rawJson?: string
  /** Bytes sent as they are (an archive, an evidence file); `Content-Type` comes from `headers`. */
  rawBody?: Uint8Array
  /** A body that is sent as it is read, and can end early or fail (a download that breaks). */
  stream?: ReadableStream<Uint8Array>
  /** The connection breaks: the client gets no HTTP response at all. */
  networkError?: boolean
  headers?: Record<string, string>
}

export const ok = (body: unknown): Reply => ({ status: 200, body })
export const created = (body: unknown): Reply => ({ status: 201, body })
export const noContent = (): Reply => ({ status: 204 })
export const accepted = (task: Task): Reply => ({
  status: 202,
  body: task,
  headers: { Location: `${API_BASE_PATH}/tasks/${task.id}` },
})

export interface Ctx {
  s: MockState
  params: Record<string, string>
  url: URL
  request: Request
  body: unknown
}

export type Handler = (ctx: Ctx) => Reply | Promise<Reply>

const SETUP_OPS = new Set<OperationId>([
  'getHealth',
  'getReadiness',
  'getNodeState',
  'checkSetupToken',
  'initCluster',
  'joinCluster',
])
const MUTATING = new Set(['POST', 'PUT', 'PATCH', 'DELETE'])

/** Returns `limit` items from the cursor position and the cursor of the next page. */
export function paginate<T>(items: T[], url: URL): { items: T[]; nextCursor: string | null } {
  const limit = Math.min(500, Math.max(1, Number(url.searchParams.get('limit') ?? 50)))
  const cursor = url.searchParams.get('cursor')
  if (cursor && mockConfig.rejectCursors)
    throw problem(
      'bad_request',
      'The cursor is not valid: it was issued by another revision of the API.',
    )
  const offset = cursor ? Number(atob(cursor)) : 0
  const page = items.slice(offset, offset + limit)
  const next = offset + limit < items.length ? btoa(String(offset + limit)) : null
  return { items: page, nextCursor: next }
}

function toMswPath(path: string): string {
  return `*${API_BASE_PATH}${path.replace(/\{(\w+)\}/g, ':$1')}`
}

let requestCounter = 0

/** Registers one operation. Method and path come from the contract, not from this file. */
export function register(operationId: OperationId, handler: Handler): HttpHandler {
  const op = operations[operationId]
  const method = op.method.toLowerCase() as 'get' | 'post' | 'put' | 'patch' | 'delete'
  return http[method](toMswPath(op.path), async ({ request, params }) => {
    const requestId = `mock-${++requestCounter}`
    if (mockConfig.latencyMs > 0) await delay(mockConfig.latencyMs)
    const s = getState()
    tickTasks(s)
    tickHa(s)
    syncLedgerAlerts(s)
    try {
      precheck(s, operationId, request)
      const dryRun = new URL(request.url).searchParams.get('dryRun') === 'true'
      // Contract 0.6.0: an audited mutation is refused before anything is done when the audit log cannot be written.
      if (
        mockConfig.auditUnwritable &&
        MUTATING.has(request.method) &&
        !dryRun &&
        operationId !== 'login' &&
        AUDIT_ACTIONS.includes(operationId)
      )
        throw problem(
          'service_unavailable',
          'The audit log cannot be written; nothing was changed.',
        )
      if (mockConfig.unsupported.has(operationId)) {
        throw problem(
          'unsupported_operation',
          'This operation is not implemented by this server version.',
        )
      }
      let body: unknown = undefined
      let hasBody = false
      if (MUTATING.has(request.method) && request.headers.get('content-type')?.includes('json')) {
        body = await request.json().catch(() => {
          throw problem('bad_request', 'The request body is not valid JSON.')
        })
        hasBody = true
      }
      // The request must conform to the contract (body and query), as the real server checks it:
      // a console that sends what the server refuses fails here too.
      if (requestValidation.enabled) {
        const issues = validateRequest(operationId, body, hasBody, new URL(request.url))
        if (issues.length > 0) {
          // A handler has its own, finer rules (names the field and the reason as the server does): when it
          // refuses the request itself, its answer stands. When it takes a request the contract refuses, the
          // contract wins; this is the bug of the console that the validation exists to find.
          // Known limit: a handler that takes such a request has changed the mock state (the mock keeps parts of it beside
          // the state by its identity, so the handler cannot run on a copy), and the refusals of the handlers carry the
          // field names of the server that tests assert, so the contract cannot simply refuse first.
          await handler({
            s,
            params: Object.fromEntries(Object.entries(params).map(([k, v]) => [k, String(v)])),
            url: new URL(request.url),
            request,
            body,
          })
          throw validationFailed(issues)
        }
      }
      const flat: Record<string, string> = {}
      // MSW has already percent-decoded the path parameters; decoding them again would change
      // every name that contains a percent sign.
      for (const [k, v] of Object.entries(params)) flat[k] = String(v)
      const reply = await handler({ s, params: flat, url: new URL(request.url), request, body })
      // A dry run changes nothing and writes no audit event.
      if (MUTATING.has(request.method) && operationId !== 'login' && !dryRun)
        audit(
          s,
          operationId,
          flat,
          reply.status,
          reply.status === 202 ? ((reply.body as Task | undefined)?.id ?? null) : null,
        )
      const headers = { 'X-Request-Id': requestId, ...reply.headers }
      if (reply.networkError) return HttpResponse.error()
      if (reply.stream !== undefined)
        return new HttpResponse(reply.stream, { status: reply.status, headers })
      if (reply.rawJson !== undefined)
        return new HttpResponse(reply.rawJson, {
          status: reply.status,
          headers: { ...headers, 'Content-Type': 'application/json' },
        })
      if (reply.rawBody !== undefined)
        return new HttpResponse(reply.rawBody as BodyInit, { status: reply.status, headers })
      if (reply.status === 204 || reply.body === undefined)
        return new HttpResponse(null, { status: reply.status, headers })
      return HttpResponse.json(reply.body as Record<string, unknown>, {
        status: reply.status,
        headers,
      })
    } catch (error) {
      if (error instanceof MockProblem) {
        return HttpResponse.json(error.toProblem(requestId) as unknown as Record<string, unknown>, {
          status: STATUS[error.code],
          headers: {
            'Content-Type': 'application/problem+json',
            'X-Request-Id': requestId,
            ...(error.code === 'system_database_stopped' ? { 'Retry-After': '10' } : {}),
            ...(error.code === 'workbench_busy' ? { 'Retry-After': '2' } : {}),
            ...(error.code === 'rate_limited' ? { 'Retry-After': '10' } : {}),
            ...(error.code === 'leader_unavailable' ? { 'Retry-After': '5' } : {}),
          },
        })
      }
      throw error
    }
  })
}

/**
 * The operations that work while the system database is stopped (0.6.0). All of them need a session this
 * server checked before the stop (here: the one the mock holds); without one the answer is the 503.
 */
const WORKS_WHILE_STOPPED = new Set<OperationId>([
  'startThisServerInstance',
  'getSession',
  'listThisServerInstances',
])

/** Operations that need no session check against the leader (contract 0.7.0, `leader_unavailable`). */
const LEADER_FREE = new Set<OperationId>([
  'getHealth',
  'getReadiness',
  'getNodeState',
  'getSession',
  'startThisServerInstance',
  'listThisServerInstances',
])

/** Setup state, authentication, CSRF and role checks. */
/** Answered by a server that is stopped on purpose or resetting; these keep answering. */
const ALWAYS_UP = new Set<OperationId>(['getHealth', 'getReadiness', 'getNodeState'])

function precheck(s: MockState, operationId: OperationId, request: Request): void {
  const role = operations[operationId].role
  if (s.leave) {
    if (Date.now() >= s.leave.until) {
      // The server finished resetting itself: it is uninitialized and has no sessions.
      s.leave = null
      s.node.state = 'uninitialized'
      s.session = null
    } else if (!ALWAYS_UP.has(operationId)) {
      throw problem('service_unavailable', 'The server is resetting after it left the cluster.')
    }
  }
  if (
    s.systemDatabaseStopped &&
    !ALWAYS_UP.has(operationId) &&
    !(WORKS_WHILE_STOPPED.has(operationId) && (s.session !== null || SETUP_OPS.has(operationId)))
  )
    throw problem(
      'system_database_stopped',
      'The instance that hosts the system database is stopped. Start it with startThisServerInstance.',
    )
  if (s.node.state === 'uninitialized') {
    if (SETUP_OPS.has(operationId)) return
    // GET /tasks/{id} is not available here: setup progress is read from GET /setup/state.
    throw problem('node_uninitialized')
  }
  if (role === 'none') return
  // 0.7.0: a follower that has not heard the leader for the leader-loss bound refuses what needs a session check.
  // The probes, the node state, `getSession` (it answers from memory) and the start of a stopped instance still work.
  if (mockConfig.leaderLost && !LEADER_FREE.has(operationId))
    throw problem(
      'leader_unavailable',
      'This server has not heard from the manager leader for longer than the leader-loss bound.',
    )
  if (!s.session) throw problem('unauthenticated')
  if (new Date(s.session.expiresAt).getTime() < Date.now()) {
    s.session = null
    throw problem('session_expired')
  }
  if (MUTATING.has(request.method) && request.headers.get('X-CSRF-Token') !== s.session.csrfToken) {
    throw problem('csrf_token_invalid')
  }
  if (!canCall(s.session.clusterRoles, operationId)) throw problem('forbidden')
}

const AUDIT_ACTIONS: readonly string[] = auditActions

function audit(
  s: MockState,
  operationId: OperationId,
  params: Record<string, string>,
  status: number,
  taskId: number | null = null,
): void {
  // Only operations in the closed AuditAction enum are audited (not plans, proofs or token checks).
  if (!AUDIT_ACTIONS.includes(operationId)) return
  const [resourceType, resourceId] = Object.entries(params)[0] ?? []
  s.audit.unshift({
    id: s.nextAuditId++,
    timestamp: new Date().toISOString(),
    actor: s.session?.username ?? 'setup',
    source: 'panel',
    serverId: '10.0.0.11',
    action: operationId as AuditAction,
    resourceType: resourceType?.replace(/(Id|Name)$/, ''),
    resourceId,
    outcome: status < 400 ? 'success' : 'failure',
    taskId,
  })
}

/** Looks up a task and checks that it exists (used by several handlers). */
export function requireTask(s: MockState, id: number) {
  const rec = findTask(s, id)
  if (!rec) throw problem('not_found', `Task ${id} does not exist.`)
  return rec
}
