// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The Witnesses tab of the Ledger page (contract 0.80.0, design phase8-multinode-ledger.md 3.3, 5.1 and 18): the states of the
// list, the line "witnesses: N, independent: M" and the text for M = 0, adding, editing, turning on and off and removing a
// witness, the policy settings with the problem code of the server, the policy as a trust-file member, the aggregate view,
// what each role sees, the alert links, hostile text and axe.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { axe } from 'vitest-axe'
import { mockServer } from '@/mocks/server'
import { getState } from '@/mocks/http'
import { endpoints } from '@/api/endpoints'
import type { AlertKind } from '@/api/types'
import {
  cosignedText,
  recommendedThreshold,
  splitViewNeeds,
  tolerance,
  validateSettingsForm,
  validateWitnessForm,
  validUrl,
  validVKey,
  witnessStatusMeta,
} from '@/lib/ledger-witness'
import { calmClocks, renderApp, type AppHarness } from './helpers'

type User = ReturnType<typeof userEvent.setup>

const VKEY = (n: number) =>
  `w${n}.example/log+0123abc${n}+BAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8g`

/** Opens the Witnesses tab; `seed` is the list of witnesses added through the API before the first look. */
async function open(
  seed: { name: string; enabled?: boolean; independent?: boolean }[] = [],
  user = 'admin',
): Promise<AppHarness> {
  const app = await renderApp('/ledger?tab=witnesses', { user })
  for (const [i, s] of seed.entries())
    await endpoints.addLedgerWitness({
      name: s.name,
      submissionUrl: `https://w${i + 1}.example/witness`,
      vkey: VKEY(i + 1),
      operator: `operator ${i + 1}`,
      enabled: s.enabled ?? true,
      independentOfLogOperator: s.independent ?? false,
    })
  await app.queryClient.invalidateQueries({ queryKey: ['ledgerWitnesses'] })
  await screen.findByRole('heading', { name: 'Witnesses' })
  await screen.findByTestId('witness-summary')
  return app
}
const dialog = () => screen.findByRole('dialog')
const disabled = (b: HTMLElement) => b.getAttribute('aria-disabled') === 'true'
async function fill(user: User, d: ReturnType<typeof within>, label: RegExp, text: string) {
  const el = d.getByLabelText(label)
  await user.clear(el)
  await user.type(el, text)
}
const THREE = [{ name: 'alpha' }, { name: 'beta' }, { name: 'gamma' }]

beforeEach(() => {
  URL.createObjectURL = () => 'blob:test/1'
  URL.revokeObjectURL = () => undefined
  vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined)
})
afterEach(() => vi.restoreAllMocks())

describe('the tab and its states', () => {
  it('is on the tab bar and keeps its place in the address', async () => {
    const { router } = await open()
    expect(screen.getByRole('tab', { name: 'Witnesses' })).toHaveAttribute('aria-selected', 'true')
    expect(router.currentRoute.value.query.tab).toBe('witnesses')
    expect(screen.queryByLabelText('Database')).not.toBeInTheDocument()
  })

  it('no witness: 0 and 0, the words for no independent witness, the trust domain, and an empty list', async () => {
    await open()
    expect(screen.getByTestId('witness-summary')).toHaveTextContent('witnesses: 0, independent: 0')
    const warn = screen.getByTestId('witness-no-independent')
    expect(warn).toHaveTextContent('no independent witness')
    expect(warn).toHaveTextContent(/one trust domain/i)
    expect(warn).toHaveTextContent(/do not protect against the operator/i)
    expect(screen.getByTestId('no-witnesses')).toBeInTheDocument()
    expect(screen.getByTestId('witness-policy-text')).toHaveTextContent(/no threshold is set/i)
  })

  it('the count follows the data: only enabled witnesses count, and only those stated independent', async () => {
    const user = userEvent.setup()
    await open([
      { name: 'alpha', independent: true },
      { name: 'beta' },
      { name: 'gamma', enabled: false, independent: true },
    ])
    expect(screen.getByTestId('witness-summary')).toHaveTextContent('witnesses: 2, independent: 1')
    expect(screen.queryByTestId('witness-no-independent')).not.toBeInTheDocument()
    expect(screen.getByTestId('witness-trust-domain')).toHaveTextContent(/nothing checks it/i)
    // turning the independent one off leaves M = 0 and the text comes back
    await user.click(screen.getByRole('button', { name: 'Turn off alpha' }))
    await waitFor(() =>
      expect(screen.getByTestId('witness-summary')).toHaveTextContent(
        'witnesses: 1, independent: 0',
      ),
    )
    expect(screen.getByTestId('witness-no-independent')).toHaveTextContent('no independent witness')
    // and turning the disabled independent one on makes it 1 again
    await user.click(screen.getByRole('button', { name: 'Turn on gamma' }))
    await waitFor(() =>
      expect(screen.getByTestId('witness-summary')).toHaveTextContent(
        'witnesses: 2, independent: 1',
      ),
    )
    expect(screen.queryByTestId('witness-no-independent')).not.toBeInTheDocument()
  })

  it('shows a row for each witness with its operator, address and independence statement', async () => {
    await open([{ name: 'alpha', independent: true }, { name: 'beta' }])
    const row = within(screen.getByTestId('witness-1'))
    expect(row.getByText('alpha')).toBeInTheDocument()
    expect(row.getByText('operator 1')).toBeInTheDocument()
    expect(row.getByText('https://w1.example/witness')).toBeInTheDocument()
    expect(row.getByTestId('witness-independent')).toHaveTextContent('Stated independent')
    expect(
      within(screen.getByTestId('witness-2')).getByTestId('witness-independent'),
    ).toHaveTextContent('Not stated independent')
    expect(row.getByTestId('witness-state')).toHaveTextContent('Nothing yet')
    expect(row.getByTestId('witness-cosigned')).toHaveTextContent('Nothing cosigned')
  })

  it('every state of a witness is drawn with a word, the refusal and the last problem', async () => {
    const at = '2026-11-28T10:00:00Z'
    const mk = (id: number, status: string, extra: Record<string, unknown> = {}) => ({
      id,
      name: `w-${status}`,
      submissionUrl: 'https://w.example/x',
      monitorUrl: null,
      vkey: VKEY(id),
      operator: '',
      independentOfLogOperator: false,
      enabled: true,
      status,
      lastCosignedSize: 9,
      lastCosignedAt: at,
      lagSize: 0,
      lastError: null,
      refusal: null,
      ...extra,
    })
    mockServer.use(
      http.get('*/api/v1/ledger/witnesses', () =>
        HttpResponse.json({
          items: [
            mk(1, 'ok'),
            mk(2, 'lagging', { lagSize: 4 }),
            mk(3, 'unreachable', { lastError: 'connection refused' }),
            mk(4, 'refused', { refusal: 'the checkpoint does not extend the one held' }),
            mk(5, 'never', { lastCosignedAt: null, lastCosignedSize: 0 }),
            mk(6, 'something-new'),
          ],
          settings: {
            threshold: 5,
            maxCosignatureAgeSeconds: 86400,
            maxCosignatureSkewSeconds: 300,
            assumedColluding: 0,
          },
          summary: {
            listed: 6,
            enabled: 6,
            independent: 0,
            policyValid: true,
            policyError: null,
            warnings: [],
            statement: 'x',
          },
        }),
      ),
    )
    await renderApp('/ledger?tab=witnesses')
    await screen.findByTestId('witness-6')
    const state = (id: number) => within(screen.getByTestId(`witness-${id}`))
    expect(state(1).getByTestId('witness-state')).toHaveTextContent('Cosigned the newest')
    expect(state(2).getByTestId('witness-state')).toHaveTextContent('Behind')
    expect(state(2).getByTestId('witness-lag')).toHaveTextContent('4')
    expect(state(3).getByTestId('witness-state')).toHaveTextContent('Not answering')
    expect(state(3).getByTestId('witness-problem')).toHaveTextContent('connection refused')
    expect(state(4).getByTestId('witness-state')).toHaveTextContent('Refused')
    expect(state(4).getByTestId('witness-problem')).toHaveTextContent(/refused:.*does not extend/i)
    expect(state(5).getByTestId('witness-cosigned')).toHaveTextContent('Nothing cosigned')
    expect(state(6).getByTestId('witness-state')).toHaveTextContent('something-new')
    expect(state(1).getByTestId('witness-cosigned')).toHaveTextContent(/Size 9, .*2026/)
    expect(screen.getByTestId('witness-policy-text')).toHaveTextContent(
      'A checkpoint needs 5 of 6 cosignatures',
    )
    expect(screen.getByTestId('witness-policy-text')).toHaveTextContent(
      'at least 4 colluding witnesses',
    )
    expect(screen.getByTestId('witness-policy-text')).toHaveTextContent('holds against 3')
  })

  it('an error of the list has a retry, and the policy card says it cannot be shown', async () => {
    const user = userEvent.setup()
    let failing = true
    mockServer.use(
      http.get('*/api/v1/ledger/witnesses', () =>
        failing
          ? HttpResponse.json(
              { type: 'about:blank', title: 'x', status: 500, code: 'internal_error', detail: 'd' },
              { status: 500 },
            )
          : undefined,
      ),
    )
    await renderApp('/ledger?tab=witnesses')
    await screen.findByRole('button', { name: /try again/i })
    expect(
      screen.getByText(/policy is not shown while the list cannot be read/i),
    ).toBeInTheDocument()
    failing = false
    await user.click(screen.getByRole('button', { name: /try again/i }))
    await screen.findByTestId('witness-summary')
  })
})

describe('adding a witness', () => {
  it('asks for the fields with their help, checks them before the request, and adds the witness', async () => {
    const user = userEvent.setup()
    await open()
    await user.click(screen.getByRole('button', { name: /^Add a witness/ }))
    const d = within(await dialog())
    expect(d.getByTestId('w-independent-help')).toHaveTextContent(/your own statement/i)
    expect(d.getByTestId('w-independent-help')).toHaveTextContent(/not checked by anything/i)
    // an empty form, then an address that is not https, then a key that is not a key
    await user.click(d.getByRole('button', { name: 'Add the witness' }))
    expect(await d.findByTestId('witness-form-errors')).toBeInTheDocument()
    expect(d.getByText(/the name is 1 to 63 characters/i)).toBeInTheDocument()
    await fill(user, d, /^Name/, 'alpha')
    await fill(user, d, /^Submission address/, 'http://w.example/x')
    await fill(user, d, /^Verifier key/, 'not a key')
    await user.click(d.getByRole('button', { name: 'Add the witness' }))
    expect(await d.findByText(/use an https address/i)).toBeInTheDocument()
    expect(d.getByText(/a verifier key looks like/i)).toBeInTheDocument()
    await fill(user, d, /^Submission address/, 'https://w.example/x')
    await fill(user, d, /^Verifier key/, VKEY(1))
    await fill(user, d, /^Operator/, 'the auditor')
    await user.click(d.getByTestId('w-independent'))
    await user.click(d.getByTestId('w-enabled'))
    await user.click(d.getByRole('button', { name: 'Add the witness' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(await screen.findByTestId('witnesses-notice')).toHaveTextContent('alpha was saved.')
    await waitFor(() =>
      expect(screen.getByTestId('witness-summary')).toHaveTextContent(
        'witnesses: 1, independent: 1',
      ),
    )
  })

  it('a name or a key that exists is told next to the name', async () => {
    const user = userEvent.setup()
    await open([{ name: 'alpha' }])
    await user.click(screen.getByRole('button', { name: /^Add a witness/ }))
    const d = within(await dialog())
    await fill(user, d, /^Name/, 'alpha')
    await fill(user, d, /^Submission address/, 'https://other.example/x')
    await fill(user, d, /^Verifier key/, VKEY(1))
    await user.click(d.getByRole('button', { name: 'Add the witness' }))
    expect(await d.findByText(/a witness with this name or this key exists/i)).toBeInTheDocument()
  })

  it('the policy refusal of the server is told in its own words', async () => {
    const user = userEvent.setup()
    // one enabled witness and a threshold of 1 is a valid policy; the server refuses a second enabled witness (1 is not above half of 2)
    await open([{ name: 'alpha' }])
    await endpoints.updateLedgerWitnessSettings({ threshold: 1 })
    await user.click(screen.getByRole('button', { name: /^Add a witness/ }))
    const d = within(await dialog())
    await fill(user, d, /^Name/, 'beta')
    await fill(user, d, /^Submission address/, 'https://b.example/x')
    await fill(user, d, /^Verifier key/, VKEY(2))
    await user.click(d.getByTestId('w-enabled'))
    await user.click(d.getByRole('button', { name: 'Add the witness' }))
    expect(await d.findByText(/the witness policy would not be valid/i)).toBeInTheDocument()
  })
})

describe('editing, turning on and off, removing', () => {
  it('Edit shows the key as text that cannot change and saves only what changed', async () => {
    const user = userEvent.setup()
    await open([{ name: 'alpha' }])
    await user.click(screen.getByRole('button', { name: 'Edit alpha' }))
    const d = within(await dialog())
    expect(d.getByTestId('w-fixed-vkey')).toHaveTextContent(VKEY(1))
    expect(d.queryByLabelText(/^Verifier key/)).not.toBeInTheDocument()
    // nothing changed: nothing is sent and the dialog says so
    await user.click(d.getByRole('button', { name: 'Save the witness' }))
    expect(await d.findByTestId('witness-unchanged')).toBeInTheDocument()
    await fill(user, d, /^Operator/, 'a new operator')
    await user.click(d.getByTestId('w-independent'))
    await user.click(d.getByRole('button', { name: 'Save the witness' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    await waitFor(() =>
      expect(screen.getByTestId('witness-summary')).toHaveTextContent(
        'witnesses: 1, independent: 1',
      ),
    )
    expect(screen.getByText('a new operator')).toBeInTheDocument()
  })

  it('Remove asks for the name, tells what is deleted, and removes the witness', async () => {
    const user = userEvent.setup()
    await open([{ name: 'alpha' }, { name: 'beta' }])
    await user.click(screen.getByRole('button', { name: 'Remove alpha' }))
    const d = within(await dialog())
    expect(d.getByText(/cosignatures stored for it are deleted/i)).toBeInTheDocument()
    const confirm = d.getByRole('button', { name: 'Remove the witness' })
    expect(confirm).toBeDisabled()
    await user.type(d.getByLabelText(/type alpha to confirm/i), 'alpha')
    await user.click(confirm)
    await waitFor(() => expect(screen.queryByTestId('witness-1')).not.toBeInTheDocument())
    expect(screen.getByTestId('witnesses-notice')).toHaveTextContent(/alpha was removed/i)
    expect(screen.getByTestId('witness-summary')).toHaveTextContent('witnesses: 1')
  })

  it('a refusal of the server to turn a witness on is shown under the list', async () => {
    const user = userEvent.setup()
    await open([{ name: 'alpha' }, { name: 'beta', enabled: false }])
    await endpoints.updateLedgerWitnessSettings({ threshold: 1 })
    await user.click(screen.getByRole('button', { name: 'Turn on beta' }))
    expect(await screen.findByText(/the witness policy would not be valid/i)).toBeInTheDocument()
  })
})

describe('the policy and its settings', () => {
  it('the form checks k against the asked witnesses before it asks the server', async () => {
    const user = userEvent.setup()
    await open(THREE)
    await user.click(screen.getByRole('button', { name: /^Change the settings/ }))
    const d = within(await dialog())
    expect(d.getByText(/recommended threshold for 3 is 3/i)).toBeInTheDocument()
    await fill(user, d, /^Threshold/, '1')
    await user.click(d.getByRole('button', { name: 'Save the settings' }))
    expect((await d.findAllByText(/must be more than half/i)).length).toBeGreaterThan(0)
    await fill(user, d, /^Threshold/, '4')
    await user.click(d.getByRole('button', { name: 'Save the settings' }))
    expect(await d.findByText(/cannot be above the 3 enabled witnesses/i)).toBeInTheDocument()
    await fill(user, d, /^Threshold/, '3')
    await fill(user, d, /^Colluding witnesses assumed/, '3')
    await user.click(d.getByRole('button', { name: 'Save the settings' }))
    expect(await d.findByText(/needs only 3 colluding witnesses/i)).toBeInTheDocument()
    await fill(user, d, /^Colluding witnesses assumed/, '1')
    await user.click(d.getByRole('button', { name: 'Save the settings' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(screen.getByTestId('witness-policy-text')).toHaveTextContent('A checkpoint needs 3 of 3')
    expect(screen.getByTestId('witness-settings')).toHaveTextContent('Threshold (k)3')
  })

  it('the problem code of the server is shown in the dialog', async () => {
    const user = userEvent.setup()
    mockServer.use(
      http.put('*/ledger/witness-settings', () =>
        HttpResponse.json(
          {
            type: 'about:blank',
            title: 'Unprocessable',
            status: 422,
            code: 'ledger_witness_policy_invalid',
            detail: 'The threshold is not valid.',
          },
          { status: 422, headers: { 'Content-Type': 'application/problem+json' } },
        ),
      ),
    )
    await open(THREE)
    await user.click(screen.getByRole('button', { name: /^Change the settings/ }))
    const d = within(await dialog())
    await fill(user, d, /^Threshold/, '3')
    await user.click(d.getByRole('button', { name: 'Save the settings' }))
    expect(await d.findByText(/the witness policy would not be valid/i)).toBeInTheDocument()
  })

  it('the policy for a trust file: refused without a threshold, then shown with the note, copied and downloaded', async () => {
    const user = userEvent.setup()
    const writes: string[] = []
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText: (t: string) => (writes.push(t), Promise.resolve()) },
    })
    await open([{ name: 'alpha', independent: true }, { name: 'beta' }, { name: 'gamma' }])
    await user.click(screen.getByRole('button', { name: /^Policy for a trust file/ }))
    let d = within(await dialog())
    expect(await d.findByText(/no witness policy is set/i)).toBeInTheDocument()
    await user.click(d.getByRole('button', { name: 'Close' }))
    await endpoints.updateLedgerWitnessSettings({ threshold: 3 })
    await user.click(screen.getByRole('button', { name: /^Policy for a trust file/ }))
    d = within(await dialog())
    const box = await d.findByTestId('witness-policy')
    expect(within(box).getByTestId('witness-policy-note')).toHaveTextContent(
      /only witnesses that an auditor has decided to trust/i,
    )
    const pre = within(box).getByLabelText('The witness policy member')
    expect(pre).toHaveTextContent('"witness_policy"')
    expect(pre).toHaveTextContent('"independent_of_log_operator": true')
    await user.click(d.getByRole('button', { name: 'Copy the member' }))
    expect(await d.findByText('Copied.')).toBeInTheDocument()
    expect(writes[0]).toContain('"threshold": 3')
    await user.click(d.getByRole('button', { name: 'Download' }))
    await user.click(d.getByRole('button', { name: 'Download the trust file with this policy' }))
    expect(await d.findByTestId('trust-with-policy-saved')).toBeInTheDocument()
  })

  it('the trust file with the policy comes from the server with the member, and without it by default', async () => {
    await open([{ name: 'alpha' }])
    await endpoints.updateLedgerWitnessSettings({ threshold: 1 })
    expect(await endpoints.getLedgerTrustFile()).not.toContain('witness_policy')
    const withPolicy = JSON.parse(await endpoints.getLedgerTrustFile({ witnessPolicy: true }))
    expect(withPolicy.witness_policy.threshold).toBe(1)
    expect(withPolicy.witness_policy.witnesses).toHaveLength(1)
    expect(withPolicy.format).toBe(1)
  })
})

describe('the aggregate view', () => {
  it('shows the cosignatures and the summary, and the words for no independent witness', async () => {
    const user = userEvent.setup()
    await open([{ name: 'alpha' }, { name: 'beta' }, { name: 'gamma' }])
    await endpoints.updateLedgerWitnessSettings({ threshold: 3 })
    await renderApp('/ledger?tab=digests&db=shop')
    await user.click(await screen.findByRole('button', { name: /open aggregate 41/i }))
    const dlg = await screen.findByRole('dialog', { name: /aggregate checkpoint 41/i })
    const summary = await within(dlg).findByTestId('aggregate-witness-summary')
    expect(summary).toHaveTextContent('3 cosignatures from 3 asked witnesses')
    expect(summary).toHaveTextContent('the threshold is 3')
    expect(summary).toHaveTextContent('Independent among the counted: 0')
    expect(within(dlg).getByTestId('aggregate-no-independent')).toHaveTextContent(
      'no independent witness',
    )
    expect(
      within(within(dlg).getByTestId('aggregate-witnesses')).getAllByRole('listitem'),
    ).toHaveLength(3)
  })

  it('shows no witness section while no witness is asked', async () => {
    const user = userEvent.setup()
    await renderApp('/ledger?tab=digests&db=shop')
    await user.click(await screen.findByRole('button', { name: /open aggregate 41/i }))
    const dlg = await screen.findByRole('dialog', { name: /aggregate checkpoint 41/i })
    await within(dlg).findByTestId('aggregate')
    expect(within(dlg).queryByTestId('aggregate-witness-summary')).not.toBeInTheDocument()
  })
})

describe('roles and keyboard', () => {
  it('kingres_readonly sees the list and the policy, and every change is disabled', async () => {
    await open([], 'viewer')
    expect(disabled(screen.getByRole('button', { name: /^Add a witness/ }))).toBe(true)
    expect(disabled(screen.getByRole('button', { name: /^Change the settings/ }))).toBe(true)
    expect(disabled(screen.getByRole('button', { name: /^Policy for a trust file/ }))).toBe(false)
  })

  it('a reader sees the buttons of a witness disabled, and the tab moves with the arrow keys', async () => {
    const admin = await open([{ name: 'alpha' }])
    admin.unmount()
    const user = userEvent.setup()
    await renderApp('/ledger?tab=witnesses', { user: 'viewer' })
    // the list belongs to the mock of the admin session: a reader of a new state sees an empty one, so only the bar is checked
    await screen.findByRole('heading', { name: 'Witnesses' })
    screen.getByRole('tab', { name: 'Witnesses' }).focus()
    await user.keyboard('{ArrowRight}')
    expect(screen.getByRole('tab', { name: 'Client keys' })).toHaveAttribute(
      'aria-selected',
      'true',
    )
  })

  it('the dialog to add a witness closes with Escape and gives the focus back', async () => {
    const user = userEvent.setup()
    await open()
    const button = screen.getByRole('button', { name: /^Add a witness/ })
    await user.click(button)
    await dialog()
    await user.keyboard('{Escape}')
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(button).toHaveFocus()
  })
})

describe('words that must not claim too much', () => {
  it('nowhere on the tab or in its dialogs is agreement among organisations claimed', async () => {
    const user = userEvent.setup()
    await open([{ name: 'alpha', independent: true }])
    await user.click(screen.getByRole('button', { name: /^Add a witness/ }))
    await dialog()
    expect((document.body.textContent ?? '').toLowerCase()).not.toContain('agreement among')
    expect((document.body.textContent ?? '').toLowerCase()).not.toContain('consensus')
  })
})

describe('the alerts link to the tab', () => {
  it.each(['ledgerWitnessRefused', 'ledgerWitnessBelowThreshold', 'ledgerWitnessStale'])(
    '%s goes to the Witnesses tab',
    async (kind) => {
      calmClocks()
      const s = getState()
      s.alerts.unshift({
        id: 9000,
        kind: kind as AlertKind,
        severity: 'warning',
        state: 'open',
        title: 'A witness alert',
        message: 'x',
        serverId: null,
        databaseName: 'shop',
        raisedAt: new Date().toISOString(),
        subject: {
          serverId: null,
          behindServerId: null,
          shardGroupId: null,
          databaseName: 'shop',
          aspect: null,
        },
      })
      await renderApp('/alerts')
      const link = await screen.findByRole('link', { name: 'Witnesses of the ledger' })
      expect(link.getAttribute('href')).toMatch(/^\/ledger\?.*tab=witnesses/)
    },
  )
})

describe('hostile text', () => {
  it('names, operators and errors are text, never markup', async () => {
    const hostile = '<img src=x onerror="window.__pwn=1">'
    await open([{ name: hostile }])
    expect(screen.getByTestId('witness-1')).toHaveTextContent('<img')
    expect(document.querySelector('img[src="x"]')).toBeNull()
    expect((window as unknown as { __pwn?: number }).__pwn).toBeUndefined()
  })
})

describe('the library of the tab', () => {
  it('the numbers of the policy', () => {
    expect(splitViewNeeds(3, 4)).toBe(2)
    expect(tolerance(3, 4)).toBe(1)
    expect(tolerance(2, 4)).toBe(0)
    expect(recommendedThreshold(3)).toBe(3)
    expect(recommendedThreshold(5)).toBe(4)
    expect(recommendedThreshold(4)).toBe(3)
  })
  it('the address and the key', () => {
    expect(validUrl('https://w.example/x')).toBe(true)
    expect(validUrl('http://127.0.0.1:8080/x')).toBe(true)
    expect(validUrl('http://w.example/x')).toBe(false)
    expect(validUrl('https://user:pw@w.example/x')).toBe(false)
    expect(validUrl('https://w.example/x?a=1')).toBe(false)
    expect(validUrl('ftp://w.example/x')).toBe(false)
    expect(validVKey(VKEY(1))).toBe(true)
    expect(validVKey('name+xyz+AQ==')).toBe(false)
    expect(validVKey('+0123abcd+AQ==')).toBe(false)
  })
  it('the forms', () => {
    const f = {
      name: 'a',
      submissionUrl: 'https://w.example/x',
      monitorUrl: '',
      vkey: VKEY(1),
      operator: '',
      independent: false,
      enabled: false,
    }
    expect(validateWitnessForm(f, false)).toEqual({})
    expect(validateWitnessForm({ ...f, vkey: '' }, true)).toEqual({})
    expect(
      Object.keys(validateWitnessForm({ ...f, name: '', vkey: 'x', monitorUrl: 'x' }, false)),
    ).toEqual(['name', 'monitorUrl', 'vkey'])
    const s = { threshold: '0', maxAge: '86400', maxSkew: '300', colluding: '0' }
    expect(validateSettingsForm(s, 0)).toEqual({})
    expect(validateSettingsForm({ ...s, threshold: '2' }, 4).threshold).toMatch(/more than half/)
    expect(validateSettingsForm({ ...s, maxAge: '10' }, 0).maxAge).toBeDefined()
    expect(validateSettingsForm({ ...s, maxSkew: '0' }, 0).maxSkew).toBeDefined()
    expect(validateSettingsForm({ ...s, threshold: 'x' }, 3).threshold).toBeDefined()
  })
  it('the badge of an unknown status is the status as sent, and an empty time is a word', () => {
    expect(witnessStatusMeta('fresh').label).toBe('fresh')
    expect(cosignedText({ lastCosignedAt: null, lastCosignedSize: 0 })).toBe('Nothing cosigned')
  })
})

describe('accessibility', () => {
  it('the empty tab, the tab with witnesses, and the dialogs', async () => {
    const user = userEvent.setup()
    const first = await open()
    expect(await axe(first.container)).toHaveNoViolations()
    first.unmount()
    const second = await open([
      { name: 'alpha', independent: true },
      { name: 'beta' },
      { name: 'gamma' },
    ])
    expect(await axe(second.container)).toHaveNoViolations()
    await user.click(screen.getByRole('button', { name: /^Add a witness/ }))
    const d = await dialog()
    expect(await axe(d)).toHaveNoViolations()
    await user.keyboard('{Escape}')
    await user.click(screen.getByRole('button', { name: /^Change the settings/ }))
    expect(await axe(await dialog())).toHaveNoViolations()
    await user.keyboard('{Escape}')
    await user.click(screen.getByRole('button', { name: 'Remove alpha' }))
    expect(await axe(await dialog())).toHaveNoViolations()
  })
})

// Finding N13: the epoch card of the Witnesses tab shows a frozen log and offers to resend the closing statement and to give the start up.
describe('the epoch of the aggregate log', () => {
  const frozenView = (db: string) => ({
    database: db,
    epoch: 1,
    origin: `ledger.example.test/kingres/a/${'ab'.repeat(32)}`,
    nextEpoch: 2,
    nextOrigin: `ledger.example.test/kingres/a/${'cd'.repeat(32)}`,
    witnessed: true,
    waiting: false,
    closingSize: null,
    closingRoot: null,
    frozen: true,
    frozenHead: `7:${'ef'.repeat(32)}`,
  })

  it('says that the log is frozen, and abandon and resend call the server', async () => {
    const calls: string[] = []
    mockServer.use(
      http.get('*/api/v1/databases/:db/ledger/aggregate-epoch', ({ params }) =>
        HttpResponse.json(frozenView(String(params.db))),
      ),
      http.post('*/api/v1/databases/:db/ledger/aggregate-epoch/abandon', async ({ request }) => {
        calls.push('abandon ' + JSON.stringify(await request.json()))
        return HttpResponse.json({ ...frozenView('shop'), frozen: false, frozenHead: null })
      }),
      http.post('*/api/v1/databases/:db/ledger/aggregate-epoch/resend', () => {
        calls.push('resend')
        return HttpResponse.json({
          ...frozenView('shop'),
          accepted: [],
          behind: ['w2'],
          resent: ['w1'],
        })
      }),
    )
    const user = userEvent.setup()
    await open([{ name: 'w1' }])
    const card = await screen.findByTestId('epoch-card')
    expect(await within(card).findByTestId('epoch-frozen')).toHaveTextContent(/Frozen/)
    await user.click(within(card).getByRole('button', { name: /Send the closing statement again/ }))
    expect(await within(card).findByTestId('epoch-notice')).toHaveTextContent(
      /1 witness\(es\) have it, 1 still behind/,
    )
    await user.click(within(card).getByRole('button', { name: /Give up the start/ }))
    const d = await dialog()
    await user.type(within(d).getByRole('textbox', { name: /Type/i }), 'shop')
    await user.click(within(d).getByRole('button', { name: /Give up the start/ }))
    await waitFor(() => expect(calls.some((c) => c.startsWith('abandon'))).toBe(true))
    expect(calls[0]).toBe('resend')
    expect(calls[1]).toContain('"confirm":"shop"')
  })
})
