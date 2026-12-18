// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The last of the prerequisite review: a link to a step checks the role that takes the step as well as the
// role that opens its page, the alerts of security open the tab that shows them, and the way back names
// its page through SafeName.
import { describe, expect, it } from 'vitest'
import { screen } from '@testing-library/vue'
import { h } from 'vue'
import { renderComponent } from './helpers'
import PrereqLink from '@/components/PrereqLink.vue'
import { alertFix } from '@/lib/alert-links'
import type { Alert } from '@/api/types'

describe('a link to a step that changes something', () => {
  const link = () =>
    h(
      PrereqLink,
      { to: { name: 'settings', hash: '#settings-replication' }, op: 'updateClusterSettings' },
      () => 'Settings, Replication',
    )

  it('gives a role that may read the page but not take the step the words and the role it needs', async () => {
    await renderComponent(link, {}, { user: 'ops' })
    expect(screen.getByText(/Settings, Replication/).closest('a')).toBeNull()
    expect(screen.getByTestId('prereq-not-allowed')).toHaveTextContent(
      'Settings, Replication (the kingres_admin cluster role takes this step)',
    )
  })

  it('gives a role that takes the step the link with the way back', async () => {
    await renderComponent(link, {}, { user: 'admin' })
    const a = screen.getByText('Settings, Replication').closest('a')
    expect(a?.getAttribute('href')).toBe('/settings?from=/dashboard#settings-replication')
  })
})

describe('the alerts of security and of certificates', () => {
  const fix = (kind: string, serverId?: string) => alertFix({ kind, serverId } as Alert)?.to

  it('open the tab of Security that shows them', () => {
    expect(fix('ldapBindFailing')).toEqual({
      name: 'security',
      query: { tab: 'network' },
      hash: '#ldap-secrets-title',
    })
    expect(fix('kerberosKeytabExpiring')).toEqual({ name: 'security', query: { tab: 'network' } })
    expect(fix('certificateAuthorityExpiring')).toEqual({ name: 'security', query: { tab: 'ca' } })
    expect(fix('secretUnreadable')).toEqual({ name: 'security', query: { tab: 'secrets' } })
  })

  it('send an expiring server certificate to the servers, or to none when its server is named', () => {
    expect(fix('certificateExpiring')).toEqual({ name: 'servers' })
    expect(fix('certificateExpiring', 's1')).toBeUndefined()
  })
})
