// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The five operations of the shared credential store (contract 0.45.0, a placeholder number) for the mock API. The mock keeps no value, as the server does.
import type { components } from '@/api/schema'
import type { OperationId } from '@/api/operations.generated'
import { accepted, ok, problem, type Handler } from './http'
import { createTask, type MockState } from './state'

type S = components['schemas']

const state = new WeakMap<MockState, { recs: S['StoredSecret'][] }>()
export function storedSecrets(s: MockState): S['StoredSecret'][] {
  let v = state.get(s)
  if (!v) {
    v = { recs: [] }
    state.set(s, v)
  }
  return v.recs
}

export function storedSecretHandlers(): Partial<Record<OperationId, Handler>> {
  const need = (s: MockState, id: string) => {
    const r = storedSecrets(s).find((x) => x.secretId === id)
    if (!r) throw problem('not_found', 'No secret has this id.')
    return r
  }
  return {
    listSecrets: (c) => ok({ items: storedSecrets(c.s) } satisfies S['StoredSecretList']),
    getSecret: (c) => ok(need(c.s, c.params.secretId ?? '')),
    discardStagedSecret: (c) => {
      const r = need(c.s, c.params.secretId ?? '')
      const want = Number(c.url.searchParams.get('generation') ?? 0)
      if (r.stagedGeneration === 0)
        throw problem('secret_generation_mismatch', 'No generation is staged.')
      if (want && want !== r.stagedGeneration)
        throw problem(
          'secret_generation_mismatch',
          `The staged generation is ${r.stagedGeneration}.`,
        )
      r.stagedGeneration = 0
      r.servers = r.servers.map((x) => ({
        ...x,
        stagedGeneration: 0,
        state: x.state === 'staged' ? 'ok' : x.state,
      }))
      return ok(r)
    },
    confirmSecretRotated: (c) => {
      const r = need(c.s, c.params.secretId ?? '')
      const b = (c.body ?? {}) as S['StoredSecretRotationConfirmation']
      const open = r.pendingReminders ?? []
      const cleared = b.serverId ? open.filter((x) => x === b.serverId) : open
      if (b.serverId && cleared.length === 0)
        throw problem('not_found', 'No reminder is open for this secret and server.')
      r.pendingReminders = open.filter((x) => !cleared.includes(x))
      return ok({ cleared } satisfies S['StoredSecretRotationConfirmationResult'])
    },
    rekeyServerStore: (c) => {
      const id = c.params.serverId ?? ''
      if (!c.s.servers.some((x) => x.id === id))
        throw problem('not_found', 'No server has this id.')
      return accepted(
        createTask(c.s, {
          kind: 'secret.rekey',
          subject: { type: 'secretStore', id },
          steps: ['Move the secrets of the server to a new root key'],
          apply: () => undefined,
        }),
      )
    },
  }
}
