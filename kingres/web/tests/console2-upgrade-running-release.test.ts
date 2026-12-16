// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The release list is what the last check found, and it includes the release the servers already run. The Upgrade
// page does not offer that one as an available release (nothing to fetch, nothing to upgrade to).
import { afterEach, describe, expect, it } from 'vitest'
import { screen, within } from '@testing-library/vue'
import { http, HttpResponse } from 'msw'
import { mockServer } from '@/mocks/server'
import { renderApp } from './helpers'

afterEach(() => mockServer.resetHandlers())

const release = (version: string) => ({
  version,
  source: 'github',
  publishedAt: '2026-12-01T00:00:00Z',
  notes: '',
  stored: false,
  verified: false,
})

describe('the releases on the Upgrade page', () => {
  it('leave out the release every server already runs', async () => {
    mockServer.use(
      http.get('*/api/v1/upgrade/releases', () =>
        HttpResponse.json({ items: [release('0.2.0')], checkedAt: '2026-12-15T10:00:00Z' }),
      ),
    )
    await renderApp('/settings/upgrade')
    expect(await screen.findByTestId('upgrade-none')).toHaveTextContent(/no newer release/i)
    expect(screen.queryByTestId('upgrade-releases')).toBeNull()
  })

  it('keep a release that is newer, next to the running one', async () => {
    mockServer.use(
      http.get('*/api/v1/upgrade/releases', () =>
        HttpResponse.json({ items: [release('0.3.0'), release('0.2.0')] }),
      ),
    )
    await renderApp('/settings/upgrade')
    const list = within(await screen.findByTestId('upgrade-releases'))
    expect(list.getByText('0.3.0')).toBeInTheDocument()
    expect(list.queryByText('0.2.0')).toBeNull()
  })

  const status = (...versions: string[]) =>
    http.get('*/api/v1/upgrade', () =>
      HttpResponse.json({
        state: 'none',
        servers: versions.map((v, i) => ({
          serverId: `s${i + 1}`,
          version: v,
          platform: 'deb-amd64',
          packages: [`kingres-pg18 ${v}`],
          helperVersion: v,
          helperPresent: true,
          storeVerified: true,
          keys: [],
        })),
      }),
    )

  it('leave out a release that is older than what the servers run', async () => {
    mockServer.use(
      status('0.10.0'),
      http.get('*/api/v1/upgrade/releases', () =>
        HttpResponse.json({ items: [release('0.9.0'), release('0.2.0')] }),
      ),
    )
    await renderApp('/settings/upgrade')
    expect(await screen.findByTestId('upgrade-none')).toHaveTextContent(/no newer release/i)
  })

  it('read the versions as numbers: 0.10.0 is newer than 0.9.0, and a packaging revision is not a newer release', async () => {
    mockServer.use(
      status('0.9.0-1'),
      http.get('*/api/v1/upgrade/releases', () =>
        HttpResponse.json({ items: [release('0.10.0'), release('0.9.0')] }),
      ),
    )
    await renderApp('/settings/upgrade')
    const list = within(await screen.findByTestId('upgrade-releases'))
    expect(list.getByText('0.10.0')).toBeInTheDocument()
    expect(list.queryByText('0.9.0')).toBeNull()
  })

  it('keep a release that one server of a mixed cluster does not run yet', async () => {
    mockServer.use(
      status('0.3.0', '0.2.0'),
      http.get('*/api/v1/upgrade/releases', () => HttpResponse.json({ items: [release('0.3.0')] })),
    )
    await renderApp('/settings/upgrade')
    const list = within(await screen.findByTestId('upgrade-releases'))
    expect(list.getByText('0.3.0')).toBeInTheDocument()
  })
})
