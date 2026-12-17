// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The shared credential store (contract 0.43.0; ADR 0067): the page shows state and nothing else. T15 of the design, console part: no field
// takes a secret, no text shows one, and nothing of the page is in the URL or the browser storage.
import { describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import {
  PROTECTION_TEXT,
  describeStoredSecretKind,
  describeStoredSecretState,
} from '@/lib/stored-secrets'
import { operations } from '@/api/operations.generated'
import { getState } from '@/mocks/http'
import { storedSecrets } from '@/mocks/storedsecrets'
import { renderApp, settled } from './helpers'

function seed(): void {
  storedSecrets(getState()).push(
    {
      secretId: 's-1f2e3d',
      kind: 'backup.s3',
      audience: 'all',
      owner: { kind: 'backupRepository', id: 'main' },
      activeGeneration: 2,
      stagedGeneration: 3,
      version: 'ab'.repeat(16),
      updatedAt: '2026-12-06T08:00:00Z',
      updatedBy: 'alice',
      servers: [
        { serverId: 'a', state: 'ok', activeGeneration: 2, stagedGeneration: 3 },
        { serverId: 'b', state: 'bindingMismatch', activeGeneration: 2, stagedGeneration: 0 },
      ],
      pendingReminders: ['c'],
    },
    {
      secretId: 's-9a8b7c',
      kind: 'transfer.connection',
      audience: 'mapgroup',
      owner: { kind: 'transferConnection', id: 'src' },
      activeGeneration: 1,
      stagedGeneration: 0,
      version: 'cd'.repeat(16),
      updatedAt: '2026-12-06T08:30:00Z',
      updatedBy: 'bob',
      servers: [{ serverId: 'a', state: 'ok', activeGeneration: 1, stagedGeneration: 0 }],
    },
  )
}

async function openPage() {
  const user = userEvent.setup()
  await renderApp('/security')
  await user.click(await screen.findByRole('tab', { name: 'Stored secrets' }))
  return { user, page: within(await screen.findByTestId('stored-secrets')) }
}

describe('the words', () => {
  it('say what protects a secret and what does not, without softening it (decision Q5)', () => {
    expect(PROTECTION_TEXT).toMatch(/same disk/)
    expect(PROTECTION_TEXT).toMatch(/superuser/)
    expect(PROTECTION_TEXT).toMatch(/pg_read_server_files/)
    expect(PROTECTION_TEXT).toMatch(/root can read everything/)
    expect(PROTECTION_TEXT).toMatch(/secrets-key-file/)
    expect(PROTECTION_TEXT).toMatch(/server that is removed/)
    expect(describeStoredSecretState('bindingMismatch')).toMatch(/binding/)
    expect(describeStoredSecretKind('transfer.role')).toMatch(/Replication password/)
  })

  it('give the five operations the roles of the design', () => {
    expect(operations.listSecrets.role).toBe('kingres_ops')
    expect(operations.getSecret.role).toBe('kingres_ops')
    for (const id of ['discardStagedSecret', 'confirmSecretRotated', 'rekeyServerStore'] as const)
      expect(operations[id].role, id).toBe('kingres_admin')
  })
})

describe('the page of the stored secrets', () => {
  it('lists the state, has no field that takes a secret and never shows one', async () => {
    seed()
    const { page } = await openPage()
    expect(await page.findByTestId('stored-secret-s-1f2e3d')).toBeInTheDocument()
    expect(page.getByTestId('stored-secrets-protection')).toHaveTextContent(/same disk/)
    const row = within(page.getByTestId('stored-secret-s-1f2e3d'))
    expect(row.getByText(/Object-store access key/)).toBeInTheDocument()
    expect(row.getByText(/does not carry the binding/)).toBeInTheDocument()
    // no input of any kind, no password field, no textarea: the page has nothing to type a secret into
    const root = screen.getByTestId('stored-secrets')
    expect(root.querySelectorAll('input, textarea, select')).toHaveLength(0)
    expect(root.querySelectorAll('input[type="password"]')).toHaveLength(0)
    await settled()
    expect(window.location.href).not.toMatch(/secret|version|abab/)
    expect(JSON.stringify({ ...localStorage, ...sessionStorage })).not.toMatch(/abab|cdcd|s-1f2e3d/)
  })

  it('discards a staged generation and clears a rotation reminder', async () => {
    seed()
    const { user, page } = await openPage()
    const row = within(await page.findByTestId('stored-secret-s-1f2e3d'))
    await user.click(row.getByRole('button', { name: /Discard the staged generation/ }))
    await user.click(
      within(await screen.findByRole('dialog')).getByRole('button', { name: /^discard$/i }),
    )
    await waitFor(() => expect(storedSecrets(getState())[0]?.stagedGeneration).toBe(0))
    await waitFor(() =>
      expect(
        within(screen.getByTestId('stored-secret-s-1f2e3d')).queryByRole('button', {
          name: /Discard the staged generation/,
        }),
      ).toBeNull(),
    )
    await user.click(row.getByRole('button', { name: /changed at the external system/ }))
    await waitFor(() => expect(storedSecrets(getState())[0]?.pendingReminders).toEqual([]))
    // the second secret has nothing to discard and no reminder
    const other = within(page.getByTestId('stored-secret-s-9a8b7c'))
    expect(other.queryByRole('button')).toBeNull()
  })

  it('says so when nothing is stored', async () => {
    const { page } = await openPage()
    expect(await page.findByText('No secret is stored.')).toBeInTheDocument()
  })
})
