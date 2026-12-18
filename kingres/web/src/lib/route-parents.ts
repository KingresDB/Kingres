// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The page one level up, for the pages that are not in the side navigation: the breadcrumb of a page, the item of
// the side navigation that stays marked while the person is on it, and the words of the browser tab.

/** A page of the console that is not in the menu -> the page one level up (a route name). */
export const PARENT_ROUTE: Record<string, string> = {
  server: 'servers',
  database: 'databases',
  atomicVisibility: 'database',
  table: 'database',
  mirror: 'mirrors',
  'mirror-cutover': 'mirror',
  'this-server-logs': 'this-server',
}

/** True when `current` is the page `item` or lies below it (a database below Databases, a cutover below Mirrors). */
export function isWithin(current: unknown, item: string): boolean {
  let name = typeof current === 'string' ? current : ''
  for (let i = 0; name && i < 8; i++) {
    if (name === item) return true
    name = PARENT_ROUTE[name] ?? ''
  }
  return false
}

/** The title of the browser tab: the page, and the database, table, mirror or server it is about. */
export function pageTitle(title: string, params: Record<string, unknown>): string {
  const one = (k: string): string => {
    const v = params[k]
    return Array.isArray(v) ? v.join('/') : typeof v === 'string' ? v : ''
  }
  const subject = one('table') ? `${one('schema')}.${one('table')}` : one('name') || one('id')
  return subject ? `${title} ${subject}` : title
}
