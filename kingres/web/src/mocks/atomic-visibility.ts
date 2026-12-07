// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Atomic visibility in the mock (contract 0.51.0, phase 8, not released). The mock is the contract in executable form: the stages go up one at a time,
// a refused request carries the problem code and every reason and changes nothing, the change is a 202 with a task of kind `atomicVisibility.setMode`
// (subject: the database), a second request for a database that a task holds is 409 `operation_in_progress`, and the kill switch answers 200, is
// idempotent and lists the servers that have not applied it. The URL switch `?atomic=` (see `applyAtomicSwitch`) reaches the states that are hard to
// reach by hand.
import type { components } from '@/api/schema'
import type { OperationId } from '@/api/operations.generated'
import { accepted, ok, problem, validationFailed, type Handler } from './http'
import { createTask, nowIso, tickTasks, type MockState } from './state'

type S = components['schemas']
type Mode = S['AtomicVisibility']['mode']
type Scope = S['AtomicVisibility']['scope']
type Reason = S['AtomicVisibilityReason']

const MODES: Mode[] = ['off', 'record', 'observe', 'enforce']
const RETENTION_PLUS_WT_S = 63

export interface AtomicState {
  dbs: Record<
    string,
    {
      mode: Mode
      scope: Scope
      clusterReady: boolean
      gapReason: string | null
      readySeconds: number
    }
  >
  kill: { active: boolean; since: string | null; by: string | null }
  knobs: {
    /** A node has kingres_shard 0.10: nothing above off can be set. */
    old: boolean
    /** The group with this id is not ready (a failover without proof). */
    groupNotReady: number | null
    /** A prepare overrun was counted a moment ago: enforce is refused with `av_overrun_recent`. */
    overrun: boolean
    /** The last node does not answer. */
    away: boolean
    /** The kill switch is on and a server has not applied it. */
    killPending: boolean
  }
}

export function atomicOf(s: MockState): AtomicState {
  s.atomic ??= {
    dbs: {},
    kill: { active: false, since: null, by: null },
    knobs: { old: false, groupNotReady: null, overrun: false, away: false, killPending: false },
  }
  return s.atomic
}

const rank = (m: Mode): number => MODES.indexOf(m)

function databaseOf(s: MockState, name: string) {
  const rec = s.databases.find((d) => d.info.name === name)
  if (!rec) throw problem('not_found', `Database "${name}" does not exist.`)
  return rec
}

function dbState(s: MockState, name: string) {
  return (atomicOf(s).dbs[name] ??= {
    mode: 'off',
    scope: 'autocommit',
    clusterReady: false,
    gapReason: null,
    readySeconds: 0,
  })
}

/** The nodes of the mock: one primary per server, and one standby on the next server for the first group. */
function nodes(s: MockState, name: string): S['AtomicVisibilityNode'][] {
  const a = atomicOf(s)
  const st = dbState(s, name)
  const ids = s.servers.map((x) => x.id)
  const out: S['AtomicVisibilityNode'][] = ids.map((id, i) => ({
    nodeId: i + 1,
    shardGroupId: i,
    serverId: id,
    role: 'primary' as const,
    reachable: true,
    version: '0.11',
    mode: st.mode,
    recording: rank(st.mode) >= 1,
    kill: a.kill.active,
    groupReady: rank(st.mode) >= 1 && st.clusterReady && a.knobs.groupNotReady !== i,
    readySeconds: rank(st.mode) >= 1 ? st.readySeconds : 0,
    clusterReady: st.clusterReady,
    settingsMatch: true,
    dtxWindowAction: st.mode === 'enforce' ? ('rollback' as const) : ('count' as const),
    young: false,
    clockAnomaly: false,
    detail: a.knobs.old
      ? 'It lacks what atomic visibility needs: function kingres.av_set_kill(boolean).'
      : null,
  }))
  const last = out[out.length - 1]
  if (a.knobs.away && last) {
    Object.assign(last, {
      reachable: false,
      version: null,
      mode: null,
      recording: null,
      kill: null,
      groupReady: null,
      readySeconds: null,
      clusterReady: null,
      settingsMatch: null,
      dtxWindowAction: null,
      young: null,
      clockAnomaly: null,
      detail: 'connection refused',
    })
  }
  return out
}

function busy(s: MockState, name: string): boolean {
  tickTasks(s)
  return s.tasks.some(
    (r) =>
      r.task.state === 'running' &&
      r.task.subject?.id === name &&
      r.task.kind.startsWith('atomicVisibility.'),
  )
}

const reason = (code: string, object: string, message: string): Reason => ({
  code,
  object,
  message,
})

/** Why the stage `to` is refused now, in the order the manager checks; empty when it is accepted. */
function refusals(s: MockState, name: string, to: Mode, scope: Scope): Reason[] {
  const a = atomicOf(s)
  const st = dbState(s, name)
  const from = st.mode
  if (to === from && !(to === 'enforce' && scope !== st.scope))
    return [
      reason('av_invalid_transition', 'cluster', `The database is in the mode "${from}" already.`),
    ]
  if (rank(to) > rank(from) + 1)
    return [
      reason(
        'av_invalid_transition',
        'cluster',
        `Go up one stage at a time: the next stage after "${from}" is "${MODES[rank(from) + 1]}".`,
      ),
    ]
  const up = rank(to) > rank(from)
  const ns = nodes(s, name)
  const out: Reason[] = []
  for (const n of ns) {
    if (!n.reachable && (up || n.role === 'primary'))
      out.push(
        reason(
          'av_node_unreachable',
          `node ${n.nodeId}`,
          `node ${n.nodeId} did not answer: connection refused.`,
        ),
      )
    else if (a.knobs.old && n.role === 'primary')
      out.push(
        reason(
          'av_objects_missing',
          `node ${n.nodeId}`,
          `node ${n.nodeId} lacks what atomic visibility needs: function kingres.av_set_kill(boolean). Every primary must have these objects before a stage above off.`,
        ),
      )
  }
  if (out.length > 0) return out
  const notReady = (needAge: number): Reason[] => {
    const r: Reason[] = []
    if (!st.clusterReady)
      r.push(
        reason(
          'av_cluster_not_ready',
          'cluster',
          `The cluster is not ready: ${st.gapReason ?? 'recording has not been made continuous yet'}.`,
        ),
      )
    for (const n of ns)
      if (n.groupReady === false)
        r.push(
          reason(
            'av_cluster_not_ready',
            `group ${n.shardGroupId}`,
            `Group ${n.shardGroupId} is not ready (restore).`,
          ),
        )
      else if (needAge > 0 && (n.readySeconds ?? 0) < needAge)
        r.push(
          reason(
            'av_cluster_not_ready',
            `group ${n.shardGroupId}`,
            `Group ${n.shardGroupId} has been ready for ${Math.round(n.readySeconds ?? 0)}s; the next stage needs ${needAge}s of continuous recording.`,
          ),
        )
    return r
  }
  if (from === 'record' && to === 'observe') return notReady(RETENTION_PLUS_WT_S)
  if (from === 'observe' && to === 'enforce') {
    const r = notReady(0)
    if (a.knobs.overrun)
      r.push(
        reason(
          'av_overrun_recent',
          'node 1',
          'node 1 counted a prepare phase longer than the window 1s ago; the window without one must be 4s.',
        ),
      )
    return r
  }
  return []
}

function request(s: MockState, name: string, body: S['SetAtomicVisibilityRequest']) {
  databaseOf(s, name)
  const errors: { field: string; message: string; code?: string }[] = []
  if (!MODES.includes(body.mode))
    errors.push({
      field: '/mode',
      message: 'must be off, record, observe or enforce',
      code: 'enum',
    })
  if (body.scope !== undefined && body.scope !== 'autocommit' && body.scope !== 'statements')
    errors.push({ field: '/scope', message: 'must be autocommit or statements', code: 'enum' })
  if (body.scope === 'statements' && body.mode !== 'enforce')
    errors.push({
      field: '/scope',
      message: 'statements is for the mode enforce only',
      code: 'mismatch',
    })
  if (errors.length > 0) throw validationFailed(errors)
  const st = dbState(s, name)
  const scope: Scope =
    body.scope ?? (body.mode === 'enforce' && st.mode === 'enforce' ? st.scope : 'autocommit')
  if (busy(s, name))
    throw problem(
      'operation_in_progress',
      'A change of the atomic visibility of this database is running; wait for it to end.',
    )
  const why = refusals(s, name, body.mode, scope)
  if (why.length > 0) {
    const first = why[0] as Reason
    throw problem(first.code as never, why.map((r) => r.message).join('; '), {
      reasons: why as never,
    })
  }
  const from = st.mode
  const to = body.mode
  const steps =
    from === 'off' && to === 'record'
      ? [
          'Check every node and the stage',
          'Mark the cluster not ready and wait for every node to acknowledge',
          `Set the mode record at every shard group`,
          'Push the expected settings to every node and wait for the acknowledgements',
          'Wait until recording is continuous, then mark the groups and the cluster ready',
          'Record the change',
        ]
      : from === 'observe' && to === 'enforce'
        ? [
            'Check every node and the stage',
            'Set dtx_window_action to rollback on every node',
            'Push the expected settings to every node and wait for the acknowledgements',
            'Wait for a window without a prepare overrun',
            'Check again and set the mode enforce',
            'Record the change',
          ]
        : to === 'off'
          ? [
              'Check every node and the stage',
              'Mark the cluster not ready and wait for every node to acknowledge',
              'Set the mode off at every shard group',
              'Set dtx_window_action to count on every node',
              'Push the expected settings to every node and wait for the acknowledgements',
              'Record the change',
            ]
          : [
              'Check every node and the stage',
              `Set the mode ${to} at every shard group`,
              'Record the change',
            ]
  return createTask(s, {
    kind: 'atomicVisibility.setMode',
    subject: { type: 'database', id: name },
    steps,
    cancellable: true,
    apply: () => {
      const cur = dbState(s, name)
      cur.mode = to
      cur.scope = scope
      if (to === 'off') {
        cur.clusterReady = false
        cur.gapReason = 'recording of distributed transactions stops'
        cur.readySeconds = 0
      } else if (from === 'off') {
        cur.clusterReady = true
        cur.gapReason = null
        cur.readySeconds = 0
      }
    },
  })
}

function view(s: MockState, name: string): S['AtomicVisibility'] {
  databaseOf(s, name)
  const a = atomicOf(s)
  const st = dbState(s, name)
  const ns = nodes(s, name)
  const next =
    rank(st.mode) < MODES.length - 1 ? (MODES[rank(st.mode) + 1] as Exclude<Mode, 'off'>) : null
  const why = next ? refusals(s, name, next, 'autocommit') : []
  const blockedNode = ns.find((n) => n.groupReady === false)
  const running = s.tasks.find(
    (r) =>
      r.task.state === 'running' &&
      r.task.subject?.id === name &&
      r.task.kind.startsWith('atomicVisibility.'),
  )
  tickTasks(s)
  return {
    database: name,
    mode: st.mode,
    scope: st.scope,
    supported: !a.knobs.old,
    kill: {
      active: a.kill.active,
      since: a.kill.since,
      by: a.kill.by,
      pendingServerIds:
        a.knobs.killPending && a.kill.active ? [s.servers[s.servers.length - 1]?.id ?? ''] : [],
    },
    clusterReady: st.clusterReady,
    gapReason: st.clusterReady ? null : st.gapReason,
    blocking:
      rank(st.mode) < 1
        ? null
        : blockedNode
          ? {
              shardGroupId: blockedNode.shardGroupId,
              nodeId: blockedNode.nodeId,
              serverId: blockedNode.serverId,
              reason: 'notReady',
              message: `Group ${blockedNode.shardGroupId} is not ready (restore).`,
            }
          : !st.clusterReady
            ? {
                shardGroupId: null,
                nodeId: null,
                serverId: null,
                reason: 'clusterNotReady',
                message: `The cluster is not ready: ${st.gapReason ?? 'recording has not been made continuous yet'}.`,
              }
            : null,
    nodes: ns,
    settings: {
      dtxWindowMs: 1000,
      dtxWindowAction: st.mode === 'enforce' ? 'rollback' : 'count',
      slopMs: 500,
      wtMs: 3000,
      waitTimeoutMs: 5000,
      maxRounds: 20,
      youngWaitMs: 6000,
      memberRetentionMs: 60000,
      memberMaxRows: 5_000_000,
      maxParts: 16,
      avoidRepartition: true,
      strict: false,
      expectedSettingsHash: rank(st.mode) >= 1 ? '0123456789abcdef0123456789abcdef' : '',
      settingsValid: true,
      settingsProblems: [],
    },
    metrics:
      rank(st.mode) >= 1
        ? [
            { name: 'dtx_member_rows', labels: {}, value: 12840 },
            { name: 'dtx_window_overrun_total', labels: {}, value: a.knobs.overrun ? 3 : 0 },
            ...(rank(st.mode) >= 2
              ? [{ name: 'av_shadow_violations_total', labels: {}, value: 41 }]
              : []),
            ...(st.mode === 'enforce'
              ? [
                  { name: 'av_validations_total', labels: { result: 'ok' }, value: 90210 },
                  { name: 'av_errors_total', labels: { sqlstate: 'KS031' }, value: 2 },
                ]
              : []),
          ]
        : [],
    switch: { nextMode: next, allowed: next !== null && why.length === 0, reasons: why },
    taskId: running ? running.task.id : null,
    partial: a.knobs.away,
  }
}

function setKill(s: MockState, on: boolean): S['AtomicVisibilityKill'] {
  const a = atomicOf(s)
  if (a.kill.active !== on || a.kill.since === null) {
    a.kill = { active: on, since: nowIso(), by: s.session?.username ?? 'system' }
  }
  return {
    ...a.kill,
    pendingServerIds: a.knobs.killPending && on ? [s.servers[s.servers.length - 1]?.id ?? ''] : [],
  }
}

export function atomicVisibilityHandlers(): Partial<Record<OperationId, Handler>> {
  return {
    getAtomicVisibility: (c) => ok(view(c.s, c.params.databaseName ?? '')),
    setAtomicVisibility: (c) =>
      accepted(
        request(
          c.s,
          c.params.databaseName ?? '',
          (c.body ?? {}) as S['SetAtomicVisibilityRequest'],
        ),
      ),
    killAtomicVisibility: (c) => ok(setKill(c.s, true)),
    unkillAtomicVisibility: (c) => ok(setKill(c.s, false)),
  }
}

export const ATOMIC_VISIBILITY_OPERATIONS: OperationId[] = [
  'getAtomicVisibility',
  'setAtomicVisibility',
  'killAtomicVisibility',
  'unkillAtomicVisibility',
]

/**
 * The URL switch `?atomic=<a>,<b>,...` (development and tests):
 * observing  shop is in observe with every group ready for an hour; enforcing: the same in enforce
 * recording  shop is in record, ready for 20 s (observe is not allowed yet)
 * old        a node has kingres_shard 0.10 (the cluster is unsupported)
 * notready   group 1 is not ready after a failover
 * overrun    a prepare phase overran the window a moment ago
 * away       the last node does not answer
 * kill       the kill switch is on; killpending: a server has not applied it
 */
export function applyAtomicSwitch(entry: string, s: MockState): void {
  const a = atomicOf(s)
  const seed = (mode: Mode, seconds: number) => {
    const st = dbState(s, 'shop')
    st.mode = mode
    st.clusterReady = true
    st.gapReason = null
    st.readySeconds = seconds
  }
  if (entry === 'observing') seed('observe', 3600)
  if (entry === 'enforcing') seed('enforce', 3600)
  if (entry === 'recording') seed('record', 20)
  if (entry === 'old') a.knobs.old = true
  if (entry === 'notready') a.knobs.groupNotReady = 1
  if (entry === 'overrun') a.knobs.overrun = true
  if (entry === 'away') a.knobs.away = true
  if (entry === 'kill') a.kill = { active: true, since: nowIso(), by: 'admin' }
  if (entry === 'killpending') a.knobs.killPending = true
}
