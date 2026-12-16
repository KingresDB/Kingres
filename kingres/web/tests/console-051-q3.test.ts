// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// 0.5.1, leftovers of the walkthrough (agent fix051q3): switch-over words, the mirror pages that stay quiet when mirroring is off, the restore button, the target database.
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'

const src = (p: string) => readFileSync(join(__dirname, '..', 'src', p), 'utf8')

describe('switch-over words', () => {
  it('names the group to switch over, with the label the other pages use', () => {
    const s = src('components/FailoverDialog.vue')
    expect(s).toMatch(/group \? 'Group to switch over' : 'Groups to fail over'/)
    expect(s).toMatch(
      /`Switch over \$\{groupLabel\(props\.group\.id, props\.group\.isMapGroup\)\}`/,
    )
  })
  it('says the reason that the cancel is refused once, to a screen reader as well', () => {
    expect(src('components/FailoverProgress.vue')).toMatch(
      /data-testid="cancel-reason"\s+aria-hidden="true"/,
    )
  })
})

describe('the mirror pages ask only when mirroring is on', () => {
  it('gates the sources and servers queries, and tries the servers once', () => {
    expect(src('api/queries.ts')).toMatch(/settings\.data\.value\?\.cdc\?\.enabled !== false/)
    for (const f of [
      'components/cdc/CdcServers.vue',
      'components/cdc/CdcSources.vue',
      'components/cdc/MirrorSetup.vue',
      'pages/MirrorDetailPage.vue',
    ])
      expect(src(f)).toMatch(/enabled: ask/)
    expect(src('components/cdc/CdcServers.vue')).toMatch(/retry: false/)
    expect(src('pages/MirrorDetailPage.vue')).toMatch(
      /listCdcServers,\s+enabled: ask,\s+retry: false/,
    )
  })
  it('accepts a database that SQL made as the target, when the person may list them', () => {
    const s = src('components/cdc/MirrorSetup.vue')
    expect(s).toMatch(/useUnmanagedDatabases/)
    expect(s).toMatch(/unmanaged\.data\.value\.items\.some/)
  })
})

describe('the restore button of the Servers page', () => {
  it('is blocked with the reason of the Replication page when no group is away', () => {
    const s = src('pages/ServersPage.vue')
    expect(s).toMatch(/Every group is already on its preferred server\./)
    expect(s).toMatch(/isOnPreferredServer/)
  })
})
