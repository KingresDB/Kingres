// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Fixes of the review of pull request 94 (console): the lineages of the backups beyond the first page, the edit of a connection that logs in with a
// client certificate, the first tab of the Security page once the role is known, the restore of the preferred primaries, and the small ones.
import { describe, expect, it } from 'vitest'
import { screen, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { backupMockState, setBackupOn } from '@/mocks/backup'
import { renderApp } from './helpers'

describe('the lineages of the backups', () => {
  it('loads the lineages after the first 50 with Load more', async () => {
    setBackupOn(true)
    const m = backupMockState()
    for (let id = 3; id <= 62; id++)
      m.backups.push({ ...m.backups[0]!, id: 100 + id, lineageId: id, label: `L${id}` })
    const user = userEvent.setup()
    await renderApp('/backup?tab=backups')
    const lineages = within(await screen.findByTestId('backup-lineages'))
    expect(await lineages.findByTestId('lineage-1')).toBeInTheDocument()
    expect(lineages.queryByTestId('lineage-62')).toBeNull()
    await user.click(lineages.getByTestId('lineages-more'))
    expect(await lineages.findByTestId('lineage-62')).toBeInTheDocument()
    expect(lineages.queryByTestId('lineages-more')).toBeNull()
  })
})
