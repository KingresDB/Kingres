// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The upload of the files of a release (contract 0.39.0) with a mock that keeps the bytes and the offset like the server: several chunks, an
// offset that moved under the uploader (409), a connection that breaks, the refusal of the signed sums (422, the upload is deleted), the order
// of the files (409), pause and resume from the offset the server holds (one upload, never a second), and cancel (deleteUpgradeUpload).
import { beforeEach, describe, expect, it } from 'vitest'
import { createPinia } from 'pinia'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { endpoints } from '@/api/endpoints'
import { ApiError } from '@/api/problem'
import { getState } from '@/mocks/http'
import { upgradeOf } from '@/mocks/upgrade'
import { sha256Hex } from '@/mocks/sha256'
import { Uploader, type UploaderApi } from '@/lib/uploader'
import { releaseFileNameOk, upgradeUploaderApi } from '@/lib/upgrade-upload'
import { bytesOf, SEGMENT } from './transfer-helpers'
import { renderApp, signInAs } from './helpers'

const file = (bytes: Uint8Array<ArrayBuffer>, name: string) =>
  new File([bytes], name, { lastModified: 1_700_000_000_000 })

function make(f: File, wrap: Partial<UploaderApi> = {}) {
  return new Uploader({
    file: f,
    api: { ...upgradeUploaderApi, ...wrap },
    purpose: 'databaseArchive',
    chunkBytes: SEGMENT,
    sleep: async () => undefined,
  })
}

/** The state of the mock, after the sums (and their note) are in, so that other files are accepted. */
function withSumsUploaded(): void {
  const u = upgradeOf(getState())
  u.uploads.push({
    uploadId: '900',
    state: 'complete',
    fileName: 'kingres-SHA256SUMS.note',
    sizeBytes: 1,
    offset: 1,
    chunkBytesMax: 65536,
    chunkAlign: 65536,
    sha256: null,
  })
}

describe('the name of a release file', () => {
  it('follows the pattern of the contract', () => {
    for (const bad of ['.', '..', '.hidden', '-x', '', 'a'.repeat(256)])
      expect(releaseFileNameOk(bad)).toBe(false)
    for (const good of ['kingres-SHA256SUMS', '_x.deb', '+a', 'kingres_0.5.2_amd64.deb'])
      expect(releaseFileNameOk(good)).toBe(true)
  })
})

describe('the upload of a release file, at the library level', () => {
  beforeEach(async () => {
    await signInAs(createPinia())
    upgradeOf(getState()).chunkBytesMax = SEGMENT
    withSumsUploaded()
  })

  it('sends a file in several chunks, each at the offset the server holds', async () => {
    const bytes = bytesOf(3 * SEGMENT + 77)
    const offsets: number[] = []
    const u = make(file(bytes, 'kingres_0.5.2_amd64.deb'), {
      uploadDataChunk: (id, offset, chunk, signal) => {
        offsets.push(offset)
        return upgradeUploaderApi.uploadDataChunk(id, offset, chunk, signal)
      },
    })
    await u.start()
    expect(u.snapshot).toMatchObject({ phase: 'complete', sha256: sha256Hex(bytes) })
    expect(offsets).toEqual([0, SEGMENT, 2 * SEGMENT, 3 * SEGMENT])
    const rec = upgradeOf(getState()).uploads.find((x) => x.uploadId === u.snapshot.uploadId)!
    expect(rec).toMatchObject({ state: 'complete', offset: bytes.length })
  })

  it('reads the offset again after a conflict and goes on from where the server is', async () => {
    const bytes = bytesOf(3 * SEGMENT)
    let once = true
    const u = make(file(bytes, 'kingres_0.5.2_amd64.deb'), {
      uploadDataChunk: async (id, offset, chunk, signal) => {
        if (once && offset === 0) {
          once = false
          // another request writes the first chunk first: this request now carries a stale offset
          await endpoints.uploadUpgradeChunk(id, 0, chunk.slice(0, SEGMENT))
        }
        return upgradeUploaderApi.uploadDataChunk(id, offset, chunk, signal)
      },
    })
    await u.start()
    expect(u.snapshot.phase).toBe('complete')
    expect(u.snapshot.resumes).toBe(1)
  })

  it('answers a chunk at a wrong offset with the offset of the server (409), not with a refusal', async () => {
    const created = await endpoints.createUpgradeUpload({
      fileName: 'kingres-upgrade-0.5.2.json',
      sizeBytes: 2 * SEGMENT,
    })
    const wrong = await endpoints.uploadUpgradeChunk(
      created.uploadId,
      SEGMENT,
      new Blob([bytesOf(SEGMENT)]),
    )
    expect(wrong).toEqual({ offset: 0, conflict: true })
    const right = await endpoints.uploadUpgradeChunk(
      created.uploadId,
      0,
      new Blob([bytesOf(SEGMENT)]),
    )
    expect(right).toEqual({ offset: SEGMENT, conflict: false })
  })

  it('survives a broken connection: the offset is read again and the upload goes on', async () => {
    const bytes = bytesOf(3 * SEGMENT)
    upgradeOf(getState()).dropChunks = 2
    const u = make(file(bytes, 'kingres_0.5.2_amd64.deb'))
    await u.start()
    expect(u.snapshot).toMatchObject({ phase: 'complete', resumes: 2 })
    expect(
      upgradeOf(getState()).uploads.filter((x) => x.fileName === 'kingres_0.5.2_amd64.deb'),
    ).toHaveLength(1)
  })

  it('refuses a file the signed sums do not match: the server deletes the upload', async () => {
    const bytes = bytesOf(2 * SEGMENT)
    upgradeOf(getState()).expected['kingres_0.5.2_amd64.deb'] = 'f'.repeat(64)
    const u = make(file(bytes, 'kingres_0.5.2_amd64.deb'))
    await u.start()
    expect(u.snapshot).toMatchObject({ phase: 'failed', failure: 'checksum' })
    expect(
      upgradeOf(getState()).uploads.some((x) => x.fileName === 'kingres_0.5.2_amd64.deb'),
    ).toBe(false)
  })

  it('refuses a file before the signed sums and their note are in (409 upgrade_upload_order)', async () => {
    upgradeOf(getState()).uploads = []
    const err = await endpoints
      .createUpgradeUpload({ fileName: 'kingres_0.5.2_amd64.deb', sizeBytes: 10 })
      .catch((e: unknown) => e)
    expect(err).toBeInstanceOf(ApiError)
    expect((err as ApiError).code).toBe('upgrade_upload_order')
    const u = make(file(bytesOf(10), 'kingres_0.5.2_amd64.deb'))
    await u.start()
    expect(u.snapshot.phase).toBe('failed')
  })

  it('pauses and goes on from the offset the server holds, in the same upload', async () => {
    const bytes = bytesOf(4 * SEGMENT)
    const holder: { u?: Uploader } = {}
    holder.u = make(file(bytes, 'kingres_0.5.2_amd64.deb'), {
      uploadDataChunk: async (id, offset, chunk, signal) => {
        const r = await upgradeUploaderApi.uploadDataChunk(id, offset, chunk, signal)
        if (offset === SEGMENT) holder.u!.pause()
        return r
      },
    })
    const u = holder.u
    await u.start()
    expect(u.snapshot.phase).toBe('paused')
    const id = u.snapshot.uploadId!
    const held = upgradeOf(getState()).uploads.find((x) => x.uploadId === id)!.offset
    expect(held).toBeGreaterThan(0)
    expect(held).toBeLessThan(bytes.length)
    await u.resume()
    expect(u.snapshot).toMatchObject({ phase: 'complete', uploadId: id, sha256: sha256Hex(bytes) })
    expect(
      upgradeOf(getState()).uploads.filter((x) => x.fileName === 'kingres_0.5.2_amd64.deb'),
    ).toHaveLength(1)
  })

  it('cancels: the staged file is deleted on the server', async () => {
    const holder: { u?: Uploader } = {}
    holder.u = make(file(bytesOf(4 * SEGMENT), 'kingres_0.5.2_amd64.deb'), {
      uploadDataChunk: async (id, offset, chunk, signal) => {
        const r = await upgradeUploaderApi.uploadDataChunk(id, offset, chunk, signal)
        if (offset === 0) holder.u!.pause()
        return r
      },
    })
    const u = holder.u
    await u.start()
    expect(
      upgradeOf(getState()).uploads.some((x) => x.fileName === 'kingres_0.5.2_amd64.deb'),
    ).toBe(true)
    await u.cancel()
    expect(u.snapshot.phase).toBe('cancelled')
    expect(
      upgradeOf(getState()).uploads.some((x) => x.fileName === 'kingres_0.5.2_amd64.deb'),
    ).toBe(false)
    expect(Object.keys(upgradeOf(getState()).received)).not.toContain(String(u.snapshot.uploadId))
  })
})

describe('the upload card', () => {
  it('sends a file of several chunks and shows it verified', async () => {
    const user = userEvent.setup()
    await renderApp('/settings/upgrade')
    upgradeOf(getState()).chunkBytesMax = SEGMENT
    const card = within(await screen.findByTestId('upgrade-upload'))
    await user.upload(card.getByTestId('upgrade-upload-files'), [
      file(bytesOf(10), 'kingres-SHA256SUMS'),
      file(bytesOf(10), 'kingres-SHA256SUMS.note'),
      file(bytesOf(2 * SEGMENT + 5), 'kingres_0.5.2_amd64.deb'),
    ])
    await waitFor(() =>
      expect(card.getByTestId('upgrade-upload-send')).not.toHaveAttribute('aria-disabled'),
    )
    await user.click(card.getByTestId('upgrade-upload-send'))
    expect(await card.findByTestId('upgrade-upload-done')).toBeInTheDocument()
    expect(card.getAllByRole('progressbar')).toHaveLength(3)
  })

  it('stops at a file the sums refuse, and Cancel deletes what is staged', async () => {
    const user = userEvent.setup()
    await renderApp('/settings/upgrade')
    const s = upgradeOf(getState())
    s.chunkBytesMax = SEGMENT
    s.expected['kingres_0.5.2_amd64.deb'] = 'f'.repeat(64)
    const card = within(await screen.findByTestId('upgrade-upload'))
    await user.upload(card.getByTestId('upgrade-upload-files'), [
      file(bytesOf(10), 'kingres-SHA256SUMS'),
      file(bytesOf(10), 'kingres-SHA256SUMS.note'),
      file(bytesOf(SEGMENT + 5), 'kingres_0.5.2_amd64.deb'),
    ])
    await waitFor(() =>
      expect(card.getByTestId('upgrade-upload-send')).not.toHaveAttribute('aria-disabled'),
    )
    await user.click(card.getByTestId('upgrade-upload-send'))
    const stopped = await card.findByTestId('upgrade-upload-stopped')
    expect(stopped).toHaveTextContent('kingres_0.5.2_amd64.deb')
    expect(card.getByTestId('upgrade-upload-list')).toHaveTextContent(
      'differs from the signed sums',
    )
    expect(card.getByTestId('upgrade-upload-send')).toHaveTextContent('Continue')
    await user.click(card.getByTestId('upgrade-upload-cancel'))
    await waitFor(() => expect(card.queryByTestId('upgrade-upload-stopped')).toBeNull())
    expect(card.getByTestId('upgrade-upload-send')).toHaveTextContent('Send the files')
    expect(s.uploads.map((x) => x.fileName)).toEqual([
      'kingres-SHA256SUMS',
      'kingres-SHA256SUMS.note',
    ])
  })
})
