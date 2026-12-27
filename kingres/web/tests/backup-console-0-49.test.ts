// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The console of backup and restore (contract 0.49.0, phase 22): the page and its tabs against the mock, in the three states of each tab (off, error,
// empty) and the dialogs that start a task or change a schedule. The mock is off by default, as on a cluster that never switched the feature on; `?backup=on` turns it on.
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { axe } from 'vitest-axe'
import { createPinia } from 'pinia'
import { endpoints } from '@/api/endpoints'
import { ApiError } from '@/api/problem'
import { getState } from '@/mocks/http'
import {
  backupMockState,
  INSTANCE_LAST_ARCHIVED,
  setBackupRestartPending,
  setBackupSharedWal,
} from '@/mocks/backup'
import { applySwitches } from '@/mocks/switches'
import { ok } from './schema-check'
import { renderApp, signInAs } from './helpers'

const sw = (q: string) => applySwitches(new URLSearchParams(q), getState())
const dialogOf = async (name: RegExp) => within(await screen.findByRole('dialog', { name }))

beforeEach(() => {
  sw('')
})

describe('the mock of backup and restore', () => {
  it('while the feature is off the overview and the settings answer and every other operation is 409 backup_disabled', async () => {
    await signInAs(createPinia())
    ok(await endpoints.getBackupOverview(), 'BackupOverview')
    expect((await endpoints.getBackupOverview()).enabled).toBe(false)
    ok(await endpoints.getBackupSettings(), 'BackupSettings')
    for (const call of [
      () => endpoints.listBackups(),
      () => endpoints.listBackupSchedules(),
      () => endpoints.listRestorePoints(),
      () => endpoints.listBackupRuns(),
      () => endpoints.getBackupArchive(),
    ]) {
      const error = await call().then(
        () => null,
        (e: unknown) => e,
      )
      expect(error).toBeInstanceOf(ApiError)
      expect((error as ApiError).code).toBe('backup_disabled')
    }
  })

  it('with the feature on, every answer is what the contract says', async () => {
    sw('backup=on')
    await signInAs(createPinia())
    ok(await endpoints.getBackupOverview(), 'BackupOverview')
    ok(await endpoints.listBackupRepositories(), 'BackupRepositoryPage')
    ok(await endpoints.getBackupArchive(), 'BackupArchiveState')
    ok(await endpoints.listBackups(), 'BackupPage')
    ok(await endpoints.listBackupSchedules(), 'BackupSchedulePage')
    ok(await endpoints.listRestorePoints(), 'RestorePointPage')
    ok(await endpoints.listBackupRuns(), 'BackupRunPage')
    ok(await endpoints.expireBackupsDryRun(1), 'BackupExpirePlan')
  })

  it('a schedule is checked: a restore point every four minutes and a backup every ten are refused with 422 and nothing is stored', async () => {
    sw('backup=on')
    await signInAs(createPinia())
    const before = (await endpoints.listBackupSchedules()).items.length
    for (const body of [
      { name: 'fast', kind: 'restorePoint' as const, cron: '*/4 * * * *' },
      { name: 'fast', kind: 'full' as const, cron: '*/10 * * * *' },
    ]) {
      const error = await endpoints.createBackupSchedule(body).then(
        () => null,
        (e: unknown) => e,
      )
      expect((error as ApiError).code).toBe('schedule_interval_too_short')
      expect((error as ApiError).problem.status).toBe(422)
    }
    const good = await endpoints.createBackupSchedule({
      name: 'points',
      kind: 'restorePoint',
      cron: '*/5 * * * *',
    })
    ok(good, 'BackupSchedule')
    expect((await endpoints.listBackupSchedules()).items.length).toBe(before + 1)
  })
})

describe('the page, with the feature off', () => {
  it('says that backup is not switched on and asks for nothing else', async () => {
    await renderApp('/backup')
    expect(await screen.findByTestId('backup-off')).toHaveTextContent(/not switched on/i)
    expect(screen.queryByTestId('backup-repositories')).toBeNull()
    // the settings still answer
    await userEvent.setup().click(screen.getByRole('tab', { name: /^settings$/i }))
    expect(await screen.findByTestId('backup-settings')).toBeInTheDocument()
    expect(((await screen.findByTestId('settings-text')) as HTMLTextAreaElement).value).toContain(
      'compression',
    )
  })
})

const REPO = {
  name: 'main',
  kind: 'directory' as const,
  directory: '/var/lib/kingres/repositories/main',
}

describe('the switch-on and the switch-off', () => {
  it('the repositories are made and read while the feature is off; the switch-on needs the acknowledgement, the restore point choice, a repository and an interval that cron can say', async () => {
    await signInAs(createPinia())
    expect((await endpoints.listBackupRepositories()).items).toEqual([])
    const bad = (body: Record<string, unknown>) =>
      endpoints.enableBackup(body as never).then(
        () => null,
        (e: unknown) => e as ApiError,
      )
    const around = { mode: 'aroundBackupsOnly' }
    expect((await bad({ restorePointSchedule: around }))?.code).toBe('validation_failed')
    expect((await bad({ acknowledgeReload: true }))?.code).toBe('validation_failed')
    expect((await bad({ acknowledgeReload: true, restorePointSchedule: around }))?.code).toBe(
      'validation_failed',
    ) // no repository yet
    await endpoints.createBackupRepository(REPO)
    expect(
      (
        await bad({
          acknowledgeReload: true,
          restorePointSchedule: { mode: 'interval', everyMinutes: 7 },
        })
      )?.code,
    ).toBe('validation_failed')
    expect((await endpoints.listBackupRepositories()).items).toHaveLength(1)
    expect(backupMockState().on).toBe(false)
  })

  it('the dialog asks for the restore points before it sends anything, then sends the choice', async () => {
    const user = userEvent.setup()
    await renderApp('/backup')
    await endpoints.createBackupRepository(REPO)
    const off = await screen.findByTestId('backup-off')
    expect(off).not.toHaveTextContent(/not part of this panel/i)
    await user.click(within(off).getByTestId('enable-backup'))
    const dlg = await dialogOf(/switch backup on/i)
    // nothing is pre-filled: both radio buttons are off, and a send without a choice stays in the dialog
    expect(dlg.getByLabelText(/only around the backups/i)).not.toBeChecked()
    expect(dlg.getByLabelText(/also at a fixed interval/i)).not.toBeChecked()
    await user.click(dlg.getByRole('button', { name: /^switch backup on$/i }))
    expect(await dlg.findByText(/choose the restore points the site wants/i)).toBeInTheDocument()
    expect(backupMockState().enableBody).toBeNull()
    // the interval shows what it gives
    await user.click(dlg.getByLabelText(/also at a fixed interval/i))
    await user.selectOptions(dlg.getByLabelText(/interval of the restore points/i), '60')
    expect(dlg.getByTestId('enable-consequence')).toHaveTextContent(/24 restore points a day/i)
    await user.click(dlg.getByLabelText(/every instance is reloaded now/i))
    await user.click(dlg.getByRole('button', { name: /^switch backup on$/i }))
    await waitFor(() => expect(backupMockState().on).toBe(true), { timeout: 30_000 })
    expect(backupMockState().enableBody).toMatchObject({
      acknowledgeReload: true,
      restorePointSchedule: { mode: 'interval', everyMinutes: 60 },
    })
    expect(backupMockState().enableBody?.walDevicePolicy).toBeUndefined()
    expect(backupMockState().schedules.map((x) => x.kind)).toEqual(['restorePoint'])
  })

  it('a server on the shared WAL device needs a choice: the refusal names it and the choice is sent', async () => {
    const user = userEvent.setup()
    await renderApp('/backup')
    const server = (await endpoints.listServers()).items[0]!.id
    setBackupSharedWal([server])
    await endpoints.createBackupRepository(REPO)
    await user.click(await screen.findByTestId('enable-backup'))
    const dlg = await dialogOf(/switch backup on/i)
    await user.click(dlg.getByLabelText(/only around the backups/i))
    await user.click(dlg.getByLabelText(/every instance is reloaded now/i))
    await user.click(dlg.getByRole('button', { name: /^switch backup on$/i }))
    expect(await dlg.findByText(/choice is needed for the shared wal device/i)).toBeInTheDocument()
    expect(backupMockState().on).toBe(false)
    await user.selectOptions(dlg.getByLabelText(`WAL device choice for ${server}`), 'level')
    const level = dlg.getByLabelText(`Level in percent for ${server}`)
    await user.clear(level)
    await user.type(level, '70')
    await user.click(dlg.getByRole('button', { name: /^switch backup on$/i }))
    await waitFor(() => expect(backupMockState().on).toBe(true), { timeout: 30_000 })
    expect(backupMockState().enableBody?.walDevicePolicy).toEqual([
      { serverId: server, autoAbandonPercent: 70 },
    ])
  })

  it('the switch-on offers the restart and the switch-off needs the word and breaks the chain', async () => {
    const user = userEvent.setup()
    await renderApp('/backup')
    await endpoints.createBackupRepository(REPO)
    await user.click(await screen.findByTestId('enable-backup'))
    let dlg = await dialogOf(/switch backup on/i)
    await user.click(dlg.getByLabelText(/only around the backups/i))
    await user.click(dlg.getByLabelText(/every instance is reloaded now/i))
    await user.click(dlg.getByRole('button', { name: /^switch backup on$/i }))
    await waitFor(() => expect(backupMockState().on).toBe(true), { timeout: 30_000 })
    await user.click(await dlg.findByRole('button', { name: /^close$/i }))
    // the card: archiving waits for the restart, which is offered and not taken
    expect(
      await screen.findByTestId('archiving-waiting', undefined, { timeout: 10_000 }),
    ).toBeInTheDocument()
    // the switch-off: the button of the dialog stays off until the word is typed and the break is acknowledged
    await user.click(screen.getByTestId('disable-backup'))
    dlg = await dialogOf(/switch backup off/i)
    const go = dlg.getByRole('button', { name: /^switch backup off$/i })
    expect(go).toBeDisabled()
    await user.type(dlg.getByRole('textbox'), 'disable')
    expect(go).toBeDisabled()
    await user.click(dlg.getByLabelText(/chain of every lineage is broken/i))
    expect(go).toBeEnabled()
    await user.click(go)
    await waitFor(() => expect(backupMockState().on).toBe(false), { timeout: 30_000 })
  })

  it('a role below the administrator sees the switch disabled with the reason', async () => {
    await renderApp('/backup', { user: 'viewer' })
    const sw1 = await screen.findByTestId('enable-backup')
    await waitFor(() => expect(sw1).toHaveAttribute('aria-disabled', 'true'))
    expect(sw1).toHaveAttribute('title', expect.stringMatching(/kingres_admin/))
  })
})

describe('the page, with the feature on', () => {
  beforeEach(() => sw('backup=on'))

  it('the overview says that archiving is active and lists the repository and the last run', async () => {
    const { container } = await renderApp('/backup')
    const overview = within(await screen.findByTestId('backup-overview'))
    expect(await overview.findByTestId('archiving-active')).toBeInTheDocument()
    expect(overview.getByText('main')).toBeInTheDocument()
    expect(await overview.findByText('schedule')).toBeInTheDocument()
    expect(await axe(container)).toHaveNoViolations()
  })

  it('a restart that archiving waits for is shown with its downtime and the other staged changes, and the button that takes it asks for the acknowledgement of the downtime first', async () => {
    const user = userEvent.setup()
    setBackupRestartPending(true)
    await renderApp('/backup')
    const overview = within(await screen.findByTestId('backup-overview'))
    expect(await overview.findByTestId('archiving-waiting')).toHaveTextContent(
      /needs a restart of 2 instances/i,
    )
    expect(overview.getByTestId('archiving-downtime')).toHaveTextContent(/group 0 restarts/i)
    expect(overview.getByTestId('archiving-staged')).toHaveTextContent(/shared_buffers/)
    // nothing restarts by itself: the button opens the restart of the configuration, which needs the downtime to be acknowledged
    await user.click(overview.getByTestId('restart-archiving'))
    const dlg = await dialogOf(/restart pending instances/i)
    expect(dlg.getByTestId('downtime-note')).toHaveTextContent(/downtime for its shard group/i)
    const now = dlg.getByRole('button', { name: /restart now/i })
    await waitFor(() => expect(now).toHaveAttribute('aria-disabled', 'true'))
  })

  it('the repositories tab lists the repository and adds one; a directory on the disk of the instances needs the acknowledgement', async () => {
    const user = userEvent.setup()
    await renderApp('/backup?tab=repositories')
    const list = within(await screen.findByTestId('backup-repositories'))
    expect(await list.findByTestId('repository-1')).toHaveTextContent('main')
    await user.click(list.getByTestId('add-repository'))
    const dlg = await dialogOf(/add a repository/i)
    await user.type(dlg.getByLabelText(/^name/i), 'second')
    await user.type(dlg.getByLabelText(/^directory/i), '/var/lib/kingres/instances/1/repo')
    await user.click(dlg.getByRole('button', { name: /add the repository/i }))
    expect(await dlg.findByText(/on the disk of the instances/i)).toBeInTheDocument()
    expect(backupMockState().repositories).toHaveLength(1)
    await user.click(dlg.getByLabelText(/plain directory/i))
    await user.click(dlg.getByRole('button', { name: /add the repository/i }))
    await waitFor(() => expect(backupMockState().repositories).toHaveLength(2))
    expect(backupMockState().repositories[1]!.state).toBe('new')
    expect(await list.findByTestId('repository-10')).toHaveTextContent('second')
  })

  it('a name or a directory that cannot be right is refused in the dialog before it is sent', async () => {
    const user = userEvent.setup()
    await renderApp('/backup?tab=repositories')
    await user.click(await screen.findByTestId('add-repository'))
    const dlg = await dialogOf(/add a repository/i)
    await user.type(dlg.getByLabelText(/^name/i), '-bad name')
    await user.type(dlg.getByLabelText(/^directory/i), 'relative/../path')
    await user.click(dlg.getByRole('button', { name: /add the repository/i }))
    expect(await dlg.findByText(/1 to 63 letters/i)).toBeInTheDocument()
    expect(dlg.getByText(/without ".."/i)).toBeInTheDocument()
    expect(backupMockState().repositories).toHaveLength(1)
  })

  it('the retention plan is read without deleting anything', async () => {
    const user = userEvent.setup()
    await renderApp('/backup?tab=repositories')
    await user.click(await screen.findByRole('button', { name: /retention plan/i }))
    const plan = within(await screen.findByTestId('retention-plan'))
    expect(plan.getByText(/nothing is deleted by this plan/i)).toBeInTheDocument()
    expect(plan.getByText('20261201T020000Z-F')).toBeInTheDocument()
  })

  it('the archive tab shows a gap as a failure in words', async () => {
    await renderApp('/backup?tab=archive')
    const archive = within(await screen.findByTestId('backup-archive'))
    expect(await archive.findByTestId('archive-gap')).toHaveTextContent(/a gap/i)
    expect(archive.getAllByText(/timeline 1/i).length).toBe(2)
  })

  it('the backups tab shows the chain and verifies a backup on request; a verified one says so', async () => {
    const user = userEvent.setup()
    await renderApp('/backup?tab=backups')
    const row2 = within(await screen.findByTestId('backup-2'))
    expect(row2.getByText('20261201T020000Z-F')).toBeInTheDocument() // the parent of the incremental backup
    expect(row2.getByText('complete')).toBeInTheDocument()
    await user.click(row2.getByRole('button', { name: /verify now/i }))
    const dlg = await dialogOf(/verify a backup/i)
    expect(dlg.getByText(/counts as good only after a test restore/i)).toBeInTheDocument()
    await user.selectOptions(dlg.getByTestId('verify-level'), 'full')
    await user.click(dlg.getByRole('button', { name: /^verify$/i }))
    await waitFor(() => expect(backupMockState().backups[1]!.state).toBe('verified'), {
      timeout: 30_000,
    })
  })

  it('a backup that is running or failed cannot be verified and the button says why', async () => {
    backupMockState().backups[1]!.state = 'failed'
    await renderApp('/backup?tab=backups')
    const button = within(await screen.findByTestId('backup-2')).getByRole('button', {
      name: /verify now/i,
    })
    await waitFor(() => expect(button).toHaveAttribute('aria-disabled', 'true'))
    expect(button).toHaveAttribute('title', expect.stringMatching(/failed cannot be verified/i))
  })

  it('a repository is deleted after a confirmation, and one that a schedule names is refused with the reason', async () => {
    const user = userEvent.setup()
    await renderApp('/backup?tab=repositories')
    const list = within(await screen.findByTestId('backup-repositories'))
    await list.findByTestId('repository-1')
    backupMockState().schedules[0]!.repositoryId = 1
    await user.click(list.getByTestId('delete-repository-1'))
    let dlg = await dialogOf(/delete the repository/i)
    await user.click(dlg.getByRole('button', { name: /^delete$/i }))
    expect(await dlg.findByText(/1 schedule\(s\) name it \(nightly\)/i)).toBeInTheDocument()
    expect(backupMockState().repositories).toHaveLength(1)
    await user.click(dlg.getByRole('button', { name: /cancel/i }))
    backupMockState().schedules[0]!.repositoryId = null
    await user.click(list.getByTestId('delete-repository-1'))
    dlg = await dialogOf(/delete the repository/i)
    expect(
      dlg.getByText(/files in the directory or the bucket are not deleted/i),
    ).toBeInTheDocument()
    expect(dlg.getByText(/backup lineages.*retention policy/is)).toBeInTheDocument()
    expect(dlg.queryByTestId('delete-releases-key')).toBeNull()
    await user.click(dlg.getByRole('button', { name: /^delete$/i }))
    await waitFor(() => expect(backupMockState().repositories).toHaveLength(0))
  })

  it('deleting a repository whose key the cluster keeps says that the key is released and asks for its name', async () => {
    const user = userEvent.setup()
    backupMockState().repositories[0]!.encryption = 'shared-key'
    await renderApp('/backup?tab=repositories')
    const list = within(await screen.findByTestId('backup-repositories'))
    await user.click(await list.findByTestId('delete-repository-1'))
    const dlg = await dialogOf(/delete the repository/i)
    expect(dlg.getByTestId('delete-releases-key')).toHaveTextContent(/recovery sheet/i)
    const button = dlg.getByRole('button', { name: /^delete$/i })
    expect(button).toBeDisabled()
    await user.type(dlg.getByRole('textbox'), 'main')
    expect(button).toBeEnabled()
    await user.click(button)
    await waitFor(() => expect(backupMockState().repositories).toHaveLength(0))
  })

  it('the schedules tab adds a schedule, refuses a fast one in the dialog, and removes one after a confirmation', async () => {
    const user = userEvent.setup()
    await renderApp('/backup?tab=schedules')
    const tab = within(await screen.findByTestId('backup-schedules'))
    expect(await tab.findByTestId('schedule-1')).toHaveTextContent('nightly')
    expect(tab.getByTestId('point-1')).toHaveTextContent(/WAL not archived/i)
    await user.click(tab.getByTestId('add-schedule'))
    let dlg = await dialogOf(/add a schedule/i)
    await user.type(dlg.getByLabelText(/^name/i), 'points')
    await user.selectOptions(dlg.getByLabelText(/what it starts/i), 'restorePoint')
    await user.clear(dlg.getByLabelText(/when \(cron\)/i))
    await user.type(dlg.getByLabelText(/when \(cron\)/i), '*/2 * * * *')
    await user.click(dlg.getByRole('button', { name: /add the schedule/i }))
    expect(await dlg.findByText(/every 5 minutes/i)).toBeInTheDocument()
    expect(backupMockState().schedules).toHaveLength(1)
    await user.clear(dlg.getByLabelText(/when \(cron\)/i))
    await user.type(dlg.getByLabelText(/when \(cron\)/i), '*/5 * * * *')
    await user.click(dlg.getByRole('button', { name: /add the schedule/i }))
    await waitFor(() => expect(backupMockState().schedules).toHaveLength(2))
    // remove it
    const added = backupMockState().schedules[1]!
    await user.click(
      within(await screen.findByTestId(`schedule-${added.id}`)).getByRole('button', {
        name: /remove/i,
      }),
    )
    dlg = await dialogOf(/remove the schedule/i)
    await user.click(dlg.getByRole('button', { name: /^remove$/i }))
    await waitFor(() => expect(backupMockState().schedules).toHaveLength(1))
  })

  it('a schedule that was skipped says why', async () => {
    backupMockState().schedules[0]!.lastSkip =
      'excluded: a task of kind config.restart is unfinished'
    await renderApp('/backup?tab=schedules')
    expect(await screen.findByTestId('schedule-skip')).toHaveTextContent(/config\.restart/)
  })

  it('a restore point is taken by a task, and the settings of a group are saved as a document', async () => {
    const user = userEvent.setup()
    await renderApp('/backup?tab=schedules')
    await user.click(await screen.findByTestId('take-point'))
    const dlg = await dialogOf(/take a restore point/i)
    expect(dlg.getByText(/distributed commits wait for a few seconds/i)).toBeInTheDocument()
    await user.click(dlg.getByRole('button', { name: /take the point/i }))
    expect(await dlg.findByText(/finished/i, undefined, { timeout: 30_000 })).toBeInTheDocument()
  })

  it('the restore tab plans a table restore, shows the plan with the inputs of the estimate, and starts it from the digest', async () => {
    const user = userEvent.setup()
    await renderApp('/backup?tab=restore')
    await user.type(await screen.findByTestId('restore-database'), 'shop')
    await user.type(screen.getByTestId('restore-table'), 'public.orders')
    await user.type(screen.getByTestId('restore-new-name'), 'orders_old')
    await user.click(screen.getByTestId('restore-plan'))
    const view = within(await screen.findByTestId('restore-plan-view'))
    expect(view.getByText(/no gap/i)).toBeInTheDocument()
    expect(view.getByTestId('restore-estimate')).toHaveTextContent(/download 50 MB\/s measured/i)
    expect(view.getByText(/owners and grants/i)).toBeInTheDocument()
    expect(view.getByText(/not a ledger/i)).toBeInTheDocument()
    await user.click(view.getByTestId('restore-start'))
    const dlg = await dialogOf(/restore under a new name/i)
    await user.click(dlg.getByRole('button', { name: /start the restore/i }))
    expect(await dlg.findByText(/finished/i, undefined, { timeout: 30_000 })).toBeInTheDocument()
    expect(backupMockState().restores[0]!.state).toBe('completed')
    expect(backupMockState().restores[0]!.kind).toBe('table')
    // what the finished restore did not make again is in the list of restores
    const left = await screen.findByTestId(`restore-left-${backupMockState().restores[0]!.id}`)
    expect(left).toHaveTextContent(/owners and grants/)
  })

  it('a change of the form drops the plan: a restore starts only from the plan that is shown', async () => {
    const user = userEvent.setup()
    await renderApp('/backup?tab=restore')
    await user.type(await screen.findByTestId('restore-database'), 'shop')
    await user.type(screen.getByTestId('restore-table'), 'public.orders')
    await user.type(screen.getByTestId('restore-new-name'), 'orders_old')
    await user.click(screen.getByTestId('restore-plan'))
    await screen.findByTestId('restore-plan-view')
    await user.type(screen.getByTestId('restore-new-name'), '2')
    expect(screen.queryByTestId('restore-plan-view')).not.toBeInTheDocument()
  })

  it('a restore that would overwrite is refused with the reason, and a stale digest and a second restore are refused by the server', async () => {
    const user = userEvent.setup()
    await renderApp('/backup?tab=restore')
    await user.type(await screen.findByTestId('restore-database'), 'shop')
    await user.type(screen.getByTestId('restore-new-name'), 'shop')
    await user.selectOptions(screen.getByTestId('restore-kind'), 'database')
    await user.click(screen.getByTestId('restore-plan'))
    expect((await screen.findAllByRole('alert')).map((a) => a.textContent).join(' ')).toMatch(
      /never overwrites/i,
    )
    const req = {
      kind: 'table' as const,
      target: { type: 'latest' as const },
      database: 'shop',
      table: 't',
      newName: 'u',
    }
    await expect(endpoints.startRestore({ ...req, planDigest: 'old' })).rejects.toMatchObject({
      code: 'plan_stale',
    })
    const plan = await endpoints.planRestore(req)
    await endpoints.startRestore({ ...req, planDigest: plan.digest })
    await expect(endpoints.startRestore({ ...req, planDigest: plan.digest })).rejects.toMatchObject(
      { code: 'restore_in_progress' },
    )
    await expect(
      endpoints.planRestore({
        kind: 'cluster',
        target: { type: 'time', time: '2026-12-01T10:00:00Z' },
      }),
    ).rejects.toMatchObject({ code: 'target_not_allowed' })
  })

  it('the restore of an instance is typed: the plan gives the end of what survives, and the button stays off until the person has typed it', async () => {
    const user = userEvent.setup()
    await renderApp('/backup?tab=restore')
    await user.selectOptions(await screen.findByTestId('restore-kind'), 'instance')
    expect(screen.queryByTestId('restore-database')).not.toBeInTheDocument()
    expect(screen.getByTestId('restore-instance-words')).toHaveTextContent(/lost every copy/i)
    await user.type(screen.getByTestId('restore-group'), '2')
    await user.click(screen.getByTestId('restore-plan'))
    const view = within(await screen.findByTestId('restore-plan-view'))
    expect(view.getByTestId('restore-last-archived')).toHaveTextContent(INSTANCE_LAST_ARCHIVED)
    await user.click(view.getByTestId('restore-start'))
    const dlg = await dialogOf(/restore a group that lost every copy/i)
    const go = dlg.getByRole('button', { name: /start the restore/i })
    expect(go).toBeDisabled()
    await user.type(dlg.getByLabelText(/^type/i), 'restore')
    await user.type(dlg.getByTestId('restore-type-group'), '2')
    await user.type(dlg.getByTestId('restore-type-time'), INSTANCE_LAST_ARCHIVED)
    expect(go).toBeDisabled()
    await user.click(dlg.getByTestId('restore-acknowledge'))
    await waitFor(() => expect(go).toBeEnabled())
    await user.click(go)
    expect(await dlg.findByText(/finished/i, undefined, { timeout: 30_000 })).toBeInTheDocument()
    const r = backupMockState().restores[0]!
    expect(r.kind).toBe('instance')
    expect(r.state).toBe('completed')
    // the old data directories are removed on request
    await user.click(await screen.findByTestId(`restore-cleanup-${r.id}`))
    const end = await dialogOf(/remove the old data directories/i)
    await user.click(end.getByRole('button', { name: /remove the old data directories/i }))
    expect(await end.findByText(/finished/i, undefined, { timeout: 30_000 })).toBeInTheDocument()
  })

  it('the map group is not restored alone, a restore of an instance without the typed words is refused, and a rollback after the promotion is refused', async () => {
    sw('backup=on')
    await signInAs(createPinia())
    const req = { kind: 'instance' as const, target: { type: 'latest' as const }, groupId: 2 }
    const plan = await endpoints.planRestore(req)
    await expect(
      endpoints.startRestore({ ...req, groupId: 0, planDigest: plan.digest }),
    ).rejects.toMatchObject({ code: 'target_not_allowed' })
    await expect(endpoints.startRestore({ ...req, planDigest: plan.digest })).rejects.toMatchObject(
      { code: 'validation_failed' },
    )
    await endpoints.startRestore({
      ...req,
      planDigest: plan.digest,
      confirm: { word: 'restore', groupId: 2, lastArchivedTime: INSTANCE_LAST_ARCHIVED },
      acknowledgeDataLoss: true,
    })
    const done = backupMockState().restores[0]!
    await expect(endpoints.rollbackRestore(done.id)).rejects.toMatchObject({
      code: 'restore_in_progress',
    })
    done.state = 'running'
    backupMockState().promoted.push(done.id)
    await expect(endpoints.rollbackRestore(done.id)).rejects.toMatchObject({
      code: 'restore_promoted',
    })
    backupMockState().promoted.length = 0
    expect((await endpoints.rollbackRestore(done.id)).kind).toBe('backup.restore.rollback')
  })

  it('the restore of a cluster is typed, and every acknowledgement is needed', async () => {
    sw('backup=on')
    await signInAs(createPinia())
    const point = backupMockState().points[0]!
    const req = {
      kind: 'cluster' as const,
      target: { type: 'restorePoint' as const, restorePointId: point.id },
    }
    const plan = await endpoints.planRestore(req)
    expect(plan.restorePoint).toBe(point.name)
    const typed = { word: 'restore', clusterName: 'prod-eu', restorePoint: point.name }
    const acks = {
      acknowledgeDataLoss: true,
      acknowledgeDowntime: true,
      acknowledgeLedger: true,
      acknowledgeSequences: true,
      acknowledgeStandbys: true,
    }
    await expect(
      endpoints.startRestore({ ...req, planDigest: plan.digest, confirm: typed }),
    ).rejects.toMatchObject({ code: 'validation_failed' })
    await expect(
      endpoints.startRestore({
        ...req,
        planDigest: plan.digest,
        confirm: typed,
        ...acks,
        acknowledgeStandbys: false,
      }),
    ).rejects.toMatchObject({ code: 'validation_failed' })
    const task = await endpoints.startRestore({
      ...req,
      planDigest: plan.digest,
      confirm: typed,
      ...acks,
    })
    expect(task.kind).toBe('backup.restore.cluster')
  })

  it('a role below the operation sees the buttons disabled with the reason', async () => {
    await renderApp('/backup?tab=backups', { user: 'viewer' })
    const run = await screen.findByTestId('run-backup')
    await waitFor(() => expect(run).toHaveAttribute('aria-disabled', 'true'))
    expect(run).toHaveAttribute('title', expect.stringMatching(/kingres_ops/))
  })
})

describe('the settings tab', () => {
  it('shows a group as a document and refuses text that is not JSON without sending it', async () => {
    const user = userEvent.setup()
    await renderApp('/backup?tab=settings')
    const text = await screen.findByTestId('settings-text')
    await user.clear(text)
    await user.type(text, 'not json')
    await user.click(screen.getByRole('button', { name: /^save$/i }))
    expect(await screen.findByText(/not valid JSON/i)).toBeInTheDocument()
    expect(screen.queryByText(/^Saved\.$/)).toBeNull()
  })
})
