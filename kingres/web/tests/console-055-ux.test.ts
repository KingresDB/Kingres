// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Three console faults found on 0.5.4: the path above the Local logs page named "This server" twice, the Stored secrets page
// listed two servers for a transfer or a mirror secret without saying why (and showed the kind cdc-source raw), and the Shards
// page (and the Access tab) opened on a database that KingresDB made for its own work.
import { describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { getState } from '@/mocks/http'
import { storedSecrets } from '@/mocks/storedsecrets'
import { MAP_GROUP_AUDIENCE_TEXT, describeStoredSecretKind } from '@/lib/stored-secrets'
import { renderApp } from './helpers'

describe('the path above a page of This server', () => {
  it('names This server once on the Local logs page', async () => {
    await renderApp('/this-server/logs')
    await screen.findByRole('heading', { level: 1, name: 'Local logs' })
    const crumbs = screen.getByRole('navigation', { name: 'Breadcrumb' })
    const items = within(crumbs)
      .getAllByRole('listitem')
      .map((li) => li.textContent?.trim())
    expect(items).toEqual(['This server', 'Local logs'])
    expect(within(crumbs).getByRole('link', { name: 'This server' })).toHaveAttribute(
      'href',
      '/this-server',
    )
  })

  it('shows no path on the This server page itself', async () => {
    await renderApp('/this-server')
    await screen.findByRole('heading', { level: 1, name: 'This server' })
    expect(screen.queryByRole('navigation', { name: 'Breadcrumb' })).toBeNull()
  })
})

describe('the servers of a stored secret', () => {
  function seed(): void {
    const base = {
      activeGeneration: 1,
      stagedGeneration: 0,
      version: 'ab'.repeat(16),
      updatedAt: '2026-12-20T08:00:00Z',
      updatedBy: 'alice',
    }
    storedSecrets(getState()).push(
      {
        ...base,
        secretId: 's-backup',
        kind: 'backup.repokey',
        audience: 'all',
        owner: { kind: 'backupRepository', id: '1' },
        servers: ['kgs-1', 'kgs-2', 'kgs-3'].map((serverId) => ({
          serverId,
          state: 'ok',
          activeGeneration: 1,
          stagedGeneration: 0,
        })),
      },
      {
        ...base,
        secretId: 's-cdc',
        kind: 'cdc-source',
        audience: 'mapgroup',
        owner: { kind: 'cdcSource', id: '1' },
        servers: ['kgs-1', 'kgs-2'].map((serverId) => ({
          serverId,
          state: 'ok',
          activeGeneration: 1,
          stagedGeneration: 0,
        })),
      },
    )
  }

  it('says why a secret of a mirror is on the map group servers only, and names its kind', async () => {
    seed()
    const user = userEvent.setup()
    await renderApp('/security')
    await user.click(await screen.findByRole('tab', { name: 'Stored secrets' }))
    const cdc = await screen.findByTestId('stored-secret-s-cdc')
    expect(within(cdc).getByText('Login of the source of a mirror')).toBeInTheDocument()
    expect(within(cdc).getByTestId('stored-secret-audience-s-cdc')).toHaveTextContent(
      MAP_GROUP_AUDIENCE_TEXT,
    )
    const backup = screen.getByTestId('stored-secret-s-backup')
    expect(within(backup).queryByTestId('stored-secret-audience-s-backup')).toBeNull()
    expect(within(backup).getAllByRole('listitem')).toHaveLength(3)
    // Every cell of the row is a table cell: the buttons sit in a box inside the last cell, not in a cell that is a flex box.
    for (const td of cdc.querySelectorAll('td')) expect(td.classList.contains('row')).toBe(false)
  })

  it('has words for every kind of the store', () => {
    for (const k of [
      'ldap.bind',
      'backup.s3',
      'backup.repokey',
      'transfer.connection',
      'transfer.role',
      'cdc-source',
    ])
      expect(describeStoredSecretKind(k)).not.toBe(k)
  })
})

describe('a database that KingresDB made for its own work', () => {
  function addInternal(): string {
    const s = getState()
    const sharded = s.databases.find((d) => d.info.sharding.enabled)!
    const copy = structuredClone(sharded)
    copy.info.name = 'kingres_transfer_7'
    s.databases.unshift(copy)
    return sharded.info.name
  }

  it('is not where the Shards page opens, even when a server still lists it first', async () => {
    const user = addInternal()
    await renderApp('/shards')
    const select = (await screen.findByLabelText('Database')) as HTMLSelectElement
    await waitFor(() => expect(select.value).toBe(user))
    expect(within(select).queryByRole('option', { name: 'kingres_transfer_7' })).toBeNull()
  })

  it('is not offered on the Access tab of Security', async () => {
    addInternal()
    const u = userEvent.setup()
    await renderApp('/security')
    await u.click(await screen.findByRole('tab', { name: 'Access' }))
    const select = (await screen.findByLabelText('Database')) as HTMLSelectElement
    await waitFor(() => expect(select.value).not.toBe(''))
    expect(select.value).not.toBe('kingres_transfer_7')
    expect(
      within(select)
        .queryAllByRole('option')
        .map((o) => o.textContent?.trim()),
    ).not.toContain('kingres_transfer_7')
  })
})
