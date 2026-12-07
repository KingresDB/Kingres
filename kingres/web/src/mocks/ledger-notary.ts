// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The two operations that contract 0.51.0 added for the notary of the ledger, for the mock API: the state and the switch of the submitter.
// With the switch on the mock shows a notary node that is fine and one aggregate log that is recorded; a test that needs another phase
// overrides the answer. Nothing secret is part of any answer.
import type { components } from '@/api/schema'
import type { OperationId } from '@/api/operations.generated'
import { ok, validationFailed } from './http'
import type { Ctx, Handler } from './http'
import { nowIso } from './state'

type S = components['schemas']

const states = new WeakMap<object, { enabled: boolean }>()

function stateOf(c: Ctx): { enabled: boolean } {
  const key = c.s as unknown as object
  let n = states.get(key)
  if (!n) {
    n = { enabled: false }
    states.set(key, n)
  }
  return n
}

const STATEMENT =
  'The notary is a network of validators that agrees on one ordered record of the signed checkpoints of ledger logs. Validators run by the operator of this cluster or by the project are one trust domain with the operator.'

export function notaryHandlers(): Partial<Record<OperationId, Handler>> {
  return {
    getLedgerNotary: (c) => {
      const n = stateOf(c)
      const at = nowIso()
      const view: S['LedgerNotary'] = {
        enabled: n.enabled,
        configured: true,
        node: n.enabled
          ? {
              chainId: 'kingres-notary-test',
              height: 120,
              catchingUp: false,
              validatorAddress: 'AB12CD34',
              votingPower: 10,
            }
          : null,
        nodeError: '',
        nodeCheckedAt: n.enabled ? at : null,
        downSeconds: 0,
        supervisor: null,
        logs: n.enabled
          ? [
              {
                database: 'shop',
                origin:
                  'ledger.example/kingres/a/0000000000000000000000000000000000000000000000000000000000000001',
                size: 41,
                registeredSize: 41,
                phase: 'current',
                lastSubmitAt: at,
                lastError: '',
                proofSize: 41,
                proofAt: at,
              },
            ]
          : [],
        statement: STATEMENT,
      }
      return ok(view)
    },
    updateLedgerNotarySettings: (c) => {
      const b = (c.body ?? {}) as Partial<S['LedgerNotarySettingsUpdate']>
      if (typeof b.enabled !== 'boolean')
        throw validationFailed([{ field: '/enabled', message: 'required', code: 'required' }])
      stateOf(c).enabled = b.enabled
      return ok({ enabled: b.enabled } satisfies S['LedgerNotarySettings'])
    },
  }
}
