// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The pages of the side navigation, built from the router's route table: a page is listed only when the
// signed-in role satisfies the `x-required-role` of the operation it is built on. The side navigation and
// the command palette both use this list.
import { computed } from 'vue'
import { useRouter } from 'vue-router'
import { useSessionStore } from '@/stores/session'
import type { IconName } from '@/lib/icons'

/**
 * The order of the menu. `router.getRoutes()` sorts by how specific a path is, which put Extensions and Upgrade (settings/...) before the
 * Dashboard (0.4.0); the menu says what it wants: the dashboard first, the things that hold data, the work, then the settings.
 */
export const NAV_ORDER = [
  'Dashboard',
  'Servers',
  'Databases',
  'Mirrors',
  'Shards',
  'Replication',
  'Rebalance',
  'Security',
  'Ledger',
  'Backup',
  'Query workbench',
  'Tasks',
  'Alerts',
  'Logs',
  'Settings',
  'Configuration',
  'Extensions',
  'Upgrade',
  'Warm-up',
  'This server',
  'Local logs',
]

const ICON_BY_TITLE: Record<string, IconName> = {
  Dashboard: 'dashboard',
  Servers: 'servers',
  Databases: 'databases',
  Mirrors: 'mirrors',
  Shards: 'shards',
  Replication: 'replication',
  Rebalance: 'rebalance',
  Security: 'security',
  Ledger: 'ledger',
  Backup: 'backup',
  'Query workbench': 'workbench',
  Tasks: 'tasks',
  Alerts: 'alerts',
  Logs: 'logs',
  Settings: 'settings',
  Configuration: 'config',
  Extensions: 'extensions',
  Upgrade: 'upgrade',
  'Warm-up': 'warmup',
  'This server': 'thisServer',
  'Local logs': 'logs',
}

/** "g" then one letter jumps to a page (the keys are listed in the shortcut help). */
export const GO_KEYS: Record<string, string> = {
  d: 'Dashboard',
  s: 'Servers',
  b: 'Databases',
  m: 'Mirrors',
  r: 'Replication',
  k: 'Backup',
  w: 'Query workbench',
  t: 'Tasks',
  a: 'Alerts',
  l: 'Logs',
  c: 'Configuration',
}

export interface NavItem {
  name: string
  path: string
  title: string
  icon: IconName
  /** The key after "g", if the page has one. */
  key?: string
}

const rank = (title: string): number => {
  const i = NAV_ORDER.indexOf(title)
  return i === -1 ? NAV_ORDER.length : i
}

export function useNavItems() {
  const router = useRouter()
  const session = useSessionStore()

  function itemsFor(scope: 'cluster' | 'server'): NavItem[] {
    return router
      .getRoutes()
      .filter((r) => r.meta.nav === scope && r.meta.operation && session.can(r.meta.operation))
      .map((r) => {
        const title = r.meta.title ?? String(r.name)
        return {
          name: String(r.name),
          path: r.path,
          title,
          icon: ICON_BY_TITLE[title] ?? 'dashboard',
          key: Object.entries(GO_KEYS).find(([, t]) => t === title)?.[0],
        }
      })
      .sort((a, b) => rank(a.title) - rank(b.title))
  }

  const clusterItems = computed(() => itemsFor('cluster'))
  const serverItems = computed(() => itemsFor('server'))
  return { clusterItems, serverItems }
}
