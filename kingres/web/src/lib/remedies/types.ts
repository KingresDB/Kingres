// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// A remedy is the step that must be done before an action can work: where it is done (a route that opens the
// right page, tab or section) and the operation that does it, so the console offers the step right where the
// action was refused and only to a role that may take it; a lower role is told which role takes it.
import type { RouteLocationRaw } from 'vue-router'
import type { OperationId } from '@/api/roles'

export interface Remedy {
  /** The words of the link: the step, as a verb ("Turn on change data capture"). */
  label: string
  /** Where the step is done: a page, with `query.tab` or a hash that opens the right place. */
  to: RouteLocationRaw
  /** The operation that takes the step: the link is offered only to a role that may call it. */
  op: OperationId
}

/** Remedies keyed by the problem code of the refusal (the closed list of the contract). */
export type RemedyMap = Partial<Record<string, Remedy>>
