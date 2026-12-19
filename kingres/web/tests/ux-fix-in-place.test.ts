// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// A step that must come first is taken where the action was refused (RemedyAction): the button opens a confirmation that says what
// changes, the same operation as the Settings page is called, the queries are read again and the page goes on; a role that may not
// take the step gets no button; a refusal of the server stays in the dialog and nothing is half done.
import { afterEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { getState } from '@/mocks/http'
import { mockServer } from '@/mocks/server'
import { remedyFor } from '@/lib/remedies'
import { fixOp, settingPlan } from '@/lib/remedies/fixes'
import { ApiError } from '@/api/problem'
import ProblemNotice from '@/components/ProblemNotice.vue'
import { renderApp, renderComponent, settled } from './helpers'

afterEach(() => mockServer.resetHandlers())

function dataTransferOff(): void {
  getState().settings.dataTransfer = { ...getState().settings.dataTransfer!, enabled: false }
}

describe('the remedies that can be taken in place', () => {
  it('name the fix for the switches, and the role of the fix is the role of the remedy', () => {
    for (const code of [
      'data_transfer_disabled',
      'cdc_disabled',
      'live_transfer_disabled',
      'warmup_disabled',
      'clone_snapshot_disabled',
      'backup_disabled',
    ]) {
      const r = remedyFor(code)!
      expect(r.fix, code).toBeTruthy()
      expect(fixOp(r.fix!), code).toBe(r.op)
    }
    // the page of the step stays as the second way
    expect(remedyFor('data_transfer_disabled')?.to).toEqual({
      name: 'settings',
      hash: '#settings-data-transfer',
    })
  })

  it('send only the switch, nothing else of the group', () => {
    expect(settingPlan({ kind: 'setting', id: 'dataTransfer' }).changes).toMatch(/stays as it is/)
    expect(
      settingPlan({ kind: 'setting', id: 'cloneSnapshot', part: 'tableSnapshots' }).title,
    ).toMatch(/snapshots of a table/i)
  })
})

describe('data transfer is turned on from the Databases page', () => {
  it('asks first, calls the settings operation, and lets the person go on', async () => {
    dataTransferOff()
    const user = userEvent.setup()
    let body: unknown = null
    mockServer.use(
      http.patch('*/api/v1/settings/cluster', async ({ request }) => {
        body = await request.clone().json()
        return undefined
      }),
    )
    await renderApp('/databases')
    await settled()
    const note = await screen.findByTestId('import-remedy')
    // nothing changes before the click on the confirmation
    expect(getState().settings.dataTransfer!.enabled).toBe(false)
    await user.click(within(note).getByTestId('remedy-fix'))
    const dialog = within(await screen.findByRole('dialog', { name: /turn on data transfer/i }))
    expect(dialog.getByTestId('remedy-fix-changes')).toHaveTextContent(/export and import/i)
    expect(getState().settings.dataTransfer!.enabled).toBe(false)
    await user.click(dialog.getByRole('button', { name: /^turn on data transfer$/i }))
    await waitFor(() => expect(getState().settings.dataTransfer!.enabled).toBe(true))
    expect(body).toEqual({ dataTransfer: { enabled: true } })
    // the reason and the blocked button are gone: the person goes on where they were
    await waitFor(() => expect(screen.queryByTestId('import-remedy')).toBeNull())
    expect(screen.getByTestId('import-database')).not.toHaveAttribute('aria-disabled', 'true')
  })

  it('does not change anything when the confirmation is cancelled', async () => {
    dataTransferOff()
    const user = userEvent.setup()
    await renderApp('/databases')
    await settled()
    await user.click(within(await screen.findByTestId('import-remedy')).getByTestId('remedy-fix'))
    const dialog = within(await screen.findByRole('dialog', { name: /turn on data transfer/i }))
    await user.click(dialog.getByRole('button', { name: /cancel/i }))
    expect(screen.queryByRole('dialog', { name: /turn on data transfer/i })).toBeNull()
    expect(getState().settings.dataTransfer!.enabled).toBe(false)
  })

  it('keeps the link to Settings as the second way', async () => {
    dataTransferOff()
    await renderApp('/databases')
    await settled()
    const note = await screen.findByTestId('import-remedy')
    expect(within(note).getByTestId('remedy-link')).toHaveAttribute(
      'href',
      expect.stringContaining('/settings'),
    )
  })

  it('shows a refusal in the dialog and leaves the switch off', async () => {
    dataTransferOff()
    const user = userEvent.setup()
    mockServer.use(
      http.patch('*/api/v1/settings/cluster', () =>
        HttpResponse.json(
          {
            type: 'about:blank',
            title: 'Refused',
            status: 409,
            code: 'config_conflict',
            detail: 'No.',
          },
          { status: 409, headers: { 'Content-Type': 'application/problem+json' } },
        ),
      ),
    )
    await renderApp('/databases')
    await settled()
    await user.click(within(await screen.findByTestId('import-remedy')).getByTestId('remedy-fix'))
    const dialog = within(await screen.findByRole('dialog', { name: /turn on data transfer/i }))
    await user.click(dialog.getByRole('button', { name: /^turn on data transfer$/i }))
    expect(await dialog.findByRole('alert')).toBeInTheDocument()
    expect(getState().settings.dataTransfer!.enabled).toBe(false)
  })

  it('gives a role that may not change settings no button, and says who can', async () => {
    dataTransferOff()
    await renderApp('/databases', { user: 'ops' })
    await settled()
    const note = await screen.findByTestId('import-remedy')
    expect(within(note).queryByTestId('remedy-fix')).toBeNull()
    expect(within(note).getByTestId('remedy-role')).toHaveTextContent(/kingres_admin/)
  })
})

describe('clone and snapshots are turned on from the tab that needs them', () => {
  it('turns on the part of the tab only', async () => {
    const user = userEvent.setup()
    await renderApp('/databases/shop?tab=clone')
    const off = await screen.findByTestId('clone-off')
    await user.click(within(off).getByRole('button', { name: /turn on clone of a database now/i }))
    const dialog = within(await screen.findByRole('dialog', { name: /clone of a database/i }))
    await user.click(dialog.getByRole('button', { name: /^turn on clone of a database$/i }))
    await waitFor(() => expect(screen.queryByTestId('clone-off')).toBeNull())
  })

  it('tells a role below the administrator who can, without a button', async () => {
    await renderApp('/databases/shop?tab=clone', { user: 'ops' })
    const off = await screen.findByTestId('clone-off')
    expect(within(off).queryByRole('button')).toBeNull()
    expect(within(off).getByTestId('clone-settings-role')).toHaveTextContent(/kingres_admin/)
  })
})

describe('mirroring has a checklist', () => {
  it('lists what a mirror needs, with the first step to do marked', async () => {
    getState().settings.cdc = { ...getState().settings.cdc!, enabled: false }
    await renderApp('/mirrors')
    const list = within(await screen.findByTestId('prereq-checklist'))
    expect(list.getByTestId('check-turn-on')).toBeInTheDocument()
    expect(list.getByTestId('check-source')).toBeInTheDocument()
    expect(list.getByTestId('mirrors-turn-on')).toBeInTheDocument()
  })
})

describe('a refusal shows the step and retries when it was taken', () => {
  const refusal = (code: string) =>
    new ApiError({ type: 'about:blank', title: 'Refused', status: 409, code } as never)

  it('turns mirroring on from the refusal and asks the page to retry', async () => {
    getState().settings.cdc = { ...getState().settings.cdc!, enabled: false }
    const user = userEvent.setup()
    const { emitted } = (await renderComponent(ProblemNotice, {
      error: refusal('cdc_disabled'),
    })) as unknown as { emitted: () => Record<string, unknown[]> }
    await user.click(await screen.findByTestId('remedy-fix'))
    const dialog = within(await screen.findByRole('dialog', { name: /turn on mirroring/i }))
    expect(dialog.getByText(/only the switch/i)).toBeInTheDocument()
    await user.click(dialog.getByRole('button', { name: /^turn on mirroring$/i }))
    await waitFor(() => expect(getState().settings.cdc!.enabled).toBe(true))
    await waitFor(() => expect(emitted().retry).toBeTruthy())
  })

  it('opens the switch-on dialog of backup over the page', async () => {
    const user = userEvent.setup()
    await renderComponent(ProblemNotice, { error: refusal('backup_disabled') })
    await user.click(await screen.findByTestId('remedy-fix'))
    expect(await screen.findByRole('dialog', { name: /backup/i })).toBeInTheDocument()
  })

  it('makes the person choose the part of clone and snapshots when the refusal does not name it', async () => {
    const user = userEvent.setup()
    await renderComponent(ProblemNotice, { error: refusal('clone_snapshot_disabled') })
    await user.click(await screen.findByTestId('remedy-fix'))
    const dialog = within(await screen.findByRole('dialog', { name: /clone and snapshots/i }))
    expect(dialog.getByTestId('remedy-fix-choose')).toBeInTheDocument()
    await user.click(dialog.getByRole('radio', { name: /snapshots of a table/i }))
    expect(dialog.queryByTestId('remedy-fix-choose')).toBeNull()
    expect(dialog.getByTestId('remedy-fix-changes')).toHaveTextContent(/snapshots of a table/i)
  })
})
