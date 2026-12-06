// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Trusted table owners in the console (issue 57, contract 0.45.0 placeholder): the card of the cluster settings, the dialog that asks for
// the typed name, the notice of the storage dialog with "Trust this owner", the deprecated switch, and the mock that follows the contract.
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { createPinia } from 'pinia'
import { endpoints } from '@/api/endpoints'
import { getState } from '@/mocks/http'
import { applySwitches } from '@/mocks/switches'
import { mockServer } from '@/mocks/server'
import { renderApp, signInAs } from './helpers'

const sw = (q: string) => applySwitches(new URLSearchParams(q), getState())
const dialogOf = async (name: RegExp) => within(await screen.findByRole('dialog', { name }))
const bodies: unknown[] = []
let recording = false
mockServer.events.on('request:start', async ({ request }) => {
  if (
    recording &&
    request.method === 'PATCH' &&
    new URL(request.url).pathname.endsWith('/settings/cluster')
  )
    bodies.push(await request.clone().json())
})
beforeEach(() => {
  bodies.length = 0
  recording = false
})

type Fail = { problem?: { errors?: { field: string; code?: string }[] } }
const update = (trustedOwners: object) =>
  endpoints.updateClusterSettings({ analytics: { trustedOwners } })
async function codesOf(p: Promise<unknown>): Promise<string[]> {
  try {
    await p
  } catch (e) {
    const errs = (e as Fail).problem?.errors ?? []
    return errs.map((x) => `${x.field}:${x.code}`)
  }
  return []
}

describe('the mock follows the contract for the list of trusted owners', () => {
  it('is empty by default, and the answer always has the list', async () => {
    await signInAs(createPinia())
    const s = await endpoints.getClusterSettings()
    expect(s.analytics?.trustedOwners).toEqual([])
    expect(s.analytics?.allowNonSuperuserOwners).toBe(false)
  })

  it('adds and removes by name, sorted, with information about each listed role', async () => {
    await signInAs(createPinia())
    const s = await update({ add: ['analyst', 'app_rw'] })
    expect(s.analytics?.trustedOwners).toEqual(['analyst', 'app_rw'])
    expect(
      s.analytics?.trustedOwnersInfo?.map((i) => [i.name, i.exists, i.canLogin, i.identity]),
    ).toEqual([
      ['analyst', true, true, 'ok'],
      ['app_rw', true, true, 'ok'],
    ])
    const after = await update({ remove: ['app_rw', 'nobody'] })
    expect(after.analytics?.trustedOwners).toEqual(['analyst'])
  })

  it('refuses the entries that the contract refuses, with the field and the code', async () => {
    await signInAs(createPinia())
    expect(await codesOf(update({ add: ['nobody'] }))).toEqual([
      '/analytics/trustedOwners/add/0:not_found',
    ])
    expect(await codesOf(update({ add: ['admin'] }))).toEqual([
      '/analytics/trustedOwners/add/0:already_trusted',
    ])
    expect(await codesOf(update({ add: ['kingres_admin'] }))).toEqual([
      '/analytics/trustedOwners/add/0:not_found',
    ])
    expect(await codesOf(update({ add: ['app_ro'] }))).toEqual([
      '/analytics/trustedOwners/add/0:group_role',
    ])
    expect(await codesOf(update({ add: ['analyst'], remove: ['analyst'] }))).toEqual([
      '/analytics/trustedOwners/add/0:conflict',
    ])
    expect(await codesOf(update({}))).toEqual(['/analytics/trustedOwners:required'])
    expect(
      (await update({ add: ['app_ro'], allowGroupRole: true })).analytics?.trustedOwners,
    ).toEqual(['app_ro'])
    expect(getState().settings.analytics?.trustedOwners).toEqual(['app_ro'])
  })

  it('refuses groups_differ unless the name is in confirmDifferences', async () => {
    sw('analytics=owner:differs')
    await signInAs(createPinia())
    expect(await codesOf(update({ add: ['analyst'] }))).toEqual([
      '/analytics/trustedOwners/add/0:groups_differ',
    ])
    expect(await codesOf(update({ add: ['analyst'], confirmDifferences: ['app_rw'] }))).toEqual([
      '/analytics/trustedOwners/add/0:groups_differ',
    ])
    expect(
      (await update({ add: ['analyst'], confirmDifferences: ['analyst'] })).analytics
        ?.trustedOwners,
    ).toEqual(['analyst'])
  })

  it('refuses a cluster role that exists, and a list of more than 64', async () => {
    await signInAs(createPinia())
    getState().roles.push({ ...getState().roles[1]!, name: 'kingres_ops', clusterRoles: [] })
    expect(await codesOf(update({ add: ['kingres_ops'] }))).toEqual([
      '/analytics/trustedOwners/add/0:group_role',
    ])
    for (let i = 0; i < 65; i++)
      getState().roles.push({ ...getState().roles[1]!, name: `bulk_${i}`, clusterRoles: [] })
    const names = Array.from({ length: 65 }, (_, i) => `bulk_${i}`)
    expect(await codesOf(update({ add: names }))).toEqual(['/analytics/trustedOwners/add:too_many'])
  })

  it('a listed owner is trusted by the list in the preview, and the blocker names the owner', async () => {
    sw('analytics=timeseries,owner:untrusted')
    await signInAs(createPinia())
    const req = { accessMethod: 'columnar' } as const
    const before = await endpoints.previewTableStorage('shop', 'public', 'clicks', req)
    expect(before.ownerTrusted).toBe(false)
    expect(before.ownerTrustedBy).toBeNull()
    expect(before.blockers.find((b) => b.code === 'owner_not_trusted')?.owner).toBe('analyst')
    await update({ add: ['analyst'] })
    const after = await endpoints.previewTableStorage('shop', 'public', 'clicks', req)
    expect(after.ownerTrusted).toBe(true)
    expect(after.ownerTrustedBy).toBe('listed')
    expect(after.blockers.find((b) => b.code === 'owner_not_trusted')).toBeUndefined()
  })

  it('the switch alone still trusts, and the answer says it is the switch', async () => {
    sw('analytics=timeseries,owner:untrusted')
    await signInAs(createPinia())
    await endpoints.updateClusterSettings({ analytics: { allowNonSuperuserOwners: true } })
    const p = await endpoints.previewTableStorage('shop', 'public', 'clicks', {
      accessMethod: 'columnar',
    })
    expect(p.ownerTrustedBy).toBe('switch')
  })
})

describe('the card Trusted table owners', () => {
  it('is empty by default and says what a listed role means', async () => {
    await renderApp('/settings')
    const card = within(await screen.findByTestId('trusted-owners-card'))
    expect(card.getByTestId('trusted-owners-empty')).toHaveTextContent(
      /only the tables of superusers/i,
    )
    expect(card.getByTestId('trusted-owners-text')).toHaveTextContent(
      /list only a role that you would give superuser access to\. a listed role is trusted together with everyone who can become it/i,
    )
    expect(screen.getByTestId('allow-non-superuser-owners-deprecated')).toHaveTextContent(
      /deprecated: trusts every role\. prefer the list/i,
    )
    expect(screen.queryByTestId('trusted-owners-switch-on')).not.toBeInTheDocument()
  })

  it('asks for the typed name before it trusts, and sends only that change', async () => {
    const user = userEvent.setup()
    recording = true
    await renderApp('/settings')
    await user.click(await screen.findByTestId('trusted-owner-add'))
    const dialog = await dialogOf(/trust this table owner\?/i)
    expect(dialog.getByTestId('trust-owner-warning')).toHaveTextContent(/superuser access/i)
    const pick = await dialog.findByTestId('trust-owner-role')
    await waitFor(() =>
      expect(within(pick).getByRole('option', { name: 'analyst' })).toBeInTheDocument(),
    )
    // neither a superuser nor a cluster role nor a group is pre-listed as a choice a person can click through
    expect(within(pick).queryByRole('option', { name: 'admin' })).not.toBeInTheDocument()
    await user.selectOptions(pick, 'analyst')
    const confirm = dialog.getByRole('button', { name: /^trust owner$/i })
    expect(confirm).toBeDisabled()
    await user.type(dialog.getByRole('textbox'), 'analys')
    expect(confirm).toBeDisabled()
    await user.type(dialog.getByRole('textbox'), 't')
    await waitFor(() => expect(confirm).toBeEnabled())
    expect(bodies).toEqual([])
    await user.click(confirm)
    expect(await screen.findByTestId('trusted-owner-analyst')).toBeInTheDocument()
    expect(bodies).toEqual([{ analytics: { trustedOwners: { add: ['analyst'] } } }])
  })

  it('a role that cannot log in needs the group confirmation, and sends allowGroupRole', async () => {
    const user = userEvent.setup()
    recording = true
    await renderApp('/settings')
    await user.click(await screen.findByTestId('trusted-owner-add'))
    const dialog = await dialogOf(/trust this table owner\?/i)
    const pick = await dialog.findByTestId('trust-owner-role')
    await waitFor(() =>
      expect(within(pick).getByRole('option', { name: 'app_ro' })).toBeInTheDocument(),
    )
    await user.selectOptions(pick, 'app_ro')
    expect(await dialog.findByTestId('trust-owner-group')).toHaveTextContent(
      /cannot log in, so it is a group/i,
    )
    await user.type(dialog.getByRole('textbox'), 'app_ro')
    await user.click(dialog.getByRole('button', { name: /^trust owner$/i }))
    expect(bodies).toEqual([])
    await user.click(dialog.getByRole('checkbox'))
    await user.click(dialog.getByRole('button', { name: /^trust owner$/i }))
    expect(await screen.findByTestId('trusted-owner-app_ro')).toBeInTheDocument()
    expect(bodies).toEqual([
      { analytics: { trustedOwners: { add: ['app_ro'], allowGroupRole: true } } },
    ])
  })

  it('shows a refusal of differing groups, and sends confirmDifferences only after the person confirms', async () => {
    sw('analytics=owner:differs')
    const user = userEvent.setup()
    recording = true
    await renderApp('/settings')
    await user.click(await screen.findByTestId('trusted-owner-add'))
    const dialog = await dialogOf(/trust this table owner\?/i)
    const pick = await dialog.findByTestId('trust-owner-role')
    await waitFor(() =>
      expect(within(pick).getByRole('option', { name: 'analyst' })).toBeInTheDocument(),
    )
    await user.selectOptions(pick, 'analyst')
    await user.type(dialog.getByRole('textbox'), 'analyst')
    await user.click(dialog.getByRole('button', { name: /^trust owner$/i }))
    // refused: nothing is listed, the difference is shown, and there is a separate confirmation step
    expect(await dialog.findByTestId('trust-owner-differs')).toHaveTextContent(
      /not the same on every server group.*differs between servers 1 and 2 \(login, createdb\)/is,
    )
    expect(bodies).toEqual([{ analytics: { trustedOwners: { add: ['analyst'] } } }])
    expect(getState().settings.analytics?.trustedOwners).toEqual([])
    const again = dialog.getByRole('button', { name: /trust owner despite the differences/i })
    await user.click(again)
    expect(bodies).toHaveLength(1)
    await user.click(dialog.getByRole('checkbox'))
    await user.click(again)
    expect(await screen.findByTestId('trusted-owner-analyst')).toBeInTheDocument()
    expect(bodies[1]).toEqual({
      analytics: { trustedOwners: { add: ['analyst'], confirmDifferences: ['analyst'] } },
    })
  })

  // The answer of the server when the role is refused on several counts at once (ownertrust.go: groups_differ with group_role).
  async function openWith(role: string, handler: ((body: unknown) => Response | null) | null) {
    const user = userEvent.setup()
    if (handler) {
      const { http } = await import('msw')
      mockServer.use(
        http.patch(
          '*/settings/cluster',
          async ({ request }) => handler(await request.clone().json()) ?? undefined,
        ),
      )
    }
    await renderApp('/settings')
    await user.click(await screen.findByTestId('trusted-owner-add'))
    const dialog = await dialogOf(/trust this table owner?/i)
    const pick = await dialog.findByTestId('trust-owner-role')
    await waitFor(() =>
      expect(within(pick).getByRole('option', { name: role })).toBeInTheDocument(),
    )
    await user.selectOptions(pick, role)
    await user.type(dialog.getByRole('textbox'), role)
    return { user, dialog, pick }
  }
  const problem = (errors: { field: string; message: string; code: string }[]) =>
    new Response(
      JSON.stringify({
        type: 'about:blank',
        title: 'x',
        status: 400,
        code: 'validation_failed',
        errors,
      }),
      { status: 400, headers: { 'Content-Type': 'application/problem+json' } },
    )
  const F = '/analytics/trustedOwners/add/0'

  it('groups_differ together with group_role shows the group box too and sends both confirmations', async () => {
    recording = true
    let calls = 0
    const { user, dialog } = await openWith('analyst', (b) => {
      calls++
      const t = (
        b as {
          analytics: { trustedOwners: { allowGroupRole?: boolean; confirmDifferences?: string[] } }
        }
      ).analytics.trustedOwners
      const errs: { field: string; message: string; code: string }[] = []
      if (!t.confirmDifferences)
        errs.push({
          field: F,
          message: 'differs between servers 1 and 2 (login)',
          code: 'groups_differ',
        })
      if (!t.allowGroupRole)
        errs.push({ field: F, message: 'cannot log in on server 2', code: 'group_role' })
      return errs.length ? problem(errs) : null
    })
    expect(dialog.queryByTestId('trust-owner-group')).not.toBeInTheDocument()
    await user.click(dialog.getByRole('button', { name: /^trust owner$/i }))
    expect(await dialog.findByTestId('trust-owner-differs')).toBeInTheDocument()
    expect(await dialog.findByTestId('trust-owner-group')).toHaveTextContent(
      /on at least one server/i,
    )
    expect(dialog.getByTestId('trust-owner-differs-hint')).toBeInTheDocument()
    const again = dialog.getByRole('button', { name: /trust owner despite the differences/i })
    await user.click(again)
    expect(calls).toBe(1)
    await user.click(within(dialog.getByTestId('trust-owner-group')).getByRole('checkbox'))
    await user.click(again)
    expect(calls).toBe(1)
    await user.click(within(dialog.getByTestId('trust-owner-differs-check')).getByRole('checkbox'))
    await user.click(again)
    expect(await screen.findByTestId('trusted-owner-analyst')).toBeInTheDocument()
    expect(bodies[1]).toEqual({
      analytics: {
        trustedOwners: { add: ['analyst'], allowGroupRole: true, confirmDifferences: ['analyst'] },
      },
    })
  })

  it('a repeated groups_differ answer needs a fresh tick, and a role change resets the box', async () => {
    const { user, dialog, pick } = await openWith('analyst', () =>
      problem([{ field: F, message: 'differs again', code: 'groups_differ' }]),
    )
    await user.click(dialog.getByRole('button', { name: /^trust owner$/i }))
    const box = within(await dialog.findByTestId('trust-owner-differs-check')).getByRole('checkbox')
    await user.click(box)
    expect(box).toBeChecked()
    await user.click(dialog.getByRole('button', { name: /despite the differences/i }))
    await waitFor(() => expect(box).not.toBeChecked())
    expect(dialog.getByTestId('trust-owner-differs')).toHaveTextContent(/differs again/)
    await user.selectOptions(pick, 'app_rw')
    expect(dialog.queryByTestId('trust-owner-differs')).not.toBeInTheDocument()
    expect(dialog.getByRole('button', { name: /^trust owner$/i })).toBeInTheDocument()
  })

  it('a refusal that is not groups_differ still shows the problem notice, and so does a network error', async () => {
    const { user, dialog } = await openWith('analyst', () =>
      problem([{ field: F, message: 'no such role', code: 'not_found' }]),
    )
    await user.click(dialog.getByRole('button', { name: /^trust owner$/i }))
    expect(await dialog.findByText(/no such role/)).toBeInTheDocument()
    expect(dialog.queryByTestId('trust-owner-differs')).not.toBeInTheDocument()
  })

  it('a network error shows the problem notice and no differs box', async () => {
    const { http, HttpResponse } = await import('msw')
    const { user, dialog } = await openWith('analyst', null)
    mockServer.use(http.patch('*/settings/cluster', () => HttpResponse.error()))
    await user.click(dialog.getByRole('button', { name: /^trust owner$/i }))
    await waitFor(() => expect(document.querySelector('[data-code]')).not.toBeNull(), {
      timeout: 20000,
    })
    expect(dialog.queryByTestId('trust-owner-differs')).not.toBeInTheDocument()
    expect(getState().settings.analytics?.trustedOwners).toEqual([])
  })

  it('removes a role after a plain confirmation', async () => {
    getState().settings.analytics = { allowNonSuperuserOwners: false, trustedOwners: ['analyst'] }
    const user = userEvent.setup()
    recording = true
    await renderApp('/settings')
    await user.click(await screen.findByTestId('trusted-owner-remove-analyst'))
    const dialog = await dialogOf(/stop trusting analyst\?/i)
    expect(bodies).toEqual([])
    await user.click(dialog.getByRole('button', { name: /^remove$/i }))
    await waitFor(() => expect(screen.getByTestId('trusted-owners-empty')).toBeInTheDocument())
    expect(bodies).toEqual([{ analytics: { trustedOwners: { remove: ['analyst'] } } }])
  })

  it('says that the list has no effect while the global switch is on', async () => {
    getState().settings.analytics = { allowNonSuperuserOwners: true, trustedOwners: [] }
    await renderApp('/settings')
    expect(await screen.findByTestId('trusted-owners-switch-on')).toHaveTextContent(
      /the global switch is on: every owner is trusted, the list has no effect/i,
    )
  })
})

describe('the notice of an owner that is not trusted', () => {
  it('says that nobody trusts the owner, and Trust this owner opens the dialog with the name; nothing is trusted by the click', async () => {
    sw('analytics=timeseries,owner:untrusted')
    const user = userEvent.setup()
    recording = true
    await renderApp('/databases/shop/tables/public/clicks')
    await user.click(await screen.findByTestId('convert-storage'))
    const dialog = await dialogOf(/^convert storage of table clicks/i)
    const notice = await dialog.findByTestId('owner-not-trusted')
    expect(within(notice).getByTestId('owner-trusted-by')).toHaveTextContent(
      /nobody trusts this owner/i,
    )
    await user.click(within(notice).getByTestId('trust-this-owner'))
    expect(bodies).toEqual([])
    const trust = await dialogOf(/trust this table owner\?/i)
    expect(await trust.findByTestId('trust-owner-role')).toHaveValue('analyst')
    const confirm = trust.getByRole('button', { name: /^trust owner$/i })
    expect(confirm).toBeDisabled()
    await user.type(trust.getByRole('textbox'), 'analyst')
    await user.click(confirm)
    await waitFor(() =>
      expect(bodies).toEqual([{ analytics: { trustedOwners: { add: ['analyst'] } } }]),
    )
    expect(getState().settings.analytics?.trustedOwners).toEqual(['analyst'])
  })
})
