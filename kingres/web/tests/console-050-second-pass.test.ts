// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The second pass of the 0.5.0 console design: the row menu, the compact resources, the breadcrumbs, the
// summary cards of the dashboard, the steppers (set up backup, create a table and distribute it) and
// the pictures of empty lists.
import { describe, expect, it } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { axe } from 'vitest-axe'
import MiniMeter from '@/components/MiniMeter.vue'
import Stepper from '@/components/Stepper.vue'
import TableSetupGuide from '@/components/TableSetupGuide.vue'
import SegmentBar from '@/components/SegmentBar.vue'
import { meanPoints } from '@/lib/metrics'
import { getState } from '@/mocks/http'
import type { Table } from '@/api/types'
import { openRowMenu, renderApp, renderComponent } from './helpers'

const table = (name: string, classes: string[]): Table =>
  ({ schema: 'public', name, classes }) as Table

describe('the menu of a server row', () => {
  it('holds the actions: none is a button of the row, the dangerous one comes last after a separator', async () => {
    const user = userEvent.setup()
    await renderApp('/servers')
    const row = await screen.findByTestId('server-row-10.0.0.12')
    expect(within(row).queryByRole('button', { name: /^remove$/i })).toBeNull()
    await openRowMenu(user, row)
    const menu = await screen.findByRole('menu')
    const items = within(menu).getAllByRole('menuitem')
    expect(items.map((i) => i.textContent?.trim())).toEqual([
      'Fail over',
      'Drain',
      'Weight',
      'Remove',
    ])
    expect(within(menu).getByRole('separator')).toBeInTheDocument()
    expect(items[3]).toHaveClass('row-menu-danger')
  })

  it('is reached by keyboard: arrows move, Escape closes and returns to the button', async () => {
    const user = userEvent.setup()
    await renderApp('/servers')
    const row = await screen.findByTestId('server-row-10.0.0.12')
    const button = within(row).getByRole('button', { name: /^actions for/i })
    button.focus()
    await user.keyboard('{Enter}')
    const menu = await screen.findByRole('menu')
    const items = within(menu).getAllByRole('menuitem')
    expect(items[0]).toHaveFocus()
    await user.keyboard('{ArrowDown}{ArrowDown}')
    expect(items[2]).toHaveFocus()
    await user.keyboard('{End}')
    expect(items[3]).toHaveFocus()
    await user.keyboard('{ArrowDown}')
    expect(items[0]).toHaveFocus()
    await user.keyboard('{Escape}')
    await waitFor(() => expect(screen.queryByRole('menu')).toBeNull())
    expect(button).toHaveFocus()
  })

  it('keeps an action the role may not use, marked and with its reason', async () => {
    const user = userEvent.setup()
    await renderApp('/servers', { user: 'viewer' })
    const row = await screen.findByTestId('server-row-10.0.0.12')
    await openRowMenu(user, row)
    const remove = await screen.findByRole('menuitem', { name: /remove/i })
    expect(remove).toHaveAttribute('aria-disabled', 'true')
    await user.click(remove)
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('has no accessibility violations while open', async () => {
    const user = userEvent.setup()
    await renderApp('/servers')
    await openRowMenu(user, await screen.findByTestId('server-row-10.0.0.11'))
    await screen.findByRole('menu')
    expect(await axe(document.body)).toHaveNoViolations()
  })
})

describe('the resources of a server', () => {
  it('are one line each with a meter, and "n/a" instead of a bar when unknown', async () => {
    await renderApp('/servers')
    const known = await screen.findByTestId('server-row-10.0.0.11')
    const meters = within(known).getAllByRole('meter')
    expect(meters).toHaveLength(3)
    expect(meters[1]).toHaveAttribute('aria-label', expect.stringMatching(/^Mem: .* of /))
    const unknown = screen.getByTestId('server-row-10.0.0.13')
    expect(within(unknown).queryAllByRole('meter')).toHaveLength(0)
  })

  it('MiniMeter writes the number, and the level is a class on the bar', () => {
    const { container, rerender } = render(MiniMeter, { props: { label: 'CPU', value: 95 } })
    expect(screen.getByText('95%')).toBeInTheDocument()
    expect(container.querySelector('.mini-high')).not.toBeNull()
    void rerender({ label: 'CPU', value: 20 })
  })
})

describe('the head of a page', () => {
  it('shows where the page is, and a detail page links to the list above it', async () => {
    await renderApp('/servers/10.0.0.12')
    await screen.findByRole('heading', { level: 1, name: /server 10\.0\.0\.12/i })
    const crumbs = screen.getByRole('navigation', { name: 'Breadcrumb' })
    expect(within(crumbs).getByRole('link', { name: 'Servers' })).toHaveAttribute(
      'href',
      '/servers',
    )
    expect(within(crumbs).getByText('10.0.0.12').closest('[aria-current]')).toHaveAttribute(
      'aria-current',
      'page',
    )
  })
})

describe('the dashboard', () => {
  it('has the four summary cards: health, servers, alerts and running tasks', async () => {
    await renderApp('/dashboard')
    const health = await screen.findByTestId('hero-health')
    expect(within(health).getByRole('img', { name: /^Buckets: / })).toBeInTheDocument()
    const servers = screen.getByTestId('hero-servers')
    expect(within(servers).getByText(/3 \/ 3 live/)).toBeInTheDocument()
    expect(within(servers).getByRole('img', { name: /Servers: 3 live/ })).toBeInTheDocument()
    expect(screen.getByTestId('kpi-open-alerts')).toBeInTheDocument()
    expect(screen.getByTestId('hero-tasks')).toHaveTextContent(/running tasks/i)
  })

  it('says that nothing is running when no task is', async () => {
    await renderApp('/dashboard')
    const card = await screen.findByTestId('hero-tasks')
    await waitFor(() => expect(card).toHaveTextContent(/Nothing is running/))
    expect(card).toHaveTextContent(/^Running tasks\s*0/)
  })

  it('SegmentBar names its parts and drops the empty ones', () => {
    render(SegmentBar, {
      props: {
        name: 'Servers',
        segments: [
          { label: 'live', value: 2, tone: 'ok' },
          { label: 'dead', value: 0, tone: 'danger' },
        ],
      },
    })
    expect(screen.getByRole('img', { name: 'Servers: 2 live' })).toBeInTheDocument()
  })

  it('meanPoints averages the series at each time', () => {
    const at = (t: string, value: number) => ({ timestamp: t, value })
    const result = {
      series: [
        { labels: {}, points: [at('2026-01-01T00:00:00Z', 2), at('2026-01-01T00:01:00Z', 4)] },
        { labels: {}, points: [at('2026-01-01T00:00:00Z', 4), at('2026-01-01T00:01:00Z', 8)] },
      ],
    } as never
    expect(meanPoints(result)).toEqual([3, 6])
    expect(meanPoints(undefined)).toEqual([])
  })
})

describe('the steppers', () => {
  it('Stepper marks the current step and says the state in words', () => {
    render(Stepper, {
      props: {
        label: 'Steps',
        steps: [
          { id: 'a', title: 'One', state: 'done' },
          { id: 'b', title: 'Two', state: 'current' },
          { id: 'c', title: 'Three', state: 'todo' },
        ],
      },
    })
    const list = screen.getByRole('list', { name: 'Steps' })
    const items = within(list).getAllByRole('listitem')
    expect(items[1]).toHaveAttribute('aria-current', 'step')
    expect(items[0]).toHaveTextContent('(done)')
    expect(items[2]).toHaveTextContent('(not yet)')
  })

  it('the backup guide starts at step 1 while backup is off and opens the switch-on dialog', async () => {
    const user = userEvent.setup()
    await renderApp('/backup')
    const guide = await screen.findByTestId('backup-guide')
    expect(within(guide).getByTestId('step-enable')).toHaveAttribute('aria-current', 'step')
    expect(within(guide).getAllByRole('listitem')).toHaveLength(5)
    await user.click(within(guide).getByTestId('guide-action'))
    expect(await screen.findByRole('dialog')).toBeInTheDocument()
  })

  it('the table guide asks for a table first, then offers the distribution of one', async () => {
    const user = userEvent.setup()
    const first = await renderComponent(TableSetupGuide, { databaseName: 'shop', tables: [] })
    expect(await screen.findByRole('heading', { name: 'Create a table' })).toBeInTheDocument()
    expect(screen.getByTestId('step-table')).toHaveAttribute('aria-current', 'step')
    first.unmount()

    const second = await renderComponent(TableSetupGuide, {
      databaseName: 'shop',
      tables: [table('orders', ['plain'])],
      onDistribute: () => undefined,
    })
    expect(screen.getByTestId('step-distribute')).toHaveAttribute('aria-current', 'step')
    await user.click(screen.getByTestId('guide-distribute'))
    second.unmount()

    await renderComponent(TableSetupGuide, {
      databaseName: 'shop',
      tables: [table('orders', ['distributed'])],
    })
    expect(screen.queryByTestId('table-setup-guide')).toBeNull()
  })
})

describe('the add-server dialog', () => {
  it('has three numbered parts and says what to read on the new server first', async () => {
    const user = userEvent.setup()
    await renderApp('/servers')
    await user.click(await screen.findByRole('button', { name: /add server/i }))
    const dialog = await screen.findByRole('dialog', { name: /add server/i })
    expect(within(dialog).getByTestId('add-prepare')).toHaveTextContent(/setup token/i)
    expect(within(dialog).getByRole('heading', { name: /where it is/i })).toBeInTheDocument()
    expect(within(dialog).getByRole('heading', { name: /right one/i })).toBeInTheDocument()
    expect(within(dialog).getByRole('heading', { name: /where it belongs/i })).toBeInTheDocument()
  })
})

describe('empty lists', () => {
  it('have a picture that is hidden from assistive technology', async () => {
    getState().tasks.length = 0
    await renderApp('/tasks')
    const empty = await screen.findByText('No tasks')
    const art = empty.closest('.empty-state')!.querySelector('.art')
    expect(art).toHaveAttribute('aria-hidden', 'true')
    expect(art!.querySelector('[data-icon="tasks"]')).not.toBeNull()
  })
})
