// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Contract 0.41.0: resumeTask takes a paused wal.move as well as a paused preload.update (a move paused with startedWithWarning or stopWaitExceeded has no
// other way on than the cancel). The mock follows: a paused move runs again, a running one is refused, and another kind is still unsupported.
import { beforeEach, describe, expect, it } from 'vitest'
import { createPinia } from 'pinia'
import { endpoints } from '@/api/endpoints'
import { ApiError } from '@/api/problem'
import { createTask } from '@/mocks/state'
import { getState } from '@/mocks/http'
import { signInAs } from './helpers'

async function refused(promise: Promise<unknown>) {
  const error = await promise.then(
    () => null,
    (e: unknown) => e,
  )
  expect(error).toBeInstanceOf(ApiError)
  const e = error as ApiError
  return { status: e.problem.status, code: e.code }
}

async function move(state: 'paused' | 'running') {
  const t = createTask(getState(), {
    kind: 'wal.move',
    subject: { type: 'walmove', id: 's1' } as never,
    steps: ['Check the plan', 'Move the WAL of instance 1'],
    cancellable: true,
    apply: () => undefined,
    durationMs: 600_000,
    ...(state === 'paused' ? { pauseAt: 0 } : {}),
  })
  // a paused task is the one that the mock stopped at its step when it was read
  expect((await endpoints.getTask(t.id)).state).toBe(state)
  return t
}

beforeEach(async () => {
  await signInAs(createPinia())
})

describe('resumeTask for a move of the WAL in the mock', () => {
  it('runs a paused move again', async () => {
    const t = await move('paused')
    const r = await endpoints.resumeTask(t.id)
    expect(r.kind).toBe('wal.move')
    expect(r.state).toBe('running')
  })
  it('refuses a move that is not paused', async () => {
    const t = await move('running')
    expect(await refused(endpoints.resumeTask(t.id))).toMatchObject({
      status: 409,
      code: 'operation_in_progress',
    })
  })
})
