// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The console fixes of 0.5.1 (the walkthrough of 0.5.0): the repositories tab that reads the last probe as the contract says, the mirror
// servers card on a server without the -cdc package, the add-server dialog without a server group, the databases that a person may pick, the
// group choice of a restore and the rounded rates of its estimate.
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { applySwitches } from '@/mocks/switches'
import { getState } from '@/mocks/http'
import { mockServer } from '@/mocks/server'
import { cdcSwitches } from '@/mocks/cdc-data'
import { seedMirror } from '@/mocks/cdc'
import { isInternalDatabase } from '@/lib/databaseNames'
import { openRowMenu, renderApp } from './helpers'

const sw = (q: string) => applySwitches(new URLSearchParams(q), getState())

beforeEach(() => {
  sw('')
  cdcSwitches.packageMissing = false
})

describe('the databases that the product made for itself', () => {
  it('are recognised by their prefix and nothing else is', () => {
    for (const n of [
      'kingres_transfer_1_646272e7',
      'kingres_clone_3',
      'kingres_snap_x',
      'kingres_import_9',
    ])
      expect(isInternalDatabase(n)).toBe(true)
    for (const n of ['shop', 'postgres', 'my_kingres_transfer_1', 'kingres_system'])
      expect(isInternalDatabase(n)).toBe(false)
  })

  it('the Workbench does not offer the private copy of an incoming transfer', async () => {
    const s = getState()
    s.databases.push({
      ...s.databases[0]!,
      info: { ...s.databases[0]!.info, name: 'kingres_transfer_1_646272e7' },
    })
    await renderApp('/workbench')
    const select = await screen.findByLabelText('Database')
    await waitFor(() => expect(within(select).queryAllByRole('option').length).toBeGreaterThan(0))
    expect(within(select).queryByRole('option', { name: /kingres_transfer_/ })).toBeNull()
  })
})

describe('the servers card of the mirrors page', () => {
  it('says calmly which sources need the package when the server answers 503 runner_unavailable', async () => {
    seedMirror(getState())
    mockServer.use(
      http.get('*/api/v1/cdc/servers', () =>
        HttpResponse.json(
          {
            type: 'about:blank',
            title: 'The runner is not available',
            status: 503,
            code: 'runner_unavailable',
            detail: 'The runner of mirrors is not built into this server yet.',
          },
          { status: 503, headers: { 'Content-Type': 'application/problem+json' } },
        ),
      ),
    )
    await renderApp('/mirrors')
    const note = await screen.findByTestId('cdc-no-package')
    expect(note).toHaveTextContent(/MySQL, MariaDB, SQL Server, Oracle and DB2/)
    expect(note).toHaveTextContent(/PostgreSQL source do not need it/)
    expect(within(screen.getByTestId('cdc-servers')).queryByRole('alert')).toBeNull()
  })
})

describe('the add-server dialog', () => {
  it('offers no server group (the server refuses one) and says where to set it', async () => {
    const user = userEvent.setup()
    await renderApp('/servers')
    await user.click(await screen.findByRole('button', { name: /add server/i }))
    const dialog = within(await screen.findByRole('dialog', { name: /add server/i }))
    expect(dialog.queryByLabelText(/server group/i)).toBeNull()
    expect(dialog.getByTestId('add-group-note')).toHaveTextContent(/on the page of the server/)
  })
})

const repoPage = (lastProbe: unknown) =>
  http.get('*/api/v1/backup/repositories', () =>
    HttpResponse.json({
      items: [
        {
          id: 7,
          name: 'probed',
          kind: 'directory',
          directory: '/var/lib/kingres/repositories/x',
          state: 'unreachable',
          encryption: 'none',
          lastProbeAt: '2026-12-01T10:00:00Z',
          lastProbe,
        },
      ],
      nextCursor: null,
    }),
  )

describe('the repositories tab', () => {
  it('lists a repository and shows the failed step of its last probe, a list of servers as the contract says', async () => {
    sw('backup=on')
    mockServer.use(
      repoPage([
        {
          serverId: 's1',
          ok: false,
          steps: [{ name: 'write marker', ok: false, millis: 3, error: 'disk full' }],
        },
      ]),
    )
    await renderApp('/backup?tab=repositories')
    const row = await screen.findByTestId('repository-7')
    expect(within(row).getByTestId('probe-failure')).toHaveTextContent(
      's1: write marker: disk full',
    )
  })

  it('does not fail on a last probe that is the whole document of an older answer', async () => {
    sw('backup=on')
    mockServer.use(repoPage({ at: 'x', ok: false, servers: [] }))
    await renderApp('/backup?tab=repositories')
    const row = await screen.findByTestId('repository-7')
    expect(within(row).queryByTestId('probe-failure')).toBeNull()
  })
})

describe('the restore form', () => {
  it('offers the groups of the cluster as a choice for a table when there are several', async () => {
    sw('backup=on')
    const user = userEvent.setup()
    await renderApp('/backup?tab=restore')
    await screen.findByTestId('restore-group')
    await waitFor(() => expect(screen.getByTestId('restore-group').tagName).toBe('SELECT'), {
      timeout: 8000,
    })
    const picker = screen.getByTestId('restore-group')
    const options = within(picker).getAllByRole('option')
    expect(options[0]).toHaveTextContent('Choose a group')
    expect(options.length).toBeGreaterThan(2)
    expect(screen.getByTestId('restore-group-hint')).toHaveTextContent(/distributed table/)
    await user.selectOptions(picker, options[1]!)
    expect((picker as HTMLSelectElement).value).not.toBe('')
  })

  it('keeps a typed group for an instance that lost every copy', async () => {
    sw('backup=on')
    const user = userEvent.setup()
    await renderApp('/backup?tab=restore')
    await user.selectOptions(await screen.findByTestId('restore-kind'), 'instance')
    expect((await screen.findByTestId('restore-group')).tagName).toBe('INPUT')
  })
})

describe('the fail-over dialog', () => {
  it('shows the recommended standby as chosen at once, not a blank select', async () => {
    const user = userEvent.setup()
    await renderApp('/servers')
    const row = await screen.findByTestId('server-row-10.0.0.11')
    await openRowMenu(user, row)
    await user.click(await screen.findByRole('menuitem', { name: /fail ?over/i }))
    const dialog = within(await screen.findByRole('dialog', { name: /fail over server/i }))
    const select = (
      await dialog.findAllByLabelText(/standby to promote in/i)
    )[0] as HTMLSelectElement
    expect(select.value).toBe('')
    expect(select.selectedIndex).toBe(0)
    expect(select.options[0]!.textContent).toMatch(/most WAL/)
  })
})
