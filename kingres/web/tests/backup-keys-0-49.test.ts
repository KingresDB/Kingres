// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The keys of backup and restore (contract 0.49.0, phase 22, placeholder revision): a bucket and a sealed repository against the mock, and the dialogs that make them: the
// recovery sheet that is shown once and must be checked, the public key, the access keys that are write-only, and the check of the sheet.
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { axe } from 'vitest-axe'
import { createPinia } from 'pinia'
import { endpoints } from '@/api/endpoints'
import type { ApiError } from '@/api/problem'
import { getState } from '@/mocks/http'
import { backupMockState } from '@/mocks/backup'
import { applySwitches } from '@/mocks/switches'
import { ok } from './schema-check'
import { renderApp, signInAs } from './helpers'

const sw = (q: string) => applySwitches(new URLSearchParams(q), getState())
const dialogOf = async (name: RegExp) => within(await screen.findByRole('dialog', { name }))
const refused = (p: Promise<unknown>) =>
  p.then(
    () => null,
    (e: unknown) => e as ApiError,
  )

beforeEach(() => {
  sw('backup=on')
})

const BUCKET = {
  name: 'offsite',
  kind: 's3' as const,
  s3: { endpoint: 'https://s3.example.org', region: 'eu-west-1', bucket: 'kingres-backups' },
}

describe('the mock of the keys', () => {
  it('a sealed repository answers with its recovery sheet once, and the answers match the contract', async () => {
    await signInAs(createPinia())
    const made = await endpoints.createBackupRepository({
      name: 'sealed',
      kind: 'directory',
      directory: '/var/lib/kingres/repositories/sealed',
      encryption: 'shared-key',
    })
    ok(made, 'BackupRepositoryCreated')
    expect(made.recoverySheet?.key).toMatch(/^kingres-shared-key-v1:/)
    const again = await endpoints.listBackupRepositories()
    ok(again, 'BackupRepositoryPage')
    expect(JSON.stringify(again)).not.toContain(made.recoverySheet!.key)
  })

  it('a bucket takes its keys as a task and shows where they are; the body is write-only', async () => {
    await signInAs(createPinia())
    const made = await endpoints.createBackupRepository(BUCKET)
    ok(made, 'BackupRepositoryCreated')
    expect(made.credentialsMissing).toBe(true)
    const task = await endpoints.setBackupRepositoryCredentials(made.id, {
      accessKeyId: 'AKIAEXAMPLE',
      secretAccessKey: 'example-secret-value',
    })
    ok(task, 'Task')
    expect(task.kind).toBe('backup.repository.credentials')
    await waitFor(async () => {
      const r = (await endpoints.listBackupRepositories()).items.find((x) => x.id === made.id)!
      expect(r.credentialsMissing).toBe(false)
    })
    const after = await endpoints.listBackupRepositories()
    ok(after, 'BackupRepositoryPage')
    expect(JSON.stringify(after)).not.toContain('example-secret-value')
    // a directory has no keys
    const e = await refused(
      endpoints.setBackupRepositoryCredentials(1, { accessKeyId: 'a', secretAccessKey: 'b' }),
    )
    expect(e?.code).toBe('validation_failed')
  })

  it('the check of the sheet opens with the key that was shown and says key_check_failed for another', async () => {
    await signInAs(createPinia())
    const made = await endpoints.createBackupRepository({
      name: 'sealed',
      kind: 'directory',
      directory: '/var/lib/kingres/repositories/sealed',
      encryption: 'shared-key',
    })
    const bad = await refused(endpoints.checkBackupKey(made.id, 'kingres-shared-key-v1:WRONG'))
    expect(bad?.code).toBe('key_check_failed')
    expect(bad?.problem.status).toBe(422)
    ok(await endpoints.checkBackupKey(made.id, made.recoverySheet!.key), 'BackupKeyCheckResult')
    const none = await refused(endpoints.checkBackupKey(1, 'kingres-shared-key-v1:X'))
    expect(none?.code).toBe('validation_failed') // repository 1 is not sealed
  })
})

describe('the switch-on of an encrypted repository', () => {
  it('is refused with key_sheet_unchecked until the sheet was checked', async () => {
    await signInAs(createPinia())
    const made = await endpoints.createBackupRepository({
      name: 'sealed',
      kind: 'directory',
      directory: '/var/lib/kingres/repositories/sealed',
      encryption: 'shared-key',
    })
    const body = {
      repositoryId: made.id,
      acknowledgeReload: true,
      restorePointSchedule: { mode: 'aroundBackupsOnly' as const },
    }
    const e = await refused(endpoints.enableBackup(body))
    expect(e?.code).toBe('key_sheet_unchecked')
    expect(e?.problem.status).toBe(409)
    await endpoints.checkBackupKey(made.id, made.recoverySheet!.key)
    ok(await endpoints.enableBackup(body), 'Task')
  })
})

describe('the dialogs of the keys', () => {
  it('a sealed directory shows its sheet once and cannot be closed before the sheet has been checked', async () => {
    const user = userEvent.setup()
    await renderApp('/backup?tab=repositories')
    await user.click(await screen.findByTestId('add-repository'))
    const dlg = await dialogOf(/add a repository/i)
    expect(dlg.getByLabelText(/a key that the cluster keeps/i)).toBeChecked() // the default
    await user.type(dlg.getByLabelText(/^name/i), 'sealed')
    await user.type(dlg.getByLabelText(/^directory/i), '/var/lib/kingres/repositories/sealed')
    await user.click(dlg.getByRole('button', { name: /add the repository/i }))

    const step = await dialogOf(/keep the recovery sheet/i)
    const shown = step.getByTestId('recovery-sheet-key').textContent!.trim()
    expect(shown).toMatch(/^kingres-shared-key-v1:/)
    expect(step.getByTestId('recovery-sheet')).toHaveTextContent(/sealed \(number \d+\)/)
    expect(step.getByTestId('sheet-done')).toBeDisabled()
    // a key that was mistyped is found and the dialog stays
    await user.type(step.getByTestId('key-check-input'), 'kingres-shared-key-v1:MISTYPED')
    await user.click(step.getByRole('button', { name: /check the key/i }))
    expect(await step.findByText(/does not open the repository/i)).toBeInTheDocument()
    expect(step.getByTestId('sheet-done')).toBeDisabled()
    expect(step.getByTestId('key-check-input')).toHaveValue('') // what was typed is not kept
    // the key as it is written on the sheet opens it
    await user.type(step.getByTestId('key-check-input'), shown)
    await user.click(step.getByRole('button', { name: /check the key/i }))
    expect(await step.findByTestId('key-check-ok')).toBeInTheDocument()
    await waitFor(() => expect(step.getByTestId('sheet-done')).toBeEnabled())
    await user.click(step.getByTestId('sheet-done'))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    // the sheet is not on the page any more, and the list says the sheet was checked
    expect(document.body.textContent).not.toContain(shown)
    expect(await screen.findByTestId('keys-10')).toHaveTextContent(/sheet checked/i)
  })

  it('a public key is asked for with the confirmation that the private key is kept, and no sheet is shown', async () => {
    const user = userEvent.setup()
    await renderApp('/backup?tab=repositories')
    await user.click(await screen.findByTestId('add-repository'))
    const dlg = await dialogOf(/add a repository/i)
    await user.type(dlg.getByLabelText(/^name/i), 'mine')
    await user.type(dlg.getByLabelText(/^directory/i), '/var/lib/kingres/repositories/mine')
    await user.click(dlg.getByLabelText(/a key that you keep/i))
    await user.type(dlg.getByLabelText(/^public key/i), 'not a key')
    await user.click(dlg.getByRole('button', { name: /add the repository/i }))
    expect(await dlg.findByText(/paste the public key/i)).toBeInTheDocument()
    await user.clear(dlg.getByLabelText(/^public key/i))
    await user.type(dlg.getByLabelText(/^public key/i), 'kingres-public-key-v1:ABCDE-FGHIJ')
    await user.click(dlg.getByRole('button', { name: /add the repository/i }))
    expect(await dlg.findByText(/confirm that the private key is kept/i)).toBeInTheDocument()
    expect(backupMockState().repositories).toHaveLength(1)
    await user.click(dlg.getByLabelText(/private key is kept where no server/i))
    await user.click(dlg.getByRole('button', { name: /add the repository/i }))
    await waitFor(() => expect(backupMockState().repositories).toHaveLength(2))
    expect(backupMockState().repositories[1]!.encryption).toBe('public-key')
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  })

  it('no encryption is allowed behind a plain warning and its acknowledgement', async () => {
    const user = userEvent.setup()
    await renderApp('/backup?tab=repositories')
    await user.click(await screen.findByTestId('add-repository'))
    const dlg = await dialogOf(/add a repository/i)
    await user.type(dlg.getByLabelText(/^name/i), 'plain')
    await user.type(dlg.getByLabelText(/^directory/i), '/var/lib/kingres/repositories/plain')
    await user.click(dlg.getByLabelText(/^not sealed/i))
    expect(dlg.getByText(/no authenticity at all/i)).toBeInTheDocument()
    await user.click(dlg.getByRole('button', { name: /add the repository/i }))
    expect(await dlg.findByText(/confirm that the repository is not sealed/i)).toBeInTheDocument()
    expect(backupMockState().repositories).toHaveLength(1)
    await user.click(dlg.getByLabelText(/i understand, and the repository is not sealed/i))
    await user.click(dlg.getByRole('button', { name: /add the repository/i }))
    await waitFor(() => expect(backupMockState().repositories).toHaveLength(2))
    expect(backupMockState().repositories[1]!.encryption).toBe('none')
  })

  it('a bucket is made, then its keys are asked for at once; the keys are never on the page afterwards', async () => {
    const user = userEvent.setup()
    const { container } = await renderApp('/backup?tab=repositories')
    await user.click(await screen.findByTestId('add-repository'))
    const dlg = await dialogOf(/add a repository/i)
    await user.click(dlg.getByLabelText(/an s3-compatible bucket/i))
    await user.type(dlg.getByLabelText(/^name/i), 'offsite')
    await user.type(dlg.getByLabelText(/^endpoint/i), 'http://10.20.30.40:9000')
    await user.type(dlg.getByLabelText(/^region/i), 'us-east-1')
    await user.type(dlg.getByLabelText(/^bucket/i), 'Bad_Bucket')
    await user.click(dlg.getByLabelText(/not sealed/i))
    await user.click(dlg.getByLabelText(/i understand, and the repository is not sealed/i))
    await user.click(dlg.getByRole('button', { name: /add the repository/i }))
    // the plain http endpoint (a plain endpoint is not accepted at all) and the bucket name are refused in the dialog before anything is sent
    expect(await dlg.findByText(/give the https url/i)).toBeInTheDocument()
    expect(dlg.getByText(/3 to 63 lower case letters/i)).toBeInTheDocument()
    expect(backupMockState().repositories).toHaveLength(1)
    await user.clear(dlg.getByLabelText(/^endpoint/i))
    await user.type(dlg.getByLabelText(/^endpoint/i), 'https://s3.lab.example:9000')
    await user.clear(dlg.getByLabelText(/^bucket/i))
    await user.type(dlg.getByLabelText(/^bucket/i), 'lab-bucket')
    await user.click(dlg.getByRole('button', { name: /add the repository/i }))

    const keys = await dialogOf(/set the keys of the bucket/i)
    const secret = 'example-secret-' + 'k'.repeat(12)
    await user.click(keys.getByRole('button', { name: /^set the keys$/i }))
    expect(await keys.findByText(/give the access key id/i)).toBeInTheDocument()
    await user.type(keys.getByLabelText(/^access key id/i), 'AKIAEXAMPLE')
    await user.type(keys.getByLabelText(/^secret access key/i), secret)
    expect(keys.getByLabelText(/^secret access key/i)).toHaveAttribute('type', 'password')
    await user.click(keys.getByRole('button', { name: /^set the keys$/i }))
    await waitFor(
      () => {
        const r = backupMockState().repositories.find((x) => x.name === 'offsite')!
        expect(r.credentials?.generation).toBeGreaterThan(0)
        expect(r.credentialsMissing).toBe(false)
      },
      { timeout: 30_000 },
    )
    expect(backupMockState().lastCredentials?.secretAccessKey).toBe(secret) // what the server received
    expect(document.body.textContent).not.toContain(secret)
    expect(document.body.innerHTML).not.toContain(secret)
    expect(await axe(container)).toHaveNoViolations()
  })

  it('a repository that holds no keys on a server says so, and an encrypted one says whether its sheet was checked', async () => {
    const user = userEvent.setup()
    const s = backupMockState()
    s.repositories.push({
      id: 7,
      name: 'bucket',
      kind: 's3',
      s3: { endpoint: 'https://s3.example.org', region: 'r', bucket: 'bkt-seven' },
      encryption: 'shared-key',
      state: 'new',
      credentials: {
        generation: 3,
        changedBy: 'alice',
        servers: [
          { serverId: '10.0.0.11', state: 'ok' },
          { serverId: '10.0.0.12', state: 'missing' },
        ],
      },
      credentialsMissing: true,
      keySheetCheckedAt: null,
    })
    s.sheets[7] = 'kingres-shared-key-v1:SEVEN-ABCDE'
    await renderApp('/backup?tab=repositories')
    const cell = within(await screen.findByTestId('keys-7'))
    expect(cell.getByText('shared-key')).toBeInTheDocument()
    expect(
      cell.getByText(/set on 1 of 2 servers, generation 3, last changed by alice/i),
    ).toBeInTheDocument()
    expect(cell.getByTestId('credentials-missing')).toHaveTextContent(/holds no keys/i)
    expect(cell.getByText(/sheet not checked/i)).toBeInTheDocument()
    // the check from the list
    const row = within(screen.getByTestId('repository-7'))
    await user.click(row.getByRole('button', { name: /check the key/i }))
    const dlg = await dialogOf(/check the recovery sheet/i)
    await user.type(dlg.getByTestId('key-check-input'), 'kingres-shared-key-v1:SEVEN-ABCDE')
    await user.click(dlg.getByRole('button', { name: /check the key/i }))
    expect(await dlg.findByTestId('key-check-ok')).toBeInTheDocument()
    expect(s.repositories.find((r) => r.id === 7)!.keySheetCheckedAt).not.toBeNull()
  })
})
