// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Test helpers: render the real app (router, pinia, query client) against the mock API.
import { createMemoryHistory, type Router } from 'vue-router'
import { setActivePinia, type Pinia } from 'pinia'
import { VueQueryPlugin, type QueryClient } from '@tanstack/vue-query'
import { render, screen, waitFor, within, type RenderResult } from '@testing-library/vue'
import type userEvent from '@testing-library/user-event'
import type { Component } from 'vue'
import App from '@/App.vue'
import { createKingres } from '@/bootstrap'
import { useSessionStore } from '@/stores/session'
import { getState } from '@/mocks/http'

export interface AppHarness extends RenderResult {
  router: Router
  pinia: Pinia
  queryClient: QueryClient
}

/**
 * Builds the real app graph (see bootstrap.ts) with a memory history and test query defaults:
 * no retries, nothing kept between tests.
 */
const built: { dispose: () => void }[] = []

/** Removes the global hooks of every app built by the test that just ended. */
export function disposeBuiltApps(): void {
  for (const app of built.splice(0)) app.dispose()
}

function build() {
  const kingres = createKingres(createMemoryHistory())
  built.push(kingres)
  setActivePinia(kingres.pinia)
  const { queryClient } = kingres
  queryClient.setDefaultOptions({
    ...queryClient.getDefaultOptions(),
    queries: { ...queryClient.getDefaultOptions().queries, retry: false, gcTime: 0, staleTime: 0 },
  })
  return kingres
}

/** Signs in through the mock API and returns once the session store knows the user. */
export async function signInAs(pinia: Pinia, username = 'admin'): Promise<void> {
  await useSessionStore(pinia).signIn(username, 'demo-password')
}

/** Renders the whole app at `path`, signed in as `user` (or signed out with `user: null`). */
export async function renderApp(
  path: string,
  options: { user?: string | null } = {},
): Promise<AppHarness> {
  const { pinia, queryClient, router } = build()
  const user = options.user === undefined ? 'admin' : options.user
  if (user) await signInAs(pinia, user)
  await router.push(path)
  await router.isReady()
  const result = render(App as Component, {
    global: { plugins: [pinia, [VueQueryPlugin, { queryClient }], router] },
  })
  return { ...result, router, pinia, queryClient }
}

/** Renders a single component with the app plugins (no router outlet). */
export async function renderComponent(
  component: Component,
  props: Record<string, unknown> = {},
  options: { user?: string } = {},
): Promise<AppHarness> {
  const { pinia, queryClient, router } = build()
  await signInAs(pinia, options.user ?? 'admin')
  await router.push('/dashboard')
  const result = render(component, {
    props,
    global: { plugins: [pinia, [VueQueryPlugin, { queryClient }], router] },
  })
  return { ...result, router, pinia, queryClient }
}

/** Waits until the loading placeholders are gone. */
export async function settled(): Promise<void> {
  await waitFor(() => {
    if (document.querySelector('.skeleton')) throw new Error('still loading')
  })
}

/**
 * Puts every clock of the mock in line with the answering server's. The seed has one server whose clock is 1.82 s off
 * (contract 0.8.0), which raises the alert `clockDifference`; tests of alerts that count or list alerts do not want it.
 */
export function calmClocks(): void {
  for (const clock of Object.values(getState().config.clocks)) clock.offsetMs = 0
}

/**
 * Moves the primary of one group to a standby of it, as a failover would, so that the group runs away from its
 * preferred server. Since 0.5.1 "Restore preferred primaries" is blocked while every group is on its preferred
 * server, which is the state of the seed: a test that opens that dialog makes the state first.
 */
export function putAPrimaryAwayFromHome(): void {
  const g = getState().groups.find(
    (x) => x.primaryServerId !== null && x.standbyServerIds.length > 0,
  )
  const [other, ...rest] = g?.standbyServerIds ?? []
  if (!g || g.primaryServerId === null || other === undefined)
    throw new Error('the mock has no group with a standby')
  g.standbyServerIds = [g.primaryServerId, ...rest]
  g.primaryServerId = other
}

/** Opens the "..." menu of a table row. */
export async function openRowMenu(
  user: ReturnType<typeof userEvent.setup>,
  row: HTMLElement,
): Promise<void> {
  await user.click(within(row).getByRole('button', { name: /^actions for/i }))
}

/** Clicks an action of a table row: the button itself when the row shows one, else the item of its "..." menu. */
export async function clickRowAction(
  user: ReturnType<typeof userEvent.setup>,
  row: HTMLElement,
  name: RegExp,
): Promise<void> {
  const direct = within(row).queryByRole('button', { name })
  if (direct) {
    await user.click(direct)
    return
  }
  await openRowMenu(user, row)
  await user.click(await screen.findByRole('menuitem', { name }))
}

/** Opens the menu of the n-th server row of the Servers page and clicks the item with this test id. */
export async function clickMenuItem(
  user: ReturnType<typeof userEvent.setup>,
  index: number,
  testid: string,
): Promise<void> {
  const rows = await screen.findAllByTestId(/^server-row-/)
  await openRowMenu(user, rows[index]!)
  await user.click(await screen.findByTestId(testid))
}

/** The address of a link without its way back (`from`, lib/return-to.ts): what the link opens. */
export function hrefOf(el: Element | null | undefined): string | null {
  const href = el?.getAttribute('href') ?? null
  if (href === null) return null
  const [rest, hash] = href.split('#') as [string, string | undefined]
  const [path, query] = rest.split('?') as [string, string | undefined]
  const kept = (query ?? '').split('&').filter((p) => p !== '' && p.split('=')[0] !== 'from')
  return path + (kept.length ? `?${kept.join('&')}` : '') + (hash !== undefined ? `#${hash}` : '')
}
