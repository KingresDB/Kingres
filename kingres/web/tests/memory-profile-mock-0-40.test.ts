// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Phase 20 in the mock (contract 0.40.0, a placeholder number): the memory profile of this server. A request that carries a profile needs the
// switch "profiles" (409 warmup_disabled), is staged whole and changes nothing in force; a quota alone on a server whose profile is not balanced is
// staged too; a quota alone on a plain server is written as before; the shape of the profile and of the ratios is checked.
import { beforeEach, describe, expect, it } from 'vitest'
import { createPinia } from 'pinia'
import { endpoints } from '@/api/endpoints'
import { ApiError } from '@/api/problem'
import { getState } from '@/mocks/http'
import { setupFigures } from '@/mocks/memory'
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

beforeEach(async () => {
  await signInAs(createPinia())
})

describe('the memory profile of this server', () => {
  it('is refused while the switch of the profiles is off and changes nothing', async () => {
    const r = await refused(
      endpoints.updateThisServerSettings({
        memoryQuota: { totalMegabytes: 16384, profile: 'cache' },
      }),
    )
    expect(r).toMatchObject({ status: 409, code: 'warmup_disabled' })
    const l = await endpoints.getThisServerSettings()
    expect(l.memoryStaged ?? null).toBeNull()
    expect(l.restartRequired).toBe(false)
  })

  it('is staged whole, with the values now and after, and the profile in force stays', async () => {
    const w = getState().warmup ?? (await endpoints.getWarmupSettings(), getState().warmup)!
    w.settings.enabled = true
    w.settings.profiles.enabled = true
    const l = await endpoints.updateThisServerSettings({
      memoryQuota: { totalMegabytes: 16384, profile: 'cache' },
    })
    ok(l, 'LocalSettings')
    expect(l.memoryQuota).toMatchObject({ totalMegabytes: 16384, profile: 'balanced' })
    expect(l.restartRequired).toBe(true)
    expect(l.memoryStaged?.memoryQuota).toMatchObject({ totalMegabytes: 16384, profile: 'cache' })
    const sb = l.memoryStaged?.settings.find((s) => s.setting === 'shared_buffers')
    expect(sb).toMatchObject({ current: '4096MB', staged: '6553MB', restartRequired: true })
    // another change while one waits is refused
    const r = await refused(
      endpoints.updateThisServerSettings({
        memoryQuota: { totalMegabytes: 16384, profile: 'balanced' },
      }),
    )
    expect(r).toMatchObject({ status: 409, code: 'memory_change_staged' })
  })

  it('checks the shape of the profile and of the ratios', async () => {
    const w = getState().warmup ?? (await endpoints.getWarmupSettings(), getState().warmup)!
    w.settings.enabled = true
    w.settings.profiles.enabled = true
    const bad = (memoryQuota: Record<string, unknown>) =>
      refused(endpoints.updateThisServerSettings({ memoryQuota } as never))
    expect((await bad({ totalMegabytes: 16384, profile: 'fast' })).errors[0]?.field).toBe(
      '/memoryQuota/profile',
    )
    expect((await bad({ totalMegabytes: 16384, profile: 'custom' })).errors[0]?.field).toBe(
      '/memoryQuota/custom',
    )
    expect(
      (
        await bad({
          totalMegabytes: 16384,
          profile: 'cache',
          custom: { sharedBuffers: 0.3 },
        })
      ).errors[0]?.field,
    ).toBe('/memoryQuota/custom')
  })

  it('writes a quota alone on a plain server as before', async () => {
    const l = await endpoints.updateThisServerSettings({ memoryQuota: { totalMegabytes: 8192 } })
    expect(l.memoryQuota.totalMegabytes).toBe(8192)
    expect(l.memoryStaged ?? null).toBeNull()
    expect(l.restartRequired).toBe(true)
  })
})

describe('the memory check of the setup', () => {
  it('shows the figures of the calculator through the operation', async () => {
    const r = await endpoints.checkSetupMemory({
      memoryQuota: { totalMegabytes: 16_384, profile: 'cache' },
    })
    ok(r, 'SetupMemoryCheck')
    expect(r.memory).toMatchObject({ physicalMegabytes: 65_536, ceilingPercent: 50, refused: [] })
    expect(r.memory?.takenBytes).toBe(Math.floor((16_384 * 2) / 5) * 1024 * 1024)
    expect((await endpoints.checkSetupMemory({})).memory).toBeUndefined()
  })

  it('refuses a profile that would overcommit the machine and says the largest quota that fits', () => {
    const small = setupFigures({ totalMegabytes: 4096, profile: 'analytic' }, 4096)
    expect(small.refused.map((x) => x.reason)).toEqual(['memory_overcommitted'])
    expect(small.largestQuotaMegabytes).toBeGreaterThan(512)
    expect(small.largestQuotaMegabytes).toBeLessThan(4096)
    const balanced = setupFigures({ totalMegabytes: 4096, profile: 'balanced' }, 4096)
    expect(balanced.refused).toEqual([])
    expect(balanced.largestQuotaMegabytes).toBe(4096)
  })
})
