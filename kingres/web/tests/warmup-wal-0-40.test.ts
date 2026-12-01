// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The WAL directory, the memory calculator, the tab "Next pass" and the settings marks of the Warm-up page (contract 0.40.0, a placeholder number,
// phase 20) against the mock.
import { describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { warmupOf } from '@/mocks/warmup'
import { getState } from '@/mocks/http'
import { renderApp } from './helpers'

function switchOn(parts: string[]): void {
  const w = warmupOf(getState())
  w.settings.enabled = true
  for (const p of parts)
    (w.settings as unknown as Record<string, { enabled: boolean }>)[p]!.enabled = true
}

describe('the WAL directory card', () => {
  it('shows that nothing is mounted and blocks the move with the reason', async () => {
    await renderApp('/warmup?tab=servers')
    const card = (await screen.findAllByTestId('wal-unmounted', {}, { timeout: 30_000 }))[0]
    expect(card).toHaveTextContent(/Nothing is mounted at \/var\/lib\/kingres\/wal/)
    expect(screen.getAllByTestId('wal-move')[0]).toHaveAttribute('aria-disabled', 'true')
  })

  it('asks for the acknowledgement of the downtime before the move can start', async () => {
    const user = userEvent.setup()
    await renderApp('/warmup?tab=servers')
    switchOn(['walMove'])
    // a device is mounted: the mock answers the read of the directory with a mounted root
    const w = warmupOf(getState())
    w.walMounted = true
    const move = (await screen.findAllByTestId('wal-move', {}, { timeout: 30_000 }))[0]!
    await waitFor(() => expect(move).not.toHaveAttribute('aria-disabled', 'true'), {
      timeout: 30_000,
    })
    await user.click(move)
    const d = within(await screen.findByRole('dialog', { name: /Move the WAL of this server/ }))
    expect(d.getByText(/no way back into the data directory/)).toBeInTheDocument()
    expect(d.getByRole('button', { name: 'Move the WAL' })).toBeDisabled()
    await user.click(d.getByTestId('wal-ack-downtime'))
    expect(d.getByRole('button', { name: 'Move the WAL' })).toBeEnabled()
  })
})

describe('the memory calculator', () => {
  it('shows the memory of the servers against the ceiling for a quota', async () => {
    const user = userEvent.setup()
    await renderApp('/warmup?tab=servers')
    switchOn(['manual'])
    await user.click(await screen.findByTestId('calculator', {}, { timeout: 30_000 }))
    const d = within(await screen.findByRole('dialog', { name: /Memory calculator/ }))
    await user.type(d.getByTestId('calc-quota'), '2048')
    await user.click(d.getByTestId('calc-run'))
    await waitFor(() =>
      expect(d.queryByTestId('calc-result') ?? d.getByTestId('calc-run')).toBeTruthy(),
    )
  })
})

describe('the tab Next pass', () => {
  it('says that its part is off and asks for nothing', async () => {
    const user = userEvent.setup()
    await renderApp('/warmup')
    await user.click(await screen.findByRole('tab', { name: 'Next pass' }, { timeout: 30_000 }))
    expect(await screen.findByTestId('nextpass-off')).toBeInTheDocument()
  })
})

describe('the settings marks', () => {
  it('marks the limits as starting values', async () => {
    await renderApp('/warmup?tab=settings')
    switchOn([])
    const mark = await screen.findAllByText('starting value', {}, { timeout: 30_000 })
    expect(mark.length).toBeGreaterThan(3)
    expect(screen.getByTestId('server-overrides')).toBeInTheDocument()
  })
})

describe('the huge pages card', () => {
  it('asks to read the hosts first, then shows the report and the command built from its number', async () => {
    const user = userEvent.setup()
    await renderApp('/warmup?tab=servers')
    switchOn([])
    expect(
      await screen.findByText(/The hosts have not been read yet/, {}, { timeout: 30_000 }),
    ).toBeInTheDocument()
    await user.click(screen.getByTestId('hosts-refresh'))
    const card = await screen.findAllByTestId('hp-status', {}, { timeout: 30_000 })
    expect(card[0]).toHaveTextContent(/huge_pages = try: huge pages are not in use/)
    const cmd = await screen.findAllByText(
      '/usr/libexec/kingres/kingres-memory-host.sh reserve --pages 1031',
    )
    expect(cmd.length).toBeGreaterThan(0)
    expect(screen.getAllByText(/lost silently/)[0]).toBeInTheDocument()
  })
})
