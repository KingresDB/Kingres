// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// 0.5.1, the second console walkthrough of 0.5.0 (agent fix051qb): each defect found with a real browser, with its test.
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { ApiError, describeProblem } from '@/api/problem'
import { formatMovedBytes } from '@/lib/format'
import { plainDirectoryError } from '@/lib/repository-errors'
import { backupMockState } from '@/mocks/backup'
import { cdcOf, seedMirror } from '@/mocks/cdc'
import { getState } from '@/mocks/http'
import { applySwitches } from '@/mocks/switches'
import { renderApp } from './helpers'

const sw = (q: string) => applySwitches(new URLSearchParams(q), getState())
const src = (p: string) => readFileSync(join(__dirname, '..', 'src', p), 'utf8')

beforeEach(() => sw(''))

describe('the extensions tab of a database without sharding (Q17)', () => {
  it('says the reason that every row shares once, above the table, and not under every switch', async () => {
    sw('extensions=old')
    await renderApp('/databases/shop?tab=extensions')
    const common = await screen.findByTestId('common-reason')
    expect(common).toHaveTextContent(/sharding is off in this database/i)
    const rows = within(await screen.findByTestId('extension-table'))
    for (const r of rows.queryAllByTestId('switch-reason'))
      expect(r).not.toHaveTextContent(/sharding is off in this database/i)
    // the switches stay described by the shared reason
    expect(
      rows.getAllByRole('switch').some((s) => s.getAttribute('aria-describedby') === common.id),
    ).toBe(true)
  })
})

describe('Take a backup defaults to a full backup while none exists', () => {
  it('offers Full when the list has no full backup and Incremental when it has one', async () => {
    sw('backup=on')
    const user = userEvent.setup()
    backupMockState().backups.forEach((b) => (b.kind = 'incremental'))
    await renderApp('/backup?tab=backups')
    await user.click(await screen.findByTestId('run-backup'))
    expect(await within(await screen.findByRole('dialog')).findByLabelText('Kind')).toHaveValue(
      'full',
    )
  })

  it('keeps Incremental once a full backup exists', async () => {
    sw('backup=on')
    const user = userEvent.setup()
    backupMockState().backups[0]!.kind = 'full'
    await renderApp('/backup?tab=backups')
    await user.click(await screen.findByTestId('run-backup'))
    expect(await within(await screen.findByRole('dialog')).findByLabelText('Kind')).toHaveValue(
      'incremental',
    )
  })
})

describe('a repository whose directory is missing says it in words', () => {
  it('turns "lstat ...: no such file or directory" into a sentence with the path', () => {
    const text = plainDirectoryError(
      'the repository path: lstat /var/lib/kingres/backup-repo/nodir: no such file or directory',
    )
    expect(text).not.toMatch(/lstat/)
    expect(text).toMatch(/\/var\/lib\/kingres\/backup-repo\/nodir does not exist/)
    expect(plainDirectoryError('lstat /x: permission denied')).toMatch(/cannot be read/)
    expect(plainDirectoryError('lstat /x: not a directory')).toMatch(/is not a directory/)
    expect(plainDirectoryError('something else')).toBe('something else')
  })
})

describe('the data moved by a rebalance whose size is not known', () => {
  it('does not say 0 B when moves were done', () => {
    expect(formatMovedBytes(0, 12)).toBe('size not known')
    expect(formatMovedBytes(0, 0)).toBe('0 B')
    expect(formatMovedBytes(536870912, 12)).toBe('512 MiB')
  })
})

describe('the reason of an unsupported operation is shown (live transfer push)', () => {
  it('puts the detail of the server under the general text', () => {
    const p = describeProblem(
      new ApiError({
        type: 'x',
        title: 'Unprocessable',
        status: 422,
        code: 'unsupported_operation',
        detail: 'The table public.customers is a plain table of a cluster with several groups.',
      }),
    )
    expect(p.heading).toBe('Not available on this server version yet')
    expect(JSON.stringify(p)).toMatch(/plain table of a cluster with several groups/)
  })
})

describe('words and flow of the transfer and mirror pages', () => {
  it('does not call the incoming direction "not built" in the connections text', () => {
    expect(src('components/livetransfer/TransferConnections.vue')).not.toMatch(/not built/i)
  })

  it('refuses a mirror target database that does not exist, in step 2 of the wizard', () => {
    const s = src('components/cdc/MirrorSetup.vue')
    expect(s).toMatch(/does not exist in this cluster/)
  })

  it('leaves the page of a mirror that was deleted', () => {
    const s = src('components/cdc/MirrorActions.vue')
    expect(s).toMatch(/@done="leaveDeleted"/)
    expect(s).toMatch(/router\.push\(\{ name: 'mirrors' \}\)/)
  })
})

describe('the mirror wizard asks for a target database that exists', () => {
  it('refuses a name that is not a database of the cluster', async () => {
    const user = userEvent.setup()
    const st = getState()
    st.settings.cdc!.enabled = true
    seedMirror(st, { kind: 'postgres', state: 'draft' })
    cdcOf(st).mirrors.length = 0
    await renderApp('/mirrors')
    await user.click(await screen.findByTestId('mirrors-setup'))
    const setup = within(await screen.findByTestId('mirror-setup'))
    await user.selectOptions(setup.getByTestId('ms-source-select'), '1')
    await user.click(setup.getByTestId('ms-test'))
    expect(await setup.findByTestId('ms-test-result')).toHaveTextContent(/test result: ok/i)
    await user.click(setup.getByTestId('ms-next-1'))
    await user.type(setup.getByTestId('ms-name'), 'm1')
    await user.type(setup.getByTestId('ms-target'), 'nowhere')
    await user.type(setup.getByTestId('ms-schema-0'), 'public')
    await user.type(setup.getByTestId('ms-table-0'), 'orders')
    await user.click(setup.getByTestId('ms-next-2'))
    expect(await setup.findByText(/database nowhere does not exist in this cluster/i)).toBeVisible()
  })
})

describe('the search button of the top bar (axe: label-content-name-mismatch)', () => {
  it('is named by its visible text, so the name holds the words that are on the button', async () => {
    await renderApp('/dashboard')
    const button = await screen.findByRole('button', { name: 'Search' })
    expect(button).toHaveAttribute('title', 'Search pages, databases and servers')
    expect(button).not.toHaveAttribute('aria-label')
  })
})
