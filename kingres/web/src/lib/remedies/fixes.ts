// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// What a fix of a remedy does when it is taken in place: the words of the confirmation (what changes, what else happens), the
// operation that is called (the same client function that the Settings page and the tabs call, with the same request shape) and
// the queries that are read again afterwards. No new request is made here.
import { endpoints } from '@/api/endpoints'
import type { OperationId } from '@/api/roles'
import { keys } from '@/api/queries'
import { warmupKeys } from '@/composables/useWarmup'
import type { RemedyFix, SettingFix } from './types'

export interface FixPlan {
  /** The title of the confirmation, and the label of the button that opens it. */
  title: string
  button: string
  /** The operation that is called (a role below it does not get the button). */
  op: OperationId
  /** What changes, as a sentence. */
  changes: string
  /** What else happens or what is not done by this step, one sentence each. */
  effects: string[]
  /** Calls the operation. */
  run: () => Promise<unknown>
  /** The queries that are read again when it succeeded. */
  invalidate: readonly (readonly unknown[])[]
}

export type CloneSnapshotPart = NonNullable<SettingFix['part']>
export const CLONE_PARTS: { id: CloneSnapshotPart; title: string; why: string }[] = [
  { id: 'clone', title: 'Clone of a database', why: 'Databases can be cloned.' },
  {
    id: 'databaseSnapshots',
    title: 'Snapshots of a database',
    why: 'Snapshots of a database can be taken and gone back to.',
  },
  {
    id: 'tableSnapshots',
    title: 'Snapshots of a table',
    why: 'Snapshots of a table can be taken and gone back to.',
  },
]

/** The plan of a switch that is a member of the cluster settings. */
export function settingPlan(fix: SettingFix): FixPlan {
  switch (fix.id) {
    case 'dataTransfer':
      return {
        title: 'Turn on data transfer',
        button: 'Turn on data transfer now',
        op: 'updateClusterSettings',
        changes:
          'Allows table export and import (CSV files) for the whole cluster. Every other limit of data transfer stays as it is.',
        effects: [
          'Turning it on is recorded in the audit log.',
          'A transfer works only over HTTPS. Files are kept on the manager leader until their retention time ends.',
        ],
        run: () => endpoints.updateClusterSettings({ dataTransfer: { enabled: true } }),
        invalidate: [keys.clusterSettings, keys.cluster, keys.createOptions],
      }
    case 'cdc':
      return {
        title: 'Turn on mirroring',
        button: 'Turn on mirroring now',
        op: 'updateClusterSettings',
        changes:
          'Allows mirrors (read-only copies kept current from the log of another server) for the whole cluster.',
        effects: [
          'It is only the switch: no job runs and nothing connects to any source until a mirror is set up.',
          'It is refused, with the reason, when a server that can lead lacks the package kingres-cdc or cannot open the key of the credential store.',
        ],
        run: () => endpoints.updateClusterSettings({ cdc: { enabled: true } }),
        invalidate: [keys.clusterSettings, keys.cdcMirrors, keys.cdcSources],
      }
    case 'liveTransfer':
      return {
        title: 'Allow the live transfer',
        button: 'Allow the live transfer now',
        op: 'updateClusterSettings',
        changes:
          'Allows the live transfer of a database into or out of this cluster for the whole cluster.',
        effects: [
          'No transfer starts by itself: the switch only allows one to be started.',
          'It also starts the background jobs of the live transfer on the manager leader (the ones that watch the transfers); they stop again when the switch is turned off.',
          'It is refused, with the reason, when a server that can lead cannot open the key of the credential store.',
        ],
        run: () => endpoints.updateClusterSettings({ liveTransfer: { enabled: true } }),
        invalidate: [keys.clusterSettings, keys.cluster],
      }
    case 'warmup':
      return {
        title: 'Switch Warm-up on',
        button: 'Switch Warm-up on now',
        op: 'updateWarmupSettings',
        changes: 'Switches the master switch of Warm-up on. Its parts stay as they are.',
        effects: [
          'This stores the switch and nothing else. Every part still has its own switch, nothing restarts, and nothing is read until a part is switched on and you ask for it.',
        ],
        run: () => endpoints.updateWarmupSettings({ enabled: true }),
        invalidate: [warmupKeys.all],
      }
    case 'cloneSnapshot': {
      const part = fix.part
      const info = CLONE_PARTS.find((p) => p.id === part)
      return {
        title: info ? `Turn on ${info.title.toLowerCase()}` : 'Turn on clone and snapshots',
        button: info
          ? `Turn on ${info.title.toLowerCase()} now`
          : 'Turn on clone and snapshots now',
        op: 'updateCloneSnapshotSettings',
        changes: info
          ? `${info.why} Every limit of clone and snapshots stays as it is.`
          : 'Turns on the part that you choose. Every limit stays as it is.',
        effects: [
          'A change applies to the next operation; turning a part off later leaves what exists.',
        ],
        run: () => endpoints.updateCloneSnapshotSettings({ [part ?? 'clone']: { enabled: true } }),
        invalidate: [keys.cloneSnapshotSettings],
      }
    }
  }
}

/** The operation that takes the step of a fix (a role below it is not offered the button). */
export function fixOp(fix: RemedyFix): OperationId {
  return fix.kind === 'dialog' ? 'enableBackup' : settingPlan(fix).op
}

/** The plan of the part of clone and snapshots that the person chose (the fix names none). */
export function cloneSnapshotPlan(part: CloneSnapshotPart): FixPlan {
  return settingPlan({ kind: 'setting', id: 'cloneSnapshot', part })
}
