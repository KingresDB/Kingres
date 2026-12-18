// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The drafts of dialogs, after the review of the merge of pull request 94 (release 0.5.3): an acknowledgement or a consent is never
// restored from a draft (a rule in lib/dialog-drafts.ts, so a new dialog cannot forget it), the way back reopens the drain, the replica
// count and the create-database dialogs, a draft is matched by tab and expires, an explicit sign-out leaves none, and the small fixes
// of the same review (hours in the upgrade interval, a retry for a restore task, the retired state of a key, warm-up before its overview).
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { getState } from '@/mocks/http'
import { mockServer } from '@/mocks/server'
import { backupMockState } from '@/mocks/backup'
import { createTask } from '@/mocks/state'
import { applySwitches } from '@/mocks/switches'
import {
  DRAFT_MAX_AGE_MS,
  clearDialogDrafts,
  draftKeys,
  draftOnPath,
  hasDraft,
  neverKept,
  saveDraft,
  startDrafts,
  takeDraft,
  withoutSecrets,
} from '@/lib/dialog-drafts'
import { useSessionStore } from '@/stores/session'
import { readFileSync } from 'node:fs'
import { noDialogDraft } from '@/composables/useDialogDraft'
import { clickRowAction, renderApp } from './helpers'

beforeEach(() => {
  startDrafts()
  clearDialogDrafts()
})
afterEach(() => {
  vi.useRealTimers()
  startDrafts()
  clearDialogDrafts()
})

describe('what a draft never holds: secrets and acknowledgements', () => {
  it('drops every field named like an acknowledgement or a consent, and the ones on the explicit list', () => {
    const kept = withoutSecrets({
      name: 'a',
      ackNoEncryption: true,
      ackPrivateKey: true,
      acknowledgePlainDirectory: true,
      acknowledgeLocalData: true,
      acceptFewerReplicas: true,
      acknowledged: true,
      confirmed: true,
      iAgree: true,
      userConsent: true,
      removeWhenDone: true,
      allowDataLoss: true,
      enableSharding: true,
      nested: { acceptGap: true, visible: 1 },
    })
    expect(kept).toEqual({ name: 'a', nested: { visible: 1 } })
  })

  it('keeps names that only contain the letters, such as a backup or a feedback', () => {
    for (const name of ['backupName', 'feedback', 'stack', 'trackId', 'acknowledgementsCount0']) {
      // the last one starts with "acknowledge" on purpose: a name that begins with the word is an acknowledgement
      expect(neverKept(name)).toBe(name === 'acknowledgementsCount0')
    }
  })
})

describe('a draft is matched by its tab, expires and is not saved after a sign-out', () => {
  it('two dialogs of one path on two tabs are not confused', () => {
    saveDraft({
      key: 'create-repository',
      title: 'R',
      path: '/backup',
      tab: 'repositories',
      values: { a: 1 },
    })
    saveDraft({
      key: 'schedule:new',
      title: 'S',
      path: '/backup',
      tab: 'schedules',
      values: { a: 1 },
    })
    expect(draftOnPath('/backup?tab=schedules')?.key).toBe('schedule:new')
    expect(draftOnPath('/backup?tab=repositories')?.key).toBe('create-repository')
    // no tab is the tab 'default': neither draft belongs to it
    expect(draftOnPath('/backup')).toBeNull()
    saveDraft({ key: 'x', title: 'X', path: '/backup', tab: 'default', values: { a: 1 } })
    expect(draftOnPath('/backup')?.key).toBe('x')
    expect(draftOnPath('/backup?tab=schedules')?.key).toBe('schedule:new')
    expect(draftOnPath('/databases')).toBeNull()
  })

  it('is forgotten after thirty minutes', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-18T10:00:00Z'))
    saveDraft({ key: 'k', title: 'T', path: '/p', values: { a: 1 } })
    saveDraft({ key: 'j', title: 'T', path: '/p', values: { a: 1 } })
    vi.setSystemTime(Date.now() + DRAFT_MAX_AGE_MS - 1000)
    expect(hasDraft('k')).toBe(true)
    vi.setSystemTime(Date.now() + 2000)
    expect(hasDraft('k')).toBe(false)
    expect(draftOnPath('/p')).toBeNull()
    expect(takeDraft('j')).toBeNull()
  })

  it('an explicit sign-out clears the drafts and a dialog that unmounts after it saves none', async () => {
    saveDraft({ key: 'k', title: 'T', path: '/p', values: { a: 1 } })
    await renderApp('/databases')
    const session = useSessionStore()
    await session.signOut()
    expect(hasDraft('k')).toBe(false)
    saveDraft({ key: 'late', title: 'T', path: '/p', values: { a: 1 } })
    expect(hasDraft('late')).toBe(false)
    // the next sign-in goes through adopt(), which must accept drafts again
    await session.signIn('admin', 'demo-password')
    saveDraft({ key: 'next', title: 'T', path: '/p', values: { a: 1 } })
    expect(hasDraft('next')).toBe(true)
  })
})

describe('a different person after the session ended', () => {
  it('does not find the drafts of the one before (end(), then another user signs in)', async () => {
    await renderApp('/databases')
    const session = useSessionStore()
    saveDraft({ key: 'k', title: 'T', path: '/p', values: { a: 1 } })
    session.end()
    expect(hasDraft('k')).toBe(true) // an expired session of the same person keeps it
    await session.signIn('ops', 'demo-password')
    expect(hasDraft('k')).toBe(false)
  })
})

describe('Edit database: an irreversible switch is not restored', () => {
  it('"Turn on sharding" is unticked after the trip', async () => {
    getState().databases.find((x) => x.info.name === 'shop')!.info.sharding.enabled = false
    const user = userEvent.setup()
    const { router } = await renderApp('/databases/shop')
    await user.click(await screen.findByRole('button', { name: 'Edit settings' }))
    const dlg = within(await screen.findByRole('dialog', { name: /edit shop/i }))
    const box = await dlg.findByRole('checkbox', { name: /turn on sharding/i })
    await user.click(box)
    expect(box).toBeChecked()
    await router.push({ path: '/settings', query: { from: '/databases/shop' } })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(takeDraft('edit-database:shop')?.values).not.toHaveProperty('enableSharding')
  })
})

describe('the way back opens a dialog only when its action is offered and a draft exists', () => {
  it('does not open Drain for a crafted link without a draft', async () => {
    const { router } = await renderApp('/servers/10.0.0.13?resume=drain-server:10.0.0.13')
    await screen.findByTestId('drain-server')
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(router.currentRoute.value.path).toBe('/servers/10.0.0.13')
  })

  it('does not open Drain for a server that no longer offers it, on either page', async () => {
    const srv = getState().servers.find((x) => x.id === '10.0.0.13')!
    srv.shouldHaveShards = false
    saveDraft({ key: 'drain-server:10.0.0.13', title: 'Drain', path: '/servers', values: {} })
    await renderApp('/servers?resume=drain-server:10.0.0.13')
    await screen.findByTestId('server-row-10.0.0.13')
    expect(screen.queryByRole('dialog')).toBeNull()
    clearDialogDrafts()
    saveDraft({
      key: 'drain-server:10.0.0.13',
      title: 'Drain',
      path: '/servers/10.0.0.13',
      values: {},
    })
    await renderApp('/servers/10.0.0.13?resume=drain-server:10.0.0.13')
    await screen.findAllByText(/10\.0\.0\.13/)
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('does not open the replica count for a link without a draft', async () => {
    await renderApp('/replication?resume=replica-count')
    await screen.findByRole('button', { name: /change the replica count|replica count/i })
    expect(screen.queryByRole('dialog')).toBeNull()
  })
})

describe('Drain server: the way back reopens the dialog, and the acknowledgements are asked again', () => {
  it('goes to a step and back from the return bar', async () => {
    const user = userEvent.setup()
    const { router } = await renderApp('/servers')
    const row = await screen.findByTestId('server-row-10.0.0.13')
    await clickRowAction(user, row, /drain/i)
    let dlg = within(await screen.findByRole('dialog', { name: /drain server 10\.0\.0\.13/i }))
    const remove = await dlg.findByRole('checkbox', {
      name: /remove the server when it owns no bucket/i,
    })
    await user.click(remove)
    await router.push({ path: '/replication', query: { from: '/servers' } })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    // a consent was ticked and the form was left: a draft exists, with no consent in it
    expect(hasDraft('drain-server:10.0.0.13')).toBe(true)
    expect(await screen.findByTestId('return-draft')).toHaveTextContent(
      /drain server 10\.0\.0\.13/i,
    )
    await user.click(screen.getByTestId('return-link'))
    await waitFor(() => expect(router.currentRoute.value.path).toBe('/servers'))
    dlg = within(await screen.findByRole('dialog', { name: /drain server 10\.0\.0\.13/i }))
    expect(
      await dlg.findByRole('checkbox', { name: /remove the server when it owns no bucket/i }),
    ).not.toBeChecked()
    expect(dlg.getByTestId('draft-restored')).toHaveTextContent(/acknowledgements are never kept/i)
    expect(router.currentRoute.value.query.resume).toBeUndefined()
    expect(hasDraft('drain-server:10.0.0.13')).toBe(false)
  })

  it('the page of one server reopens the drain with ?resume=', async () => {
    saveDraft({
      key: 'drain-server:10.0.0.13',
      title: 'Drain server 10.0.0.13',
      path: '/servers/10.0.0.13',
      values: {},
    })
    const { router } = await renderApp('/servers/10.0.0.13?resume=drain-server:10.0.0.13')
    expect(await screen.findByRole('dialog', { name: /drain server 10\.0\.0\.13/i })).toBeVisible()
    await waitFor(() => expect(router.currentRoute.value.query.resume).toBeUndefined())
  })
})

describe('Replica count: the way back reopens the dialog with the number', () => {
  it('goes away and comes back', async () => {
    const user = userEvent.setup()
    const { router } = await renderApp('/replication')
    await user.click(
      await screen.findByRole('button', { name: /change the replica count|replica count/i }),
    )
    let dlg = within(await screen.findByRole('dialog', { name: /replica count/i }))
    const field = await dlg.findByRole('spinbutton')
    await user.clear(field)
    await user.type(field, '3')
    await router.push({ path: '/servers', query: { from: '/replication' } })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(hasDraft('replica-count')).toBe(true)
    await user.click(await screen.findByTestId('return-link'))
    await waitFor(() => expect(router.currentRoute.value.path).toBe('/replication'))
    dlg = within(await screen.findByRole('dialog', { name: /replica count/i }))
    expect(await dlg.findByRole('spinbutton')).toHaveValue(3)
    expect(dlg.getByTestId('draft-restored')).toBeInTheDocument()
    expect(router.currentRoute.value.query.resume).toBeUndefined()
  })
})

describe('Create database for a mirror keeps nothing', () => {
  it('the handle of a dialog that no page can reopen keeps nothing and restores nothing', async () => {
    const h = noDialogDraft()
    expect(h.restored.value).toBe(false)
    h.rebase()
    h.discard()
    const run = async (n: number): Promise<number> => n + 1
    expect(await h.guard(run)(1)).toBe(2)
    expect(draftKeys.value).toEqual([])
  })

  it('the create-database dialog takes that handle when it has a name to start with (the guide of a mirror)', () => {
    const source = readFileSync('src/components/CreateDatabaseDialog.vue', 'utf8')
    expect(source).toMatch(/props\.initialName\s*\?\s*noDialogDraft\(\)/)
  })
})

describe('Backup repository: acknowledgements are asked again', () => {
  beforeEach(() => {
    applySwitches(new URLSearchParams('backup=on'), getState())
  })

  it('"no encryption" comes back as chosen, its acknowledgement does not', async () => {
    const user = userEvent.setup()
    const { router } = await renderApp('/backup?tab=repositories')
    await user.click(await screen.findByRole('button', { name: /add a repository/i }))
    let dlg = within(await screen.findByRole('dialog', { name: 'Add a repository' }))
    await user.type(await dlg.findByRole('textbox', { name: /^Name/ }), 'offsite')
    await user.click(dlg.getByRole('radio', { name: /not sealed|no encryption|none/i }))
    await user.click(await dlg.findByRole('checkbox', { name: /i understand/i }))
    await router.push({ path: '/tasks', query: { from: '/backup?tab=repositories' } })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    const draft = takeDraft('create-repository')
    expect(draft?.values.name).toBe('offsite')
    expect(draft?.values.encryption).toBe('none')
    expect(Object.keys(draft?.values ?? {}).filter((k) => /^ack/.test(k))).toEqual([])
    expect(draft?.tab).toBe('repositories')
    saveDraft(draft!)
    await router.push('/backup?tab=repositories&resume=create-repository')
    dlg = within(await screen.findByRole('dialog', { name: 'Add a repository' }))
    expect(await dlg.findByRole('textbox', { name: /^Name/ })).toHaveValue('offsite')
    expect(await dlg.findByRole('checkbox', { name: /i understand/i })).not.toBeChecked()
    expect(dlg.getByTestId('draft-restored')).toHaveTextContent(/acknowledgements are never kept/i)
  })
})

describe('the small fixes of the same review', () => {
  it('the upgrade interval is said in hours below two days, not as a long fraction of a day', async () => {
    mockServer.use(
      http.get('*/api/v1/upgrade/settings', () =>
        HttpResponse.json({ checkEnabled: true, checkIntervalSeconds: 3600, fetchEnabled: false }),
      ),
    )
    await renderApp('/settings/upgrade')
    const state = await screen.findByTestId('upgrade-settings-state')
    await waitFor(() => expect(state).toHaveTextContent(/about every 1 hour\./))
    expect(state.textContent).not.toMatch(/0\.04/)
  })
})

describe('a restore whose task cannot be read, a key that stays trusted, warm-up before its overview', () => {
  it('offers to read the task again, and the buttons come back when it is read', async () => {
    applySwitches(new URLSearchParams('backup=on'), getState())
    const t = createTask(getState(), {
      kind: 'backup.restore.cluster',
      subject: { type: 'cluster', id: 'backup-restore' },
      steps: ['Promote the groups'],
      apply: () => {},
      durationMs: 600_000,
    })
    getState().tasks.find((x) => x.task.id === t.id)!.task.state = 'paused'
    backupMockState().restores.unshift({
      id: 91,
      taskId: t.id,
      kind: 'cluster',
      state: 'running',
      target: {},
      plan: {},
      startedAt: null,
      finishedAt: null,
      report: null,
      createdAt: '2026-12-01T10:00:00Z',
      requestedBy: 'admin',
    } as never)
    let failing = true
    mockServer.use(
      http.get(`*/api/v1/tasks/${t.id}`, ({ request }) => {
        void request
        if (failing)
          return HttpResponse.json(
            { type: 'about:blank', title: 'x', status: 500, code: 'internal', detail: 'no' },
            { status: 500 },
          )
        return undefined
      }),
    )
    const user = userEvent.setup()
    await renderApp('/backup?tab=restore')
    const retry = await screen.findByTestId('restore-task-retry-91')
    expect(screen.queryByTestId('restore-resume-91')).toBeNull()
    failing = false
    await user.click(retry)
    expect(await screen.findByTestId('restore-resume-91')).toBeInTheDocument()
    expect(screen.queryByTestId('restore-task-error-91')).toBeNull()
  })

  it('says that a key is still trusted when the request did not retire it, and keeps the dialog', async () => {
    mockServer.use(
      http.post('*/api/v1/upgrade/keys/:fp/retire', () =>
        HttpResponse.json({ fingerprint: 'aaaaaaaa', state: 'trusted' }),
      ),
    )
    const user = userEvent.setup()
    await renderApp('/settings/upgrade')
    await user.click(await screen.findByTestId('upgrade-retire-aaaaaaaa'))
    const dialog = within(await screen.findByRole('dialog', { name: 'Retire a release key' }))
    await user.type(dialog.getByTestId('retire-statement'), 'statement')
    await user.click(dialog.getByTestId('retire-confirm'))
    expect(await dialog.findByTestId('retire-still')).toHaveTextContent(/trusted/)
    expect(screen.getByRole('dialog', { name: 'Retire a release key' })).toBeInTheDocument()
  })

  it('sends the master switch with the part when the overview is not read yet', async () => {
    let body: unknown = null
    mockServer.use(
      http.get('*/api/v1/warmup', async () => {
        await new Promise((r) => setTimeout(r, 400))
        return undefined
      }),
      http.patch('*/api/v1/warmup/settings', async ({ request }) => {
        body = await request.json()
        return undefined
      }),
    )
    const user = userEvent.setup()
    await renderApp('/warmup?tab=tables')
    await user.click(await screen.findByTestId('warmup-part-off-on'))
    await waitFor(() => expect(body).not.toBeNull())
    expect((body as { enabled?: boolean }).enabled).toBe(true)
  })
})
