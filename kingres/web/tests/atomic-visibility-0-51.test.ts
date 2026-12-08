// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Atomic visibility in the console (contract 0.51.0, phase 8, not released): the words and rules of src/lib/atomic-visibility.ts, the
// four operations in the mock (the contract in executable form), the page Database -> Atomic visibility, its dialog that lists the
// reasons of a refusal, and the kill switch with its confirmation.
import { describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { axe } from 'vitest-axe'
import { createPinia } from 'pinia'
import { endpoints } from '@/api/endpoints'
import { ApiError } from '@/api/problem'
import { getState } from '@/mocks/http'
import { mockConfig } from '@/mocks/state'
import { applySwitches } from '@/mocks/switches'
import {
  AV_MODES,
  blockingLabel,
  consequence,
  headline,
  metricTitle,
  metricTotal,
  nextStage,
  nodeBadge,
  offeredStages,
  readyFor,
  reasonsOfError,
} from '@/lib/atomic-visibility'
import type { AtomicVisibility, AtomicVisibilityNode } from '@/api/types'
import { ok } from './schema-check'
import { renderApp, signInAs } from './helpers'

const sw = (q: string) => applySwitches(new URLSearchParams(q), getState())
const page = '/databases/shop/atomic-visibility'
const settled = (id: number, state: 'done' | 'failed' = 'done') =>
  waitFor(async () => expect((await endpoints.getTask(id)).state).toBe(state), { timeout: 30_000 })
async function refused(promise: Promise<unknown>) {
  const error = await promise.then(
    () => null,
    (e: unknown) => e,
  )
  expect(error).toBeInstanceOf(ApiError)
  const e = error as ApiError
  return {
    status: e.problem.status,
    code: e.code,
    reasons: reasonsOfError(e),
    detail: e.problem.detail,
  }
}

describe('the words and rules', () => {
  it('the stages go up one at a time and down freely', () => {
    expect(AV_MODES).toEqual(['off', 'record', 'observe', 'enforce'])
    expect(nextStage('off')).toBe('record')
    expect(nextStage('enforce')).toBeNull()
    expect(offeredStages('off')).toEqual(['record'])
    expect(offeredStages('record')).toEqual(['observe', 'off'])
    expect(offeredStages('observe')).toEqual(['enforce', 'off', 'record'])
    expect(offeredStages('enforce')).toEqual(['off', 'record', 'observe', 'enforce'])
  })

  it('says what each change does and warns where it matters', () => {
    expect(consequence('off', 'record').points.join(' ')).toMatch(/not ready.*acknowledge/i)
    expect(consequence('record', 'observe').warning).toMatch(/retention time/i)
    expect(consequence('observe', 'enforce').points.join(' ')).toMatch(
      /rollback on every node.*standbys/i,
    )
    expect(consequence('observe', 'enforce').warning).toMatch(/rolled back/i)
    expect(consequence('enforce', 'off').warning).toMatch(/not ready/i)
    expect(consequence('enforce', 'observe').warning).toBe('')
    expect(consequence('enforce', 'enforce').points[0]).toMatch(/scope/i)
  })

  it('reads the reasons of a refusal and nothing else', () => {
    const e = new ApiError({
      type: 'x',
      title: 'x',
      status: 409,
      code: 'av_cluster_not_ready',
      reasons: [
        { code: 'av_cluster_not_ready', object: 'group 1', message: 'Group 1 is not ready.' },
        { nonsense: true },
        'text',
      ],
    } as never)
    expect(reasonsOfError(e)).toEqual([
      { code: 'av_cluster_not_ready', object: 'group 1', message: 'Group 1 is not ready.' },
    ])
    expect(reasonsOfError(new Error('x'))).toEqual([])
    expect(
      reasonsOfError(new ApiError({ type: 'x', title: 'x', status: 409, code: 'conflict' })),
    ).toEqual([])
  })

  it('shows a node as icon and words, in the order of what matters most', () => {
    const base: AtomicVisibilityNode = {
      nodeId: 1,
      shardGroupId: 0,
      serverId: 's',
      role: 'primary',
      reachable: true,
      version: '0.11',
      mode: 'observe',
      recording: true,
      kill: false,
      groupReady: true,
      readySeconds: 5,
      clusterReady: true,
      settingsMatch: true,
      dtxWindowAction: 'count',
      young: false,
      clockAnomaly: false,
      detail: null,
    }
    expect(nodeBadge(base).label).toBe('Ready')
    expect(nodeBadge({ ...base, young: true }).label).toBe('Young')
    expect(nodeBadge({ ...base, settingsMatch: false }).label).toBe('Settings differ')
    expect(nodeBadge({ ...base, groupReady: false }).label).toBe('Group not ready')
    expect(nodeBadge({ ...base, clockAnomaly: true, groupReady: false }).label).toBe(
      'Clock anomaly',
    )
    expect(nodeBadge({ ...base, reachable: false }).label).toBe('Not reachable')
    expect(nodeBadge({ ...base, recording: false }).label).toBe('Not recording')
    for (const n of [base, { ...base, reachable: false }]) expect(nodeBadge(n).icon).not.toBe('')
  })

  it('formats times, names reasons and totals metrics without inventing zeros', () => {
    expect(readyFor(null)).toBe('-')
    expect(readyFor(30)).toBe('30 s')
    expect(readyFor(300)).toBe('5 min')
    expect(readyFor(7200)).toBe('2.0 h')
    expect(blockingLabel('notReady')).toMatch(/group is not ready/i)
    expect(blockingLabel('somethingNew')).toBe('somethingNew')
    const m = [
      { name: 'av_validations_total', labels: { result: 'ok' }, value: 5 },
      { name: 'av_validations_total', labels: { result: 'retaken' }, value: 2 },
    ]
    expect(metricTotal(m, 'av_validations_total')).toBe(7)
    expect(metricTotal(m, 'av_errors_total')).toBeNull()
    expect(metricTitle(m[0]!)).toBe('Validated statements (result: ok)')
  })

  it('the headline says what the stage gives, and the kill switch and an old node win', () => {
    const av = (p: Partial<AtomicVisibility>): AtomicVisibility => ({
      database: 'shop',
      mode: 'observe',
      scope: 'autocommit',
      supported: true,
      kill: { active: false, since: null, by: null, pendingServerIds: [] },
      clusterReady: true,
      gapReason: null,
      blocking: null,
      nodes: [],
      settings: {} as never,
      metrics: [],
      switch: { nextMode: null, allowed: false, reasons: [] },
      taskId: null,
      partial: false,
      ...p,
    })
    expect(headline(av({ supported: false }))).toMatch(/lacks objects that atomic visibility needs/)
    expect(
      headline(av({ kill: { active: true, since: null, by: null, pendingServerIds: [] } })),
    ).toMatch(/kill switch is on/i)
    expect(headline(av({ mode: 'off' }))).toMatch(/off for this database/i)
    expect(headline(av({ clusterReady: false, gapReason: 'group 1 was promoted' }))).toMatch(
      /not ready \(group 1 was promoted\)/,
    )
    expect(headline(av({ mode: 'enforce', scope: 'statements' }))).toMatch(
      /Enforce: Statements of explicit transactions too/,
    )
  })
})

describe('the operations in the mock', () => {
  it('a database that was never touched is off, ready for the first stage, and the answer is the contract', async () => {
    await signInAs(createPinia())
    const a = await endpoints.getAtomicVisibility('shop')
    ok(a, 'AtomicVisibility')
    expect(a).toMatchObject({
      mode: 'off',
      scope: 'autocommit',
      supported: true,
      clusterReady: false,
      blocking: null,
      taskId: null,
      partial: false,
    })
    expect(a.switch).toMatchObject({ nextMode: 'record', allowed: true, reasons: [] })
    expect(a.nodes.length).toBe(getState().servers.length)
    expect(a.kill).toEqual({ active: false, since: null, by: null, pendingServerIds: [] })
    await expect(endpoints.getAtomicVisibility('nosuch')).rejects.toMatchObject({
      code: 'not_found',
    })
  })

  it('goes up one stage at a time; a skip is refused with every reason and nothing changes', async () => {
    mockConfig.taskDurationMs = 60
    await signInAs(createPinia())
    const skip = await refused(endpoints.setAtomicVisibility('shop', { mode: 'enforce' }))
    expect(skip).toMatchObject({ status: 409, code: 'av_invalid_transition' })
    expect(skip.reasons[0]?.message).toMatch(/one stage at a time/i)
    expect(getState().tasks.some((t) => t.task.kind === 'atomicVisibility.setMode')).toBe(false)

    const t = await endpoints.setAtomicVisibility('shop', { mode: 'record' })
    ok(t, 'Task')
    expect(t.kind).toBe('atomicVisibility.setMode')
    expect(t.subject).toEqual({ type: 'database', id: 'shop' })
    // while it runs a second request is refused
    expect((await refused(endpoints.setAtomicVisibility('shop', { mode: 'record' }))).code).toBe(
      'operation_in_progress',
    )
    await settled(t.id)
    expect((await endpoints.getAtomicVisibility('shop')).mode).toBe('record')
  })

  it('refuses observe until recording has run long enough, and enforce while overruns are counted, with the reasons', async () => {
    sw('atomic=recording')
    await signInAs(createPinia())
    const early = await refused(endpoints.setAtomicVisibility('shop', { mode: 'observe' }))
    expect(early).toMatchObject({ status: 409, code: 'av_cluster_not_ready' })
    expect(early.reasons.length).toBeGreaterThan(1)
    expect(
      early.reasons.every((r) => r.code === 'av_cluster_not_ready' && r.object.startsWith('group')),
    ).toBe(true)

    sw('atomic=observing,overrun')
    const over = await refused(endpoints.setAtomicVisibility('shop', { mode: 'enforce' }))
    expect(over.code).toBe('av_overrun_recent')
    expect(over.reasons[0]?.message).toMatch(/longer than the window/)
    expect((await endpoints.getAtomicVisibility('shop')).switch).toMatchObject({ allowed: false })
  })

  it('refuses with the code of the first reason: an old node, a node that does not answer, a request that is not valid', async () => {
    sw('atomic=old')
    await signInAs(createPinia())
    expect(await refused(endpoints.setAtomicVisibility('shop', { mode: 'record' }))).toMatchObject({
      status: 422,
      code: 'av_objects_missing',
    })
    expect((await endpoints.getAtomicVisibility('shop')).supported).toBe(false)
    getState().atomic!.knobs.old = false
    sw('atomic=away')
    const away = await refused(endpoints.setAtomicVisibility('shop', { mode: 'record' }))
    expect(away).toMatchObject({ status: 409, code: 'av_node_unreachable' })
    const status = await endpoints.getAtomicVisibility('shop')
    expect(status.partial).toBe(true)
    expect(status.nodes.at(-1)).toMatchObject({
      reachable: false,
      mode: null,
      detail: 'connection refused',
    })
    getState().atomic!.knobs.away = false
    expect(
      (await refused(endpoints.setAtomicVisibility('shop', { mode: 'strict' as never }))).code,
    ).toBe('validation_failed')
    expect(
      (
        await refused(
          endpoints.setAtomicVisibility('shop', { mode: 'observe', scope: 'statements' }),
        )
      ).code,
    ).toBe('validation_failed')
    await expect(endpoints.setAtomicVisibility('nosuch', { mode: 'record' })).rejects.toMatchObject(
      { code: 'not_found' },
    )
  })

  it('names the group that blocks and the reason', async () => {
    sw('atomic=observing,notready')
    await signInAs(createPinia())
    const a = await endpoints.getAtomicVisibility('shop')
    ok(a, 'AtomicVisibility')
    expect(a.blocking).toMatchObject({ shardGroupId: 1, reason: 'notReady' })
    expect(a.nodes.find((n) => n.shardGroupId === 1)?.groupReady).toBe(false)
  })

  it('the kill switch answers 200, is idempotent, keeps who and when, and lists a server that has not applied it', async () => {
    sw('atomic=killpending')
    await signInAs(createPinia())
    const k = await endpoints.killAtomicVisibility()
    ok(k, 'AtomicVisibilityKill')
    expect(k).toMatchObject({ active: true, by: 'admin' })
    expect(k.pendingServerIds).toHaveLength(1)
    const again = await endpoints.killAtomicVisibility()
    expect(again.since).toBe(k.since)
    const u = await endpoints.unkillAtomicVisibility()
    expect(u).toMatchObject({ active: false, pendingServerIds: [] })
    expect((await endpoints.getAtomicVisibility('shop')).kill.active).toBe(false)
  })

  it.each([
    ['viewer', 'set'],
    ['ops', 'set'],
    ['viewer', 'kill'],
    ['ops', 'unkill'],
  ])('%s gets 403 on %s and nothing changes', async (user, op) => {
    await signInAs(createPinia(), user)
    const call = {
      set: () => endpoints.setAtomicVisibility('shop', { mode: 'record' }),
      kill: () => endpoints.killAtomicVisibility(),
      unkill: () => endpoints.unkillAtomicVisibility(),
    }[op as 'set']
    expect((await refused(call())).status).toBe(403)
    expect(getState().tasks.some((t) => t.task.kind === 'atomicVisibility.setMode')).toBe(false)
    expect(getState().atomic?.kill.active ?? false).toBe(false)
  })

  it('a read-only role reads the state', async () => {
    await signInAs(createPinia(), 'viewer')
    expect((await endpoints.getAtomicVisibility('shop')).mode).toBe('off')
  })
})

describe('the page', () => {
  it('shows the stage, readiness per node, the next stage and the metrics', async () => {
    sw('atomic=observing')
    await renderApp(page)
    expect(await screen.findByTestId('av-headline')).toHaveTextContent(/observe/i)
    const nodes = within(screen.getByTestId('av-nodes'))
    expect(nodes.getAllByRole('row')).toHaveLength(getState().servers.length + 1)
    expect(nodes.getAllByText('Ready').length).toBe(getState().servers.length)
    expect(within(screen.getByTestId('av-next')).getByText('Allowed now')).toBeInTheDocument()
    expect(
      within(screen.getByTestId('av-metrics')).getByText(/shadow violations/i),
    ).toBeInTheDocument()
    expect(within(screen.getByTestId('av-settings')).getByText(/1000 ms/)).toBeInTheDocument()
    expect(screen.getByTestId('av-help')).toHaveTextContent(
      /causal order across transactions - remains/i,
    )
    expect(screen.queryByText(/global snapshot/i)).toBeNull()
  })

  it('names what blocks and the reasons that keep the next stage back', async () => {
    sw('atomic=observing,notready,overrun')
    await renderApp(page)
    const blocking = await screen.findByTestId('av-blocking')
    expect(blocking).toHaveTextContent(/a group is not ready.*shard group 1/i)
    const reasons = within(screen.getByTestId('av-next')).getByTestId('av-next-reasons')
    expect(reasons).toHaveTextContent(/group 1/i)
    expect(reasons).toHaveTextContent(/longer than the window/i)
    expect(within(screen.getByTestId('av-nodes')).getByText('Group not ready')).toBeInTheDocument()
  })

  it('says a node that does not answer, and that the answer is partial', async () => {
    sw('atomic=observing,away')
    await renderApp(page)
    expect(await screen.findByTestId('av-partial')).toBeInTheDocument()
    expect(within(screen.getByTestId('av-nodes')).getByText('Not reachable')).toBeInTheDocument()
  })

  it('a cluster with an old node says so and cannot change the stage', async () => {
    sw('atomic=old')
    await renderApp(page)
    expect(await screen.findByTestId('av-headline')).toHaveTextContent(
      /lacks objects that atomic visibility needs/,
    )
    expect(screen.getByTestId('av-change')).toHaveAttribute('aria-disabled', 'true')
  })

  it('a role below kingres_admin reads the page and the buttons say why they are off', async () => {
    sw('atomic=observing')
    await renderApp(page, { user: 'viewer' })
    await screen.findByTestId('av-headline')
    for (const id of ['av-change', 'av-kill']) {
      const b = screen.getByTestId(id)
      expect(b).toHaveAttribute('aria-disabled', 'true')
      expect(b).toHaveTextContent(/kingres_admin/)
    }
  })

  it('has no accessibility violations', async () => {
    sw('atomic=observing,notready')
    const { container } = await renderApp(page)
    await screen.findByTestId('av-nodes')
    expect(await axe(container)).toHaveNoViolations()
  })

  it('is reached from the database page', async () => {
    const user = userEvent.setup()
    const h = await renderApp('/databases/shop')
    await user.click(await screen.findByTestId('atomic-visibility-link'))
    await waitFor(() => expect(h.router.currentRoute.value.name).toBe('atomicVisibility'))
    expect(await screen.findByTestId('av-state')).toBeInTheDocument()
  })
})

describe('the dialogs', () => {
  it('starts the first stage after saying what it does', async () => {
    mockConfig.taskDurationMs = 60
    const user = userEvent.setup()
    await renderApp(page)
    await user.click(await screen.findByTestId('av-change'))
    const dialog = within(await screen.findByRole('dialog', { name: /atomic visibility of shop/i }))
    expect(dialog.getByTestId('av-current')).toHaveTextContent('Off')
    expect(dialog.getByTestId('av-consequence')).toHaveTextContent(/not ready.*acknowledge/i)
    expect(dialog.getByTestId('av-warning')).toBeInTheDocument()
    expect(dialog.getAllByRole('radio')).toHaveLength(1)
    await user.click(dialog.getByRole('button', { name: /start the change/i }))
    await waitFor(() =>
      expect(getState().tasks.some((t) => t.task.kind === 'atomicVisibility.setMode')).toBe(true),
    )
    await waitFor(() => expect(getState().atomic?.dbs.shop?.mode).toBe('record'), {
      timeout: 30_000,
    })
  })

  it('lists every reason when the request is refused', async () => {
    sw('atomic=recording')
    const user = userEvent.setup()
    await renderApp(page)
    await user.click(await screen.findByTestId('av-change'))
    const dialog = within(await screen.findByRole('dialog', { name: /atomic visibility of shop/i }))
    await user.click(dialog.getByRole('button', { name: /start the change/i }))
    const reasons = await dialog.findByTestId('av-reasons')
    expect(within(reasons).getAllByRole('listitem').length).toBeGreaterThan(1)
    expect(reasons).toHaveTextContent(/group 0/i)
    expect(getState().tasks.some((t) => t.task.kind === 'atomicVisibility.setMode')).toBe(false)
    expect(getState().atomic?.dbs.shop?.mode).toBe('record')
  })

  it('offers the scope only for enforce, and the stages below when it is in enforce', async () => {
    sw('atomic=observing')
    const user = userEvent.setup()
    await renderApp(page)
    await user.click(await screen.findByTestId('av-change'))
    const dialog = within(await screen.findByRole('dialog', { name: /atomic visibility of shop/i }))
    expect(dialog.getAllByRole('radio').map((r) => (r as HTMLInputElement).value)).toEqual([
      'enforce',
      'off',
      'record',
    ])
    expect(dialog.getByTestId('av-scope')).toBeInTheDocument()
    await user.click(dialog.getByTestId('av-stage-off'))
    expect(dialog.queryByTestId('av-scope')).toBeNull()
    expect(dialog.getByTestId('av-warning')).toHaveTextContent(/not ready/i)
  })

  it('asks before the kill switch and says that recording goes on; taking it off asks too', async () => {
    sw('atomic=observing')
    const user = userEvent.setup()
    await renderApp(page)
    await user.click(await screen.findByTestId('av-kill'))
    const dialog = within(
      await screen.findByRole('dialog', { name: /switch atomic visibility off everywhere/i }),
    )
    expect(dialog.getByTestId('kill-text')).toHaveTextContent(/recording goes on/i)
    // nothing happened yet
    expect(getState().atomic?.kill.active ?? false).toBe(false)
    await user.click(dialog.getByRole('button', { name: /^kill switch on$/i }))
    await waitFor(() => expect(getState().atomic?.kill.active).toBe(true))
    await waitFor(() => expect(screen.getByTestId('av-kill-state')).toHaveTextContent(/✖\s*On/))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

    await user.click(await screen.findByTestId('av-unkill'))
    const off = within(await screen.findByRole('dialog', { name: /take the kill switch off/i }))
    await user.click(off.getByRole('button', { name: /^kill switch off$/i }))
    await waitFor(() => expect(getState().atomic?.kill.active).toBe(false))
  })

  it('cancel leaves the kill switch as it was', async () => {
    const user = userEvent.setup()
    await renderApp(page)
    await user.click(await screen.findByTestId('av-kill'))
    const dialog = within(await screen.findByRole('dialog'))
    await user.click(dialog.getByRole('button', { name: /^cancel$/i }))
    expect(getState().atomic?.kill.active ?? false).toBe(false)
  })
})
