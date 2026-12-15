// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The workbench shows the notices and warnings PostgreSQL sent while a statement ran, above the grid.
import { describe, expect, it } from 'vitest'
import { fireEvent, screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { mockServer } from '@/mocks/server'
import { renderApp } from './helpers'

const answer = (notices: unknown[], dropped = 0) =>
  HttpResponse.json({
    columns: [],
    rows: [],
    rowCount: 0,
    truncated: false,
    commandTag: 'DO',
    durationMs: 1.5,
    notices,
    noticesDropped: dropped,
  })

async function runStatement() {
  const user = userEvent.setup()
  await renderApp('/workbench')
  await screen.findByRole('option', { name: 'shop' })
  await user.type(screen.getByLabelText(/^sql/i), 'select 1')
  await user.click(screen.getByRole('button', { name: /^run$/i }))
  return screen.findByTestId('result')
}

describe('notices of a statement', () => {
  it('lists each notice with its severity, detail and hint above the grid', async () => {
    mockServer.use(
      http.post('*/api/v1/query', () =>
        answer([
          { severity: 'NOTICE', message: 'first', code: '00000' },
          {
            severity: 'WARNING',
            message: 'second',
            code: '01000',
            detail: 'why',
            hint: 'try this',
          },
        ]),
      ),
    )
    await runStatement()
    const box = await screen.findByTestId('notices')
    const items = within(box).getAllByTestId('notice')
    expect(items).toHaveLength(2)
    expect(items[0]).toHaveTextContent('NOTICE')
    expect(items[0]).toHaveTextContent('first')
    expect(items[1]).toHaveTextContent('WARNING')
    expect(items[1]).toHaveTextContent('Detail: why')
    expect(items[1]).toHaveTextContent('Hint: try this')
    expect(screen.queryByTestId('notices-dropped')).toBeNull()
  })

  it('says how many notices were left out', async () => {
    mockServer.use(
      http.post('*/api/v1/query', () => answer([{ severity: 'NOTICE', message: 'only' }], 30)),
    )
    await runStatement()
    expect(await screen.findByTestId('notices-dropped')).toHaveTextContent('30 more notice(s)')
  })

  it('shows nothing when there were no notices', async () => {
    mockServer.use(http.post('*/api/v1/query', () => answer([])))
    await runStatement()
    expect(screen.queryByTestId('notices')).toBeNull()
  })

  it('shows the notices of the mock for a DO block with RAISE NOTICE', async () => {
    const user = userEvent.setup()
    await renderApp('/workbench')
    await screen.findByRole('option', { name: 'shop' })
    const editor = screen.getByRole('textbox', { name: /sql/i })
    await fireEvent.update(editor, "DO $$ BEGIN RAISE NOTICE 'hello' END $$")
    await user.click(screen.getByRole('button', { name: /^run$/i }))
    await waitFor(() => expect(screen.getByTestId('notices')).toHaveTextContent('hello'))
  })
})
