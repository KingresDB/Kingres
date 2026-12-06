// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The adoption of an existing database (issue 59; contract 0.91.0, a placeholder revision): the band of the databases that are not managed, and the dialog
// with the checks, the choices and the typed name.
import { describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { getState } from '@/mocks/http'
import { renderApp, settled } from './helpers'

async function openAdopt(name: string) {
  const user = userEvent.setup()
  await renderApp('/databases')
  await settled()
  const band = await screen.findByTestId('unmanaged-band')
  await user.click(within(band).getByTestId(`adopt-${name}`))
  const dialog = await screen.findByRole('dialog', { name: /adopt database/i })
  return { user, dialog, band }
}

describe('Adopt database', () => {
  it('lists the databases that are not managed, and says that nothing is moved or created', async () => {
    await renderApp('/databases')
    await settled()
    const band = await screen.findByTestId('unmanaged-band')
    for (const n of ['kexp', 'legacy_ledger', 'Old Reports'])
      expect(within(band).getByText(n)).toBeInTheDocument()
    expect(
      within(band).getByText(/moves no data and creates no database on any server/i),
    ).toBeInTheDocument()
    expect(within(band).getByText(/1 refusal/i)).toBeInTheDocument()
  })

  it('is for an administrator only: a read-only role sees no band and no button', async () => {
    await renderApp('/databases', { user: 'viewer' })
    await settled()
    expect(screen.queryByTestId('unmanaged-band')).not.toBeInTheDocument()
  })

  it('shows the checks, asks for the acknowledgement and the typed name, then adopts', async () => {
    const { user, dialog } = await openAdopt('kexp')
    expect(await within(dialog).findByTestId('adopt-adoptable')).toBeInTheDocument()
    expect(within(dialog).getByTestId('adopt-consequence')).toHaveTextContent(
      /no database is created on any server/i,
    )
    expect(within(dialog).getByTestId('adopt-consequence')).toHaveTextContent(/no way back/i)
    // a warning, and the information, with the servers where the database is missing
    expect(within(dialog).getByTestId('adopt-warn')).toHaveTextContent(/search_path_objects/)
    expect(within(dialog).getByTestId('adopt-info')).toHaveTextContent(
      /creates no database anywhere/i,
    )
    expect(within(dialog).getByTestId('adopt-detected')).toHaveTextContent(
      /missing on: 10\.0\.0\.12 \(it stays missing\)/i,
    )
    const go = within(dialog).getByRole('button', { name: /^adopt database$/i })
    expect(go).toBeDisabled()
    expect(within(dialog).getByTestId('adopt-blocked')).toHaveTextContent(
      /acknowledge each warning/i,
    )

    await user.click(within(dialog).getByTestId('ack-search_path_objects'))
    expect(within(dialog).queryByTestId('adopt-blocked')).not.toBeInTheDocument()
    // the typed name is still needed
    expect(within(dialog).getByRole('button', { name: /^adopt database$/i })).toBeDisabled()
    await user.type(within(dialog).getByRole('textbox', { name: /type/i }), 'kexp')
    await user.selectOptions(within(dialog).getByTestId('adopt-ledger'), 'optIn')
    await user.click(within(dialog).getByRole('button', { name: /^adopt database$/i }))
    expect(await within(dialog).findByText('Finished.')).toBeInTheDocument()

    const created = getState().databases.find((d) => d.info.name === 'kexp')
    expect(created?.info.managed).toBe(true)
    expect(created?.info.adoption?.adoptedBy).toBe('admin')
    expect(created?.info.ledger.mode).toBe('optIn')
    await user.click(within(dialog).getByRole('button', { name: /^close$/i }))
    await waitFor(() => expect(screen.queryByTestId('adopt-kexp')).not.toBeInTheDocument())
  })

  it('refuses a name that no operation can handle and keeps the button disabled', async () => {
    const { dialog } = await openAdopt('Old Reports')
    expect(await within(dialog).findByTestId('adopt-refused')).toBeInTheDocument()
    expect(within(dialog).getByTestId('adopt-refuse')).toHaveTextContent(/name_unsupported/)
    expect(within(dialog).getByTestId('adopt-refuse')).toHaveTextContent(
      /rename the database first/i,
    )
    expect(within(dialog).queryByTestId('adopt-ledger')).not.toBeInTheDocument()
    expect(within(dialog).getByRole('button', { name: /^adopt database$/i })).toBeDisabled()
    expect(within(dialog).getByTestId('adopt-blocked')).toHaveTextContent(/a check refuses/i)
  })

  it('keeps the chain of a ledger that is there: the mode is fixed to Opt-in', async () => {
    const { dialog } = await openAdopt('legacy_ledger')
    const ledger = await within(dialog).findByTestId('adopt-ledger')
    expect(ledger).toHaveValue('optIn')
    expect(ledger).toBeDisabled()
    expect(within(dialog).getByTestId('adopt-info')).toHaveTextContent(/keeps its chain/i)
  })

  it('marks a database that is not managed in the list of databases', async () => {
    getState().databases[0]!.info.managed = false
    await renderApp('/databases')
    await settled()
    expect(await screen.findByTestId('not-managed')).toHaveTextContent(
      /not managed by the control plane/i,
    )
  })
  it('says on the page of a database that is not managed how to adopt it', async () => {
    getState().databases[0]!.info.managed = false
    await renderApp('/databases/shop')
    await settled()
    const note = await screen.findByTestId('db-not-managed')
    expect(note).toHaveTextContent(/not managed by the control plane/i)
    expect(
      within(note).getByRole('link', { name: /adopt it from the databases page/i }),
    ).toHaveAttribute('href', '/databases')
  })
})
