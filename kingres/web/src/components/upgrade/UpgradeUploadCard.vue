<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The upload of the files of a release to the store of the manager leader, for a cluster that cannot reach GitHub (contract 0.39.0). The person
// chooses the files of one release (the signed sums and their notes, the manifest and the package files); they are sent one after the other in
// the order the server needs, each in chunks that survive a broken connection. The server checks every file against the signed sums when its
// last byte is in and refuses a file they do not list; nothing is installed by an upload. Needs kingres_admin (the button says so).
import { computed, onBeforeUnmount, ref, shallowRef } from 'vue'
import { useQueryClient } from '@tanstack/vue-query'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import SafeName from '@/components/SafeName.vue'
import { Uploader, type UploadSnapshot } from '@/lib/uploader'
import {
  MAX_RELEASE_FILE_BYTES,
  orderReleaseFiles,
  releaseFileNameOk,
  releaseFileRank,
  upgradeUploaderApi,
} from '@/lib/upgrade-upload'
import { formatBytes } from '@/lib/format'

interface Row {
  key: string
  file: File
  snapshot: UploadSnapshot | null
}

const client = useQueryClient()
const rows = shallowRef<Row[]>([])
const running = ref(false)
const stopped = ref<string | null>(null)
const cancelling = ref(false)
// One uploader per file, kept for the life of the card: it holds the id of the staged upload, so a pause, a break or the end of the session goes
// on from the offset the server holds and never starts a second upload of the same file.
const uploaders = new Map<string, Uploader>()
let current: Uploader | null = null
let gone = false

const keyOf = (f: File): string => `${f.name}:${f.size}:${f.lastModified}`

const badNames = computed(() =>
  rows.value.filter((r) => !releaseFileNameOk(r.file.name)).map((r) => r.file.name),
)
const tooLarge = computed(() =>
  rows.value.filter((r) => r.file.size > MAX_RELEASE_FILE_BYTES).map((r) => r.file.name),
)
const noSums = computed(
  () => rows.value.length > 0 && !rows.value.some((r) => releaseFileRank(r.file.name) === 0),
)
const blocked = computed(() => {
  if (rows.value.length === 0) return 'Choose the files of the release first.'
  if (badNames.value.length) return 'A file name is not the name of a release file.'
  if (tooLarge.value.length) return 'A file is larger than 1 GiB.'
  return ''
})
const done = computed(
  () => rows.value.length > 0 && rows.value.every((r) => r.snapshot?.phase === 'complete'),
)
// Rows whose staged upload exists on the server and is not complete: they can be continued, and cancelled (deleted).
const partial = computed(() =>
  rows.value.filter((r) => r.snapshot?.uploadId != null && r.snapshot.phase !== 'complete'),
)
const canContinue = computed(() => partial.value.length > 0)
const pendingDelete = computed(() => rows.value.filter((r) => r.snapshot?.deletePending))

function choose(e: Event): void {
  const input = e.target as HTMLInputElement
  const files = orderReleaseFiles(Array.from(input.files ?? []))
  const keep = new Set(files.map(keyOf))
  // A staged upload of a file that is no longer chosen would stay on the server with its room reserved: it is deleted.
  for (const [k, u] of uploaders) {
    if (!keep.has(k)) {
      if (u.snapshot.phase !== 'complete') void u.cancel()
      uploaders.delete(k)
    }
  }
  const before = new Map(rows.value.map((r) => [r.key, r.snapshot]))
  rows.value = files.map((file) => ({
    key: keyOf(file),
    file,
    snapshot: before.get(keyOf(file)) ?? null,
  }))
  stopped.value = null
}

function update(key: string, s: UploadSnapshot): void {
  if (gone) return
  rows.value = rows.value.map((r) => (r.key === key ? { ...r, snapshot: s } : r))
}

async function send(): Promise<void> {
  running.value = true
  stopped.value = null
  window.addEventListener('beforeunload', leaving)
  try {
    for (const row of rows.value.slice()) {
      if (gone) return
      if (row.snapshot?.phase === 'complete') continue
      let up = uploaders.get(row.key)
      const again = up !== undefined && up.snapshot.uploadId !== null
      if (!up) {
        up = new Uploader({
          file: row.file,
          api: upgradeUploaderApi,
          purpose: 'databaseArchive', // not capped by the size of one import; the cap of a release file is checked above
          maxFileBytes: MAX_RELEASE_FILE_BYTES,
          onChange: (s) => update(row.key, s),
        })
        uploaders.set(row.key, up)
      }
      current = up
      if (again) await up.resume()
      else await up.start()
      if (gone || cancelling.value || up.snapshot.phase === 'cancelled') return
      if (up.snapshot.phase !== 'complete') {
        stopped.value = row.file.name
        return
      }
    }
    void client.invalidateQueries({ queryKey: ['upgrade'] })
  } finally {
    current = null
    running.value = false
    window.removeEventListener('beforeunload', leaving)
  }
}

function pause(): void {
  current?.pause()
}

// Stops what runs and deletes every staged upload that is not complete (contract: deleteUpgradeUpload). Files that are complete stay in the store.
async function cancelAll(): Promise<void> {
  cancelling.value = true
  try {
    for (const row of rows.value.slice()) {
      const up = uploaders.get(row.key)
      if (!up || up.snapshot.phase === 'complete') continue
      await up.cancel()
      if (!up.snapshot.deletePending) {
        uploaders.delete(row.key)
        rows.value = rows.value.map((r) => (r.key === row.key ? { ...r, snapshot: null } : r))
      }
    }
    stopped.value = null
  } finally {
    cancelling.value = false
  }
}

function leaving(e: BeforeUnloadEvent): void {
  e.preventDefault()
}

onBeforeUnmount(() => {
  gone = true
  window.removeEventListener('beforeunload', leaving)
  // Stops the request in flight and the loop; the staged upload stays on the server (it expires), nothing more is sent.
  for (const u of uploaders.values()) u.detach()
})
const percent = (s: UploadSnapshot | null): number =>
  s && s.size > 0 ? Math.floor((s.offset / s.size) * 100) : 0
const phaseText = (s: UploadSnapshot | null): string => {
  if (!s) return 'waiting'
  switch (s.phase) {
    case 'complete':
      return 'verified against the signed sums'
    case 'sending':
    case 'starting':
      return `sending, ${percent(s)} %`
    case 'paused':
      return `paused at ${percent(s)} %`
    case 'password':
      return 'your session ended: sign in again in another tab, then press Continue'
    case 'cancelled':
      return s.deletePending
        ? 'cancelled, but the staged file could not be deleted yet'
        : 'cancelled'
    case 'failed':
      return s.failure === 'checksum'
        ? 'refused: the file differs from the signed sums'
        : `stopped (${s.failure ?? 'error'})`
    default:
      return 'waiting'
  }
}
// Read aloud when a file changes phase (not on every percent).
const liveText = computed(() => {
  const r =
    rows.value.find(
      (x) => x.snapshot && x.snapshot.phase !== 'complete' && x.snapshot.phase !== 'idle',
    ) ?? null
  if (!r || !r.snapshot) return done.value ? 'Every file is in the store.' : ''
  const p = r.snapshot.phase
  return p === 'sending' || p === 'starting'
    ? `Sending ${r.file.name}`
    : `: ${phaseText(r.snapshot)}`
})
const lastProblem = computed(() => rows.value.find((r) => r.snapshot?.problem)?.snapshot?.problem)
</script>

<template>
  <section class="card stack" aria-labelledby="up-upload-h" data-testid="upgrade-upload">
    <h2 id="up-upload-h">Upload the files of a release</h2>
    <p class="muted">
      For a cluster that cannot reach GitHub. Download the files of one release on another machine:
      the signed sums (<code>kingres-SHA256SUMS-*</code>) with their notes (<code>.note</code>), the
      manifest <code>kingres-upgrade-VERSION.json</code> and the packages of the platforms of your
      servers. They are sent to the manager leader, the sums first, and each file is checked against
      the signed sums. Nothing is installed by an upload.
    </p>
    <label for="up-files">Files of the release</label>
    <input
      id="up-files"
      type="file"
      multiple
      :disabled="running"
      data-testid="upgrade-upload-files"
      @change="choose"
    />
    <p v-if="noSums" class="notice tone-warn" data-testid="upgrade-upload-nosums">
      No signed sums are among the files. The server refuses a file that the sums it already holds
      do not list: add <code>kingres-SHA256SUMS-*</code> and their notes unless they were uploaded
      before.
    </p>
    <p v-if="badNames.length" class="notice tone-danger" data-testid="upgrade-upload-badname">
      Not the name of a release file: <SafeName :value="badNames.join(', ')" :max="200" />. Keep the
      names the release has.
    </p>
    <p v-if="tooLarge.length" class="notice tone-danger">
      Larger than 1 GiB: <SafeName :value="tooLarge.join(', ')" :max="200" />.
    </p>
    <ol v-if="rows.length" class="stack" data-testid="upgrade-upload-list">
      <li v-for="r in rows" :key="r.key">
        <SafeName :value="r.file.name" :max="120" />
        <span class="muted"> {{ formatBytes(r.file.size) }}, {{ phaseText(r.snapshot) }}</span>
        <progress
          v-if="r.snapshot && r.snapshot.phase !== 'idle'"
          :value="r.snapshot.offset"
          :max="r.snapshot.size"
          :aria-label="`Progress of ${r.file.name}`"
        ></progress>
      </li>
    </ol>
    <p class="sr-only" role="status" aria-live="polite" data-testid="upgrade-upload-live">
      {{ liveText }}
    </p>
    <ProblemNotice v-if="stopped && lastProblem" :error="lastProblem" />
    <p v-if="stopped" class="notice tone-warn" role="status" data-testid="upgrade-upload-stopped">
      The upload stopped at <SafeName :value="stopped" :max="120" />. The files before it are in the
      store; press Continue to go on, or Cancel to delete what was sent of the file.
    </p>
    <p v-if="done" class="notice tone-ok" role="status" data-testid="upgrade-upload-done">
      Every file is in the store. The release is listed above when its manifest and sums are
      complete.
    </p>
    <div class="row">
      <GateButton
        op="createUpgradeUpload"
        small
        :disabled="running || done"
        :blocked-reason="blocked"
        data-testid="upgrade-upload-send"
        @click="send"
      >
        {{ canContinue ? 'Continue' : 'Send the files' }}
      </GateButton>
      <button
        v-if="running"
        type="button"
        class="btn btn-small"
        data-testid="upgrade-upload-pause"
        @click="pause"
      >
        Pause
      </button>
      <button
        v-if="running || canContinue || pendingDelete.length"
        type="button"
        class="btn btn-small"
        :disabled="cancelling"
        data-testid="upgrade-upload-cancel"
        @click="cancelAll"
      >
        Cancel the upload
      </button>
    </div>
  </section>
</template>
