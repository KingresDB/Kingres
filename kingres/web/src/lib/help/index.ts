// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The help of every page, by route name. The text lives in one module per area and is loaded when the panel is
// first opened on a page of that area (so it is not part of the entry bundle). `HELP_ROUTES` is the list of
// pages that have help; a test checks it against the route table.
import type { HelpDoc, PageHelp } from './types'

export type HelpArea = 'cluster' | 'data' | 'operations' | 'platform'

/** Route name -> the area module that holds its text. */
export const HELP_AREA: Record<string, HelpArea> = {
  dashboard: 'cluster',
  servers: 'cluster',
  server: 'cluster',
  replication: 'cluster',
  rebalance: 'cluster',
  shards: 'cluster',
  'this-server': 'cluster',
  'this-server-logs': 'cluster',
  tasks: 'cluster',
  alerts: 'cluster',
  logs: 'cluster',
  databases: 'data',
  database: 'data',
  table: 'data',
  atomicVisibility: 'data',
  workbench: 'data',
  warmup: 'data',
  mirrors: 'data',
  mirror: 'data',
  'mirror-cutover': 'data',
  backup: 'operations',
  ledger: 'operations',
  security: 'operations',
  settings: 'platform',
  extensions: 'platform',
  upgrade: 'platform',
  configuration: 'platform',
}

export const HELP_ROUTES: string[] = Object.keys(HELP_AREA)

export function hasHelp(routeName: unknown): boolean {
  return typeof routeName === 'string' && Object.hasOwn(HELP_AREA, routeName)
}

const LOADERS: Record<HelpArea, () => Promise<{ default: Record<string, PageHelp> }>> = {
  cluster: () => import('./cluster'),
  data: () => import('./data'),
  operations: () => import('./operations'),
  platform: () => import('./platform'),
}

/** The help of one page, or undefined when the page has none. */
export async function loadHelp(routeName: string): Promise<PageHelp | undefined> {
  if (!hasHelp(routeName)) return undefined
  const area = HELP_AREA[routeName]!
  return (await LOADERS[area]()).default[routeName]
}

// The guide documents are published in the repository; the console links to them the way the footer links to the source.
const REPOSITORY = 'https://github.com/KingresDB/Kingres'
const GUIDE_BRANCH = 'kingres-18'

export function docUrl(doc: HelpDoc): string {
  return `${REPOSITORY}/blob/${GUIDE_BRANCH}/kingres/docs/guide/${doc.file}${doc.anchor ? '#' + doc.anchor : ''}`
}
