// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The way back from a prerequisite. A link that sends the person to do a step first (a remedy, a "turn it
// on in Settings") carries the page they came from in `query.from`; the shell then shows "Back to <page>"
// while they stay on the page of the step (its tabs and sections included), so that once the step is done
// they return to the action they started with in one click. Only a path of this console is followed back.
import type {
  LocationQuery,
  RouteLocationNormalizedLoaded,
  RouteLocationRaw,
  Router,
} from 'vue-router'

/** The name of the query member that carries the page to return to. */
export const RETURN_KEY = 'from'

/** The name of the query member that asks a page to reopen the dialog (by key) that was left (lib/dialog-drafts.ts). */
export const RESUME_KEY = 'resume'

/** A path of this console: it starts with one slash and is not a link to another site or a protocol. */
export function safeReturnPath(v: unknown): string | null {
  if (typeof v !== 'string' || v.length === 0 || v.length > 2000) return null
  if (!v.startsWith('/') || v.startsWith('//') || v.includes('\\')) return null
  for (let i = 0; i < v.length; i++) {
    const c = v.charCodeAt(i)
    if (c < 0x20 || c === 0x7f) return null // a control character
  }
  return v
}

/** `to` with the current page as the page to return to. A link to the current page itself gets nothing. */
export function withReturn(
  to: RouteLocationRaw,
  current: Pick<RouteLocationNormalizedLoaded, 'fullPath' | 'name'>,
): RouteLocationRaw {
  // The page to return to is this page without its own way back: a trip there and back again never nests.
  const from = safeReturnPath(withoutReturn(current.fullPath))
  if (!from) return to
  if (typeof to === 'string') {
    if (to.split(/[?#]/)[0] === current.fullPath.split(/[?#]/)[0]) return to
    const sep = to.includes('?') ? '&' : '?'
    const [path, hash] = to.split('#')
    return `${path}${sep}${RETURN_KEY}=${encodeURIComponent(from)}${hash !== undefined ? `#${hash}` : ''}`
  }
  // A link to this same page with nothing that changes the view (no other tab, section or object) needs no way back;
  // one to another tab or section of it does, so the person can return to the tab they were on.
  if (
    'name' in to &&
    to.name === current.name &&
    !('params' in to && to.params) &&
    !('query' in to && to.query) &&
    !('hash' in to && to.hash)
  )
    return to
  const query: LocationQuery = { ...((to as { query?: LocationQuery }).query ?? {}) }
  query[RETURN_KEY] = from
  return { ...to, query } as RouteLocationRaw
}

/** The words for a page to return to: its title, with the database, table, mirror or server it is about. */
export function returnLabel(router: Router, path: string): string {
  try {
    const r = router.resolve(path)
    const title = typeof r.meta.title === 'string' ? r.meta.title : 'the previous page'
    const p = r.params as Record<string, string | string[] | undefined>
    const one = (k: string): string =>
      Array.isArray(p[k]) ? (p[k] as string[]).join('/') : (p[k] ?? '')
    const subject = one('table') ? `${one('schema')}.${one('table')}` : one('name') || one('id')
    return subject ? `${title} ${subject}` : title
  } catch {
    return 'the previous page'
  }
}

/** `query` of a move inside a page (another tab) with the way back of the current address kept, so a reload still has it. */
export function keepReturn(
  current: LocationQuery,
  query: Record<string, string>,
): Record<string, string> {
  const from = safeReturnPath(current[RETURN_KEY])
  return from ? { ...query, [RETURN_KEY]: from } : query
}

/** A path without the `from` member of its query. */
export function withoutReturn(fullPath: string): string {
  const hashAt = fullPath.indexOf('#')
  const hash = hashAt >= 0 ? fullPath.slice(hashAt) : ''
  const rest = hashAt >= 0 ? fullPath.slice(0, hashAt) : fullPath
  const q = rest.indexOf('?')
  if (q < 0) return fullPath
  const kept = rest
    .slice(q + 1)
    .split('&')
    .filter((p) => p !== '' && p.split('=')[0] !== RETURN_KEY)
  return rest.slice(0, q) + (kept.length ? `?${kept.join('&')}` : '') + hash
}
