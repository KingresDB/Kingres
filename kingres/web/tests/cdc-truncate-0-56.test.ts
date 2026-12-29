// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The page of a mirror (contract 0.55.0, phase 25) and its management panel (decision P25-6): what the mirror does when the source truncates
// a table, changed in both directions on a running mirror with who and when shown; "not applicable" for a connector that reports no truncates;
// a table blocked by a truncate with its three choices and the header "paused because a table is blocked"; the note of decision P25-16 for a
// reference table; the actions and their confirmation texts.
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { getState } from '@/mocks/http'
import { cdcOf, plantGuardBroken, plantTruncate, seedMirror } from '@/mocks/cdc'
import { mockServer } from '@/mocks/server'
import { endpoints } from '@/api/endpoints'
import { renderApp } from './helpers'

const requests: { method: string; path: string; body: unknown }[] = []
mockServer.events.on('request:start', async ({ request }) => {
  const path = new URL(request.url).pathname
  if (request.method !== 'GET' && path.includes('/cdc/'))
    requests.push({
      method: request.method,
      path,
      body: await request
        .clone()
        .json()
        .catch(() => null),
    })
})
beforeEach(() => {
  requests.length = 0
})

const panel = async () => within(await screen.findByTestId('truncate-panel'))
const rec = (id: number) => cdcOf(getState()).mirrors.find((x) => x.m.mirrorId === id)!

describe('the management panel: when the source truncates a table', () => {
  it('shows block by default with what it does, and changes the whole mirror to apply and back while it runs', async () => {
    const user = userEvent.setup()
    const { mirrorId } = seedMirror(getState())
    await renderApp(`/mirrors/${mirrorId}`)
    let p = await panel()
    expect(p.getByTestId('truncate-current-value')).toHaveTextContent('block it and ask')
    expect(p.getByTestId('truncate-never-changed')).toBeInTheDocument()
    expect(p.getByText(/pauses the mirror every time/i)).toBeInTheDocument()
    expect(
      p.getByText(/an accidental truncate on the source empties the copy too/i),
    ).toBeInTheDocument()
    expect(p.getByTestId('tp-save')).toHaveAttribute('aria-disabled', 'true')

    await user.click(p.getByTestId('tp-apply'))
    await user.click(p.getByTestId('tp-save'))
    expect(await p.findByTestId('truncate-saved')).toBeInTheDocument()
    expect(requests.at(-1)).toMatchObject({ method: 'PATCH', body: { onTruncate: 'apply' } })
    expect(rec(mirrorId).m.onTruncate).toBe('apply')
    p = await panel()
    await waitFor(() =>
      expect(p.getByTestId('truncate-current-value')).toHaveTextContent('apply it'),
    )
    expect(p.getByTestId('truncate-changed-by')).toHaveTextContent(/changed by admin on /i)

    await user.click(p.getByTestId('tp-block'))
    await user.click(p.getByTestId('tp-save'))
    await waitFor(() => expect(rec(mirrorId).m.onTruncate).toBe('block'))
    expect(requests.at(-1)).toMatchObject({ body: { onTruncate: 'block' } })
    await waitFor(() =>
      expect(p.getByTestId('truncate-current-value')).toHaveTextContent('block it and ask'),
    )
  })

  it('changes one table to apply, sending only that table, and shows it after a reload of the page', async () => {
    const user = userEvent.setup()
    const { mirrorId } = seedMirror(getState(), {
      tables: [
        { schema: 'public', table: 'orders' },
        { schema: 'public', table: 'staging' },
      ],
    })
    await renderApp(`/mirrors/${mirrorId}`)
    const p = await panel()
    await user.selectOptions(await p.findByTestId('tp-table-public.staging'), 'apply')
    await user.click(p.getByTestId('tp-save'))
    await p.findByTestId('truncate-saved')
    expect(requests.at(-1)).toMatchObject({
      body: { tables: [{ schema: 'public', table: 'staging', onTruncate: 'apply' }] },
    })
    expect((requests.at(-1)!.body as Record<string, unknown>).onTruncate).toBeUndefined()
    expect(rec(mirrorId).tables.find((t) => t.sourceTable === 'staging')?.onTruncate).toBe('apply')
    // the journal says who and when
    const e = rec(mirrorId).events.find((x) => x.code === 'settings_changed')!
    expect(e.detail).toMatchObject({ by: 'admin' })
  })

  it('works on a paused mirror too, and says it has no meaning in a state where it is refused', async () => {
    const user = userEvent.setup()
    const paused = seedMirror(getState(), { state: 'paused' })
    await renderApp(`/mirrors/${paused.mirrorId}`)
    let p = await panel()
    await user.click(p.getByTestId('tp-apply'))
    await user.click(p.getByTestId('tp-save'))
    await p.findByTestId('truncate-saved')
    expect(rec(paused.mirrorId).m.onTruncate).toBe('apply')
    p = await panel()
    expect(p.queryByTestId('truncate-not-running')).toBeNull()
  })

  it('is read-only in a state where the server refuses it', async () => {
    const stopped = seedMirror(getState(), { state: 'stopped' })
    await renderApp(`/mirrors/${stopped.mirrorId}`)
    const p = await panel()
    expect(p.getByTestId('truncate-not-running')).toHaveTextContent(
      /no meaning in the state "stopped"/i,
    )
    expect(p.getByTestId('tp-block')).toBeDisabled()
    expect(p.getByTestId('tp-save')).toHaveAttribute('aria-disabled', 'true')
  })

  it('says "not applicable" for a source whose connector reports no truncates', async () => {
    const { mirrorId } = seedMirror(getState(), { kind: 'sqlserver' })
    await renderApp(`/mirrors/${mirrorId}`)
    const p = await panel()
    expect(p.getByTestId('truncate-not-applicable')).toHaveTextContent(
      /not applicable.*reports no truncates.*truncate_not_seen/is,
    )
    expect(p.queryByTestId('tp-block')).toBeNull()
  })

  it('does not let a kingres_ops account change it, and says which role it needs', async () => {
    const { mirrorId } = seedMirror(getState())
    await renderApp(`/mirrors/${mirrorId}`, { user: 'ops' })
    const p = await panel()
    await userEvent.setup().click(p.getByTestId('tp-apply'))
    const save = p.getByTestId('tp-save')
    expect(save).toHaveAttribute('aria-disabled', 'true')
    expect(save).toHaveTextContent(/requires the kingres_admin cluster role/i)
    await userEvent.setup().click(save)
    expect(requests.filter((r) => r.method === 'PATCH')).toHaveLength(0)
  })
})

describe('a table blocked by a truncate', () => {
  async function blocked(state: 'streaming' | 'paused' = 'streaming') {
    const { mirrorId } = seedMirror(getState(), {
      tables: [
        { schema: 'public', table: 'orders' },
        { schema: 'public', table: 'items' },
      ],
      state,
    })
    plantTruncate(getState(), mirrorId, 'public', 'orders')
    await renderApp(`/mirrors/${mirrorId}`)
    return mirrorId
  }

  it('says the mirror is paused because a table is blocked and offers the three choices', async () => {
    await blocked()
    expect(await screen.findByTestId('mirror-paused-blocked')).toHaveTextContent(
      /paused because a table is blocked.*public\.orders/is,
    )
    const row = within(await screen.findByTestId('mt-truncated-public.orders'))
    expect(row.getByText(/the source truncated this table/i)).toBeInTheDocument()
    expect(row.getByRole('button', { name: /apply the truncate now/i })).toBeInTheDocument()
    expect(row.getByRole('button', { name: /copy the table again/i })).toBeInTheDocument()
    expect(row.getByRole('button', { name: /stop mirroring the table/i })).toBeInTheDocument()
    // a plain resume would block again at once: it says why
    expect(screen.getByTestId('ma-resume')).toHaveAttribute('aria-disabled', 'true')
    expect(screen.getByTestId('ma-resume')).toHaveTextContent(/decide the table first/i)
  })

  it('applies the truncate now: the table is mirrored again and the mirror streams', async () => {
    const user = userEvent.setup()
    const id = await blocked()
    await user.click(await screen.findByTestId('mt-apply-public.orders'))
    await user.click(
      within(await screen.findByRole('dialog')).getByRole('button', {
        name: /^apply the truncate$/i,
      }),
    )
    await waitFor(() => expect(rec(id).tables[0]!.state).toBe('mirrored'))
    expect(requests.at(-1)!.path).toMatch(/\/tables\/public\/orders\/apply-truncate$/)
    await waitFor(() => expect(rec(id).m.state).toBe('streaming'))
    await waitFor(() => expect(screen.queryByTestId('mt-truncated-public.orders')).toBeNull())
  })

  it('stops mirroring the table: it is left out and the mirror streams', async () => {
    const user = userEvent.setup()
    const id = await blocked()
    await user.click(await screen.findByTestId('mt-blocked-exclude-public.orders'))
    await user.click(
      within(await screen.findByRole('dialog')).getByRole('button', { name: /^leave it out$/i }),
    )
    await waitFor(() => expect(rec(id).tables[0]!.state).toBe('excluded'))
    expect(requests.at(-1)!.path).toMatch(/\/exclude$/)
    await waitFor(() => expect(rec(id).m.state).toBe('streaming'))
  })

  it('copies the table again: says it is empty and then partial, asks the sentence, and acknowledges the table', async () => {
    const user = userEvent.setup()
    const id = await blocked()
    await user.click(await screen.findByTestId('mt-blocked-resnapshot-public.orders'))
    const d = within(await screen.findByRole('dialog'))
    expect(d.getByTestId('resnapshot-warning')).toHaveTextContent(
      /empty and then partial for readers/i,
    )
    const confirm = d.getByRole('button', { name: /^copy again$/i })
    expect(confirm).toBeDisabled()
    await user.type(d.getByLabelText(/type .*copy the tables again/i), 'copy the tables again')
    await user.click(confirm)
    await waitFor(() => expect(rec(id).tables[0]!.state).toBe('mirrored'))
    expect(requests.find((r) => r.path.endsWith('/resnapshot'))!.body).toEqual({
      tables: ['public.orders'],
      confirm: 'copy the tables again',
      acknowledge: ['table_unavailable:public.orders'],
    })
  })
})

describe('a source that cannot copy a table again', () => {
  it('offers no copy again, names the new mirror instead, and the server refuses the request', async () => {
    const { mirrorId } = seedMirror(getState(), { kind: 'mysql' })
    await renderApp(`/mirrors/${mirrorId}`)
    expect(await screen.findByTestId('ma-no-copy')).toHaveTextContent(/new mirror/i)
    expect(screen.queryByTestId('ma-resnapshot')).not.toBeInTheDocument()
    expect(screen.queryByTestId('mt-resnapshot-public.orders')).not.toBeInTheDocument()
    await expect(
      endpoints.resnapshotCdcMirror(mirrorId, {
        confirm: 'copy the tables again',
        acknowledge: [],
      }),
    ).rejects.toMatchObject({ code: 'runner_unavailable' })
    expect(rec(mirrorId).m.state).toBe('streaming')
  })
})

describe('the page of a mirror', () => {
  it('shows the state, the lag, one row per table and the journal; the guard is in place', async () => {
    const { mirrorId } = seedMirror(getState())
    await renderApp(`/mirrors/${mirrorId}`)
    expect(await screen.findByTestId('mirror-state')).toHaveTextContent(/streaming/i)
    expect(screen.getByTestId('mirror-lag')).toHaveTextContent('1.5 s')
    expect(
      await within(screen.getByTestId('mirror-tables')).findAllByText('public.orders'),
    ).not.toHaveLength(0)
    expect(screen.getByTestId('guard-ok')).toBeInTheDocument()
  })

  it('says the guard is broken when the journal says so, and repairs it after the sentence', async () => {
    const user = userEvent.setup()
    const { mirrorId } = seedMirror(getState())
    plantGuardBroken(getState(), mirrorId)
    await renderApp(`/mirrors/${mirrorId}`)
    expect(await screen.findByTestId('guard-broken')).toBeInTheDocument()
    await user.click(screen.getByTestId('ma-repair'))
    const d = within(await screen.findByRole('dialog'))
    await user.type(d.getByLabelText(/type .*repair the guard/i), 'repair the guard')
    await user.click(d.getByRole('button', { name: /^repair the guard$/i }))
    await waitFor(() => expect(rec(mirrorId).guard).toBe('ok'))
    expect(requests.find((r) => r.path.endsWith('/guard/repair'))!.body).toEqual({
      confirm: 'repair the guard',
    })
  })

  it('says the note of decision P25-16 where a reference table is listed (tables and guard)', async () => {
    const { mirrorId } = seedMirror(getState(), {
      tables: [{ schema: 'public', table: 'countries', kind: 'reference' }],
    })
    await renderApp(`/mirrors/${mirrorId}`)
    const notes = await screen.findAllByTestId('cdc-reference-note')
    expect(notes.length).toBe(2)
    for (const n of notes)
      expect(n).toHaveTextContent(
        'A reference table is protected only by its privileges: no trigger can be made on it. Do not grant write privileges on it to any role and do not make a role a member of pg_write_all_data; the cluster raises the alert "A mirrored reference table can be written by a role" when one can.',
      )
  })

  it('pauses and resumes a mirror', async () => {
    const user = userEvent.setup()
    const { mirrorId } = seedMirror(getState())
    await renderApp(`/mirrors/${mirrorId}`)
    await user.click(await screen.findByTestId('ma-pause'))
    await waitFor(() => expect(rec(mirrorId).m.state).toBe('paused'))
    await user.click(await screen.findByTestId('ma-resume'))
    await waitFor(() => expect(rec(mirrorId).m.state).toBe('streaming'))
  })

  it('stops a mirror only after the sentence, with the choice to keep or drop the tables', async () => {
    const user = userEvent.setup()
    const { mirrorId } = seedMirror(getState())
    await renderApp(`/mirrors/${mirrorId}`)
    await user.click(await screen.findByTestId('ma-stop'))
    const d = within(await screen.findByRole('dialog'))
    await user.click(d.getByTestId('stop-drop'))
    const go = d.getByRole('button', { name: /^stop the mirror$/i })
    expect(go).toBeDisabled()
    await user.type(d.getByLabelText(/type .*stop the mirror/i), 'stop the mirror')
    await user.click(go)
    await waitFor(() => expect(rec(mirrorId).m.state).toBe('stopped'))
    expect(requests.find((r) => r.path.endsWith('/stop'))!.body).toEqual({
      tables: 'drop',
      confirm: 'stop the mirror',
    })
  })

  it('releases the tables of an orphan guard after the sentence', async () => {
    const user = userEvent.setup()
    const { mirrorId } = seedMirror(getState())
    await renderApp(`/mirrors/${mirrorId}`)
    await user.click(await screen.findByTestId('ma-release'))
    const d = within(await screen.findByRole('dialog'))
    await user.type(d.getByTestId('release-tables'), 'public.old_orders')
    await user.type(d.getByLabelText(/type .*release the tables/i), 'release the tables')
    await user.click(d.getByRole('button', { name: /^release the tables$/i }))
    await waitFor(() => expect(requests.find((r) => r.path.endsWith('/cdc/release'))).toBeDefined())
    expect(requests.find((r) => r.path.endsWith('/cdc/release'))!.body).toEqual({
      databaseName: 'shop',
      tables: ['public.old_orders'],
      confirm: 'release the tables',
    })
  })
})
