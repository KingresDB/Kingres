// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The prerequisites of the platform pages (Settings, Configuration, Extensions, Upgrade, Security, This server): the shared
// pattern (a refusal shows the step that comes first, as a link for a role that may take it and as the role that may for one
// that may not), the routes that open the right place, the reasons that a sighted person reads, and the steps that are
// offered where they are needed.
import { afterEach, describe, expect, it } from 'vitest'
import { defineComponent, h } from 'vue'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { mockServer } from '@/mocks/server'
import { getState } from '@/mocks/http'
import { upgradeOf } from '@/mocks/upgrade'
import { ApiError } from '@/api/problem'
import ProblemNotice from '@/components/ProblemNotice.vue'
import BlockerList from '@/components/extensions/BlockerList.vue'
import RemedyLink from '@/components/RemedyLink.vue'
import { useFeatureLocks } from '@/composables/useFeatureLocks'
import { blockerRemedy } from '@/lib/remedies/platform'
import { remedyFor } from '@/lib/remedies'
import { renderApp, renderComponent } from './helpers'

afterEach(() => mockServer.resetHandlers())

const refusal = (code: string, status = 409) =>
  new ApiError({ type: 'about:blank', title: 'Refused', status, code } as never)

describe('the shared pattern: a refusal names the step that comes first', () => {
  it('links the step for a role that may take it', async () => {
    await renderComponent(ProblemNotice, { error: refusal('config_change_superseded') })
    const link = await screen.findByTestId('remedy-link')
    expect(link).toHaveTextContent('Open the changes to revert the later one')
    expect(link.getAttribute('href')).toContain('/configuration?tab=changes')
    expect(screen.queryByTestId('remedy-role')).toBeNull()
  })

  it('names the cluster role for one that may not', async () => {
    await renderComponent(
      ProblemNotice,
      { error: refusal('config_change_superseded') },
      { user: 'ops' },
    )
    expect(await screen.findByTestId('remedy-role')).toHaveTextContent(
      /needs the kingres_admin cluster role/,
    )
    expect(screen.queryByTestId('remedy-link')).toBeNull()
  })

  it('has a step for each prerequisite code of the platform', () => {
    for (const code of [
      'data_transfer_disabled',
      'config_change_superseded',
      'extension_missing',
      'preload_worker_slots',
      'extension_unavailable',
      'server_requirement_missing',
      'cluster_upgrade_in_progress',
      'upgrade_check_unavailable',
      'system_database_stopped',
    ])
      expect(remedyFor(code), code).not.toBeNull()
    expect(remedyFor('data_transfer_disabled')?.to).toEqual({
      name: 'settings',
      hash: '#settings-data-transfer',
    })
  })
})

describe('the routes that open the right place', () => {
  it('Settings opens the section of the hash', async () => {
    await renderApp('/settings#settings-data-transfer')
    await waitFor(() => expect(document.activeElement?.id).toBe('settings-data-transfer'))
  })

  it('Security opens the section of the tab, and the first readable one when the role may not read it', async () => {
    await renderApp('/security?tab=audit')
    expect(await screen.findByRole('tab', { name: 'Audit log' })).toHaveAttribute(
      'aria-selected',
      'true',
    )
  })

  it('Security for kingres_ops has the stored secrets only, and says who reads the rest', async () => {
    await renderApp('/security?tab=audit', { user: 'ops' })
    expect(await screen.findByRole('tab', { name: 'Stored secrets' })).toHaveAttribute(
      'aria-selected',
      'true',
    )
    expect(screen.queryByRole('tab', { name: 'Audit log' })).toBeNull()
    expect(await screen.findByTestId('role-note')).toHaveTextContent(/kingres_admin cluster role/)
  })

  it('the network rules point to the stored bind password of an ldap rule', async () => {
    const user = userEvent.setup()
    await renderApp('/security?tab=network')
    await user.click(await screen.findByRole('button', { name: 'Add rule' }))
    const select = (await screen.findAllByRole('combobox', { name: /method/ })).pop()!
    await user.selectOptions(select, 'ldap')
    const link = await screen.findByRole('link', { name: 'store the bind password first' })
    expect(link.getAttribute('href')).toContain('tab=network')
    expect(link.getAttribute('href')).toContain('#ldap-secrets-title')
  })
})

describe('the roles that cannot change a page say so in words', () => {
  it.each([
    ['/settings', 'Changing a cluster setting'],
    ['/configuration', 'Changing a setting'],
    ['/settings/upgrade', 'Checking for a release'],
    ['/settings/extensions', 'Changing the preload list'],
  ])('%s tells kingres_readonly who may change it', async (path, what) => {
    await renderApp(path, { user: 'viewer' })
    const note = await screen.findAllByTestId('role-note')
    expect(note.map((n) => n.textContent).join(' ')).toContain(what)
    expect(note[0]).toHaveTextContent(/kingres_admin cluster role/)
  })

  it('This server tells kingres_readonly what needs which role', async () => {
    await renderApp('/this-server', { user: 'viewer' })
    const notes = await screen.findAllByTestId('role-note')
    expect(notes).toHaveLength(2)
    expect(notes[0]).toHaveTextContent(/restarting an instance needs the kingres_ops cluster role/)
    expect(notes[1]).toHaveTextContent(/Leaving the cluster .* kingres_admin/)
  })

  it('an administrator sees no note', async () => {
    await renderApp('/settings/upgrade')
    await screen.findByTestId('upgrade-page')
    expect(screen.queryByTestId('role-note')).toBeNull()
  })
})

describe('Settings', () => {
  it('links the servers that wait for a restart to their pages', async () => {
    getState().settings.restart = { required: true, serverIds: ['10.0.0.12'] }
    await renderApp('/settings')
    const link = await screen.findByRole('link', { name: '10.0.0.12' })
    expect(link.getAttribute('href')).toBe('/servers/10.0.0.12')
  })
})

describe('Upgrade', () => {
  it('says in the page why the start waits, and why the checks do not run', async () => {
    const user = userEvent.setup()
    await renderApp('/settings/upgrade')
    expect(await screen.findByTestId('upgrade-start-reason')).toHaveTextContent(
      'The start waits: Run the checks first.',
    )
    const version = screen.getByTestId('upgrade-version')
    await user.clear(version)
    expect(screen.getByTestId('upgrade-version-hint')).toHaveTextContent(/three numbers/)
    await user.type(version, '0.3.0')
    expect(screen.queryByTestId('upgrade-version-hint')).toBeNull()
    await user.click(screen.getByTestId('upgrade-preflight'))
    await screen.findByTestId('upgrade-checks')
    expect(screen.getByTestId('upgrade-start-reason')).toHaveTextContent(
      /Confirm the backup|A check is blocked/,
    )
  })

  it('offers the fetch of the files where the checks would stop for them', async () => {
    const user = userEvent.setup()
    mockServer.use(
      http.get('*/api/v1/upgrade/releases', () =>
        HttpResponse.json({
          items: [
            {
              version: '0.3.0',
              source: 'github',
              publishedAt: '2026-12-01T00:00:00Z',
              notes: '',
              stored: false,
              verified: false,
            },
          ],
        }),
      ),
    )
    await renderApp('/settings/upgrade')
    const note = await screen.findByTestId('upgrade-unfetched')
    expect(note).toHaveTextContent(/files of 0\.3\.0 are not in the store/)
    await user.click(within(note).getByRole('button', { name: 'Fetch the files' }))
    expect(await screen.findByRole('dialog', { name: 'Fetch the release' })).toBeInTheDocument()
  })

  it('lets an administrator change the settings of the check', async () => {
    const user = userEvent.setup()
    await renderApp('/settings/upgrade')
    const card = within(await screen.findByTestId('upgrade-settings'))
    expect(await card.findByTestId('upgrade-settings-state')).toHaveTextContent(/Off\./)
    await user.click(card.getByTestId('upgrade-set-check'))
    await user.click(card.getByTestId('upgrade-set-fetch'))
    await user.click(card.getByTestId('upgrade-settings-save'))
    await waitFor(() =>
      expect(upgradeOf(getState()).settings).toEqual({
        checkEnabled: true,
        checkIntervalSeconds: 86400,
        fetchEnabled: true,
      }),
    )
    await waitFor(() =>
      expect(card.getByTestId('upgrade-settings-state')).toHaveTextContent(/On\./),
    )
  })

  it('refuses an interval below one hour in the form', async () => {
    const user = userEvent.setup()
    await renderApp('/settings/upgrade')
    const card = within(await screen.findByTestId('upgrade-settings'))
    await user.click(await card.findByTestId('upgrade-set-check'))
    const days = card.getByLabelText('Days between two checks')
    await user.clear(days)
    await user.type(days, '0.001')
    await user.click(card.getByTestId('upgrade-settings-save'))
    expect(await card.findByRole('alert')).toHaveTextContent(/3600/)
    expect(upgradeOf(getState()).settings.checkEnabled).toBe(false)
  })

  it('retires a release key with the statement, and not for kingres_readonly', async () => {
    const user = userEvent.setup()
    await renderApp('/settings/upgrade')
    await user.click(await screen.findByTestId('upgrade-retire-aaaaaaaa'))
    const dialog = within(await screen.findByRole('dialog', { name: 'Retire a release key' }))
    expect(dialog.getByTestId('retire-confirm')).toBeDisabled()
    await user.type(dialog.getByTestId('retire-statement'), 'statement')
    await user.click(dialog.getByTestId('retire-confirm'))
    await waitFor(() => expect(upgradeOf(getState()).keys[0]!.state).toBe('retired'))
    await waitFor(() => expect(screen.queryByTestId('upgrade-retire-aaaaaaaa')).toBeNull())
  })

  it('does not let kingres_readonly retire a key', async () => {
    await renderApp('/settings/upgrade', { user: 'viewer' })
    expect(await screen.findByTestId('upgrade-retire-aaaaaaaa')).toHaveAttribute(
      'aria-disabled',
      'true',
    )
  })
})

describe('Configuration', () => {
  it('offers the restart where a change that waits for one was applied', async () => {
    const user = userEvent.setup()
    await renderApp('/configuration?q=max_connections')
    const row = await screen.findByTestId('param-max_connections')
    await user.click(within(row).getByRole('button', { name: 'Edit max_connections' }))
    const dialog = within(await screen.findByRole('dialog', { name: 'Edit max_connections' }))
    await dialog.findByRole('group', { name: 'Level' })
    const input = dialog.getByLabelText('Value')
    await user.clear(input)
    await user.type(input, '200')
    const apply = await dialog.findByRole('button', { name: /^Apply/ })
    await waitFor(() => expect(apply).not.toHaveAttribute('aria-disabled', 'true'))
    await user.click(apply)
    await user.click(await dialog.findByTestId('restart-from-edit'))
    expect(
      await screen.findByRole('dialog', { name: 'Restart pending instances' }),
    ).toBeInTheDocument()
  })
})

describe('This server', () => {
  it('names the page to do first when leaving is refused', async () => {
    const user = userEvent.setup()
    mockServer.use(
      http.post('*/api/v1/this-server/leave-cluster', () =>
        HttpResponse.json(
          { type: 'about:blank', title: 'Refused', status: 409, code: 'server_owns_buckets' },
          { status: 409, headers: { 'Content-Type': 'application/problem+json' } },
        ),
      ),
    )
    await renderApp('/this-server')
    await user.click(await screen.findByRole('button', { name: /^leave cluster$/i }))
    const dialog = within(await screen.findByRole('dialog', { name: /leave the cluster/i }))
    await user.type(dialog.getByRole('textbox'), 'kdb-1.example.internal')
    await user.click(dialog.getByRole('button', { name: /^leave cluster$/i }))
    // One link to the Servers page (the problem code has its own step; the dialog does not add a second one).
    await dialog.findByTestId('remedy-link')
    const links = dialog.getAllByTestId('remedy-link')
    expect(links).toHaveLength(1)
    expect(links[0]!.getAttribute('href')).toBe('/servers?from=/this-server')
  })
})

describe('Extensions', () => {
  const blocker = (code: string) => ({
    code,
    reason: 'A reason.',
    remedy: 'A remedy.',
    count: 0,
    objects: [],
  })

  it('links the preload list from a blocker about a library, for an administrator', async () => {
    await renderComponent(BlockerList, {
      blockers: [blocker('libraryNotPreloaded')],
      database: 'shop',
    })
    const link = await screen.findByTestId('remedy-link')
    expect(link).toHaveTextContent('Open the preload list')
    expect(link.getAttribute('href')).toContain('/settings/extensions?tab=preload')
  })

  it('names the role for kingres_readonly, and gives a blocker without a step no link', async () => {
    await renderComponent(
      BlockerList,
      { blockers: [blocker('libraryNotPreloaded'), blocker('hasDependents')], database: 'shop' },
      { user: 'viewer' },
    )
    expect(await screen.findByTestId('remedy-role')).toHaveTextContent(
      /needs the kingres_admin cluster role/,
    )
    expect(screen.getAllByTestId('remedy')).toHaveLength(1)
    expect(blockerRemedy('hasDependents')).toBeNull()
  })

  it('hands the page of a lock the step that lifts it', async () => {
    mockServer.use(
      http.get('*/api/v1/databases/:name/features', () =>
        HttpResponse.json({
          database: 'shop',
          features: [
            {
              feature: 'columnar',
              state: 'locked',
              lockedBy: 'timescaledb',
              lockReason: 'It makes its own chunks.',
            },
          ],
        }),
      ),
    )
    const Probe = defineComponent({
      setup() {
        const locks = useFeatureLocks('shop')
        return () =>
          h('div', [
            h('span', { 'data-testid': 'reason' }, locks.reason('setTableStorage')),
            h(RemedyLink, { remedy: locks.remedy('setTableStorage') }),
            h(RemedyLink, { remedy: locks.remedy('distributeTable') }),
          ])
      },
    })
    await renderComponent(Probe)
    const link = await screen.findByTestId('remedy-link')
    expect(link).toHaveTextContent('Switch timescaledb off')
    expect(link.getAttribute('href')).toMatch(/^\/databases\/shop\?tab=extensions&from=\//)
    expect(screen.getAllByTestId('remedy')).toHaveLength(1)
  })
})
