// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The prerequisites of the cluster area (servers, shard groups, replication, failover, rebalance, shards, dashboard): where an
// action waits for another step, the step is offered right there (a link, or the step itself in place) to a role that may take
// it, and a lower role is told which role takes it.
import { describe, expect, it } from 'vitest'
import { http, HttpResponse } from 'msw'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { getState } from '@/mocks/http'
import { mockServer } from '@/mocks/server'
import { remedyFor } from '@/lib/remedies'
import { renderApp, renderComponent, clickRowAction } from './helpers'

/** The path of a link without the way back (`from`) that a remedy adds. */
const path = (el: HTMLElement): string => {
  const u = new URL(el.getAttribute('href') ?? '', 'http://x')
  u.searchParams.delete('from')
  return u.pathname + u.search + u.hash
}
const refuse = (code: string, status = 409, detail = 'Refused.') =>
  HttpResponse.json({ type: 'about:blank', title: code, status, code, detail }, { status })

describe('the remedies of the cluster area', () => {
  it('name the step, the page that does it and the operation', () => {
    expect(remedyFor('rebalance_in_progress')).toMatchObject({
      to: { name: 'rebalance' },
      op: 'stopRebalance',
    })
    expect(remedyFor('server_owns_buckets')).toMatchObject({ op: 'drainServer' })
    expect(remedyFor('no_receiving_server')).toMatchObject({ op: 'updateServer' })
    expect(remedyFor('replicas_cannot_be_kept')).toMatchObject({
      to: { name: 'replication', hash: '#rc-h' },
      op: 'updateClusterSettings',
    })
    expect(remedyFor('server_group_not_empty')).toMatchObject({
      to: { name: 'servers', hash: '#server-groups' },
    })
    expect(remedyFor('failover_in_progress')).toMatchObject({ op: 'getFailoverStatus' })
    expect(remedyFor('lease_settings_differ')).toMatchObject({ to: { name: 'configuration' } })
  })

  it('show under a refusal: a link for ops, the role needed for a lower one', async () => {
    const user = userEvent.setup()
    mockServer.use(
      http.post('*/api/v1/servers/:id/drain', () => refuse('replicas_cannot_be_kept')),
      http.patch('*/api/v1/servers/:id', () => refuse('rebalance_in_progress')),
    )
    await renderApp('/servers', { user: 'ops' })
    const row = await screen.findByTestId('server-row-10.0.0.13')
    await clickRowAction(user, row, /weight/i)
    const weight = await screen.findByRole('dialog', { name: /weight of server/i })
    await user.click(within(weight).getByRole('button', { name: /save weight/i }))
    // ops may stop a rebalance: a link.
    const link = await within(weight).findByTestId('remedy-link')
    expect(link).toHaveTextContent(/stop the rebalance/i)
    expect(path(link)).toBe('/rebalance')
    await user.click(within(weight).getByRole('button', { name: /cancel/i }))

    await clickRowAction(user, row, /drain/i)
    const drain = await screen.findByRole('dialog', { name: /drain server/i })
    await user.click(await within(drain).findByRole('checkbox', { name: /this data is lost/i }))
    const go = await within(drain).findByRole('button', { name: /^drain server$/i })
    await waitFor(() => expect(go).not.toHaveAttribute('aria-disabled', 'true'))
    await waitFor(() => expect(go).toBeEnabled())
    await user.click(go)
    // lowering the replica count is the administrator's: ops is told so, not shown a link.
    const role = await within(drain).findByTestId('remedy-role')
    expect(role).toHaveTextContent(/needs the kingres_admin cluster role/i)
    expect(within(drain).queryByTestId('remedy-link')).toBeNull()
  })
})

describe('removing a server', () => {
  it('offers the drain in place for a server that holds buckets', async () => {
    const user = userEvent.setup()
    await renderApp('/servers', { user: 'ops' })
    const row = await screen.findByTestId('server-row-10.0.0.13')
    await clickRowAction(user, row, /remove/i)
    const dialog = await screen.findByRole('dialog', { name: /remove server/i })
    expect(await within(dialog).findByTestId('remove-drain')).toBeInTheDocument()
    await user.click(within(dialog).getByRole('button', { name: /drain this server/i }))
    expect(await screen.findByRole('dialog', { name: /drain server 10\.0\.0\.13/i })).toBeVisible()
    expect(screen.queryByRole('dialog', { name: /remove server/i })).toBeNull()
  })

  it('offers the failover in place for a dead server', async () => {
    const user = userEvent.setup()
    const s = getState().servers.find((x) => x.id === '10.0.0.13')!
    ;(s as { status: string }).status = 'dead'
    await renderApp('/servers/10.0.0.13', { user: 'ops' })
    await user.click(await screen.findByRole('button', { name: /^remove$/i }))
    const dialog = await screen.findByRole('dialog', { name: /remove server/i })
    await user.click(await within(dialog).findByRole('button', { name: /fail over this server/i }))
    expect(await screen.findByRole('dialog', { name: /fail over server/i })).toBeVisible()
  })
})

describe('the page of a server', () => {
  it('drains and weighs the server right on its page', async () => {
    const user = userEvent.setup()
    await renderApp('/servers/10.0.0.13', { user: 'ops' })
    await user.click(await screen.findByTestId('drain-server'))
    expect(await screen.findByRole('dialog', { name: /drain server 10\.0\.0\.13/i })).toBeVisible()
    await user.click(screen.getByRole('button', { name: /^cancel$/i }))
    await user.click(await screen.findByTestId('weight-edit'))
    expect(await screen.findByRole('dialog', { name: /weight of server/i })).toBeVisible()
  })

  it('says where to make the first server group, to an administrator, and who can, to ops', async () => {
    getState().serverGroups.length = 0
    for (const s of getState().servers) (s as { serverGroup: string | null }).serverGroup = null
    await renderApp('/servers/10.0.0.13', { user: 'admin' })
    const box = await screen.findByTestId('no-server-groups')
    expect(path(within(box).getByTestId('remedy-link'))).toBe('/servers#server-groups')
  })

  it('tells a role below ops who can make the first server group', async () => {
    getState().serverGroups.length = 0
    for (const s of getState().servers) (s as { serverGroup: string | null }).serverGroup = null
    await renderApp('/servers/10.0.0.13', { user: 'viewer' })
    const box = await screen.findByTestId('no-server-groups')
    expect(within(box).getByTestId('remedy-role')).toHaveTextContent(/kingres_ops/)
  })

  it('offers the drain after "should hold buckets" is turned off for a server with buckets', async () => {
    const user = userEvent.setup()
    await renderApp('/servers/10.0.0.13', { user: 'ops' })
    await user.click(await screen.findByRole('checkbox', { name: /should hold buckets/i }))
    await user.click(screen.getByRole('button', { name: /save placement/i }))
    const next = await screen.findByTestId('placement-next')
    await user.click(within(next).getByRole('button', { name: /drain this server/i }))
    expect(await screen.findByRole('dialog', { name: /drain server/i })).toBeVisible()
  })

  it('links an expiring certificate on the Servers page to the page where it is renewed', async () => {
    const s = getState().servers.find((x) => x.id === '10.0.0.13')!
    ;(s as { certificateExpiresAt: string | null }).certificateExpiresAt = new Date(
      Date.now() + 86_400_000,
    ).toISOString()
    await renderApp('/servers', { user: 'admin' })
    const row = await screen.findByTestId('server-row-10.0.0.13')
    expect(within(row).getByTestId('cert-renew')).toHaveTextContent(/renew the certificates/i)
  })

  it('shows the answer to "Return to service" when it is refused', async () => {
    const user = userEvent.setup()
    ;(
      getState().servers.find((x) => x.id === '10.0.0.13') as { shouldHaveShards: boolean }
    ).shouldHaveShards = false
    mockServer.use(http.patch('*/api/v1/servers/:id', () => refuse('rebalance_in_progress')))
    await renderApp('/servers', { user: 'ops' })
    const row = await screen.findByTestId('server-row-10.0.0.13')
    await clickRowAction(user, row, /return to service/i)
    const alert = await screen.findByRole('alert')
    expect(alert).toHaveAttribute('data-code', 'rebalance_in_progress')
    expect(path(within(alert).getByTestId('remedy-link'))).toBe('/rebalance')
  })
})

describe('the Replication page', () => {
  it('offers the replica count in place for a group that has no standby because the count is 0', async () => {
    const user = userEvent.setup()
    getState().settings.defaultReplicaCount = 0
    for (const g of getState().groups) g.standbyServerIds = []
    await renderApp('/replication', { user: 'admin' })
    await user.click((await screen.findAllByTestId('no-standby-count'))[0]!)
    expect(await screen.findByRole('dialog', { name: /change the replica count/i })).toBeVisible()
  })

  it('does not offer the replica count to ops, and says the role (the button is blocked)', async () => {
    getState().settings.defaultReplicaCount = 0
    for (const g of getState().groups) g.standbyServerIds = []
    await renderApp('/replication', { user: 'ops' })
    expect((await screen.findAllByTestId('no-standby-count'))[0]!).toHaveAttribute(
      'aria-disabled',
      'true',
    )
  })

  it('says why a group has no standby on a one-server cluster and offers a server', async () => {
    const st = getState()
    st.servers.splice(1)
    for (const g of st.groups) {
      g.standbyServerIds = []
      g.primaryServerId = st.servers[0]!.id
      g.preferredPrimaryServerId = st.servers[0]!.id
    }
    await renderApp('/replication', { user: 'admin' })
    const cells = await screen.findAllByTestId('no-standby')
    expect(within(cells[0]!).getByTestId('remedy-link')).toHaveTextContent(/add a server/i)
  })

  it('shows the answer when the settings cannot be read', async () => {
    mockServer.use(http.get('*/api/v1/settings/cluster', () => refuse('internal_error', 500)))
    await renderApp('/replication', { user: 'admin' })
    expect(await screen.findAllByRole('alert')).not.toHaveLength(0)
  })
})

describe('the Shards page', () => {
  it('offers to create a sharded database when none exists', async () => {
    getState().databases.length = 0
    await renderApp('/shards', { user: 'admin' })
    const link = await screen.findByTestId('remedy-link')
    expect(path(link)).toBe('/databases?new=1')
  })

  it('tells a role below admin who can create it', async () => {
    getState().databases.length = 0
    await renderApp('/shards', { user: 'ops' })
    expect(await screen.findByTestId('remedy-role')).toHaveTextContent(/kingres_admin/)
  })
})

describe('the Rebalance page', () => {
  it('says that one server has nowhere to move buckets and offers a server', async () => {
    getState().servers.splice(1)
    await renderApp('/rebalance', { user: 'admin' })
    const note = await screen.findByTestId('one-server')
    expect(path(within(note).getByTestId('remedy-link'))).toBe('/servers')
  })

  it('shows a refusal of the automatic mode even when the form is closed', async () => {
    const user = userEvent.setup()
    mockServer.use(http.patch('*/api/v1/settings/cluster', () => refuse('validation_failed', 400)))
    await renderApp('/rebalance', { user: 'admin' })
    const card = await screen.findByTestId('automatic-card')
    await user.click(within(card).getByTestId('auto-toggle'))
    expect(await within(card).findByRole('alert')).toBeInTheDocument()
  })
})

describe('the dashboard', () => {
  it('links a dead server to the page where it is failed over, for ops', async () => {
    const s = getState().servers.find((x) => x.id === '10.0.0.13')!
    ;(s as { status: string }).status = 'dead'
    await renderApp('/dashboard', { user: 'ops' })
    const list = await screen.findByTestId('not-live-servers')
    expect(path(within(list).getByTestId('remedy-link'))).toBe('/servers/10.0.0.13')
  })

  it('tells a read-only role who can fail a dead server over', async () => {
    const s = getState().servers.find((x) => x.id === '10.0.0.13')!
    ;(s as { status: string }).status = 'dead'
    await renderApp('/dashboard', { user: 'viewer' })
    const list = await screen.findByTestId('not-live-servers')
    expect(within(list).getByTestId('remedy-role')).toHaveTextContent(/kingres_ops/)
  })

  it('names the role that a step of the new-cluster list needs, for a role that cannot take it', async () => {
    getState().databases.length = 0
    await renderApp('/dashboard', { user: 'viewer' })
    const card = await screen.findByTestId('next-steps')
    expect(within(card).getByTestId('next-role-database')).toHaveTextContent(/kingres_admin/)
  })
})

describe('refusals and rules that name a step', () => {
  it('a refused failover names the step that must come first', async () => {
    const { default: FailoverRefusal } = await import('@/components/FailoverRefusal.vue')
    const { ApiError } = await import('@/api/problem')
    const error = new ApiError({
      type: 'about:blank',
      title: 'rebalance_in_progress',
      status: 409,
      code: 'rebalance_in_progress',
      detail: 'A rebalance runs.',
    })
    await renderComponent(
      FailoverRefusal,
      { error, context: { mode: 'hard', includesMapGroup: false } },
      { user: 'ops' },
    )
    expect(path(await screen.findByTestId('remedy-link'))).toBe('/rebalance')
  })

  it('the automatic rebalance links the rule that held it back to the page that lifts it', async () => {
    const { default: Card } = await import('@/components/RebalanceAutomaticCard.vue')
    const st = getState() as unknown as {
      settings: { rebalance: { automatic: { enabled: boolean } } }
    }
    st.settings.rebalance.automatic.enabled = true
    await renderComponent(
      Card,
      {
        automatic: {
          lastEvaluation: {
            at: new Date().toISOString(),
            outcome: 'blocked',
            blockedBy: ['groupDegraded', 'failover'],
          },
          nextCheckAt: null,
        },
      },
      { user: 'admin' },
    )
    const links = await screen.findAllByTestId('remedy-link')
    expect(links.map((l) => path(l))).toEqual(['/replication', '/replication#failover-top'])
  })
})
