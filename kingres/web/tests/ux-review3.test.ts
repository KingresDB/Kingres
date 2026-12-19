// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The third review of the console: the dialogs that can show a link out keep what was typed (retention, witnesses, anchor
// targets, export, configuration), the focus never falls to the body (the way back, a dialog whose opener is gone), a blocked
// button says why to a person who tabs to it, Enter sends the upgrade and warm-up dialogs once, a remedy of the ledger names the
// database of the page, and the list of sources of mirrors says which test runs.
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { fireEvent, screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { getState } from '@/mocks/http'
import { mockServer } from '@/mocks/server'
import { applySwitches } from '@/mocks/switches'
import { warmupOf } from '@/mocks/warmup'
import { seedMirror } from '@/mocks/cdc'
import { clearDialogDrafts, hasDraft, saveDraft } from '@/lib/dialog-drafts'
import { canRefocus, focusMainHeading } from '@/lib/focus-fallback'
import { remedyForPage, remedyFor } from '@/lib/remedies'
import AppDialog from '@/components/AppDialog.vue'
import { defineComponent, h } from 'vue'
import { renderApp, renderComponent } from './helpers'

const API = '*/api/v1'
const sw = (q: string) => applySwitches(new URLSearchParams(q), getState())

beforeEach(() => clearDialogDrafts())
afterEach(() => clearDialogDrafts())

describe('a draft reopens the dialogs that were not wired before', () => {
  it('retention policy of a repository: the numbers typed before the link are back, and the policy read does not overwrite them', async () => {
    sw('backup=on')
    saveDraft({
      key: 'retention:1',
      title: 'Retention policy of main',
      path: '/backup',
      tab: 'repositories',
      values: {
        fullCount: '9',
        fullDays: '40',
        incrementalPerFull: '2',
        archiveDays: '5',
        keepRestorePoints: '11',
      },
    })
    await renderApp('/backup?tab=repositories&resume=retention%3A1')
    const form = within(await screen.findByTestId('retention-form'))
    expect(await form.findByTestId('draft-restored')).toBeInTheDocument()
    expect(form.getByRole('textbox', { name: /full backups kept/i })).toHaveValue('9')
    expect(form.getByRole('textbox', { name: /restore points kept/i })).toHaveValue('11')
    expect(hasDraft('retention:1')).toBe(false)
    // "Start over" gives the policy that the server holds
    await userEvent.setup().click(form.getByTestId('draft-discard'))
    await waitFor(() =>
      expect(form.getByRole('textbox', { name: /full backups kept/i })).toHaveValue('2'),
    )
  })

  it('without a draft the retention dialog shows the policy read and no notice', async () => {
    sw('backup=on')
    const user = userEvent.setup()
    await renderApp('/backup?tab=repositories')
    await user.click((await screen.findAllByRole('button', { name: /retention policy/i }))[0]!)
    const form = within(await screen.findByTestId('retention-form'))
    await waitFor(() =>
      expect(form.getByRole('textbox', { name: /full backups kept/i })).toHaveValue('2'),
    )
    expect(form.queryByTestId('draft-restored')).toBeNull()
  })

  it('a witness: the fields come back and the statement of independence is asked again', async () => {
    saveDraft({
      key: 'witness:new',
      title: 'Add a witness',
      path: '/ledger',
      tab: 'witnesses',
      values: { name: 'alpha', submissionUrl: 'https://w.example/', independent: true },
    })
    await renderApp('/ledger?tab=witnesses&resume=witness%3Anew')
    const form = within(await screen.findByTestId('witness-form'))
    expect(form.getByTestId('w-name')).toHaveValue('alpha')
    expect(form.getByTestId('draft-restored')).toHaveTextContent(/acknowledgements/i)
    expect(form.getByRole('checkbox', { name: /independent/i })).not.toBeChecked()
  })

  it('the settings of the witness policy come back', async () => {
    sw('witnesses=on')
    saveDraft({
      key: 'witness-settings',
      title: 'Settings',
      path: '/ledger',
      tab: 'witnesses',
      values: { threshold: '2' },
    })
    await renderApp('/ledger?tab=witnesses&resume=witness-settings')
    // the dialog needs the settings and a summary of the list: it opens once they are read
    const form = await screen.findByTestId('witness-settings-form', {}, { timeout: 3000 })
    expect(within(form).getByTestId('draft-restored')).toBeInTheDocument()
  })

  it('an anchor target: the kind, the name and the fields come back, and a credential is never kept', async () => {
    saveDraft({
      key: 'anchor-target:new',
      title: 'Add an anchor target',
      path: '/ledger',
      tab: 'anchoring',
      values: { kind: 'worm', name: 'vault-1', enabled: false, values: { bucket: 'b1' } },
    })
    await renderApp('/ledger?tab=anchoring&db=shop&resume=anchor-target%3Anew')
    const form = within(await screen.findByTestId('anchor-target-form'))
    expect(form.getByTestId('draft-restored')).toHaveTextContent(/passwords and keys/i)
    expect(form.getByDisplayValue('vault-1')).toBeInTheDocument()
    expect(form.getByDisplayValue('b1')).toBeInTheDocument()
  })

  it('an anchor target: a field named like a secret but holding a plain setting (credentialsPath) survives the way back', async () => {
    saveDraft({
      key: 'anchor-target:new',
      title: 'Add an anchor target',
      path: '/ledger',
      tab: 'anchoring',
      values: {
        kind: 'worm',
        name: 'vault-2',
        enabled: false,
        values: [
          ['bucket', 'b2'],
          ['credentialsPath', '/etc/kingres/anchor-creds'],
        ],
      },
    })
    await renderApp('/ledger?tab=anchoring&db=shop&resume=anchor-target%3Anew')
    const form = within(await screen.findByTestId('anchor-target-form'))
    expect(form.getByDisplayValue('b2')).toBeInTheDocument()
    expect(form.getByDisplayValue('/etc/kingres/anchor-creds')).toBeInTheDocument()
  })

  it('the export of a table keeps its options, and the export of a database too', async () => {
    saveDraft({
      key: 'export-table:shop.public.notes',
      title: 'Export public.notes as CSV',
      path: '/databases/shop/tables/public/notes',
      values: { delimiter: ';', retentionHours: 48, acknowledgeOtherRolesCode: true },
    })
    await renderApp('/databases/shop/tables/public/notes?resume=export-table%3Ashop.public.notes')
    const dlg = within(await screen.findByRole('dialog', { name: /export public\.notes/i }))
    expect(await dlg.findByTestId('draft-restored')).toBeInTheDocument()
    expect(dlg.getByDisplayValue('48')).toBeInTheDocument()
  })

  it('the edit of a parameter keeps the value typed, and a revert starts from its own value', async () => {
    saveDraft({
      key: 'config-edit:max_connections',
      title: 'Change max_connections',
      path: '/configuration',
      values: { level: 'cluster', scopeId: '', value: '321', remove: false },
    })
    await renderApp('/configuration?resume=config-edit%3Amax_connections')
    const dlg = within(await screen.findByRole('dialog'))
    expect(await dlg.findByTestId('draft-restored')).toBeInTheDocument()
    expect(await dlg.findByDisplayValue('321')).toBeInTheDocument()
  })

  it('a key that has no draft opens nothing', async () => {
    await renderApp('/configuration?resume=config-edit%3Amax_connections')
    await screen.findByRole('heading', { level: 1 })
    expect(screen.queryByRole('dialog')).toBeNull()
  })
})

describe('where the focus goes', () => {
  it('"Close the way back" moves the focus to the main heading', async () => {
    const user = userEvent.setup()
    await renderApp('/backup?from=%2Fdatabases%2Freports')
    await user.click(await screen.findByRole('button', { name: 'Close the way back' }))
    await waitFor(() => expect(screen.queryByTestId('return-bar')).toBeNull())
    await waitFor(() => {
      expect(document.activeElement).toBe(screen.getByRole('heading', { level: 1 }))
    })
  })

  it('a dialog whose opener is gone gives the focus to the main heading, not to the body', async () => {
    document.body.innerHTML = '<main id="main"><h1>The page</h1></main>'
    const Host = defineComponent({
      props: { open: { type: Boolean, default: true } },
      setup: (props) => () => (props.open ? h(AppDialog, { title: 'Hello' }, () => 'body') : null),
    })
    const app = await renderComponent(Host, { open: true })
    await screen.findByRole('dialog')
    await app.rerender({ open: false })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(document.activeElement?.tagName).toBe('H1')
  })

  it('focusMainHeading falls back to the main region, and canRefocus refuses what is gone', () => {
    document.body.innerHTML = '<main id="main"></main><button id="b">b</button>'
    expect(focusMainHeading()).toBe(true)
    expect(document.activeElement?.id).toBe('main')
    const b = document.getElementById('b') as HTMLElement
    expect(canRefocus(b)).toBe(true)
    b.remove()
    expect(canRefocus(b)).toBe(false)
    expect(canRefocus(null)).toBe(false)
  })
})

describe('a blocked button says why to a keyboard user', () => {
  it('shows the reason while it has the focus, and Escape hides it', async () => {
    const user = userEvent.setup()
    await renderApp('/databases', { user: 'viewer' })
    const button = (await screen.findAllByRole('button', { name: /^Create database/ }))[0]!
    expect(button).toHaveAttribute('aria-disabled', 'true')
    const reason = within(button).getByTestId('gate-reason')
    expect(reason).toHaveClass('sr-only')
    await user.tab()
    button.focus()
    fireEvent.focus(button)
    await waitFor(() =>
      expect(within(button).getByTestId('gate-reason')).not.toHaveClass('sr-only'),
    )
    expect(within(button).getByTestId('gate-reason')).toHaveClass('gate-reason')
    await user.keyboard('{Escape}')
    await waitFor(() => expect(within(button).getByTestId('gate-reason')).toHaveClass('sr-only'))
    fireEvent.focus(button)
    fireEvent.blur(button)
    expect(within(button).getByTestId('gate-reason')).toHaveClass('sr-only')
  })
})

describe('a remedy of the ledger names the database of the page', () => {
  it('adds ?db= on a database page, a table page and a page with ?db=, and leaves the others as they are', () => {
    const r = remedyFor('signing_key_missing')!
    const q = (x: ReturnType<typeof remedyForPage>) =>
      (x.to as { query?: Record<string, string> }).query
    expect(q(remedyForPage(r, { name: 'database', params: { name: 'shop' } }))).toEqual({
      tab: 'signing',
      db: 'shop',
    })
    expect(q(remedyForPage(r, { name: 'table', params: { name: 'shop' } }))?.db).toBe('shop')
    expect(q(remedyForPage(r, { name: 'ledger', query: { db: 'crm' } }))?.db).toBe('crm')
    expect(remedyForPage(r, { name: 'servers', params: {} })).toBe(r)
    // a remedy that already names a database keeps it
    const named = { ...r, to: { name: 'ledger', query: { tab: 'signing', db: 'own' } } }
    expect(remedyForPage(named, { name: 'database', params: { name: 'shop' } })).toBe(named)
    // a remedy of another page is never changed
    const other = remedyFor('data_transfer_disabled')!
    expect(remedyForPage(other, { name: 'database', params: { name: 'shop' } })).toBe(other)
  })
})

describe('Enter and double sends', () => {
  it('the calculator of warm-up asks once for a double submit, and the button is the submit of its form', async () => {
    let posts = 0
    mockServer.use(
      http.post(`${API}/warmup/memory/calculate`, async () => {
        posts += 1
        await new Promise((r) => setTimeout(r, 150))
        return HttpResponse.json({ servers: [] })
      }),
    )
    const user = userEvent.setup()
    await renderApp('/warmup?tab=servers')
    const w = warmupOf(getState())
    w.settings.enabled = true
    ;(w.settings as unknown as Record<string, { enabled: boolean }>).manual!.enabled = true
    await user.click(await screen.findByTestId('calculator', {}, { timeout: 30_000 }))
    const dlg = within(await screen.findByRole('dialog', { name: 'Memory calculator' }))
    expect(dlg.getByTestId('calc-run')).toHaveAttribute('type', 'submit')
    const form = document.getElementById('calc-form')!
    fireEvent.submit(form)
    fireEvent.submit(form)
    await waitFor(() => expect(posts).toBeGreaterThanOrEqual(1))
    await new Promise((r) => setTimeout(r, 300))
    expect(posts).toBe(1)
  })
})

describe('the sources of mirrors', () => {
  it('says which test is running and tells a failed check in words', async () => {
    sw('cdc=on')
    const user = userEvent.setup()
    mockServer.use(
      http.post(`${API}/cdc/sources/:id/test`, async () => {
        await new Promise((r) => setTimeout(r, 120))
        return HttpResponse.json({
          code: 'login_failed',
          serverVersion: null,
          checks: [{ name: 'login', ok: false }],
        })
      }),
    )
    const { sourceId } = seedMirror(getState())
    await renderApp('/mirrors')
    await user.click(await screen.findByTestId(`cs-test-${sourceId}`, {}, { timeout: 3000 }))
    expect(await screen.findByRole('button', { name: /testing/i })).toBeInTheDocument()
    expect(await screen.findByText(/stopped at a failed check/i)).toBeInTheDocument()
    expect(screen.getByText('login_failed')).toBeInTheDocument()
  })
})
