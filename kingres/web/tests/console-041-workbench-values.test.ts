// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// 0.4.1, C22: the workbench names `oid:2278` as void, shows a timestamp the way the rest of the console does (the exact value
// in the title) and says in words that it runs one statement at a time.
import { describe, expect, it } from 'vitest'
import { screen, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { mockServer } from '@/mocks/server'
import { columnTypeName, formatCellDate } from '@/lib/workbench-values'
import { renderApp } from './helpers'

describe('workbench values', () => {
  it('names the built-in types the server left as oid:<n>', () => {
    expect(columnTypeName('oid:2278')).toBe('void')
    expect(columnTypeName('oid:99999')).toBe('oid:99999')
    expect(columnTypeName('int4')).toBe('int4')
  })

  it('writes a timestamp as the console does and keeps the exact value', () => {
    expect(formatCellDate('timestamptz', '2026-12-12T12:24:34.123456Z')).toEqual({
      text: '12 Dec 2026, 12:24:34 UTC',
      raw: '2026-12-12T12:24:34.123456Z',
    })
    expect(formatCellDate('text', '2026-12-12T12:24:34Z').raw).toBeNull()
    expect(formatCellDate('timestamptz', 'not a time').raw).toBeNull()
    expect(formatCellDate('date', '2026-12-12T00:00:00Z').text).toBe('12 Dec 2026')
  })
})

async function run(sql: string) {
  const user = userEvent.setup()
  await renderApp('/workbench')
  await screen.findByRole('option', { name: 'shop' })
  await user.clear(screen.getByLabelText(/^SQL/))
  await user.type(screen.getByLabelText(/^SQL/), sql)
  await user.click(screen.getByRole('button', { name: /^run$/i }))
}

describe('the workbench page', () => {
  it('shows the type name and the date of a result', async () => {
    mockServer.use(
      http.post('*/api/v1/query', () =>
        HttpResponse.json({
          columns: [
            { name: 'pg_sleep', type: 'oid:2278' },
            { name: 'now', type: 'timestamptz' },
          ],
          rows: [['', '2026-12-12T12:24:34Z']],
          rowCount: 1,
          truncated: false,
          commandTag: 'SELECT 1',
          durationMs: 1,
        }),
      ),
    )
    await run('select 1')
    const result = await screen.findByTestId('result')
    expect(within(result).getByText('void')).toBeInTheDocument()
    expect(within(result).queryByText('oid:2278')).toBeNull()
    const cell = within(result).getByText('12 Dec 2026, 12:24:34 UTC')
    expect(cell).toHaveAttribute('title', '2026-12-12T12:24:34Z')
  })

  it('says that one statement is run at a time', async () => {
    mockServer.use(
      http.post('*/api/v1/query', () =>
        HttpResponse.json(
          {
            type: 'about:blank',
            title: 'SQL error',
            status: 422,
            code: 'sql_error',
            detail: 'cannot insert multiple commands into a prepared statement',
            sqlState: '42601',
          },
          { status: 422, headers: { 'content-type': 'application/problem+json' } },
        ),
      ),
    )
    await run('select 1; select 2')
    expect(await screen.findByTestId('query-error-hint')).toHaveTextContent(
      /one statement at a time/i,
    )
  })
})
