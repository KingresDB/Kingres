// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The operations that the console did not call before the review of 0.5 (branch kingres-19-0.5-mcp): the restore of the preferred primaries and the
// upload of the files of a release on the Upgrade page, the acknowledgement of a changed driver and the resume after a restore of a mirror, the
// setting of the sequences and the new password of an outgoing transfer, and the lineages of the backups.
import { describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { getState } from '@/mocks/http'
import { upgradeOf } from '@/mocks/upgrade'
import { cdcOf, seedMirror } from '@/mocks/cdc'
import { setBackupOn } from '@/mocks/backup'
import { mockServer } from '@/mocks/server'
import { orderReleaseFiles, releaseFileNameOk, releaseFileRank } from '@/lib/upgrade-upload'
import { putAPrimaryAwayFromHome, renderApp } from './helpers'

const posted: string[] = []
mockServer.events.on('request:start', ({ request }) => {
  if (request.method === 'POST') posted.push(new URL(request.url).pathname)
})

describe('the order of the files of a release', () => {
  it('puts the sums first, their notes next, and keeps the order of the others', () => {
    const names = [
      'kingres-upgrade-0.5.2.json',
      'kingres_0.5.2_amd64.deb',
      'kingres-SHA256SUMS-deb.note',
      'kingres-SHA256SUMS-deb',
      'kingres-SHA256SUMS',
    ]
    expect(orderReleaseFiles(names.map((name) => ({ name }))).map((f) => f.name)).toEqual([
      'kingres-SHA256SUMS-deb',
      'kingres-SHA256SUMS',
      'kingres-SHA256SUMS-deb.note',
      'kingres-upgrade-0.5.2.json',
      'kingres_0.5.2_amd64.deb',
    ])
    expect(releaseFileRank('kingres-SHA256SUMS.note')).toBe(1)
    expect(releaseFileNameOk('kingres_0.5.2_amd64.deb')).toBe(true)
    expect(releaseFileNameOk('../etc/passwd')).toBe(false)
    expect(releaseFileNameOk('a b.deb')).toBe(false)
  })
})

describe('the Upgrade page', () => {
  it('restores the preferred primaries while the state is mixed', async () => {
    const u = upgradeOf(getState())
    u.state = 'mixed'
    u.target = '0.3.0'
    putAPrimaryAwayFromHome()
    const user = userEvent.setup()
    await renderApp('/settings/upgrade')
    const banner = await screen.findByTestId('upgrade-mixed')
    await user.click(within(banner).getByTestId('upgrade-restore-primaries'))
    const dialog = within(await screen.findByRole('dialog'))
    expect(dialog.getByText(/go back to their preferred servers/i)).toBeInTheDocument()
    await user.click(dialog.getByRole('button', { name: /^restore$/i }))
    await waitFor(() => expect(posted).toContain('/api/v1/upgrade/state/restore-primaries'))
  })

  it('uploads the files of a release, the signed sums first', async () => {
    const user = userEvent.setup()
    await renderApp('/settings/upgrade')
    const card = within(await screen.findByTestId('upgrade-upload'))
    const send = card.getByTestId('upgrade-upload-send')
    expect(send).toHaveAttribute('aria-disabled', 'true')
    const files = [
      new File(['{}'], 'kingres-upgrade-0.3.0.json', { type: 'application/json' }),
      new File(['note'], 'kingres-SHA256SUMS-deb.note'),
      new File(['sums'], 'kingres-SHA256SUMS-deb'),
    ]
    await user.upload(card.getByTestId('upgrade-upload-files'), files)
    const list = card.getByTestId('upgrade-upload-list')
    expect(within(list).getAllByRole('listitem')[0]).toHaveTextContent('kingres-SHA256SUMS-deb')
    await waitFor(() => expect(send).not.toHaveAttribute('aria-disabled'))
    await user.click(send)
    expect(await card.findByTestId('upgrade-upload-done')).toBeInTheDocument()
    expect(upgradeOf(getState()).uploads.map((x) => x.fileName)).toEqual([
      'kingres-SHA256SUMS-deb',
      'kingres-SHA256SUMS-deb.note',
      'kingres-upgrade-0.3.0.json',
    ])
    expect(upgradeOf(getState()).uploads.every((x) => x.state === 'complete')).toBe(true)
  })

  it('refuses to send a file whose name is not a release file name', async () => {
    const user = userEvent.setup()
    await renderApp('/settings/upgrade')
    const card = within(await screen.findByTestId('upgrade-upload'))
    await user.upload(card.getByTestId('upgrade-upload-files'), [
      new File(['x'], 'kingres-SHA256SUMS-deb'),
      new File(['x'], 'my release.deb'),
    ])
    expect(card.getByTestId('upgrade-upload-badname')).toHaveTextContent('my release.deb')
    expect(card.getByTestId('upgrade-upload-send')).toHaveAttribute('aria-disabled', 'true')
  })
})

describe('a mirror of a source that is not PostgreSQL', () => {
  it('acknowledges the driver the servers have, and goes on after a restore', async () => {
    const { mirrorId } = seedMirror(getState(), { kind: 'mysql', state: 'broken' })
    const rec = cdcOf(getState()).mirrors.find((x) => x.m.mirrorId === mirrorId)!
    rec.m.stateDetail = 'restore_epoch_changed'
    const user = userEvent.setup()
    await renderApp(`/mirrors/${mirrorId}`)
    const panel = within(await screen.findByTestId('mirror-recovery'))
    expect(panel.getByTestId('mirror-restored')).toHaveTextContent('restore_epoch_changed')
    const digest = 'c'.repeat(64)
    await user.click(await panel.findByTestId(`mirror-driver-confirm-${digest}`))
    const dialog = within(await screen.findByRole('dialog'))
    await user.click(dialog.getByTestId('mirror-driver-confirm-ok'))
    await waitFor(() => expect(posted).toContain(`/api/v1/cdc/mirrors/${mirrorId}/drivers/confirm`))
    expect(await panel.findByText('acknowledged')).toBeInTheDocument()
    const resume = panel.getByTestId('mirror-resume-after-restore')
    expect(resume).not.toHaveAttribute('aria-disabled')
    await user.click(resume)
    const d2 = within(await screen.findByRole('dialog'))
    await user.click(d2.getByRole('button', { name: /^go on$/i }))
    await waitFor(() =>
      expect(posted).toContain(`/api/v1/cdc/mirrors/${mirrorId}/resume-after-restore`),
    )
  })

  it('offers the resume after a restore only to a mirror that a restore stopped', async () => {
    const { mirrorId } = seedMirror(getState(), { kind: 'mysql' })
    await renderApp(`/mirrors/${mirrorId}`)
    const panel = within(await screen.findByTestId('mirror-recovery'))
    expect(panel.getByTestId('mirror-resume-after-restore')).toHaveAttribute(
      'aria-disabled',
      'true',
    )
  })

  it('is not shown for a PostgreSQL mirror (it copies the tables again instead)', async () => {
    const { mirrorId } = seedMirror(getState())
    await renderApp(`/mirrors/${mirrorId}`)
    await screen.findByTestId('mirror-actions')
    expect(screen.queryByTestId('mirror-recovery')).not.toBeInTheDocument()
  })
})

describe('an outgoing transfer', () => {
  function seed(state: 'streaming' | 'preparing') {
    const s = getState()
    s.settings.liveTransfer!.enabled = true
    const now = '2026-12-03T09:00:00Z'
    s.liveTransfers.push({
      transferId: 1,
      direction: 'out',
      mode: 'push',
      databaseName: 'shop',
      connectionId: 4,
      state,
      stateDetail: null,
      createdBy: 'alice',
      createdAt: now,
      updatedAt: now,
      expiresAt: null,
    })
    s.nextLiveTransfer = 2
  }

  it('sets the sequences on the target and shows the outcome of each', async () => {
    seed('streaming')
    const user = userEvent.setup()
    await renderApp('/settings')
    await user.click(await screen.findByTestId('ot-sequences-1'))
    const dialog = within(await screen.findByRole('dialog'))
    expect(dialog.getByText(/after the application is stopped/i)).toBeInTheDocument()
    await user.click(dialog.getByRole('button', { name: /set the sequences/i }))
    const ok = await screen.findByTestId('ot-sequences-ok')
    expect(ok).toHaveTextContent(/can be switched/i)
    const table = within(screen.getByTestId('ot-sequences-result'))
    expect(table.getByText('public.orders_id_seq')).toBeInTheDocument()
    expect(table.getByText('2201')).toBeInTheDocument()
  })

  it('rotates the password of the transfer and never shows it', async () => {
    seed('streaming')
    const user = userEvent.setup()
    await renderApp('/settings')
    await user.click(await screen.findByTestId('ot-rotate-1'))
    const dialog = within(await screen.findByRole('dialog'))
    await user.click(dialog.getByRole('button', { name: /^rotate$/i }))
    expect(await screen.findByTestId('ot-rotated')).toHaveTextContent(/new replication role/i)
    expect(posted).toContain('/api/v1/live-transfers/1/secret-rotations')
  })

  it('offers neither while the transfer does not stream', async () => {
    seed('preparing')
    await renderApp('/settings')
    expect(await screen.findByTestId('ot-sequences-1')).toHaveAttribute('aria-disabled', 'true')
    expect(screen.getByTestId('ot-rotate-1')).toHaveAttribute('aria-disabled', 'true')
  })
})

describe('the backups tab', () => {
  it('lists the lineages', async () => {
    setBackupOn(true)
    await renderApp('/backup?tab=backups')
    const lineages = within(await screen.findByTestId('backup-lineages'))
    expect(await lineages.findByTestId('lineage-1')).toHaveTextContent('archiving')
  })
})
