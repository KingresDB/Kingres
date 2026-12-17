// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The forms of the console, looked at again: what a person typed in a dialog survives the trip to a step that must come first
// (lib/dialog-drafts.ts, composables/useDialogDraft.ts), a restore is offered only the actions its state allows
// (lib/restore-actions.ts, RestoreEnds.vue), and a form that is sent once is not sent twice.
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { fireEvent, screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { getState } from '@/mocks/http'
import { mockServer } from '@/mocks/server'
import { backupMockState } from '@/mocks/backup'
import { createTask } from '@/mocks/state'
import { applySwitches } from '@/mocks/switches'
import {
  clearDialogDrafts,
  draftKeys,
  hasDraft,
  saveDraft,
  takeDraft,
  withoutSecrets,
} from '@/lib/dialog-drafts'
import { restoreEndOffers } from '@/lib/restore-actions'
import { useSessionStore } from '@/stores/session'
import { renderApp } from './helpers'

const API = '*/api/v1'
const sw = (q: string) => applySwitches(new URLSearchParams(q), getState())

beforeEach(() => clearDialogDrafts())
afterEach(() => clearDialogDrafts())

describe('the draft of a dialog (memory only, never a secret)', () => {
  it('keeps what was typed and gives it back once', () => {
    saveDraft({ key: 'k', title: 'T', path: '/databases', values: { name: 'x', n: 3 } })
    expect(hasDraft('k')).toBe(true)
    expect(takeDraft('k')?.values).toEqual({ name: 'x', n: 3 })
    expect(takeDraft('k')).toBeNull()
  })

  it('never keeps a field that looks like a secret, in any depth, nor what is not plain data', () => {
    const kept = withoutSecrets({
      name: 'a',
      password: 'p',
      newPassword: 'p',
      passwordVerifier: 'v',
      clientKey: 'k',
      apiKey: 'a',
      accessKey: 'a',
      secretAccessKey: 's',
      token: 't',
      ackPrivateKey: true,
      nested: { password: 'p', visible: 1 },
      list: [{ secret: 1, ok: 2 }],
      file: new Blob(['x']),
      when: new Date(),
    })
    expect(kept).toEqual({ name: 'a', clientKey: 'k', nested: { visible: 1 }, list: [{ ok: 2 }] })
  })

  it('is not written to sessionStorage or localStorage', () => {
    const before = [JSON.stringify(sessionStorage), JSON.stringify(localStorage)]
    saveDraft({ key: 'k', title: 'T', path: '/p', values: { name: 'visible-in-memory' } })
    expect([JSON.stringify(sessionStorage), JSON.stringify(localStorage)]).toEqual(before)
    expect(JSON.stringify(sessionStorage) + JSON.stringify(localStorage)).not.toContain(
      'visible-in-memory',
    )
  })

  it('holds at most twenty drafts, the oldest goes first', () => {
    for (let i = 0; i < 25; i++) saveDraft({ key: `k${i}`, title: 'T', path: '/p', values: { i } })
    expect(draftKeys.value).toHaveLength(20)
    expect(hasDraft('k0')).toBe(false)
    expect(hasDraft('k24')).toBe(true)
  })

  it('is forgotten at sign-out', async () => {
    const { pinia } = await renderApp('/dashboard')
    saveDraft({ key: 'k', title: 'T', path: '/p', values: { name: 'x' } })
    await useSessionStore(pinia).signOut()
    expect(hasDraft('k')).toBe(false)
  })
})

describe('Create database: the way to cluster settings and back', () => {
  it('keeps the name and the choices, and the way back opens the dialog again with them', async () => {
    getState().settings.features.sharding = false
    const user = userEvent.setup()
    const { router } = await renderApp('/databases')
    await user.click((await screen.findAllByRole('button', { name: 'Create database' }))[0]!)
    let dlg = within(await screen.findByRole('dialog', { name: 'Create database' }))
    await user.type(await dlg.findByRole('textbox', { name: /^Name/ }), 'draft_db')
    const limit = dlg.getByRole('spinbutton', { name: /connection limit/i })
    await user.clear(limit)
    await user.type(limit, '25')
    await user.click(dlg.getAllByRole('link', { name: /cluster settings/i })[0]!)
    await waitFor(() => expect(router.currentRoute.value.path).toBe('/settings'))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(hasDraft('create-database')).toBe(true)
    // the page of the step says that the dialog opens again
    expect(await screen.findByTestId('return-draft')).toHaveTextContent(/create database/i)
    await user.click(screen.getByTestId('return-link'))
    await waitFor(() => expect(router.currentRoute.value.path).toBe('/databases'))
    dlg = within(await screen.findByRole('dialog', { name: 'Create database' }))
    expect(await dlg.findByRole('textbox', { name: /^Name/ })).toHaveValue('draft_db')
    expect(dlg.getByRole('spinbutton', { name: /connection limit/i })).toHaveValue(25)
    expect(dlg.getByTestId('draft-restored')).toBeInTheDocument()
    // the address does not keep the request to reopen: a reload does not open it again
    expect(router.currentRoute.value.query.resume).toBeUndefined()
    expect(hasDraft('create-database')).toBe(false)
    // "Start over" gives the form as it was and the server's defaults
    await user.click(dlg.getByTestId('draft-discard'))
    expect(dlg.getByRole('textbox', { name: /^Name/ })).toHaveValue('')
    expect(dlg.getByRole('spinbutton', { name: /connection limit/i })).toHaveValue(-1)
    expect(dlg.queryByTestId('draft-restored')).toBeNull()
    expect(dlg.getByRole('combobox', { name: /encoding/i })).not.toHaveValue('')
  })

  it('keeps nothing when the person cancels, and a dialog opened later starts empty', async () => {
    getState().settings.features.sharding = false
    const user = userEvent.setup()
    await renderApp('/databases')
    await user.click((await screen.findAllByRole('button', { name: 'Create database' }))[0]!)
    let dlg = within(await screen.findByRole('dialog', { name: 'Create database' }))
    await user.type(await dlg.findByRole('textbox', { name: /^Name/ }), 'gone')
    await user.click(dlg.getByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(hasDraft('create-database')).toBe(false)
    await user.click((await screen.findAllByRole('button', { name: 'Create database' }))[0]!)
    dlg = within(await screen.findByRole('dialog', { name: 'Create database' }))
    expect(await dlg.findByRole('textbox', { name: /^Name/ })).toHaveValue('')
    expect(dlg.queryByTestId('draft-restored')).toBeNull()
  })

  it('keeps nothing when the form was sent', async () => {
    getState().settings.features.sharding = false
    const user = userEvent.setup()
    const { router } = await renderApp('/databases')
    await user.click((await screen.findAllByRole('button', { name: 'Create database' }))[0]!)
    const dlg = within(await screen.findByRole('dialog', { name: 'Create database' }))
    await user.type(await dlg.findByRole('textbox', { name: /^Name/ }), 'sent_db')
    await user.click(dlg.getByRole('button', { name: 'Create database' }))
    // the task is on its way (the dialog follows it); a link now must not store the form that was sent
    await dlg.findByText(/finished|running|pending/i, undefined, { timeout: 30_000 })
    await router.push('/settings')
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(hasDraft('create-database')).toBe(false)
  })

  it('a form that was not changed leaves no draft', async () => {
    getState().settings.features.sharding = false
    const user = userEvent.setup()
    const { router } = await renderApp('/databases')
    await user.click((await screen.findAllByRole('button', { name: 'Create database' }))[0]!)
    await screen.findByRole('dialog', { name: 'Create database' })
    await router.push('/settings')
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(hasDraft('create-database')).toBe(false)
  })
})

describe('Edit database: the link to the replica count', () => {
  it('keeps the change and opens the dialog again on the way back', async () => {
    const user = userEvent.setup()
    const { router } = await renderApp('/databases/shop')
    await user.click(await screen.findByRole('button', { name: 'Edit settings' }))
    let dlg = within(await screen.findByRole('dialog', { name: /edit shop/i }))
    const limit = await dlg.findByRole('spinbutton', { name: /connection limit/i })
    await user.clear(limit)
    await user.type(limit, '77')
    await user.click(dlg.getByRole('link', { name: /settings, replication/i }))
    await waitFor(() => expect(router.currentRoute.value.path).toBe('/settings'))
    expect(hasDraft('edit-database:shop')).toBe(true)
    await user.click(await screen.findByTestId('return-link'))
    await waitFor(() => expect(router.currentRoute.value.path).toBe('/databases/shop'))
    dlg = within(await screen.findByRole('dialog', { name: /edit shop/i }))
    expect(await dlg.findByRole('spinbutton', { name: /connection limit/i })).toHaveValue(77)
    expect(dlg.getByTestId('draft-restored')).toBeInTheDocument()
  })

  it('the draft of one database is not offered for another', async () => {
    saveDraft({
      key: 'edit-database:other',
      title: 'Edit database other',
      path: '/databases/other',
      values: { connectionLimit: 5 },
    })
    const user = userEvent.setup()
    await renderApp('/databases/shop')
    await user.click(await screen.findByRole('button', { name: 'Edit settings' }))
    const dlg = within(await screen.findByRole('dialog', { name: /edit shop/i }))
    await dlg.findByRole('spinbutton', { name: /connection limit/i })
    expect(dlg.queryByTestId('draft-restored')).toBeNull()
    expect(hasDraft('edit-database:other')).toBe(true)
  })
})

describe('Backup repository: secrets are not kept', () => {
  beforeEach(() => {
    sw('backup=on')
  })

  it('keeps the choices of the form, and the acknowledgement of a private key is asked again', async () => {
    const user = userEvent.setup()
    const { router } = await renderApp('/backup?tab=repositories')
    await user.click(await screen.findByRole('button', { name: /add a repository/i }))
    let dlg = within(await screen.findByRole('dialog', { name: 'Add a repository' }))
    await user.type(await dlg.findByRole('textbox', { name: /^Name/ }), 'offsite')
    await router.push('/tasks')
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    const draft = takeDraft('create-repository')
    expect(draft?.values.name).toBe('offsite')
    expect(Object.keys(draft?.values ?? {})).not.toContain('ackPrivateKey')
    saveDraft(draft!)
    await router.push('/backup?tab=repositories&resume=create-repository')
    dlg = within(await screen.findByRole('dialog', { name: 'Add a repository' }))
    expect(await dlg.findByRole('textbox', { name: /^Name/ })).toHaveValue('offsite')
    expect(dlg.getByTestId('draft-restored')).toHaveTextContent(
      /passwords and keys are never kept/i,
    )
  })
})

describe('Enter, and a form that is sent once', () => {
  it('Enter in a field of a creation dialog sends it, once, and an invalid form is not sent', async () => {
    getState().settings.features.sharding = false
    let posts = 0
    mockServer.use(
      http.post(`${API}/databases`, async ({ request }) => {
        posts += 1
        await request.json()
        return HttpResponse.json(
          {
            id: 99,
            kind: 'database.create',
            state: 'running',
            progress: { percent: 0, currentStep: null, steps: [] },
            error: null,
            detail: null,
            subject: { type: 'database', id: 'enter_db' },
            cancellable: false,
            createdAt: '2026-01-01T00:00:00Z',
            updatedAt: '2026-01-01T00:00:00Z',
            createdBy: 'admin',
          },
          { status: 202 },
        )
      }),
    )
    const user = userEvent.setup()
    await renderApp('/databases')
    await user.click((await screen.findAllByRole('button', { name: 'Create database' }))[0]!)
    const dlg = within(await screen.findByRole('dialog', { name: 'Create database' }))
    const name = await dlg.findByRole('textbox', { name: /^Name/ })
    await user.type(name, 'Bad Name{Enter}')
    expect(posts).toBe(0)
    expect(await dlg.findByText(/lower-case|letters|name/i, { selector: '.error' })).toBeVisible()
    await user.clear(name)
    await user.type(name, 'enter_db{Enter}{Enter}')
    await waitFor(() => expect(posts).toBe(1))
    await new Promise((r) => setTimeout(r, 100))
    expect(posts).toBe(1)
  })

  it('Enter in the replica count sends one request, however often it is pressed', async () => {
    let puts = 0
    mockServer.use(
      http.patch(`${API}/settings/cluster`, async () => {
        puts += 1
        await new Promise((r) => setTimeout(r, 150))
        return HttpResponse.json({}, { status: 200 })
      }),
    )
    const user = userEvent.setup()
    await renderApp('/replication')
    const open = await screen.findByRole('button', {
      name: /change the replica count|replica count/i,
    })
    await user.click(open)
    const dlg = within(await screen.findByRole('dialog', { name: /replica count/i }))
    const field = await dlg.findByRole('spinbutton')
    await user.clear(field)
    await user.type(field, '2')
    // Enter in the field submits the form: three presses in a row
    for (let i = 0; i < 3; i++) fireEvent.submit(field.closest('form')!)
    await waitFor(() => expect(puts).toBeGreaterThanOrEqual(1))
    await new Promise((r) => setTimeout(r, 300))
    expect(puts).toBe(1)
  })

  it('Enter in the field of a schedule sends one request', async () => {
    sw('backup=on')
    let posts = 0
    mockServer.use(
      http.post(`${API}/backup/schedules`, async () => {
        posts += 1
        await new Promise((r) => setTimeout(r, 150))
        return HttpResponse.json({ message: 'no' }, { status: 500 })
      }),
    )
    const user = userEvent.setup()
    await renderApp('/backup?tab=schedules')
    await user.click(await screen.findByRole('button', { name: /add a schedule/i }))
    const dlg = within(await screen.findByRole('dialog', { name: 'Add a schedule' }))
    await user.type(await dlg.findByRole('textbox', { name: /^Name/ }), 'nightly')
    // Enter in a field of a form whose button is in the footer submits the form: twice in a row is the same as two key presses
    const form = screen.getByTestId('schedule-form')
    fireEvent.submit(form)
    fireEvent.submit(form)
    await waitFor(() => expect(posts).toBeGreaterThanOrEqual(1))
    await new Promise((r) => setTimeout(r, 300))
    expect(posts).toBe(1)
  })
})

describe('a click beside a dialog', () => {
  it('does not close a form with typed text and no draft is lost; Escape and Cancel still close it', async () => {
    getState().settings.features.sharding = false
    const user = userEvent.setup()
    await renderApp('/databases')
    await user.click((await screen.findAllByRole('button', { name: 'Create database' }))[0]!)
    const dlg = within(await screen.findByRole('dialog', { name: 'Create database' }))
    await user.type(await dlg.findByRole('textbox', { name: /^Name/ }), 'typed')
    const backdrop = document.querySelector('.dlg-backdrop') as HTMLElement
    await user.pointer({ keys: '[MouseLeft]', target: backdrop })
    expect(screen.getByRole('dialog', { name: 'Create database' })).toBeInTheDocument()
    await user.click(dlg.getByRole('textbox', { name: /^Name/ }))
    await user.keyboard('{Escape}')
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })

  it('closes a dialog that has nothing typed in it', async () => {
    getState().settings.features.sharding = false
    const user = userEvent.setup()
    await renderApp('/databases')
    await user.click((await screen.findAllByRole('button', { name: 'Create database' }))[0]!)
    await screen.findByRole('dialog', { name: 'Create database' })
    await user.pointer({ keys: '[MouseLeft]', target: document.querySelector('.dlg-backdrop')! })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })
})

describe('the actions of a restore, by what the contract allows', () => {
  const base = {
    taskId: null as number | null,
    target: {},
    plan: {},
    startedAt: null,
    finishedAt: null,
    report: null,
    createdAt: '2026-12-01T10:00:00Z',
    requestedBy: 'admin',
  }
  const pausedTask = (state: 'paused' | 'running') => {
    const t = createTask(getState(), {
      kind: 'backup.restore.cluster',
      subject: { type: 'cluster', id: 'backup-restore' },
      steps: ['Promote the groups'],
      apply: () => {},
      durationMs: 600_000,
    })
    getState().tasks.find((x) => x.task.id === t.id)!.task.state = state
    return t.id
  }

  it('the pure rules: only a paused restore of an instance or a cluster is resumed, rolled back or taken over', () => {
    const paused = restoreEndOffers({ kind: 'cluster', state: 'running' }, 'paused')
    expect([paused.resume, paused.rollback, paused.takeover].every((o) => o.offered)).toBe(true)
    expect(paused.cleanup.offered).toBe(false)
    for (const t of ['running', 'pending', 'unknown', 'none'] as const) {
      const o = restoreEndOffers({ kind: 'instance', state: 'running' }, t)
      expect([o.resume, o.rollback, o.takeover].some((x) => x.offered)).toBe(false)
      expect(o.takeover.reason).not.toBe('')
    }
    for (const s of ['planned', 'completed', 'failed', 'canceled', 'rolledBack'] as const) {
      const o = restoreEndOffers({ kind: 'cluster', state: s }, 'paused')
      expect(o.takeover.offered).toBe(false)
      expect(o.cleanup.offered).toBe(s === 'completed')
    }
    const table = restoreEndOffers({ kind: 'table', state: 'running' }, 'paused')
    expect(Object.values(table).some((o) => o.offered)).toBe(false)
  })

  it('offers Take over only for the paused one, and says why for the one that is still running', async () => {
    sw('backup=on')
    backupMockState().restores.unshift(
      { ...base, id: 81, taskId: pausedTask('paused'), kind: 'cluster', state: 'running' },
      { ...base, id: 82, taskId: pausedTask('running'), kind: 'instance', state: 'running' },
      { ...base, id: 83, kind: 'cluster', state: 'completed' },
      { ...base, id: 84, kind: 'cluster', state: 'failed' },
      { ...base, id: 85, kind: 'table', state: 'running' },
    )
    await renderApp('/backup?tab=restore')
    expect(await screen.findByTestId('restore-takeover-81')).toBeInTheDocument()
    expect(screen.getByTestId('restore-resume-81')).toBeInTheDocument()
    expect(screen.getByTestId('restore-rollback-81')).toBeInTheDocument()
    expect(screen.getByTestId('restore-takeover-note-81')).toHaveTextContent(/lost for good/i)
    // still running: nothing to take over, and the row says why
    await screen.findByTestId('restore-why-82')
    expect(screen.queryByTestId('restore-takeover-82')).toBeNull()
    expect(screen.queryByTestId('restore-resume-82')).toBeNull()
    expect(screen.queryByTestId('restore-rollback-82')).toBeNull()
    expect(screen.getByTestId('restore-why-82')).toHaveTextContent(/paused/i)
    // finished: only the old data directories can go; failed and table: none
    expect(screen.getByTestId('restore-cleanup-83')).toBeInTheDocument()
    expect(screen.queryByTestId('restore-takeover-83')).toBeNull()
    for (const id of [84, 85]) {
      expect(screen.queryByTestId(`restore-takeover-${id}`)).toBeNull()
      expect(screen.queryByTestId(`restore-cleanup-${id}`)).toBeNull()
      expect(screen.queryByTestId(`restore-resume-${id}`)).toBeNull()
    }
  })

  it('a restore without a task that can be read does not offer to take it over', async () => {
    sw('backup=on')
    backupMockState().restores.unshift({
      ...base,
      id: 86,
      kind: 'instance',
      state: 'running',
    })
    await renderApp('/backup?tab=restore')
    await screen.findByTestId('restore-why-86')
    expect(screen.queryByTestId('restore-takeover-86')).toBeNull()
    expect(screen.getByTestId('restore-why-86')).toHaveTextContent(/cannot be read/i)
  })

  it('Take over starts the task from the dialog, for an administrator', async () => {
    sw('backup=on')
    backupMockState().restores.unshift({
      ...base,
      id: 87,
      taskId: pausedTask('paused'),
      kind: 'cluster',
      state: 'running',
    })
    const user = userEvent.setup()
    await renderApp('/backup?tab=restore')
    await user.click(await screen.findByTestId('restore-takeover-87'))
    const dlg = within(await screen.findByRole('dialog', { name: /take the restore over/i }))
    expect(dlg.getByText(/lost for good/i)).toBeInTheDocument()
    await user.click(dlg.getByRole('button', { name: /take the restore over/i }))
    expect(await dlg.findByText(/finished/i, undefined, { timeout: 30_000 })).toBeInTheDocument()
  })

  it('a role below administrator sees the button as blocked, with the role that takes it', async () => {
    sw('backup=on')
    backupMockState().restores.unshift({
      ...base,
      id: 88,
      taskId: pausedTask('paused'),
      kind: 'cluster',
      state: 'running',
    })
    await renderApp('/backup?tab=restore', { user: 'ops' })
    const button = await screen.findByTestId('restore-takeover-88')
    expect(button).toHaveAttribute('aria-disabled', 'true')
    expect(button).toHaveAccessibleDescription(/kingres_admin/)
  })
})
