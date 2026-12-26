// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Where an alert can be dealt with: the page of the console that shows the thing the alert is about. The
// rules go by the first words of the alert kind (the contract names them by area), so a kind added by a
// newer server still lands in the right area. A kind that no rule matches has no link.
import type { RouteLocationRaw } from 'vue-router'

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
    /^(failover|autoFailover|splitPromotion|oldPrimary|lease|group|replication|underReplicated|mapGroup|primaryHeld)/,
    { name: 'replication' },
    'Open Replication',
  ],
  [/^(unavailableBuckets|rebalance)/, { name: 'rebalance' }, 'Open Rebalance'],
  [/^ledger/, { name: 'ledger' }, 'Open Ledger'],
  // Backup: the tab that shows the thing (the page opens on the tab that the query names).
  [/^(archive|summarizer)/, { name: 'backup', query: { tab: 'archive' } }, 'Open Backup'],
  [
    /^(repository|keySheet)/,
    { name: 'backup', query: { tab: 'repositories' } },
    'Open Backup (Repositories)',
  ],
  [
    /^(noVerifiedBackup|backupOverdue)/,
    { name: 'backup', query: { tab: 'backups' } },
    'Open Backup',
  ],
  [/^restorePoint/, { name: 'backup', query: { tab: 'schedules' } }, 'Open Backup'],
  [/^restore/, { name: 'backup', query: { tab: 'restore' } }, 'Open Backup (Restore)'],
  [/^backup/, { name: 'backup' }, 'Open Backup'],
  [/^(extension|preload)/, { name: 'extensions' }, 'Open Extensions'],
  [/^(cdc|mirror)/, { name: 'mirrors' }, 'Open Mirrors'],
  [/^(upgrade|releaseKey|clusterMixed|versionMismatch)/, { name: 'upgrade' }, 'Open Upgrade'],
  // The WAL of a server is moved on the Servers tab of Warm-up, not on the page of the server.
  [
    /^(walMove|walDirectory)/,
    { name: 'warmup', query: { tab: 'servers' } },
    'Open Warm-up (Servers)',
  ],
  [
    /^(warmTable|warmBudget)/,
    { name: 'warmup', query: { tab: 'tables' } },
    'Open Warm-up (Tables)',
  ],
  [/^(warm)/, { name: 'warmup' }, 'Open Warm-up'],
  // The trusted table owners are a setting of the cluster.
  [/^trustedOwner/, { name: 'settings', hash: '#settings-trusted-owners' }, 'Open Settings'],
  // Security opens on the section of the alert (its first readable tab is another one).
  [
    /^ldapBind/,
    { name: 'security', query: { tab: 'network' }, hash: '#ldap-secrets-title' },
    'Open Security (LDAP bind passwords)',
  ],
  [
    /^(ldap|kerberos|authMethod)/,
    { name: 'security', query: { tab: 'network' } },
    'Open Security (Network)',
  ],
  [
    /^certificateAuthority/,
    { name: 'security', query: { tab: 'ca' } },
    'Open Security (Certificate authority)',
  ],
  [/^secret/, { name: 'security', query: { tab: 'secrets' } }, 'Open Security (Secrets)'],

  // The live transfer, its connections and its slots, and the staging of data transfers, are on the Settings page.
  [
    /^(liveTransfer|transferSlot|transferStaging|clusterSlot|slotHeadroom|foreignSlot)/,
    { name: 'settings', hash: '#settings-live-transfer' },
    'Open Settings',
  ],
  [
    /^(atomicVisibility|dtx|inDoubt|snapshot|clone|partition|databaseClosed)/,
    { name: 'databases' },
    'Open Databases',
  ],
  [/^taskFailed/, { name: 'tasks' }, 'Open Tasks'],
]

/** Alerts about one server: the subject line of the alert links that server; without one, the list of servers. */
const SERVER_KIND =
  /^(server|replicationLag|diskSpace|memoryPressure|clockDifference|monotonicClock|packageSet|certificate(?!Authority))/

export function alertFix(alert: AlertLike): AlertFix | null {
  if (SERVER_KIND.test(alert.kind)) {
    // An alert that names its server already links it in its subject line: no second link.
    return alert.serverId ? null : { to: { name: 'servers' }, label: 'Open Servers' }
  }
  for (const [re, to, label] of RULES) if (re.test(alert.kind)) return { to, label }
  return null
}

/**
 * Where the follow-up of a task is: the page (and tab) that shows what the task worked on, by the first words of its kind. A kind that a
 * newer server adds, and a kind that has no page of its own, has no link.
 */
const TASK_RULES: [RegExp, RouteLocationRaw, string][] = [
  // a restore point first: its kind (backup.restorepoint) also starts with backup.restore
  [/^backup\.restorepoint/, { name: 'backup', query: { tab: 'schedules' } }, 'Open Backup'],
  [/^backup\.restore/, { name: 'backup', query: { tab: 'restore' } }, 'Open Backup (Restore)'],
  [
    /^backup\.(repository|expire)/,
    { name: 'backup', query: { tab: 'repositories' } },
    'Open Backup (Repositories)',
  ],
  [/^backup\.(run|verify|catalog)/, { name: 'backup', query: { tab: 'backups' } }, 'Open Backup'],
  [/^backup\./, { name: 'backup' }, 'Open Backup'],
  [/^wal\.move/, { name: 'warmup', query: { tab: 'servers' } }, 'Open Warm-up (Servers)'],
  [/^memory\.apply/, { name: 'warmup', query: { tab: 'servers' } }, 'Open Warm-up (Servers)'],
  [/^(memory|warmup)\./, { name: 'warmup', query: { tab: 'runs' } }, 'Open Warm-up (Runs)'],
  [/^cdc\./, { name: 'mirrors' }, 'Open Mirrors'],
  [/^transfer\./, { name: 'settings', hash: '#settings-live-transfer' }, 'Open Settings'],
  [/^rebalance/, { name: 'rebalance' }, 'Open Rebalance'],
  [/^ledger\./, { name: 'ledger' }, 'Open Ledger'],
  [/^(cluster\.upgrade|upgrade\.)/, { name: 'upgrade' }, 'Open Upgrade'],
  [/^(preload|extension)\./, { name: 'extensions' }, 'Open Extensions'],
  [/^(config)\./, { name: 'configuration' }, 'Open Configuration'],
  [/^replication\./, { name: 'replication' }, 'Open Replication'],
  [/^(server|instance)\./, { name: 'servers' }, 'Open Servers'],
  [
    /^(database|table|schema|partition|bucket|atomicVisibility|archive)\./,
    { name: 'databases' },
    'Open Databases',
  ],
]

export function taskFix(kind: string): AlertFix | null {
  for (const [re, to, label] of TASK_RULES) if (re.test(kind)) return { to, label }
  return null
}
