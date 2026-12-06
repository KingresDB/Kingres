// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The list of trusted table owners in the mock (issue 57, contract 0.45.0 placeholder): `analytics.trustedOwners` of the cluster settings,
// changed by `add` and `remove`, and the read-only `trustedOwnersInfo`. The rules are the contract's: an entry is an existing role that
// is not a superuser (`already_trusted`), not one of the four cluster roles and able to log in unless `allowGroupRole` is true
// (`group_role`); at most 64 entries (`too_many`); the same name in add and remove is `conflict`; a missing role is `not_found`.
import type { components } from '@/api/schema'
import { analyticsOf } from './analytics'
import { validationFailed } from './http'
import type { MockState } from './state'

type Info = components['schemas']['ClusterSettings']['analytics'] extends infer A
  ? A extends { trustedOwnersInfo?: (infer I)[] }
    ? I
    : never
  : never

export const CLUSTER_ROLE_NAMES = [
  'kingres_readonly',
  'kingres_stats',
  'kingres_ops',
  'kingres_admin',
]
export const MAX_TRUSTED_OWNERS = 64

/** The trusted owners and what is true of each, for the read of the settings. */
export function trustedOwnersInfo(s: MockState): Info[] {
  return (s.settings.analytics?.trustedOwners ?? []).map((name) => {
    const role = s.roles.find((r) => r.name === name)
    const members = s.roles.filter((r) => r.memberOf.includes(name)).map((r) => r.name)
    return {
      name,
      exists: role !== undefined,
      canLogin: role?.canLogin ?? false,
      identity: role ? 'ok' : 'missing',
      members: members.slice(0, 50),
      ...(members.length > 50 ? { membersMore: true } : {}),
    } as Info
  })
}

/** Applies `analytics.trustedOwners` of a settings update; throws `validation_failed` for the cases of the contract. */
export function applyTrustedOwners(
  s: MockState,
  b: {
    add?: string[]
    remove?: string[]
    allowGroupRole?: boolean
    confirmDifferences?: string[]
  },
): void {
  const base = '/analytics/trustedOwners'
  const errors: { field: string; message: string; code: string }[] = []
  const add = b.add ?? []
  const remove = b.remove ?? []
  if (add.length === 0 && remove.length === 0)
    errors.push({ field: base, message: 'add or remove is required', code: 'required' })
  add.forEach((n, i) => {
    const f = `${base}/add/${i}`
    const role = s.roles.find((r) => r.name === n)
    if (remove.includes(n))
      errors.push({ field: f, message: 'the same role is in add and in remove', code: 'conflict' })
    else if (!role) errors.push({ field: f, message: 'no such role', code: 'not_found' })
    else if (role.isSuperuser)
      errors.push({ field: f, message: 'a superuser is trusted already', code: 'already_trusted' })
    else if (CLUSTER_ROLE_NAMES.includes(n))
      errors.push({
        field: f,
        message: 'a cluster role is a group of people: trusting it trusts every member',
        code: 'group_role',
      })
    else if (!role.canLogin && b.allowGroupRole !== true)
      errors.push({
        field: f,
        message:
          'the role cannot log in, so it is a group; send allowGroupRole true if that is meant',
        code: 'group_role',
      })
  })
  // the role of that name differs between the server groups: refused unless the name is confirmed (code groups_differ); as the server does, it comes together with group_role or already_trusted of the same entry
  if (analyticsOf(s).knobs.rolesDiffer)
    add.forEach((n, i) => {
      if (!(b.confirmDifferences ?? []).includes(n) && s.roles.some((r) => r.name === n))
        errors.push({
          field: `${base}/add/${i}`,
          message:
            'the role of that name differs between servers 1 and 2 (login, createdb): it may be another role; check it on each server, then send confirmDifferences with the name to bind it',
          code: 'groups_differ',
        })
    })
  const a = (s.settings.analytics ??= { allowNonSuperuserOwners: false, trustedOwners: [] })
  const next = new Set((a.trustedOwners ?? []).filter((n) => !remove.includes(n)))
  for (const n of add) next.add(n)
  if (next.size > MAX_TRUSTED_OWNERS)
    errors.push({
      field: `${base}/add`,
      message: `the list may have at most ${MAX_TRUSTED_OWNERS} entries`,
      code: 'too_many',
    })
  if (errors.length > 0) throw validationFailed(errors)
  a.trustedOwners = [...next].sort()
}
