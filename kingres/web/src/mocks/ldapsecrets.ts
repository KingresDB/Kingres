// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The six operations of the stored LDAP bind password (contract 0.40.0, phase 16, increment 9b) for the mock API. The mock keeps no password: it keeps the
// generations, as the server does, and refuses what the server refuses (an exposure that is not acknowledged, a reference that changes its tuple, an
// activation that names another generation, a delete while a rule names the reference).
import type { components } from '@/api/schema'
import type { OperationId } from '@/api/operations.generated'
import { accepted, ok, problem, validationFailed, type Handler } from './http'
import { createTask, type MockState } from './state'

type S = components['schemas']

interface Rec {
  id: string
  tuple: S['LdapBindSecretTuple']
  active: number
  staged: number
  max: number
  setBy: string
  setAt: string
}

const state = new WeakMap<MockState, { recs: Rec[]; reminders: Record<string, string[]> }>()
const sub = (s: MockState) => {
  let v = state.get(s)
  if (!v) {
    v = { recs: [], reminders: {} }
    state.set(s, v)
  }
  return v
}

// eslint-disable-next-line no-control-regex
const FORBIDDEN = /["\\\u0000-\u001f\u007f]/

function tupleOf(b: S['LdapBindSecretWriteRequest']): S['LdapBindSecretTuple'] {
  const startTls = b.startTls === true
  const scheme = b.scheme ?? (startTls ? 'ldap' : 'ldaps')
  return {
    servers: b.servers.map((x) => x.toLowerCase()),
    scheme,
    port: b.port ?? (scheme === 'ldap' ? 389 : 636),
    startTls,
    bindDn: b.bindDn,
    baseDn: b.baseDn ?? '',
  }
}

const same = (a: S['LdapBindSecretTuple'], b: S['LdapBindSecretTuple']) =>
  JSON.stringify(a) === JSON.stringify(b)

function view(s: MockState, r: Rec): S['LdapBindSecret'] {
  const rules = s.network.rules.filter((x) => x.options?.bindPasswordRef === r.id).length
  return {
    secretId: r.id,
    activeGeneration: r.active,
    stagedGeneration: r.staged,
    tuple: r.tuple,
    tupleDigest: '0'.repeat(64),
    referencedBy: rules,
    servers: s.servers.map((x) => ({
      serverId: x.id,
      state: r.active > 0 || r.staged === 0 ? ('current' as const) : ('stagedOnly' as const),
      activeGeneration: r.active,
      stagedGeneration: r.staged,
    })),
    setBy: r.setBy,
    setAt: r.setAt,
    pendingReminders: sub(s).reminders[r.id] ?? [],
  }
}

export function ldapSecretHandlers(): Partial<Record<OperationId, Handler>> {
  const find = (s: MockState, id: string) => sub(s).recs.find((x) => x.id === id)
  const needs = (s: MockState, id: string) => {
    const r = find(s, id)
    if (!r) throw problem('not_found', 'No stored bind password has this reference.')
    return r
  }
  return {
    listLdapBindSecrets: (c) =>
      ok({ items: sub(c.s).recs.map((r) => view(c.s, r)) } satisfies S['LdapBindSecretList']),
    getLdapBindSecretStatus: (c) => ok(view(c.s, needs(c.s, c.params.secretId ?? ''))),
    setLdapBindSecret: (c) => {
      const id = c.params.secretId ?? ''
      const b = c.body as S['LdapBindSecretWriteRequest']
      if (!/^[A-Za-z0-9_-]{1,64}$/.test(id))
        throw validationFailed([{ field: 'secretId', message: 'Use letters, digits, - and _.' }])
      if (b.acknowledgeClearPassword !== true)
        throw problem(
          'unprocessable',
          'The exposure must be acknowledged: the password is sealed in the store of every server and code that runs as the server user can read it.',
        )
      if (!b.password || b.password.length > 256 || FORBIDDEN.test(b.password))
        throw problem('unprocessable', 'The password contains a character that is not allowed.')
      const t = tupleOf(b)
      if (t.scheme === 'ldap' && !t.startTls)
        throw problem(
          'unprocessable',
          'ldap needs startTls: a stored password never travels in clear.',
        )
      const old = find(c.s, id)
      if (old && !same(old.tuple, t))
        throw problem(
          'unprocessable',
          'This reference holds a password for another directory: use a new reference name.',
        )
      const rec = old ?? { id, tuple: t, active: 0, staged: 0, max: 0, setBy: '', setAt: '' }
      if (!old) sub(c.s).recs.push(rec)
      const gen = rec.max + 1
      return accepted(
        createTask(c.s, {
          kind: 'ldapSecret.stage',
          subject: { type: 'ldapSecret', id },
          steps: [
            'Check the servers',
            ...c.s.servers.map((x) => `Store the staged generation on server ${x.id}`),
            'Record the generation',
          ],
          apply: () => {
            rec.staged = gen
            rec.max = gen
            rec.setBy = c.s.session?.username ?? 'admin'
            rec.setAt = new Date().toISOString()
          },
        }),
      )
    },
    activateLdapBindSecret: (c) => {
      const id = c.params.secretId ?? ''
      const rec = needs(c.s, id)
      const b = c.body as S['LdapBindSecretActivationRequest']
      if (rec.staged !== b.generation)
        throw problem(
          'secret_generation_mismatch',
          `The staged generation is ${rec.staged}, not ${b.generation}.`,
        )
      return accepted(
        createTask(c.s, {
          kind: 'ldapSecret.activate',
          subject: { type: 'ldapSecret', id },
          steps: [
            'Check the servers',
            ...c.s.servers.map((x) => `Promote the staged generation on server ${x.id}`),
            'Record the activated generation',
          ],
          apply: () => {
            rec.active = rec.staged
            rec.staged = 0
          },
        }),
      )
    },
    deleteLdapBindSecret: (c) => {
      const id = c.params.secretId ?? ''
      const rec = needs(c.s, id)
      const n = c.s.network.rules.filter((x) => x.options?.bindPasswordRef === id).length
      if (n > 0)
        throw problem('secret_in_use', `${n} rule(s) of the network access name this reference.`)
      return accepted(
        createTask(c.s, {
          kind: 'ldapSecret.delete',
          subject: { type: 'ldapSecret', id },
          steps: [
            'Check the rules',
            'Record the deletion',
            ...c.s.servers.map((x) => `Delete on server ${x.id}`),
            'Leave the reminders',
          ],
          apply: () => {
            const v = sub(c.s)
            v.recs = v.recs.filter((x) => x.id !== rec.id)
            v.reminders[id] = c.s.servers.map((x) => x.id)
          },
        }),
      )
    },
    confirmLdapBindPasswordChanged: (c) => {
      const id = c.params.secretId ?? ''
      const b = (c.body ?? {}) as S['LdapBindPasswordConfirmation']
      const v = sub(c.s)
      const open = v.reminders[id] ?? []
      const cleared = b.serverId ? open.filter((x) => x === b.serverId) : open
      if (b.serverId && cleared.length === 0)
        throw problem('not_found', 'No reminder is open for this reference and server.')
      v.reminders[id] = open.filter((x) => !cleared.includes(x))
      return ok({ cleared } satisfies S['LdapBindPasswordConfirmationResult'])
    },
  }
}
