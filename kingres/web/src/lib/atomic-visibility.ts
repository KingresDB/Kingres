// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Atomic visibility of distributed transactions in the console (contract 0.51.0, phase 8; not released): the words for the stages, what each stage
// changes, the state of a node, what blocks, and the reasons of a refusal. Pure functions, no Vue.
import { ApiError } from '@/api/problem'
import type {
  AtomicVisibility,
  AtomicVisibilityBlocking,
  AtomicVisibilityMetric,
  AtomicVisibilityNode,
  AtomicVisibilityReason,
} from '@/api/types'
import type { StatusMeta } from './status'
import { tolerant } from './status'

export type AvMode = AtomicVisibility['mode']
export type AvScope = AtomicVisibility['scope']

/** The stages, lowest first. */
export const AV_MODES: readonly AvMode[] = ['off', 'record', 'observe', 'enforce']

export const MODE_LABEL: Record<AvMode, string> = {
  off: 'Off',
  record: 'Record',
  observe: 'Observe',
  enforce: 'Enforce',
}

/** What the database does in each stage, in plain words. */
export const MODE_SUMMARY: Record<AvMode, string> = {
  off: 'Nothing is recorded and nothing is checked. Statements that read several shard groups can see a distributed transaction on one group and not on another.',
  record:
    'Every distributed transaction writes a small evidence row at each group. Nothing changes for readers and nothing is rolled back; slow prepare phases are only counted.',
  observe:
    'Statements that read several groups also run the protocol as a shadow and count what it would have done. They are never delayed and never fail.',
  enforce:
    'Statements that read several groups read from validated snapshots, or fail with a clear error. A prepare phase longer than the window is rolled back at the origin.',
}

export const SCOPE_LABEL: Record<AvScope, string> = {
  autocommit: 'Autocommit statements',
  statements: 'Statements of explicit transactions too',
}

export const MODE_BADGE = tolerant({
  off: { tone: 'neutral', icon: '○', label: 'Off' },
  record: { tone: 'info', icon: '●', label: 'Record' },
  observe: { tone: 'info', icon: '◐', label: 'Observe' },
  enforce: { tone: 'ok', icon: '✓', label: 'Enforce' },
} satisfies Record<AvMode, StatusMeta>)

export const rankOf = (m: AvMode): number => AV_MODES.indexOf(m)

/** The next stage up, null in enforce. */
export function nextStage(m: AvMode): AvMode | null {
  const i = rankOf(m)
  return i >= 0 && i < AV_MODES.length - 1 ? (AV_MODES[i + 1] ?? null) : null
}

/** The stages the dialog offers: one up, and every one down (going up skips nothing; going down may skip), and enforce again to change the scope. */
export function offeredStages(current: AvMode): AvMode[] {
  const out: AvMode[] = []
  const up = nextStage(current)
  if (up) out.push(up)
  for (const m of AV_MODES) if (rankOf(m) < rankOf(current)) out.push(m)
  if (current === 'enforce') out.push('enforce')
  return out
}

export interface Consequence {
  /** What the change does, one sentence each. */
  points: string[]
  /** What the operator must know before confirming; empty when nothing. */
  warning: string
}

/** What a change of stage does and what it leaves; the words follow the task of the manager (design 4.1, 9.2). */
export function consequence(from: AvMode, to: AvMode): Consequence {
  if (from === to) {
    return {
      points: ['Changes only the scope of enforce. No settings of the nodes change.'],
      warning: '',
    }
  }
  if (from === 'off' && to === 'record') {
    return {
      points: [
        'The cluster is marked not ready and every primary has to acknowledge it before recording starts.',
        'Recording is switched on at every shard group, and the expected settings are pushed to every node.',
        'The task then waits until recording is continuous (the window has passed and no prepared transaction older than the gap exists) and marks the groups and the cluster ready.',
      ],
      warning:
        'Writers pay one small insert per participant of a distributed transaction. For a few seconds an origin whose settings differ from the expected ones may refuse a distributed write; repeat it.',
    }
  }
  if (from === 'record' && to === 'observe') {
    return {
      points: ['Sets the mode at every shard group. Nothing else changes, and no gap is entered.'],
      warning:
        'Allowed only after recording has run for the retention time plus the window with every group ready.',
    }
  }
  if (from === 'observe' && to === 'enforce') {
    return {
      points: [
        'Sets the action on a prepare overrun to rollback on every node, standbys included, while the mode is still observe.',
        'Waits for a window without an overrun and without an old prepared transaction, checks everything again, and sets enforce.',
      ],
      warning:
        'From then on a distributed transaction whose prepare phase is longer than the window is rolled back, and a statement that cannot be proven consistent fails with an error. If the window does not come in time the task fails and the action goes back to count.',
    }
  }
  if (to === 'off') {
    return {
      points: [
        'The cluster is marked not ready and acknowledged first, then recording stops at every shard group.',
        'The action goes back to count and the expected settings are pushed.',
      ],
      warning:
        'Recording stops, so the evidence is no longer continuous. To use atomic visibility again you climb the stages again; the cluster stays not ready until record has made it ready.',
    }
  }
  return {
    points: [
      'Lowers the mode at every shard group first, then puts the action back to count and pushes the expected settings.',
      'No gap is entered: recording goes on.',
    ],
    warning: '',
  }
}

/** The reasons carried by a refused request (problem `reasons`); an empty list for another error. */
export function reasonsOfError(e: unknown): AtomicVisibilityReason[] {
  if (!(e instanceof ApiError)) return []
  const raw = (e.problem as { reasons?: unknown }).reasons
  if (!Array.isArray(raw)) return []
  return raw.filter(
    (r): r is AtomicVisibilityReason =>
      typeof r === 'object' &&
      r !== null &&
      typeof (r as AtomicVisibilityReason).code === 'string' &&
      typeof (r as AtomicVisibilityReason).message === 'string' &&
      typeof (r as AtomicVisibilityReason).object === 'string',
  )
}

export const BLOCKING_LABEL: Record<AtomicVisibilityBlocking['reason'], string> = {
  unreachable: 'A node does not answer',
  unsupported: 'A node lacks objects of atomic visibility',
  notRecording: 'A node does not record',
  notReady: 'A group is not ready',
  clockAnomaly: 'A node reports a clock anomaly',
  young: 'A node is young (it started or was promoted a moment ago)',
  settingsDiffer: 'A node runs other settings than the cluster expects',
  clusterNotReady: 'The cluster is not ready',
}

export const blockingLabel = (reason: string): string =>
  (BLOCKING_LABEL as Record<string, string>)[reason] ?? reason

/** The state of a node as a badge: icon and words, never colour alone. */
export function nodeBadge(n: AtomicVisibilityNode): StatusMeta {
  if (!n.reachable) return { tone: 'danger', icon: '✖', label: 'Not reachable' }
  if (n.clockAnomaly === true) return { tone: 'danger', icon: '✖', label: 'Clock anomaly' }
  if (n.groupReady === false) return { tone: 'warn', icon: '▲', label: 'Group not ready' }
  if (n.settingsMatch === false) return { tone: 'warn', icon: '▲', label: 'Settings differ' }
  if (n.young === true) return { tone: 'info', icon: 'ⓘ', label: 'Young' }
  if (n.recording === false) return { tone: 'neutral', icon: '○', label: 'Not recording' }
  return { tone: 'ok', icon: '✓', label: 'Ready' }
}

/** The ready time of a group in words. */
export function readyFor(seconds: number | null): string {
  if (seconds === null) return '-'
  if (seconds < 60) return `${Math.round(seconds)} s`
  if (seconds < 3600) return `${Math.floor(seconds / 60)} min`
  return `${(seconds / 3600).toFixed(1)} h`
}

/** The labels of the metrics the page shows first; the others are listed as they come. */
export const METRIC_LABEL: Record<string, string> = {
  av_validations_total: 'Validated statements',
  av_statements_not_covered_total: 'Statements not covered',
  av_rounds_sum: 'Rounds (sum)',
  av_rounds_count: 'Statements with rounds',
  av_wait_seconds_sum: 'Time waited (seconds)',
  av_wait_seconds_count: 'Statements that waited',
  av_errors_total: 'Statements failed',
  av_shadow_violations_total: 'Shadow violations (observe)',
  av_decided_pending_age_seconds: 'Oldest decided and pending transaction (seconds)',
  dtx_member_rows: 'Rows of the evidence table',
  dtx_window_overrun_total: 'Prepare phases over the window',
}

export const metricLabel = (name: string): string => METRIC_LABEL[name] ?? name

/** A metric with its labels as text: `av_errors_total{sqlstate=KS030}`. */
export function metricTitle(m: AtomicVisibilityMetric): string {
  const keys = Object.keys(m.labels).sort()
  if (keys.length === 0) return metricLabel(m.name)
  return `${metricLabel(m.name)} (${keys.map((k) => `${k}: ${m.labels[k]}`).join(', ')})`
}

/** The sum of the metrics with this name; null when the answer has none (not zero). */
export function metricTotal(metrics: AtomicVisibilityMetric[], name: string): number | null {
  const rows = metrics.filter((m) => m.name === name)
  return rows.length === 0 ? null : rows.reduce((a, m) => a + m.value, 0)
}

/** The status line of the page: what the mode gives now, in one sentence. */
export function headline(av: AtomicVisibility): string {
  if (!av.supported)
    return 'A node lacks objects that atomic visibility needs: it cannot be switched on until the extension is updated on every primary.'
  if (av.kill.active)
    return 'The kill switch is on: statements run as without the feature. Recording goes on.'
  if (av.mode === 'off') return 'Atomic visibility is off for this database.'
  if (!av.clusterReady)
    return `${MODE_LABEL[av.mode]}: the cluster is not ready${av.gapReason ? ` (${av.gapReason})` : ''}.`
  return `${MODE_LABEL[av.mode]}: ${av.mode === 'enforce' ? SCOPE_LABEL[av.scope] : MODE_SUMMARY[av.mode].split('.')[0]}.`
}
