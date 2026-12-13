// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Where an alert can be dealt with: the page of the console that shows the thing the alert is about. The
// rules go by the first words of the alert kind (the contract names them by area), so a kind added by a
// newer server still lands in the right area. A kind that no rule matches has no link.
import type { RouteLocationRaw } from 'vue-router'
import { isAddressableSegment } from '@/lib/path-segment'

export interface AlertFix {
  to: RouteLocationRaw
  label: string
}

interface AlertLike {
  kind: string
  serverId?: string | null
}

const RULES: [RegExp, RouteLocationRaw, string][] = [
  [
    /^(failover|autoFailover|splitPromotion|oldPrimary|lease|group|replication|underReplicated|mapGroup)/,
    { name: 'replication' },
    'Open Replication',
  ],
  [/^(unavailableBuckets|rebalance)/, { name: 'rebalance' }, 'Open Rebalance'],
  [/^ledger/, { name: 'ledger' }, 'Open Ledger'],
  [
    /^(archive|summarizer|backup|restore|repository|noVerifiedBackup|keySheet)/,
    { name: 'backup' },
    'Open Backup',
  ],
  [/^(extension|preload)/, { name: 'extensions' }, 'Open Extensions'],
  [/^(cdc|mirror)/, { name: 'mirrors' }, 'Open Mirrors'],
  [/^(upgrade|releaseKey|clusterMixed|versionMismatch)/, { name: 'upgrade' }, 'Open Upgrade'],
  [/^(warm)/, { name: 'warmup' }, 'Open Warm-up'],
  [
    /^(secret|ldap|kerberos|authMethod|trustedOwner|certificateAuthority|certificate)/,
    { name: 'security' },
    'Open Security',
  ],
  [
    /^(liveTransfer|transferSlot|transferStaging|clusterSlot|slotHeadroom|foreignSlot|walMove|walDirectory)/,
    { name: 'this-server' },
    'Open This server',
  ],
  [
    /^(atomicVisibility|dtx|inDoubt|snapshot|clone|partition|databaseClosed)/,
    { name: 'databases' },
    'Open Databases',
  ],
  [/^taskFailed/, { name: 'tasks' }, 'Open Tasks'],
]

/** Alerts about one server: the page of that server when the alert names it. */
const SERVER_KIND =
  /^(server|replicationLag|diskSpace|memoryPressure|clockDifference|monotonicClock|packageSet)/

export function alertFix(alert: AlertLike): AlertFix | null {
  if (SERVER_KIND.test(alert.kind)) {
    if (!alert.serverId) return { to: { name: 'servers' }, label: 'Open Servers' }
    // A server id that no address can carry gets no link (the subject says so already).
    if (!isAddressableSegment(alert.serverId)) return null
    return { to: { name: 'server', params: { id: alert.serverId } }, label: 'Open the server' }
  }
  for (const [re, to, label] of RULES) if (re.test(alert.kind)) return { to, label }
  return null
}
