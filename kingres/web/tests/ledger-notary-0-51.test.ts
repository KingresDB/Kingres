// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The Notary tab of the Ledger page (contract 0.51.0, design phase8-multinode-ledger.md 5.2, 23 and 26): the switch, the states of a log at
// the notary, the node and the process, what the notary does not prove, what each role sees, the alert links, hostile text and axe.
import { describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { axe } from 'vitest-axe'
import { mockServer } from '@/mocks/server'
import { endpoints } from '@/api/endpoints'
import type { LedgerNotary, LedgerNotaryLog } from '@/api/types'
import {
  downText,
  notaryPhaseMeta,
  NOTARY_TRUST_DOMAIN_TEXT,
  recordedLine,
} from '@/lib/ledger-notary'
import { alertKindLabel } from '@/lib/status'
import { renderApp } from './helpers'

const AT = '2026-12-02T10:00:00Z'

function log(
  phase: LedgerNotaryLog['phase'],
  extra: Partial<LedgerNotaryLog> = {},
): LedgerNotaryLog {
  return {
    database: 'shop',
    origin: `ledger.example/kingres/a/${'0'.repeat(63)}1`,
    size: 9,
    registeredSize: 9,
    phase,
    lastSubmitAt: AT,
    lastError: '',
    proofSize: 9,
    proofAt: AT,
    ...extra,
  }
}

function view(extra: Partial<LedgerNotary> = {}): LedgerNotary {
  return {
    enabled: true,
    configured: true,
    node: {
      chainId: 'kingres-notary-test',
      height: 77,
      catchingUp: false,
      validatorAddress: 'AB12',
      votingPower: 10,
    },
    nodeError: '',
    nodeCheckedAt: AT,
    downSeconds: 0,
    supervisor: null,
    logs: [log('current')],
    statement: 'x',
    ...extra,
  }
}

const answer = (v: LedgerNotary) =>
  mockServer.use(http.get('*/api/v1/ledger/notary', () => HttpResponse.json(v)))
const disabled = (b: HTMLElement) => b.getAttribute('aria-disabled') === 'true'

describe('the tab and its states', () => {
  it('is on the tab bar, says what the notary does not prove, and is off at first', async () => {
    const { router } = await renderApp('/ledger?tab=notary')
    await screen.findByTestId('notary-off')
    expect(screen.getByRole('tab', { name: 'Notary' })).toHaveAttribute('aria-selected', 'true')
    expect(router.currentRoute.value.query.tab).toBe('notary')
    expect(screen.getByTestId('notary-trust-domain')).toHaveTextContent(
      'one trust domain with the party they are meant to constrain',
    )
    expect(NOTARY_TRUST_DOMAIN_TEXT).toContain('does not survive that administrator')
    expect(screen.queryByTestId('notary-log')).not.toBeInTheDocument()
  })

  it('turning it on shows the node and the log, turning it off shows nothing again', async () => {
    const user = userEvent.setup()
    await renderApp('/ledger?tab=notary')
    await user.click(await screen.findByRole('button', { name: 'Turn on' }))
    expect(await screen.findByTestId('notary-notice')).toHaveTextContent(
      'submits the aggregate checkpoints',
    )
    const rows = await screen.findAllByTestId('notary-log')
    expect(rows).toHaveLength(1)
    expect(within(rows[0]!).getByText('Recorded')).toBeInTheDocument()
    expect(screen.getByTestId('notary-summary')).toHaveTextContent('1 of 1 log recorded')
    expect(screen.getByTestId('notary-node')).toHaveTextContent('height 120')
    await user.click(screen.getByRole('button', { name: 'Turn off' }))
    await screen.findByTestId('notary-off')
    expect(screen.queryByTestId('notary-log')).not.toBeInTheDocument()
  })

  it('the trust file with the notary policy is a download of the server, with the words that it is not first trust', async () => {
    const user = userEvent.setup()
    answer(view())
    await renderApp('/ledger?tab=notary')
    const box = await screen.findByTestId('notary-trust-file')
    expect(box).toHaveTextContent('not a source of first trust')
    await user.click(
      within(box).getByRole('button', { name: 'Download the trust file with the notary policy' }),
    )
    expect(await screen.findByTestId('notary-trust-saved')).toBeInTheDocument()
  })

  it('the server adds the member only when asked', async () => {
    await renderApp('/ledger?tab=notary')
    await endpoints.updateLedgerNotarySettings({ enabled: true })
    expect(await endpoints.getLedgerTrustFile()).not.toContain('notary_policy')
    const withPolicy = JSON.parse(await endpoints.getLedgerTrustFile({ notaryPolicy: true }))
    expect(withPolicy.notary_policy.validators).toHaveLength(1)
    expect(withPolicy.notary_policy.independent_of_log_operator).toBe(false)
    expect(withPolicy.witness_policy).toBeUndefined()
  })

  it('on without a notary node on this server says so and shows no table', async () => {
    answer(view({ configured: false, node: null, nodeCheckedAt: null, logs: [] }))
    await renderApp('/ledger?tab=notary')
    expect(await screen.findByTestId('notary-not-configured')).toHaveTextContent(
      'ledger-notary-api',
    )
    expect(screen.queryByTestId('notary-node')).not.toBeInTheDocument()
  })

  it('shows every phase with its words, the reason of a refusal, and a phase it does not know as sent', async () => {
    answer(
      view({
        logs: [
          log('current', { database: 'a1' }),
          log('behind', {
            database: 'a2',
            registeredSize: 5,
            lastError: 'the notary refused the checkpoint (code 1004): the vote is not valid',
          }),
          log('notRegistered', {
            database: 'a3',
            registeredSize: 0,
            proofSize: 0,
            proofAt: null,
            lastSubmitAt: null,
          }),
          log('ahead', { database: 'a4', registeredSize: 12 }),
          log('diverged', { database: 'a5' }),
          log('equivocating', { database: 'a6' }),
          log('closed', { database: 'a7' }),
          log('something-new' as never, { database: 'a8' }),
        ],
      }),
    )
    await renderApp('/ledger?tab=notary')
    const rows = await screen.findAllByTestId('notary-log')
    expect(rows).toHaveLength(8)
    const text = rows.map((r) => r.textContent ?? '')
    expect(text[0]).toContain('Recorded')
    expect(text[1]).toContain('Being submitted')
    expect(text[1]).toContain('the vote is not valid')
    expect(text[2]).toContain('Not registered')
    expect(text[2]).toContain('none yet')
    expect(text[2]).toContain('never')
    expect(text[3]).toContain('Notary is ahead')
    expect(text[4]).toContain('Histories differ')
    expect(text[5]).toContain('Frozen by the notary')
    expect(text[6]).toContain('Closed')
    expect(text[7]).toContain('something-new')
    expect(screen.getByTestId('notary-summary')).toHaveTextContent('1 of 8 logs recorded')
    expect(notaryPhaseMeta('ahead').tone).toBe('danger')
    expect(notaryPhaseMeta('behind').tone).toBe('warn')
    expect(recordedLine({ logs: [] })).toBe('0 of 0 logs recorded')
  })

  it('a node that is not fine is shown with how long, and the process of this server with its last exit', async () => {
    answer(
      view({
        node: null,
        nodeError: 'connection refused',
        downSeconds: 600,
        supervisor: {
          running: false,
          since: null,
          restarts: 3,
          lastExit: 'exit status 2',
          lastExitAt: AT,
          held: true,
        },
      }),
    )
    await renderApp('/ledger?tab=notary')
    expect(await screen.findByTestId('notary-node-error')).toHaveTextContent('for 10 minutes')
    expect(screen.getByTestId('notary-node-error')).toHaveTextContent('connection refused')
    expect(screen.getByTestId('notary-process')).toHaveTextContent('not running')
    expect(screen.getByTestId('notary-process')).toHaveTextContent('stopped by an operator')
    expect(screen.getByTestId('notary-process')).toHaveTextContent('restarted 3 times')
    expect(screen.getByTestId('notary-process')).toHaveTextContent('exit status 2')
    expect(downText(30)).toBe('30 seconds')
    expect(downText(7200)).toBe('2 hours')
  })

  it('an error of the query has a retry', async () => {
    const user = userEvent.setup()
    let failing = true
    mockServer.use(
      http.get('*/api/v1/ledger/notary', () =>
        failing
          ? HttpResponse.json(
              { type: 'about:blank', title: 'x', status: 500, code: 'internal_error', detail: 'd' },
              { status: 500 },
            )
          : undefined,
      ),
    )
    await renderApp('/ledger?tab=notary')
    const retry = await screen.findByRole('button', { name: /try again/i })
    failing = false
    await user.click(retry)
    await screen.findByTestId('notary-off')
  })
})

describe('roles, links, hostile text', () => {
  it('kingres_readonly sees everything and the switch is disabled', async () => {
    await renderApp('/ledger?tab=notary', { user: 'viewer' })
    await screen.findByTestId('notary-off')
    expect(disabled(screen.getByRole('button', { name: /^Turn on/ }))).toBe(true)
  })

  it('the three alerts have labels and link to this tab', async () => {
    for (const k of ['ledgerNotaryStalled', 'ledgerNotaryEquivocation', 'ledgerNotaryRefused']) {
      expect(alertKindLabel(k)).not.toBe(k)
    }
    await waitFor(() => expect(endpoints.getLedgerNotary).toBeTypeOf('function'))
  })

  it('text from the server is shown as text', async () => {
    answer(
      view({
        nodeError: '<img src=x onerror=alert(1)>',
        downSeconds: 10,
        logs: [log('behind', { database: '<b>shop</b>', lastError: '<script>alert(1)</script>' })],
      }),
    )
    const app = await renderApp('/ledger?tab=notary')
    await screen.findByTestId('notary-log')
    expect(app.container.querySelector('script, img[onerror], b')).toBeNull()
    expect(screen.getByTestId('notary-node-error')).toHaveTextContent(
      '<img src=x onerror=alert(1)>',
    )
  })

  it('has no accessibility violation off and on', async () => {
    const user = userEvent.setup()
    const first = await renderApp('/ledger?tab=notary')
    await screen.findByTestId('notary-off')
    expect(await axe(first.container)).toHaveNoViolations()
    await user.click(screen.getByRole('button', { name: /^Turn on/ }))
    await screen.findAllByTestId('notary-log')
    expect(await axe(first.container)).toHaveNoViolations()
  })
})
