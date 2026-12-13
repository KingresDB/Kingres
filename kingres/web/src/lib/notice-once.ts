// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Which notice of a problem that concerns the whole server is the one that shows the full text: the first that was mounted.
// The others (a card of the same page that failed for the same reason) show one short line.
import { reactive } from 'vue'

const owners = reactive<Record<string, symbol[]>>({})

export function claimOnce(code: string, ticket: symbol): void {
  const list = (owners[code] ??= [])
  if (!list.includes(ticket)) list.push(ticket)
}

export function releaseOnce(code: string, ticket: symbol): void {
  const list = owners[code]
  if (!list) return
  const at = list.indexOf(ticket)
  if (at >= 0) list.splice(at, 1)
}

export function isFirstOfOnce(code: string, ticket: symbol): boolean {
  return (owners[code] ?? [])[0] === ticket
}
