// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Phase 20 in the mock (contract 0.40.0, a placeholder number): the automatic prewarm. The state needs the part autoPrewarm (409 warmup_disabled
// otherwise, the stop included: it works only while Warm-up and the part are on), shows the load per instance, and the stop needs a reason and the
// confirmation, ends the load once and answers noLoadRunning the second time.
import { beforeEach, describe, expect, it } from 'vitest'
import { createPinia } from 'pinia'
import { endpoints } from '@/api/endpoints'
import { ApiError } from '@/api/problem'
import { getState } from '@/mocks/http'
import { ok } from './schema-check'
import { signInAs } from './helpers'

async function refused(promise: Promise<unknown>) {
  const error = await promise.then(
    () => null,
    (e: unknown) => e,
  )
  expect(error).toBeInstanceOf(ApiError)
  const e = error as ApiError
  return { status: e.problem.status, code: e.code, errors: e.problem.errors ?? [] }
}

async function switchOn() {
  await endpoints.getWarmupSettings()
  const w = getState().warmup!
  w.settings.enabled = true
  w.settings.autoPrewarm.enabled = true
}

beforeEach(async () => {
  await signInAs(createPinia())
})

describe('the automatic prewarm in the mock', () => {
  it('answers 409 warmup_disabled for the state and for the stop while Warm-up or the part is off', async () => {
    expect(await refused(endpoints.getAutoPrewarm())).toMatchObject({
      status: 409,
      code: 'warmup_disabled',
    })
    expect(
      await refused(endpoints.stopAutoPrewarm({ reason: 'busy', confirm: true, instances: null })),
    ).toMatchObject({ status: 409, code: 'warmup_disabled' })
    await endpoints.getWarmupSettings()
    const w = getState().warmup!
    w.settings.enabled = true // the master switch alone is not enough
    expect(await refused(endpoints.getAutoPrewarm())).toMatchObject({ code: 'warmup_disabled' })
    expect(
      await refused(endpoints.stopAutoPrewarm({ reason: 'busy', confirm: true, instances: null })),
    ).toMatchObject({ code: 'warmup_disabled' })
  })

  it('shows the load of each instance', async () => {
    await switchOn()
    const s = await endpoints.getAutoPrewarm()
    ok(s, 'AutoPrewarmState')
    expect(s.libraryInList).toBe(true)
    const states = s.servers.flatMap((x) => x.instances.map((i) => i.state))
    expect(states.filter((x) => x === 'loading')).toHaveLength(1)
    expect(s.servers[0]?.instances[0]).toMatchObject({ state: 'loading', database: 'shop' })
  })

  it('needs a reason and the confirmation, ends the load once and then finds none', async () => {
    await switchOn()
    expect(
      await refused(endpoints.stopAutoPrewarm({ reason: '', confirm: true, instances: null })),
    ).toMatchObject({ status: 400 })
    expect(
      await refused(endpoints.stopAutoPrewarm({ reason: 'busy', confirm: false, instances: null })),
    ).toMatchObject({ status: 400 })
    const r = await endpoints.stopAutoPrewarm({
      reason: 'the disk is busy',
      confirm: true,
      instances: null,
    })
    ok(r, 'AutoPrewarmStopResult')
    expect(r.items.map((i) => i.outcome)).toEqual(['stopped', 'noLoadRunning', 'noLoadRunning'])
    const again = await endpoints.stopAutoPrewarm({
      reason: 'again',
      confirm: true,
      instances: null,
    })
    expect(again.items.every((i) => i.outcome === 'noLoadRunning')).toBe(true)
    const s = await endpoints.getAutoPrewarm()
    expect(s.servers.every((x) => x.instances.every((i) => i.state === 'idle'))).toBe(true)
  })

  it('refuses a server that is not in the cluster', async () => {
    await switchOn()
    expect(
      await refused(
        endpoints.stopAutoPrewarm({
          reason: 'x',
          confirm: true,
          instances: [{ serverId: 'nowhere', instanceId: 1 }],
        }),
      ),
    ).toMatchObject({ status: 400 })
  })
})
