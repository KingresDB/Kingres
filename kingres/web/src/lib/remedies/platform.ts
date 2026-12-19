// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Remedies of the area: Settings, configuration, extensions, upgrade, security and this server.
//
// The routes below are the forms that these pages accept (the pages open the place the route names):
//   settings        hash #settings-replication | -auto-failover | -rebalance | -features | -trusted-owners | -analytics |
//                   -data-transfer | -anchor | -clone-snapshot | -live-transfer | -cdc
//   configuration   query tab=parameters|changes|time|extensions
//   extensions      query tab=catalogue|preload|history
//   upgrade         hash #up-set-h | #up-rel-h | #up-upload-h | #up-pre-h | #up-run-h | #up-keys-h
//   security        query tab=roles|access|network|ca|secrets|audit
//   this-server     (the page)
import type { Remedy, RemedyMap } from './types'

const preload: Remedy = {
  label: 'Open the preload list',
  to: { name: 'extensions', query: { tab: 'preload' } },
  op: 'setPreloadLibraries',
}
const files: Remedy = {
  label: 'See the files on every server',
  to: { name: 'extensions' },
  op: 'listExtensionCatalog',
}

export const platformRemedies: RemedyMap = {
  data_transfer_disabled: {
    label: 'Turn on data transfer in Settings',
    to: { name: 'settings', hash: '#settings-data-transfer' },
    op: 'updateClusterSettings',
    fix: { kind: 'setting', id: 'dataTransfer' },
  },
  config_change_superseded: {
    label: 'Open the changes to revert the later one',
    to: { name: 'configuration', query: { tab: 'changes' } },
    op: 'revertConfigChange',
  },
  extension_missing: preload,
  preload_worker_slots: preload,
  extension_unavailable: files,
  extension_version_mismatch: files,
  server_requirement_missing: files,
  cluster_upgrade_in_progress: {
    label: 'Open the upgrade run',
    to: { name: 'upgrade', hash: '#up-run-h' },
    op: 'getUpgradeStatus',
  },
  upgrade_in_progress: {
    label: 'Open the upgrade run',
    to: { name: 'upgrade', hash: '#up-run-h' },
    op: 'getUpgradeStatus',
  },
  upgrade_check_unavailable: {
    label: 'Upload the files of the release',
    to: { name: 'upgrade', hash: '#up-upload-h' },
    op: 'createUpgradeUpload',
  },
  upgrade_fetch_unavailable: {
    label: 'Upload the files of the release',
    to: { name: 'upgrade', hash: '#up-upload-h' },
    op: 'createUpgradeUpload',
  },
  system_database_stopped: {
    label: 'Start the instance on This server',
    to: { name: 'this-server' },
    op: 'startThisServerInstance',
  },
}

/** The step that a blocker of an extension switch needs first (the blocker `code` of the contract is not a problem code). */
const BLOCKER_REMEDY: Record<string, Remedy> = {
  libraryNotPreloaded: preload,
  preloadWorkerSlots: preload,
  packageMissing: files,
  filesMissing: files,
  filesDiffer: files,
  versionDiffers: files,
  requirementMissing: files,
  serverUnreachable: files,
}

export function blockerRemedy(code: string): Remedy | null {
  return BLOCKER_REMEDY[code] ?? null
}
