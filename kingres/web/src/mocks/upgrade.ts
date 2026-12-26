// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The 16 operations of the tag `Upgrade` (contract 0.39.0, phase 19) for the mock API. This is the
// small first form that the contract test needs: a status, the settings, one release, a preflight, a run that is a task,
// the keys. The console page (increment W1) will extend it; what it answers is what the contract says.
import type { components } from '@/api/schema'
import type { OperationId } from '@/api/operations.generated'
import type { Task } from '@/api/types'
import { accepted, ok, problem, validationFailed, type Ctx, type Handler, type Reply } from './http'
import { createTask, nowIso, type MockState } from './state'
import { sha256Hex } from './sha256'

type S = components['schemas']

export interface UpgradeState {
  settings: S['UpgradeSettings']
  checked: boolean
  state: 'none' | 'mixed'
  target?: string
  keys: S['UpgradeKey'][]
  uploads: S['UpgradeUpload'][]
  /** The bytes each upload holds, by upload id (the offset is their length). */
  received: Record<string, Uint8Array[]>
  /** The SHA-256 the signed sums list for a file name; a file that differs is refused when its last byte is in (422, the upload is deleted). */
  expected: Record<string, string>
  /** The largest chunk the server accepts (default 64 MiB; a test lowers it to get several chunks from a small file). */
  chunkBytesMax: number
  /** The next N chunk requests are dropped before they are stored, as a connection that breaks does. */
  dropChunks: number
  nextUploadId: number
  // A cluster whose servers run from the container image under the Kubernetes operator (contract 0.48.0); awaiting is the server an image run waits for.
  image?: boolean
  /** The servers run from the image with no orchestrator (plain Docker): `orchestrator: none`. */
  plainDocker?: boolean
  /** A container without the upgrade service (its internal API is off): only the status answers. */
  noService?: boolean
  awaiting?: string
  /** The run passed the first extension update (a test sets it). */
  pointOfNoReturn?: boolean
  /** The version that a server runs, by server id (the default is 0.2.0). */
  versions?: Record<string, string>
}

const states = new WeakMap<MockState, UpgradeState>()

export function upgradeOf(s: MockState): UpgradeState {
  let u = states.get(s)
  if (!u) {
    u = {
      settings: { checkEnabled: false, checkIntervalSeconds: 86400, fetchEnabled: false },
      checked: false,
      state: 'none',
      keys: [{ fingerprint: 'a'.repeat(64), state: 'trusted', endorsed: true }],
      uploads: [],
      received: {},
      expected: {},
      chunkBytesMax: 67108864,
      dropChunks: 0,
      nextUploadId: 1,
    }
    states.set(s, u)
  }
  return u
}

const VERSION = /^[0-9]+\.[0-9]+\.[0-9]+$/
const NEWER = '0.3.0'

const release = (): S['UpgradeRelease'] => ({
  version: NEWER,
  source: 'github',
  publishedAt: '2026-12-01T00:00:00Z',
  notes:
    '<!-- SPDX-License-Identifier: AGPL-3.0-only -->\n# Release 0.3.0\n\nText from GitHub, shown as text: <img src=x onerror=alert(1)> and **bold** and `code`.\n\n- first item\n- second item\n',
  stored: true,
  verified: true,
  signedBy: 'a'.repeat(64),
})

function runOf(s: MockState, c: Ctx): Task {
  const id = Number(c.params.taskId)
  const rec = s.tasks.find((t) => t.task.id === id && t.task.kind === 'cluster.upgrade')
  if (!rec) throw problem('not_found', 'No such upgrade run.')
  return rec.task
}

function status(s: MockState): S['UpgradeStatus'] {
  const u = upgradeOf(s)
  const run = s.tasks.find((t) => t.task.kind === 'cluster.upgrade')
  return {
    state: u.state,
    ...(u.target ? { targetVersion: u.target } : {}),
    servers: s.servers.map((x) => ({
      serverId: x.id,
      name: x.id,
      version: u.versions?.[x.id] ?? '0.2.0',
      platform: 'deb-amd64',
      packages: ['kingres-pg18 0.2.0'],
      helperVersion: '0.2.0',
      helperPresent: true,
      storeVerified: u.checked,
      keys: u.keys.filter((k) => k.state === 'trusted').map((k) => k.fingerprint),
      ...(u.image
        ? {
            fromImage: true,
            orchestrator: u.plainDocker ? ('none' as const) : ('kubernetes' as const),
          }
        : {}),
    })),
    ...(u.checked ? { available: release() } : {}),
    ...(run ? { taskId: run.task.id } : {}),
    pointOfNoReturn: u.pointOfNoReturn === true,
    imageRun: u.image === true,
    ...(u.image
      ? { method: u.plainDocker ? ('containerImage' as const) : ('kubernetesOperator' as const) }
      : {}),
    ...(u.image && run ? { variant: 'image' as const } : {}),
    ...(u.image && u.awaiting
      ? { awaiting: { serverId: u.awaiting, since: '2026-12-05T10:00:00Z' } }
      : {}),
  }
}

const versionOf = (b: { version?: unknown }): string => {
  if (typeof b.version !== 'string' || !VERSION.test(b.version))
    throw validationFailed([{ field: '/version', message: 'Three numbers separated by dots.' }])
  return b.version
}

export function upgradeHandlers(): Partial<Record<OperationId, Handler>> {
  const handlers: Partial<Record<OperationId, Handler>> = {
    getUpgradeStatus: (c) => ok(status(c.s)),
    getUpgradeSettings: (c) => ok(upgradeOf(c.s).settings),
    updateUpgradeSettings: (c) => {
      const b = (c.body ?? {}) as S['UpgradeSettings']
      if (!Number.isInteger(b.checkIntervalSeconds) || b.checkIntervalSeconds < 3600)
        throw validationFailed([
          { field: '/checkIntervalSeconds', message: 'At least 3600 seconds.' },
        ])
      upgradeOf(c.s).settings = b
      return ok(b)
    },
    checkUpgrade: (c) => {
      upgradeOf(c.s).checked = true
      return ok({ items: [release()], checkedAt: nowIso() })
    },
    listUpgradeReleases: (c) => {
      const u = upgradeOf(c.s)
      return ok(u.checked ? { items: [release()], checkedAt: nowIso() } : { items: [] })
    },
    fetchUpgradeRelease: (c) => {
      if (c.params.version !== NEWER) throw problem('not_found', 'No such release.')
      return accepted(
        createTask(c.s, {
          kind: 'upgrade.fetch',
          subject: { type: 'cluster', id: 'upgrade-fetch' },
          steps: ['Fetch the files', 'Verify on every server'],
          apply: () => {
            upgradeOf(c.s).checked = true
          },
        }),
      )
    },
    getUpgradePreflight: (c) => {
      const version = versionOf((c.body ?? {}) as { version?: unknown })
      return ok({
        version,
        startable: true,
        checks: [
          { id: 'P1', name: 'Servers', status: 'ok', reason: 'Every server answers.' },
          {
            id: 'P11',
            name: 'Backup',
            status: 'warning',
            reason: 'The backup is yours to confirm.',
          },
        ],
        groups: [{ groupId: 0, synchronousStandby: true }],
        visibilityDatabases: [],
      })
    },
    startUpgrade: (c) => {
      const u = upgradeOf(c.s)
      const b = (c.body ?? {}) as S['StartUpgradeRequest']
      const version = versionOf(b)
      const errors: { field: string; message: string }[] = []
      if (b.confirm !== version)
        errors.push({ field: '/confirm', message: 'Type the target version.' })
      if (b.confirmBackup !== true)
        errors.push({ field: '/confirmBackup', message: 'Must be true.' })
      if (errors.length > 0) throw validationFailed(errors)
      if (
        c.s.tasks.some(
          (t) =>
            t.task.kind === 'cluster.upgrade' &&
            t.task.state !== 'done' &&
            t.task.state !== 'failed',
        )
      )
        throw problem('upgrade_in_progress')
      if (u.state === 'mixed') throw problem('cluster_upgrade_in_progress')
      return accepted(
        createTask(c.s, {
          kind: 'cluster.upgrade',
          subject: { type: 'cluster', id: 'upgrade' },
          steps: ['Preflight', 'Take a restore point', 'Final check', 'Clean the store'],
          apply: () => {
            u.state = 'none'
            delete u.target
          },
        }),
      )
    },
    pauseUpgrade: (c) => ok(runOf(c.s, c)),
    resumeUpgrade: (c) => ok(runOf(c.s, c)),
    cancelUpgrade: (c) => {
      const run = runOf(c.s, c)
      const b = (c.body ?? {}) as S['CancelUpgradeRequest']
      const u = upgradeOf(c.s)
      if (u.target && b.confirm !== u.target)
        throw validationFailed([{ field: '/confirm', message: 'Type the target version.' }])
      return ok(run)
    },
    declareUpgradeConsistent: (c) => {
      const u = upgradeOf(c.s)
      u.state = 'none'
      delete u.target
      return ok(status(c.s))
    },
    restoreUpgradePrimaries: (c) =>
      accepted(
        createTask(c.s, {
          kind: 'replication.restorePreferredPrimaries',
          subject: { type: 'replication', id: 'cluster' },
          steps: ['Restore the preferred primaries'],
          apply: () => undefined,
        }),
      ),
    createUpgradeUpload: (c) => {
      const b = (c.body ?? {}) as S['CreateUpgradeUploadRequest']
      if (typeof b.fileName !== 'string' || !/^[A-Za-z0-9_+][A-Za-z0-9._+-]*$/.test(b.fileName))
        throw validationFailed([{ field: '/fileName', message: 'A plain file name.' }])
      const u = upgradeOf(c.s)
      // the sums and their notes go first: the single file of a release up to 0.4.1 or the parts of 0.5.0 (kingres-SHA256SUMS-<part>), each with a note
      const signedName = /^kingres-SHA256SUMS(-[A-Za-z0-9._+-]+)?(\.note)?$/
      if (
        !signedName.test(b.fileName) &&
        !u.uploads.some((x) => /^kingres-SHA256SUMS(-[A-Za-z0-9._+-]+)?\.note$/.test(x.fileName))
      )
        throw problem('upgrade_upload_order')
      const up: S['UpgradeUpload'] = {
        uploadId: String(u.nextUploadId++),
        state: 'receiving',
        fileName: b.fileName,
        sizeBytes: b.sizeBytes,
        offset: 0,
        chunkBytesMax: u.chunkBytesMax,
        chunkAlign: 65536,
        sha256: null,
      }
      u.uploads.push(up)
      u.received[up.uploadId] = []
      return { status: 201, body: up }
    },
    getUpgradeUpload: (c) => {
      const up = upgradeOf(c.s).uploads.find((x) => x.uploadId === c.params.uploadId)
      if (!up) throw problem('not_found', 'No such upload.')
      return ok(up)
    },
    uploadUpgradeChunk: async (c): Promise<Reply> => {
      const u = upgradeOf(c.s)
      const up = u.uploads.find((x) => x.uploadId === c.params.uploadId)
      if (!up) throw problem('not_found', 'No such upload.')
      const asked = c.request.headers.get('Upload-Offset')
      if (asked === null || !/^\d{1,15}$/.test(asked))
        throw validationFailed([
          { field: 'Upload-Offset', message: 'Send the offset as a number.' },
        ])
      const bytes = new Uint8Array(await c.request.arrayBuffer())
      if (up.state !== 'receiving') throw problem('not_found', 'The upload does not exist.')
      if (u.dropChunks > 0) {
        u.dropChunks -= 1
        return { status: 0, networkError: true }
      }
      if (Number(asked) !== up.offset)
        return {
          status: 409,
          headers: {
            'Upload-Offset': String(up.offset),
            'Content-Type': 'application/problem+json',
          },
          body: {
            type: 'https://kingresdb.example/problems/upload-offset-mismatch',
            title: 'upload offset mismatch',
            status: 409,
            code: 'upload_offset_mismatch',
            detail: `The upload is at offset ${up.offset}.`,
          },
        }
      if (bytes.length > up.chunkBytesMax || up.offset + bytes.length > up.sizeBytes)
        throw problem('chunk_too_large', 'The chunk is larger than the server accepts.')
      const last = up.offset + bytes.length === up.sizeBytes
      if (bytes.length % up.chunkAlign !== 0 && !last)
        throw validationFailed([
          {
            field: 'Content-Length',
            message: 'A chunk is a multiple of 65536 bytes unless it is the last.',
          },
        ])
      u.received[up.uploadId]!.push(bytes)
      up.offset += bytes.length
      if (up.offset === up.sizeBytes) {
        const all = new Uint8Array(up.sizeBytes)
        let at = 0
        for (const p of u.received[up.uploadId]!) {
          all.set(p, at)
          at += p.length
        }
        const sum = sha256Hex(all)
        const want = u.expected[up.fileName]
        if (want !== undefined && want !== sum) {
          u.uploads = u.uploads.filter((x) => x !== up)
          delete u.received[up.uploadId]
          throw problem('upload_checksum_mismatch', 'The file differs from the signed sums.')
        }
        up.state = 'complete'
        up.sha256 = sum
      }
      return { status: 204, headers: { 'Upload-Offset': String(up.offset) } }
    },
    deleteUpgradeUpload: (c) => {
      const u = upgradeOf(c.s)
      if (!u.uploads.some((x) => x.uploadId === c.params.uploadId))
        throw problem('not_found', 'No such upload.')
      u.uploads = u.uploads.filter((x) => x.uploadId !== c.params.uploadId)
      delete u.received[c.params.uploadId as string]
      return { status: 204 }
    },
    listUpgradeKeys: (c) => ok({ items: upgradeOf(c.s).keys }),
    addUpgradeKey: (c) => {
      const b = (c.body ?? {}) as S['AddUpgradeKeyRequest']
      if (typeof b.key !== 'string' || b.key === '')
        throw validationFailed([{ field: '/key', message: 'Required.' }])
      const key: S['UpgradeKey'] = {
        fingerprint: '0123456789abcdef'.repeat(4),
        state: b.endorsement ? 'trusted' : 'pending',
        endorsed: Boolean(b.endorsement),
      }
      upgradeOf(c.s).keys.push(key)
      return { status: 201, body: key }
    },
    retireUpgradeKey: (c) => {
      const key = upgradeOf(c.s).keys.find((k) => k.fingerprint === c.params.fingerprint)
      if (!key) throw problem('not_found', 'No such key.')
      const b = (c.body ?? {}) as S['RetireUpgradeKeyRequest']
      if (typeof b.statement !== 'string' || b.statement === '') throw problem('statement_invalid')
      key.state = 'retired'
      return ok(key)
    },
  }
  return Object.fromEntries(
    Object.entries(handlers).map(([op, h]) => [
      op,
      (c: Ctx): Reply => {
        if (op !== 'getUpgradeStatus' && upgradeOf(c.s).noService)
          throw problem('unsupported_operation', 'This is a container deployment.')
        return h(c) as Reply
      },
    ]),
  )
}
