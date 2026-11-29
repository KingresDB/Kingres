// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The check `anchors` and the scheduled audit of the publication in the console (contract 0.37.0, phase 18 task 1): the words of a
// result (an incomplete check is never shown as a pass), the report with its evidence, the audit state of every database, the
// settings and the request of a run, the roles, the alert kinds, and hostile text.
import { describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { axe } from 'vitest-axe'
import { getState } from '@/mocks/http'
import {
  ANCHORS_NOT_PROVED,
  auditFindings,
  auditStateText,
  checkResultMeta,
} from '@/lib/ledger-checks'
import { alertKindHint, alertKindLabel } from '@/lib/status'
import { LEDGER_ALERT_KINDS } from '@/lib/ledger-signing'
import type { LedgerAuditDatabase, LedgerCheckReport } from '@/api/types'
import { calmClocks, renderApp } from './helpers'

calmClocks()

const NOW = '2026-11-29T10:00:00Z'

function anchorsReport(over: Partial<LedgerCheckReport> = {}): LedgerCheckReport {
  return {
    id: 1,
    databaseName: 'shop',
    kind: 'anchors',
    source: 'task',
    taskId: 41,
    result: 'incomplete',
    summary:
      'incomplete: 1 anchor(s) verified, 0 failed, 1 incomplete (not ok: an input was missing), 3 checkpoint(s) covered',
    startedAt: NOW,
    finishedAt: NOW,
    anchors: {
      scope: 'full',
      checkpointsChecked: 2,
      truncated: false,
      notProved: ['that a time is true: every time shown is what the outside party says'],
      items: [
        {
          anchorId: 7,
          targetId: 2,
          targetName: 'vault',
          kind: 'worm',
          aggregateSize: 120,
          origin: 'ledger.example.com/a/ab',
          digest: 'ab'.repeat(32),
          evidenceTime: NOW,
          result: 'ok',
          checked: ['the version v1 was read back from the store: the bytes are the anchored note'],
          notChecked: ['the lock is the store word'],
          problems: [],
        },
        {
          anchorId: 8,
          targetId: 3,
          targetName: 'stamp',
          kind: 'ots',
          aggregateSize: 120,
          origin: 'ledger.example.com/a/ab',
          digest: 'ab'.repeat(32),
          evidenceTime: null,
          result: 'incomplete',
          checked: ['every operation of the 2 calendar fragment(s) was recomputed from the digest'],
          notChecked: ['the Bitcoin attestation was not compared with a block header'],
          problems: [
            {
              code: 'ots_no_bitcoin_header',
              result: 'incomplete',
              detail: 'no block header was checked: supply the header (--btc-header)',
            },
          ],
        },
      ],
    },
    ...over,
  }
}

function publicationReport(altered: boolean): LedgerCheckReport {
  return {
    id: 2,
    databaseName: 'shop',
    kind: 'publication',
    source: 'scheduled',
    taskId: null,
    result: altered ? 'failed' : 'ok',
    summary: altered ? '1 log(s) audited: 0 intact, 1 altered' : '1 log(s) audited: 1 intact',
    startedAt: NOW,
    finishedAt: NOW,
    publication: {
      notProved: ['that the signer shows the same history to everyone'],
      logs: [
        {
          origin: 'ledger.example.com/c/ab/e1',
          kind: 'chain',
          shardGroupId: 0,
          result: altered ? 'failed' : 'ok',
          finding: altered ? 'altered' : '',
          checkedSize: 300,
          blocksCompared: 300,
          checked: ['every tile and entry bundle up to size 300 was re-read'],
          notChecked: [],
          problems: altered
            ? [
                {
                  code: 'tiles_altered',
                  result: 'failed',
                  detail: 'the stored tiles do not give the root',
                },
              ]
            : [],
        },
      ],
    },
  }
}

describe('the words of a result', () => {
  it('incomplete is a warning with the reason, never the look of ok', () => {
    const inc = checkResultMeta('incomplete')
    expect(inc.tone).toBe('warn')
    expect(inc.hint).toMatch(/not a pass/)
    expect(inc.label).not.toMatch(/ok/i)
    expect(checkResultMeta('ok').tone).toBe('ok')
    expect(checkResultMeta('failed').tone).toBe('danger')
    expect(checkResultMeta('something-new').tone).toBe('neutral')
  })
  it('the state of the audit of a database in words', () => {
    const d = (o: Partial<LedgerAuditDatabase>): LedgerAuditDatabase => ({
      databaseName: 'shop',
      state: 'idle',
      lastStartedAt: null,
      lastFinishedAt: null,
      lastResult: '',
      lastReportId: null,
      logsChecked: 0,
      logsTotal: 2,
      altered: 0,
      behind: 0,
      unreadable: 0,
      lastAcknowledgedAt: null,
      lastAcknowledgedBy: null,
      lastAcknowledgedReason: null,
      ...o,
    })
    expect(auditStateText(d({}))).toBe('Not run yet')
    expect(auditStateText(d({ lastFinishedAt: NOW }))).toBe('Idle')
    expect(auditStateText(d({ state: 'disabled' }))).toBe('Off')
    expect(auditStateText(d({ state: 'running', logsChecked: 1 }))).toBe('Running (1 of 2 logs)')
    expect(auditFindings(d({}))).toBeNull()
    expect(auditFindings(d({ altered: 1, unreadable: 2 }))).toBe('1 altered, 2 unreadable')
  })
  it('the two new alert kinds have words, a hint and are ledger alerts', () => {
    for (const k of ['ledgerPublicationAltered', 'ledgerPublicationUnreadable']) {
      expect(alertKindLabel(k)).not.toBe(k)
      expect(alertKindHint(k)).toMatch(/audit/)
      expect(LEDGER_ALERT_KINDS).toContain(k)
    }
  })
})

describe('the audit of the publication on the Publication tab', () => {
  it('shows the schedule, every database with its last result, and what is not proved', async () => {
    const user = userEvent.setup()
    getState().ledger7.reports = [publicationReport(true)]
    await renderApp('/ledger?tab=publication&db=shop')
    const card = within(await screen.findByTestId('scheduled-audit'))
    expect(await card.findByTestId('audit-schedule')).toHaveTextContent(/every 1440 minute/)
    const row = within(await card.findByTestId('audit-db-shop'))
    expect(row.getByText('Failed')).toBeInTheDocument()
    expect(await card.findByTestId('audit-findings-shop')).toHaveTextContent('1 altered')
    expect(card.getByTestId('audit-not-proved')).toHaveTextContent(
      /does not show that no other history/,
    )
    // the report of the last audit, with the finding of the log
    await user.click(row.getByRole('button', { name: /Report of the last audit of shop/ }))
    const d = within(await screen.findByRole('dialog'))
    expect(await d.findByTestId('log-finding-0')).toHaveTextContent(/Altered/)
    expect(d.getByText('tiles_altered')).toBeInTheDocument()
  })

  it('"Audit the publication now" records the request and the button waits', async () => {
    const user = userEvent.setup()
    await renderApp('/ledger?tab=publication&db=shop')
    const card = within(await screen.findByTestId('scheduled-audit'))
    const b = await card.findByRole('button', { name: 'Audit the publication now' })
    await user.click(b)
    await waitFor(() => expect(getState().ledger7.audit.runRequestedAt).not.toBeNull())
    await waitFor(() =>
      expect(card.getByTestId('audit-schedule')).toHaveTextContent(/An audit was requested/),
    )
    expect(card.getByRole('button', { name: 'Audit the publication now' })).toHaveAttribute(
      'aria-disabled',
      'true',
    )
  })

  it('switches the audit off and saves an interval, and refuses one out of range before it is sent', async () => {
    const user = userEvent.setup()
    await renderApp('/ledger?tab=publication&db=shop')
    const card = within(await screen.findByTestId('scheduled-audit'))
    const interval = await card.findByTestId('audit-interval')
    await user.clear(interval)
    await user.type(interval, '10')
    await user.click(card.getByTestId('audit-save'))
    expect(await card.findByText(/from 300 to 604800/)).toBeInTheDocument()
    expect(getState().ledger7.audit.intervalSeconds).toBe(86400)
    await user.clear(interval)
    await user.type(interval, '3600')
    await user.click(card.getByTestId('audit-save'))
    await waitFor(() => expect(getState().ledger7.audit.intervalSeconds).toBe(3600))
    await user.click(card.getByTestId('audit-toggle'))
    await waitFor(() => expect(getState().ledger7.audit.enabled).toBe(false))
    await waitFor(() =>
      expect(card.getByTestId('audit-schedule')).toHaveTextContent(/scheduled audit is off/),
    )
  })

  it('kingres_readonly sees the controls disabled with the role named', async () => {
    await renderApp('/ledger?tab=publication&db=shop', { user: 'viewer' })
    const card = within(await screen.findByTestId('scheduled-audit'))
    const toggle = await card.findByTestId('audit-toggle')
    expect(toggle).toHaveAttribute('aria-disabled', 'true')
    expect(toggle).toHaveTextContent(/kingres_admin/)
    expect(card.getByRole('button', { name: /Audit the publication now/ })).toHaveAttribute(
      'aria-disabled',
      'true',
    )
  })

  it('has no accessibility violation', async () => {
    getState().ledger7.reports = [publicationReport(false)]
    const { container } = await renderApp('/ledger?tab=publication&db=shop')
    await screen.findByTestId('audit-databases')
    expect(await axe(container)).toHaveNoViolations()
  })
})

describe('the check reports on the Overview tab', () => {
  it('lists the reports; the report of the anchors says what was compared, and an incomplete item is not ok', async () => {
    const user = userEvent.setup()
    getState().ledger7.reports = [publicationReport(false), anchorsReport()]
    await renderApp('/ledger?db=shop')
    const panel = within(await screen.findByTestId('check-reports'))
    const row = within(await panel.findByTestId('report-1'))
    expect(row.getByText('Incomplete')).toBeInTheDocument()
    await user.click(row.getByRole('button', { name: /Details of check report 1/ }))
    const d = within(await screen.findByRole('dialog'))
    expect(await d.findByTestId('anchor-item-0')).toHaveTextContent(/vault.*worm.*size 120/s)
    const ots = within(d.getByTestId('anchor-item-1'))
    expect(ots.getAllByText('Incomplete').length).toBeGreaterThan(0)
    expect(ots.queryByText('OK')).not.toBeInTheDocument()
    expect(d.getByTestId('anchor-problems-1')).toHaveTextContent(
      /ots_no_bitcoin_header.*--btc-header/s,
    )
    expect(d.getByTestId('not-proved')).toHaveTextContent(
      new RegExp(ANCHORS_NOT_PROVED.slice(0, 30)),
    )
    expect(d.getByRole('link', { name: 'Task 41' })).toBeInTheDocument()
  })

  it('text of a hostile server is drawn as text', async () => {
    const user = userEvent.setup()
    const r = anchorsReport()
    r.anchors!.items[1]!.problems[0]!.detail = '<img src=x onerror=alert(1)>'
    r.anchors!.items[1]!.targetName = '<script>alert(2)</script>'
    getState().ledger7.reports = [r]
    await renderApp('/ledger?db=shop')
    await user.click(await screen.findByRole('button', { name: /Details of check report 1/ }))
    const d = within(await screen.findByRole('dialog'))
    await d.findByTestId('anchor-item-1')
    expect(document.querySelector('img[src="x"]')).toBeNull()
    expect(document.querySelector('script')).toBeNull()
  })

  it('without a report it says so', async () => {
    getState().ledger7.reports = []
    await renderApp('/ledger?db=shop')
    expect(await screen.findByText('No check reports yet')).toBeInTheDocument()
  })
})

describe('the acknowledgement of an altered finding (the finding is sticky)', () => {
  it('is offered only where something is altered, says what it means, needs a reason, and clears the finding', async () => {
    const user = userEvent.setup()
    getState().ledger7.reports = [publicationReport(true)]
    await renderApp('/ledger?tab=publication&db=shop')
    const card = within(await screen.findByTestId('scheduled-audit'))
    await user.click(await card.findByTestId('audit-ack-shop'))
    const d = within(await screen.findByRole('dialog'))
    expect(d.getByTestId('audit-ack-text')).toHaveTextContent(/does not clear it/)
    expect(d.getByTestId('audit-ack-text')).toHaveTextContent(/repairs nothing and hides nothing/)
    await user.click(d.getByTestId('audit-ack-submit'))
    expect(await d.findByText('Give a reason of 1 to 200 characters.')).toBeInTheDocument()
    await user.type(d.getByTestId('audit-ack-reason'), 'restored from the backup of Monday')
    await user.click(d.getByTestId('audit-ack-submit'))
    await waitFor(() =>
      expect(getState().ledger7.reports[0]!.publication!.logs[0]!.finding).toBe(''),
    )
    await waitFor(() => expect(card.queryByTestId('audit-ack-shop')).not.toBeInTheDocument())
  })

  it('is not offered for an intact publication, and a reader sees it disabled with the role named', async () => {
    getState().ledger7.reports = [publicationReport(false)]
    await renderApp('/ledger?tab=publication&db=shop')
    const card = within(await screen.findByTestId('scheduled-audit'))
    await card.findByTestId('audit-db-shop')
    expect(card.queryByTestId('audit-ack-shop')).not.toBeInTheDocument()
    getState().ledger7.reports = [publicationReport(true)]
    await renderApp('/ledger?tab=publication&db=shop', { user: 'viewer' })
    const b = await screen.findByTestId('audit-ack-shop')
    expect(b).toHaveAttribute('aria-disabled', 'true')
    expect(b).toHaveTextContent(/kingres_admin/)
  })
})

describe('what was acknowledged stays visible', () => {
  it('the dialog says how a restore or an import is settled, and the state and the report show the acknowledgement', async () => {
    const user = userEvent.setup()
    const rep = publicationReport(true)
    getState().ledger7.reports = [rep]
    await renderApp('/ledger?tab=publication&db=shop')
    const card = within(await screen.findByTestId('scheduled-audit'))
    await user.click(await card.findByTestId('audit-ack-shop'))
    const d = within(await screen.findByRole('dialog'))
    expect(d.getByTestId('audit-ack-restore')).toHaveTextContent(
      /restore.*import.*new epoch|new epoch/s,
    )
    await user.type(d.getByTestId('audit-ack-reason'), 'restored from the backup of Monday')
    await user.click(d.getByTestId('audit-ack-submit'))
    expect(await card.findByTestId('audit-lastack-shop')).toHaveTextContent(
      /by\s+admin.*restored from the backup of Monday/s,
    )
    // the report that an acknowledgement writes lists who accepted what
    getState().ledger7.reports = [
      {
        ...rep,
        id: 9,
        source: 'acknowledged',
        result: 'incomplete',
        summary: '1 altered finding(s) acknowledged by alice: why',
        publication: {
          logs: [],
          notProved: ['x'],
          acknowledgements: [
            {
              origin: 'ledger.example.com/c/ab/e1',
              shardGroupId: 0,
              by: 'alice',
              at: NOW,
              reason: 'why',
              finding: 'the stored tiles do not give the root',
              oldHighSize: 300,
            },
          ],
        },
      },
    ]
    await renderApp('/ledger?db=shop')
    await user.click(await screen.findByRole('button', { name: /Details of check report 9/ }))
    const r = within(await screen.findByRole('dialog'))
    expect(await r.findByTestId('report-acks')).toHaveTextContent(
      /alice.*why.*the stored tiles.*reset: 300/s,
    )
  })
})
