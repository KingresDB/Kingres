// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The plan of a clone (contract 0.50.0, phase 23, design 16 and 20) against the mock API, the Clone tab of a database and the section
// "Clone and snapshots" of the Settings page: off by default, a plan that names every server, the refusals of the server in their own
// words, the limit of one plan per database in ten seconds, a partial save of the settings.
import { describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { endpoints } from '@/api/endpoints'
import { getState } from '@/mocks/http'
import { cloneSnapshotOf } from '@/mocks/clonesnap'
import { ApiError, describeProblem } from '@/api/problem'
import { renderApp } from './helpers'

const enable = async () => endpoints.updateCloneSnapshotSettings({ clone: { enabled: true } })

describe('getDatabaseClonePlan on the mock API', () => {
  it('is refused while the part is off, and no plan is made', async () => {
    await renderApp('/dashboard')
    await expect(endpoints.getDatabaseClonePlan('shop')).rejects.toMatchObject({
      code: 'clone_snapshot_disabled',
    })
    expect(getState().clonePlanAt).toBeUndefined()
  })

  it('names every server and has no refusal for a small database', async () => {
    await renderApp('/dashboard')
    await enable()
    const plan = await endpoints.getDatabaseClonePlan('shop')
    expect(plan.mode).toBe('data')
    expect(plan.source).toBe('shop')
    expect(plan.servers.map((s) => s.serverId)).toEqual(getState().servers.map((s) => s.id))
    expect(plan.refusals).toEqual([])
    expect(plan.closure.willClose).toBe(true)
    const size =
      getState().databases.find((d) => d.info.name === 'shop')!.info.stats.sizeBytes ||
      720 * 1024 ** 2
    expect(plan.servers[0]?.instances[0]?.strategy).toBe(
      size <= 2 * 1024 ** 3 ? 'walLog' : 'fileCopy',
    )
  })

  it('refuses a plan that leaves too little free space, and names the server', async () => {
    await renderApp('/dashboard')
    await enable()
    getState().databases.find((d) => d.info.name === 'shop')!.info.stats.sizeBytes = 700 * 1024 ** 3
    const plan = await endpoints.getDatabaseClonePlan('shop')
    expect(plan.refusals.some((r) => r.code === 'insufficient_disk')).toBe(true)
    expect(plan.refusals[0]?.serverId).toBe(getState().servers[0]?.id)
  })

  it('refuses a structure-only clone of a source over the limit, and the settings that require shared blocks', async () => {
    await renderApp('/dashboard')
    await endpoints.updateCloneSnapshotSettings({
      clone: { enabled: true, templateMaxBytes: 0, requireSharedBlocks: true },
    })
    const plan = await endpoints.getDatabaseClonePlan('shop', { mode: 'structure' })
    const codes = plan.refusals.map((r) => r.code)
    expect(codes).toContain('unprocessable')
    expect(codes).toContain('shared_blocks_required')
  })

  it('limits the plan of one database to one in ten seconds, with Retry-After', async () => {
    await renderApp('/dashboard')
    await enable()
    await endpoints.getDatabaseClonePlan('shop')
    const second = await endpoints.getDatabaseClonePlan('shop').catch((e: unknown) => e)
    expect(second).toMatchObject({ code: 'rate_limited', retryAfterSeconds: 10 })
    // Another database is not limited.
    const other = getState().databases.find((d) => d.info.name !== 'shop')
    if (other) await endpoints.getDatabaseClonePlan(other.info.name)
  })

  it('answers 404 for a database that is not there and for a snapshot that does not exist', async () => {
    await renderApp('/dashboard')
    await enable()
    await expect(endpoints.getDatabaseClonePlan('nothere')).rejects.toMatchObject({
      code: 'not_found',
    })
    await expect(endpoints.getDatabaseClonePlan('shop', { from: 'snap-1' })).rejects.toMatchObject({
      code: 'not_found',
    })
  })

  it('every new code of the phase has words of its own', () => {
    for (const code of [
      'clone_snapshot_disabled',
      'source_busy',
      'closure_deadline',
      'standby_replay_too_long',
      'tablespace_in_use',
      'restore_count_mismatch',
      'server_unreachable',
    ]) {
      const v = describeProblem(
        new ApiError({ type: 'about:blank', title: 't', status: 409, code } as never),
      )
      expect(v.heading, code).not.toMatch(/something went wrong|unexpected/i)
    }
  })
})

describe('the Clone tab of a database', () => {
  it('says that the part is off and asks nothing of the servers', async () => {
    await renderApp('/databases/shop?tab=clone')
    expect(await screen.findByTestId('clone-off')).toHaveTextContent(/turned off/i)
    expect(screen.queryByTestId('clone-plan-button')).toBeNull()
    expect(getState().clonePlanAt).toBeUndefined()
  })

  it('makes the plan only when asked, shows it by server, and says plainly when a second plan is too soon', async () => {
    const user = userEvent.setup()
    await renderApp('/dashboard')
    await enable()
    await renderApp('/databases/shop?tab=clone')
    const button = await screen.findByTestId('clone-plan-button')
    expect(getState().clonePlanAt).toBeUndefined()
    await user.click(button)
    const table = await screen.findByTestId('clone-servers')
    expect(within(table).getAllByRole('row')).toHaveLength(getState().servers.length + 1)
    expect(screen.getByTestId('clone-plan-verdict')).toHaveTextContent(/closed for about/i)
    await user.click(screen.getByTestId('clone-plan-button'))
    await waitFor(() => expect(document.querySelector('[data-code="rate_limited"]')).not.toBeNull())
  })
})

describe('the section "Clone and snapshots" of the Settings page', () => {
  it('shows the three parts off, saves only what changed, and says that it applies to the next operation', async () => {
    const user = userEvent.setup()
    await renderApp('/settings')
    const form = await screen.findByTestId('clone-snapshot-settings')
    await within(form).findByTestId('cs-clone-enabled')
    expect(within(form).getByTestId('cs-clone-enabled')).not.toBeChecked()
    expect(within(form).getByText(/a snapshot is not a backup/i)).toBeInTheDocument()
    await user.click(within(form).getByTestId('cs-clone-enabled'))
    const quiet = within(form).getByTestId('cs-clone-quietSeconds')
    await user.clear(quiet)
    await user.type(quiet, '90')
    await user.click(
      within(form).getByRole('button', { name: /save clone and snapshot settings/i }),
    )
    expect(await screen.findByTestId('clone-snapshot-saved')).toHaveTextContent(/next operation/i)
    const s = cloneSnapshotOf(getState())
    expect(s.clone.enabled).toBe(true)
    expect(s.clone.quietSeconds).toBe(90)
    expect(s.clone.maxClosedSeconds).toBe(1800)
    expect(s.databaseSnapshots.enabled).toBe(false)
  })

  it('names a refused field next to it and stores nothing', async () => {
    const user = userEvent.setup()
    await renderApp('/settings')
    const form = await screen.findByTestId('clone-snapshot-settings')
    await within(form).findByTestId('cs-clone-enabled')
    const quiet = within(form).getByTestId('cs-clone-quietSeconds')
    await user.clear(quiet)
    await user.type(quiet, '1')
    await user.click(
      within(form).getByRole('button', { name: /save clone and snapshot settings/i }),
    )
    await waitFor(() => expect(quiet).toHaveAttribute('aria-invalid', 'true'))
    expect(within(form).getAllByText(/must be 5 to 600/i).length).toBeGreaterThan(0)
    expect(cloneSnapshotOf(getState()).clone.quietSeconds).toBe(60)
  })

  it('says that nothing was saved when nothing changed', async () => {
    const user = userEvent.setup()
    await renderApp('/settings')
    const form = await screen.findByTestId('clone-snapshot-settings')
    await within(form).findByTestId('cs-clone-enabled')
    await user.click(
      within(form).getByRole('button', { name: /save clone and snapshot settings/i }),
    )
    expect(await within(form).findByText(/nothing was changed/i)).toBeInTheDocument()
  })
})
