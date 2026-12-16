<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The upload of the files of a release to the store of the manager leader, for a cluster that cannot reach GitHub (contract 0.39.0). The person
// chooses the files of one release (the signed sums and their notes, the manifest and the package files); they are sent one after the other in
// the order the server needs, each in chunks that survive a broken connection. The server checks every file against the signed sums when its
// last byte is in and refuses a file they do not list; nothing is installed by an upload. Needs kingres_admin (the button says so).
import { computed, ref, shallowRef } from 'vue'
import { useQueryClient } from '@tanstack/vue-query'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import SafeName from '@/components/SafeName.vue'
import { Uploader, type UploadSnapshot } from '@/lib/uploader'
import {
  MAX_RELEASE_FILE_BYTES,
  orderReleaseFiles,
  releaseFileNameOk,
  upgradeUploaderApi,
} from '@/lib/upgrade-upload'
import { formatBytes } from '@/lib/format'

interface Row {
  file: File
  snapshot: UploadSnapshot | null
}

const client = useQueryClient()
const rows = shallowRef<Row[]>([])
const running = ref(false)
const stopped = ref<string | null>(null)
let current: Uploader | null = null

const badNames = computed(() =>
  rows.value.filter((r) => !releaseFileNameOk(r.file.name)).map((r) => r.file.name),
)
const tooLarge = computed(() =>
  rows.value.filter((r) => r.file.size > MAX_RELEASE_FILE_BYTES).map((r) => r.file.name),
)
const noSums = computed(
  () =>
    rows.value.length > 0 && !rows.value.some((r) => r.file.name.startsWith('kingres-SHA256SUMS')),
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

function choose(e: Event): void {
  const input = e.target as HTMLInputElement
  const files = Array.from(input.files ?? [])
  rows.value = orderReleaseFiles(files).map((file) => ({ file, snapshot: null }))
  stopped.value = null
}

function update(i: number, s: UploadSnapshot): void {
  const next = rows.value.slice()
  next[i] = { ...next[i]!, snapshot: s }
  rows.value = next
}

async function send(): Promise<void> {
  running.value = true
  stopped.value = null
  try {
    for (let i = 0; i < rows.value.length; i++) {
      const row = rows.value[i]!
      if (row.snapshot?.phase === 'complete') continue
      current = new Uploader({
        file: row.file,
        api: upgradeUploaderApi,
        purpose: 'databaseArchive', // not capped by the size of one import; the cap of a release file is checked above
        maxFileBytes: MAX_RELEASE_FILE_BYTES,
        onChange: (s) => update(i, s),
      })
      await current.start()
      const s = current.snapshot
      if (s.phase !== 'complete') {
        stopped.value = row.file.name
        return
      }
    }
    void client.invalidateQueries({ queryKey: ['upgrade'] })
  } finally {
    current = null
    running.value = false
  }
}

function pause(): void {
  current?.pause()
}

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
      return 'your session ended: sign in again in another tab, then send again'
    case 'cancelled':
      return 'cancelled'
    case 'failed':
      return s.failure === 'checksum'
        ? 'refused: the file differs from the signed sums'
        : `stopped (${s.failure ?? 'error'})`
    default:
      return 'waiting'
  }
}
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
      <li v-for="r in rows" :key="r.file.name">
        <SafeName :value="r.file.name" :max="120" />
        <span class="muted"> {{ formatBytes(r.file.size) }}, {{ phaseText(r.snapshot) }}</span>
      </li>
    </ol>
    <ProblemNotice v-if="stopped && lastProblem" :error="lastProblem" />
    <p v-if="stopped" class="notice tone-warn" role="status" data-testid="upgrade-upload-stopped">
      The upload stopped at <SafeName :value="stopped" :max="120" />. The files before it are in the
      store; send again to go on.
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
        Send the files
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
    </div>
  </section>
</template>
