// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The upload of the files of a release for a cluster that cannot reach GitHub (contract 0.39.0: `createUpgradeUpload`, `getUpgradeUpload`,
// `uploadUpgradeChunk`, `deleteUpgradeUpload`). The server refuses a file that the signed sums do not list, so the sums go first, then their
// signed notes, then the rest in the order the person chose them (the order of `kingres-cli upgrade upload add`). The chunks are sent by the
// resumable uploader of the data uploads: the upgrade uploads have the same shape and the same rules.
import { endpoints } from '@/api/endpoints'
import type { DataUpload } from '@/api/types'
import type { UploaderApi } from './uploader'

/** The largest file of a release the server accepts (`sizeBytes`, 1 GiB). */
export const MAX_RELEASE_FILE_BYTES = 1024 * 1024 * 1024

/** 0 for a sums file (the single file up to 0.4.1, or a part of 0.5.0), 1 for its signed note, 2 for any other file. */
export function releaseFileRank(name: string): number {
  if (
    name === 'kingres-SHA256SUMS' ||
    (name.startsWith('kingres-SHA256SUMS-') && !name.endsWith('.note'))
  )
    return 0
  if (name.startsWith('kingres-SHA256SUMS') && name.endsWith('.note')) return 1
  return 2
}

/** The files in the order the server needs them; a stable sort, so the others keep the order given. */
export function orderReleaseFiles<T extends { name: string }>(files: readonly T[]): T[] {
  return files
    .map((f, i) => ({ f, i }))
    .sort((a, b) => releaseFileRank(a.f.name) - releaseFileRank(b.f.name) || a.i - b.i)
    .map((x) => x.f)
}

/** A plain name of a release file, as the contract has it (`CreateUpgradeUploadRequest.fileName`: it starts with a letter, a digit, underscore or plus, so `.` and `..` are out). */
export const releaseFileNameOk = (name: string): boolean =>
  name.length <= 255 && /^[A-Za-z0-9_+][A-Za-z0-9._+-]*$/.test(name)

/** The uploader's calls, on the upgrade uploads. The answers have the fields of a data upload that the uploader reads. */
export const upgradeUploaderApi: UploaderApi = {
  createDataUpload: async (body) =>
    (await endpoints.createUpgradeUpload({
      fileName: body.fileName ?? '',
      sizeBytes: body.sizeBytes,
      ...(body.sha256 ? { sha256: body.sha256 } : {}),
    })) as unknown as DataUpload,
  getDataUpload: async (uploadId) =>
    (await endpoints.getUpgradeUpload(uploadId)) as unknown as DataUpload,
  uploadDataChunk: (uploadId, offset, chunk, signal) =>
    endpoints.uploadUpgradeChunk(uploadId, offset, chunk, signal),
  deleteDataUpload: (uploadId) => endpoints.deleteUpgradeUpload(uploadId),
  refreshSession: () => endpoints.refreshSession(),
}
