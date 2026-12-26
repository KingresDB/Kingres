// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The Upgrade page (contract 0.39.0, phase 19): the servers, the check for a release, the preflight, the start with the version typed again, the
// banner while the cluster is mixed, and what a read-only user can do.
import { describe, expect, it } from 'vitest'
import { screen, within, waitFor } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { getState } from '@/mocks/http'
import { upgradeOf } from '@/mocks/upgrade'
import { renderApp } from './helpers'

describe('the Upgrade page', () => {
  it('lists the servers with their version, platform and helper', async () => {
    await renderApp('/settings/upgrade')
    const table = await screen.findByTestId('upgrade-servers')
    const rows = within(table).getAllByRole('row')
    expect(rows.length).toBeGreaterThan(1)
    expect(within(rows[1]!).getAllByText('0.2.0').length).toBeGreaterThan(0)
    expect(within(table).getAllByText('deb-amd64').length).toBeGreaterThan(0)
    expect(screen.queryByTestId('upgrade-mixed')).not.toBeInTheDocument()
    expect(screen.queryByTestId('banner-upgrade')).not.toBeInTheDocument()
  })

  it('finds a release with a check, and shows its notes as text', async () => {
    const user = userEvent.setup()
    await renderApp('/settings/upgrade')
    expect(await screen.findByTestId('upgrade-none')).toBeInTheDocument()
    await user.click(await screen.findByTestId('upgrade-check'))
    const list = await screen.findByTestId('upgrade-releases')
    expect(within(list).getByText('0.3.0')).toBeInTheDocument()
    // the notes are read as Markdown and shown as text: no element comes from the HTML in them, and the comment is hidden (issue 91)
    const notes = within(list).getByTestId('upgrade-notes')
    expect(notes).toHaveTextContent('Release 0.3.0')
    expect(notes).toHaveTextContent('<img src=x onerror=alert(1)>')
    expect(notes).not.toHaveTextContent('SPDX')
    expect(notes.querySelector('img, script')).toBeNull()
    expect(notes.querySelectorAll('li').length).toBe(2)
  })

  it('runs the checks, then starts only with the backup confirmed and the version typed', async () => {
    const user = userEvent.setup()
    await renderApp('/settings/upgrade')
    await user.click(await screen.findByTestId('upgrade-check'))
    await screen.findByTestId('upgrade-releases')
    await waitFor(() => expect(screen.getByTestId('upgrade-version')).toHaveValue('0.3.0'))
    const start = screen.getByTestId('upgrade-start')
    expect(start).toHaveAttribute('aria-disabled', 'true')
    await user.click(screen.getByTestId('upgrade-preflight'))
    const checks = await screen.findByTestId('upgrade-checks')
    expect(within(checks).getAllByText(/P11/).length).toBeGreaterThan(0)
    expect(start).toHaveAttribute('aria-disabled', 'true')
    await user.click(screen.getByTestId('upgrade-backup'))
    await waitFor(() => expect(start).not.toHaveAttribute('aria-disabled'))
    await user.click(start)
    const dialog = await screen.findByRole('dialog')
    const confirm = within(dialog).getByRole('button', { name: /start the upgrade/i })
    expect(confirm).toBeDisabled()
    await user.type(within(dialog).getByRole('textbox'), '0.3.0')
    await waitFor(() => expect(confirm).toBeEnabled())
    await user.click(confirm)
    expect(await within(dialog).findByText(/finished|preflight/i)).toBeInTheDocument()
  })

  it('says that the servers run different versions, on every page, while the state is mixed', async () => {
    const s = getState()
    const u = upgradeOf(s)
    u.state = 'mixed'
    u.target = '0.3.0'
    await renderApp('/settings/upgrade')
    const banner = await screen.findByTestId('upgrade-mixed')
    expect(banner).toHaveTextContent(/0\.3\.0/)
    expect(await screen.findByTestId('banner-upgrade')).toHaveTextContent(/different versions/i)
    expect(within(banner).getByTestId('upgrade-clear')).not.toHaveAttribute('aria-disabled')
  })

  it('shows the banner on another page too', async () => {
    const u = upgradeOf(getState())
    u.state = 'mixed'
    u.target = '0.3.0'
    await renderApp('/servers')
    expect(await screen.findByTestId('banner-upgrade')).toBeInTheDocument()
  })

  it('lists the keys and adds one that is pending without an endorsement', async () => {
    const user = userEvent.setup()
    await renderApp('/settings/upgrade')
    const keys = await screen.findByTestId('upgrade-keys')
    expect(within(keys).getByText('trusted')).toBeInTheDocument()
    await user.type(screen.getByTestId('upgrade-key'), 'kingres-verify-release+00000000+AAAA')
    await user.click(screen.getByTestId('upgrade-addkey'))
    await waitFor(() =>
      expect(within(screen.getByTestId('upgrade-keys')).getByText('pending')).toBeInTheDocument(),
    )
  })

  it('lets a read-only user read the page and gives the changes a reason', async () => {
    await renderApp('/settings/upgrade', { user: 'viewer' })
    expect(await screen.findByTestId('upgrade-servers')).toBeInTheDocument()
    expect(screen.getByTestId('upgrade-check')).toHaveAttribute('aria-disabled', 'true')
    expect(screen.getByTestId('upgrade-start')).toHaveAttribute('aria-disabled', 'true')
    expect(screen.getByTestId('upgrade-addkey')).toHaveAttribute('aria-disabled', 'true')
  })
})

// Contract 0.48.0: a cluster whose servers run from the container image is upgraded by the Kubernetes operator.
describe('the Upgrade page of a cluster that runs from the container image', () => {
  it('says that the operator starts the run, hides the start, and names the server the run waits for', async () => {
    const u = upgradeOf(getState())
    u.image = true
    u.awaiting = 'kdb-1.kingres-hl.db.svc'
    await renderApp('/settings/upgrade')
    const note = await screen.findByTestId('upgrade-image')
    expect(note).toHaveTextContent(/Kubernetes operator/)
    expect(screen.getByTestId('upgrade-awaiting')).toHaveTextContent('kdb-1.kingres-hl.db.svc')
    expect(screen.queryByTestId('upgrade-start')).not.toBeInTheDocument()
    expect(screen.queryByTestId('upgrade-preflight')).not.toBeInTheDocument()
  })

  it('does not call a cluster of plain Docker containers managed by the Kubernetes operator, and shows no package platform for an image (C11)', async () => {
    const u = upgradeOf(getState())
    u.image = true
    u.plainDocker = true
    await renderApp('/settings/upgrade')
    const note = await screen.findByTestId('upgrade-plain-image')
    expect(note).toHaveTextContent(/no Kubernetes operator/)
    expect(screen.queryByTestId('upgrade-image')).not.toBeInTheDocument()
    expect(screen.queryByText(/Managed by the Kubernetes operator/)).not.toBeInTheDocument()
    expect(screen.queryByTestId('upgrade-start')).not.toBeInTheDocument()
    const table = screen.getByTestId('upgrade-servers')
    expect(table).not.toHaveTextContent('deb-amd64')
    expect(table).toHaveTextContent('Container image')
  })

  it('does not say it for a cluster that runs from packages', async () => {
    await renderApp('/settings/upgrade')
    await screen.findByTestId('upgrade-servers')
    expect(screen.queryByTestId('upgrade-image')).not.toBeInTheDocument()
    expect(screen.getByTestId('upgrade-start')).toBeInTheDocument()
  })
})

// Issue 89: a cluster of containers with no operator is replaced by hand; the page does not offer the fetch or the checks and shows the order and the progress.
describe('the Upgrade page of containers with no operator (issue 89)', () => {
  it('offers no fetch, shows the manual steps and the order with the manager leader last', async () => {
    const user = userEvent.setup()
    const s = getState()
    const u = upgradeOf(s)
    u.image = true
    u.plainDocker = true
    await renderApp('/settings/upgrade')
    await user.click(await screen.findByTestId('upgrade-check'))
    await screen.findByTestId('upgrade-releases')
    expect(screen.queryByTestId('upgrade-fetch-0.3.0')).not.toBeInTheDocument()
    expect(screen.queryByTestId('upgrade-preflight')).not.toBeInTheDocument()
    const steps = await screen.findByTestId('upgrade-manual-steps')
    expect(steps).toHaveTextContent(/digest/)
    expect(steps).toHaveTextContent(/leader/)
    const order = await screen.findByTestId('upgrade-replace-order')
    await waitFor(() => expect(order).toHaveTextContent(/Manager leader, last/))
    const rows = within(order).getAllByRole('row')
    expect(rows[rows.length - 1]).toHaveTextContent(/Manager leader, last/)
    expect(order).toHaveTextContent('not yet')
  })

  it('shows the status and the steps only where the server has no upgrade service (issue 127)', async () => {
    const u = upgradeOf(getState())
    u.image = true
    u.plainDocker = true
    u.noService = true
    await renderApp('/settings/upgrade')
    expect(await screen.findByTestId('upgrade-manual-steps')).toHaveTextContent(/same data volume/)
    expect(screen.getByTestId('upgrade-servers')).toHaveTextContent('0.2.0')
    await waitFor(() => expect(screen.queryByTestId('upgrade-check')).not.toBeInTheDocument())
    expect(screen.queryByTestId('upgrade-keys')).not.toBeInTheDocument()
    expect(screen.queryByTestId('upgrade-preflight')).not.toBeInTheDocument()
    expect(screen.queryByText(/not available|unsupported|not configured/i)).not.toBeInTheDocument()
  })

  it('marks a server that already runs the new version', async () => {
    const user = userEvent.setup()
    const s = getState()
    const u = upgradeOf(s)
    u.image = true
    u.plainDocker = true
    u.versions = { [s.servers[0]!.id]: '0.3.0' }
    await renderApp('/settings/upgrade')
    await user.click(await screen.findByTestId('upgrade-check'))
    const order = await screen.findByTestId('upgrade-replace-order')
    await waitFor(() => expect(within(order).getAllByText('yes').length).toBe(1))
  })
})

// Issue 91 (4): servers of different versions are a mixed cluster although no run of the console is recorded.
describe('the Upgrade page while the servers run different versions without a recorded run', () => {
  it('shows a warning and the global banner, and no button to clear a state that nobody recorded', async () => {
    const s = getState()
    const u = upgradeOf(s)
    u.state = 'mixed'
    u.versions = { [s.servers[0]!.id]: '0.3.0' }
    await renderApp('/settings/upgrade')
    const banner = await screen.findByTestId('upgrade-differ')
    expect(banner).toHaveTextContent(/do not start a rebalance/i)
    expect(banner).toHaveTextContent('0.3.0 (1)')
    expect(screen.queryByTestId('upgrade-mixed')).not.toBeInTheDocument()
    expect(screen.queryByTestId('upgrade-clear')).not.toBeInTheDocument()
    expect(await screen.findByTestId('banner-upgrade')).toHaveTextContent(
      /no upgrade of the console is recorded/,
    )
  })
})
