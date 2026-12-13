// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The typed REST client. Types come from the generated schema; this file adds the session
// concerns (CSRF header, setup token), the one place where path parameters are encoded, the
// cancelling of requests when the session ends, and the conversion of failures to ApiError.
import createClient, { defaultPathSerializer, type Middleware } from 'openapi-fetch'
import type { paths } from './schema'
import { ApiError, isProblem, isSessionLost, networkError } from './problem'
import {
  registerServerStateReset,
  reportSessionLost,
  reportSystemDatabaseStopped,
} from './server-state'
import { isAddressableSegment } from '@/lib/path-segment'

export const API_BASE_PATH = '/api/v1'

/** CSRF token of the current session; the session store sets it after sign-in. */
let csrfToken: string | null = null
/** One-time setup token, held in memory only while the setup wizard is open. */
let setupToken: string | null = null

export function setCsrfToken(token: string | null): void {
  csrfToken = token
}

export function setSetupToken(token: string | null): void {
  setupToken = token
}

const MUTATING = new Set(['POST', 'PUT', 'PATCH', 'DELETE'])

const sessionHeaders: Middleware = {
  onRequest({ request }) {
    if (csrfToken && MUTATING.has(request.method)) request.headers.set('X-CSRF-Token', csrfToken)
    if (setupToken) request.headers.set('X-Setup-Token', setupToken)
    return request
  },
}

/** Absolute base URL: the Node-based test runner cannot resolve relative URLs. */
function baseUrl(): string {
  const origin = typeof location === 'undefined' ? 'http://localhost' : location.origin
  return `${origin}${API_BASE_PATH}`
}

/** Requests that have been sent and have not answered yet; they are cancelled when a session ends. */
const inFlight = new Set<AbortController>()

/** Cancels every request in flight, so that a late answer can never reach the next user. */
export function abortInFlightRequests(): void {
  for (const controller of [...inFlight]) controller.abort()
  inFlight.clear()
}
registerServerStateReset(abortInFlightRequests)

/**
 * Serializes path parameters. Every value is percent-encoded as one path segment, so that a name
 * with `/`, `?`, `#` or `%` in it addresses exactly that object. A value that no URL can carry
 * (`.`, `..` and the empty string are removed or collapsed by the URL parser, also when written
 * `%2E`) is refused: sending it would address a different object than the one shown.
 */
function pathSerializer(pathname: string, params: Record<string, unknown>): string {
  for (const value of Object.values(params)) {
    if (typeof value === 'string' && !isAddressableSegment(value)) {
      throw new ApiError({
        type: 'about:blank',
        title: 'This name cannot be used in a request',
        status: 400,
        code: 'bad_request',
        detail: `The name ${JSON.stringify(value)} cannot be sent in a URL path, so no request was made.`,
      })
    }
  }
  return defaultPathSerializer(pathname, params)
}

/** The method of the request that a response answers; `unwrap` puts it on the error, so that the words can tell a read from a change. */
const methods = new WeakMap<Response, string>()

export const api = createClient<paths>({
  baseUrl: baseUrl(),
  credentials: 'same-origin',
  pathSerializer,
  // Looked up at call time so that tests and the mock service worker can replace global fetch.
  fetch: async (request) => {
    // One controller per request: the session ending aborts it, and so does the caller's own signal.
    const controller = new AbortController()
    const fromCaller = () => controller.abort(request.signal.reason)
    if (request.signal.aborted) fromCaller()
    else request.signal.addEventListener('abort', fromCaller, { once: true })
    inFlight.add(controller)
    try {
      const response = await globalThis.fetch(new Request(request, { signal: controller.signal }))
      methods.set(response, request.method)
      return response
    } catch (cause) {
      throw networkError(cause)
    } finally {
      request.signal.removeEventListener('abort', fromCaller)
      inFlight.delete(controller)
    }
  },
})
api.use(sessionHeaders)

interface Result<T> {
  data?: T
  error?: unknown
  response: Response
}

/** Problem code for an answer that is not a problem document, from its HTTP status. */
function codeForStatus(status: number): ApiError['problem']['code'] {
  if (status === 401) return 'unauthenticated'
  if (status === 403) return 'forbidden'
  if (status === 404) return 'not_found'
  if (status === 405) return 'method_not_allowed'
  if (status === 429) return 'rate_limited'
  if ([502, 503, 504].includes(status)) return 'service_unavailable'
  return status >= 500 ? 'internal_error' : 'bad_request'
}

/** `Retry-After` as whole seconds (the contract sends a number); an HTTP date or junk is ignored. */
export function parseRetryAfter(value: string | null): number | null {
  if (value === null || !/^\d{1,6}$/.test(value.trim())) return null
  return Number(value.trim())
}

/**
 * A list answer that has nothing in it can come as `items: null` (a Go nil slice: 0.4.0 did it for the check reports of a ledger
 * database), which the contract does not allow and which broke `flatMap` and `.length` in the pages (C04). It is read as [].
 */
function emptyLists<T>(data: T): T {
  if (typeof data === 'object' && data !== null && 'items' in data && data.items === null)
    return { ...data, items: [] }
  return data
}

/**
 * Awaits an openapi-fetch call and returns its data, or throws an ApiError.
 * Every query, mutation and task poll goes through this, so components never see raw responses,
 * and an answer that says "the session is gone" is noticed in one place whoever asked.
 *
 * `keepSession` is for a transfer that must not lose its place: an answer that says the session is gone is
 * thrown as an error and is not reported, so the page is not sent to the sign-in page. The caller asks for
 * the password again and goes on (the uploader of a long file does).
 */
export async function unwrap<T>(
  call: Promise<Result<T>>,
  options: { keepSession?: boolean } = {},
): Promise<T> {
  let result: Result<T>
  try {
    result = await call
  } catch (cause) {
    throw cause instanceof ApiError ? cause : networkError(cause)
  }
  if (result.response.ok) return emptyLists(result.data) as T
  const retryAfter = parseRetryAfter(result.response.headers.get('Retry-After'))
  const error = isProblem(result.error)
    ? new ApiError(result.error, false, retryAfter)
    : new ApiError(
        {
          type: 'about:blank',
          title: result.response.statusText || 'Unexpected response',
          status: result.response.status >= 400 ? result.response.status : 500,
          // A proxy answers with its own page (not a problem document) when the server is down or
          // when it ends the session itself.
          code: codeForStatus(result.response.status),
          detail: 'The server answered with something that is not a problem document.',
        },
        true,
        retryAfter,
      )
  error.method = methods.get(result.response) ?? null
  if (isSessionLost(error) && options.keepSession !== true) reportSessionLost()
  if (error.code === 'system_database_stopped') reportSystemDatabaseStopped()
  throw error
}
