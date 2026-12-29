// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The migration assessment (issue 115): the mock of `assessDistribution`, the splitter of the statements box, and the dialog on the page of a database.
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { axe } from 'vitest-axe'
import { createPinia } from 'pinia'
import { endpoints } from '@/api/endpoints'
import { getState } from '@/mocks/http'
import { splitStatements } from '@/lib/assessment'
import { renderApp, signInAs } from './helpers'

const shopTable = (name: string) =>
  getState()
    .databases.find((d) => d.info.name === 'shop')!
    .tables.find((t) => t.name === name)!

describe('splitStatements', () => {
  it('splits at the semicolons outside quotes, comments and dollar-quoted text', () => {
    expect(splitStatements('')).toEqual([])
    expect(splitStatements('SELECT 1; ; ALTER TABLE t ADD COLUMN a int;')).toEqual([
      'SELECT 1',
      'ALTER TABLE t ADD COLUMN a int',
    ])
    expect(
      splitStatements(
        `COMMENT ON TABLE t IS 'a;b'; -- x; y\nDO $$ BEGIN PERFORM 1; END $$; /* ; */ SELECT "a;b"`,
      ),
    ).toEqual([
      `COMMENT ON TABLE t IS 'a;b'`,
      `-- x; y\nDO $$ BEGIN PERFORM 1; END $$`,
      `/* ; */ SELECT "a;b"`,
    ])
  })
})

describe('the mock of assessDistribution', () => {
  beforeEach(async () => {
    await signInAs(createPinia())
  })

  it('reports a missing table, a distributed table and a plain table, in one answer, and changes nothing', async () => {
    const t = shopTable('notes')
    t.classes = ['plain']
    t.distribution = null
    const before = JSON.stringify(getState().databases.find((d) => d.info.name === 'shop')!.tables)
    const out = await endpoints.assessDistribution('shop', {
      tables: [
        { schema: 'public', table: 'notes', distributionColumn: 'note_id' },
        { schema: 'public', table: 'gone', distributionColumn: 'id' },
      ],
      statements: [{ id: 'a', sql: 'ALTER TABLE notes ADD COLUMN x int' }],
    })
    expect(out.reportVersion).toBe(1)
    expect(out.tables.map((x) => x.table)).toEqual(['gone', 'notes'])
    expect(out.tables.find((x) => x.table === 'gone')!.status).toBe('notFound')
    expect(out.verdict).toBe('needsChanges')
    expect(out.statements[0]).toMatchObject({ id: 'a', verdict: 'unknown' })
    expect(JSON.stringify(getState().databases.find((d) => d.info.name === 'shop')!.tables)).toBe(
      before,
    )
  })

  it('refuses a request without tables', async () => {
    await expect(endpoints.assessDistribution('shop', { tables: [] })).rejects.toMatchObject({
      problem: { code: 'validation_failed' },
    })
  })
})

describe('the dialog "Assess a migration"', () => {
  it('sends the proposals and shows the report, with a download of the JSON', async () => {
    await signInAs(createPinia())
    const t = shopTable('notes')
    t.classes = ['plain']
    t.distribution = null
    const user = userEvent.setup()
    await renderApp('/databases/shop')
    await user.click(await screen.findByTestId('assess-open'))
    const dlg = within(await screen.findByRole('dialog', { name: /Assess a migration/ }))
    // a hash proposal needs its column before it can be sent
    await user.type(dlg.getByLabelText('Table (schema.table)'), 'public.notes')
    expect(dlg.getByTestId('assess-form-error')).toHaveTextContent(/distribution column/)
    expect(dlg.getByTestId('assess-run')).toBeDisabled()
    await user.type(dlg.getByLabelText('Distribution column'), 'note_id')
    await user.type(dlg.getByTestId('assess-statements'), 'ALTER TABLE notes ADD COLUMN z int;')
    await waitFor(() => expect(dlg.getByTestId('assess-run')).toBeEnabled())
    await user.click(dlg.getByTestId('assess-run'))
    const result = await dlg.findByTestId('assess-result')
    expect(within(result).getByTestId('assess-summary')).toHaveTextContent(/1 table/)
    expect(within(result).getByTestId('assess-statement-table')).toBeInTheDocument()
    expect(dlg.getByTestId('assess-download')).toBeEnabled()
    expect(await axe(document.body)).toHaveNoViolations()
  })

  it('does not say "Weakens" of an option that weakens nothing that is known', async () => {
    await signInAs(createPinia())
    const real = await endpoints.assessDistribution('shop', {
      tables: [{ schema: 'public', table: 'gone', distributionColumn: 'id' }],
    })
    real.tables[0]!.alternatives = [
      {
        kind: 'referenceTable',
        resolves: [],
        distributionColumn: null,
        preservesGuarantees: false,
        weakens: [],
        needsReview: true,
        description: 'the size of the table is not known',
      },
    ]
    const spy = vi.spyOn(endpoints, 'assessDistribution').mockResolvedValue(real)
    const user = userEvent.setup()
    await renderApp('/databases/shop')
    await user.click(await screen.findByTestId('assess-open'))
    const dlg = within(await screen.findByRole('dialog', { name: /Assess a migration/ }))
    await user.type(dlg.getByLabelText('Table (schema.table)'), 'public.gone')
    await user.type(dlg.getByLabelText('Distribution column'), 'id')
    await waitFor(() => expect(dlg.getByTestId('assess-run')).toBeEnabled())
    await user.click(dlg.getByTestId('assess-run'))
    const option = await dlg.findByTestId('assess-weakens')
    expect(option).toHaveTextContent('Needs a manual review:')
    expect(option).not.toHaveTextContent('Weakens')
    spy.mockRestore()
  })
})

describe('splitStatements agrees with the tokenizer of the server', () => {
  it('reads E strings, nested comments, and dollar tags with digits and non-ASCII letters', () => {
    expect(splitStatements("SELECT E'a\\'b;c'; SELECT 2")).toEqual([
      "SELECT E'a\\'b;c'",
      'SELECT 2',
    ])
    expect(splitStatements('SELECT 1 /* a /* b ; */ ; */; SELECT 2')).toEqual([
      'SELECT 1 /* a /* b ; */ ; */',
      'SELECT 2',
    ])
    expect(splitStatements('DO $a1$ x; y $a1$; SELECT 2')).toEqual([
      'DO $a1$ x; y $a1$',
      'SELECT 2',
    ])
    expect(splitStatements('DO $é$ x; y $é$; SELECT 2')).toEqual(['DO $é$ x; y $é$', 'SELECT 2'])
    // a parameter is not a dollar quote
    expect(splitStatements('SELECT $1; SELECT $2')).toEqual(['SELECT $1', 'SELECT $2'])
    // an unterminated text takes the rest
    expect(splitStatements("SELECT 'a; SELECT 2")).toEqual(["SELECT 'a; SELECT 2"])
  })
})
