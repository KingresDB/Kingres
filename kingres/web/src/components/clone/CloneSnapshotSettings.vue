<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The section "Clone and snapshots" of the Settings page (phase 23, contract 0.50.0, design sections 6 and 20): the three switches, each with
// the sentence that says what is off, and every limit with its range and default. A change applies to the next operation, and turning a
// part off leaves what exists. Only the members that changed are sent; the server checks every range and names every refused field.
import { computed, reactive, ref, watch } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import FormField from '@/components/FormField.vue'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import { endpoints } from '@/api/endpoints'
import { describeProblem } from '@/api/problem'
import { keys, useCloneSnapshotSettings } from '@/api/queries'
import type { CloneSnapshotSettings, CloneSnapshotSettingsUpdate } from '@/api/types'

type Group = 'clone' | 'databaseSnapshots' | 'tableSnapshots'
interface Limit {
  group: Group
  key: string
  label: string
  hint: string
  /** A choice from a list instead of a number. */
  options?: string[]
}

/** The words for the values of the choices: the setting holds the name the server uses. */
const OPTION_LABEL: Record<string, string> = {
  auto: 'Automatic',
  fileCopy: 'File copy',
  walLog: 'WAL log',
  clone: 'Clone (share blocks)',
  copy: 'Copy',
}

const GROUPS: { id: Group; title: string; off: string; limits: Limit[] }[] = [
  {
    id: 'clone',
    title: 'Clone of a database',
    off: 'While this is off, no database can be cloned and the plan of a clone is refused. Clones that exist stay databases.',
    limits: [
      {
        group: 'clone',
        key: 'strategy',
        label: 'Strategy',
        hint: 'Automatic, file copy or WAL log.',
        options: ['auto', 'fileCopy', 'walLog'],
      },
      {
        group: 'clone',
        key: 'fileCopyMethod',
        label: 'File copy method',
        hint: 'Automatic, clone or copy. Automatic clones where the probe finds that blocks can be shared.',
        options: ['auto', 'clone', 'copy'],
      },
      {
        group: 'clone',
        key: 'walLogBelowBytes',
        label: 'WAL log below (bytes)',
        hint: '0 to 1 TiB. With auto, an instance that cannot share blocks uses the WAL log below this size.',
      },
      {
        group: 'clone',
        key: 'maxClosedSeconds',
        label: 'Longest closed time (seconds)',
        hint: '30 to 86400. The copy is cancelled and the source opened again beyond this.',
      },
      {
        group: 'clone',
        key: 'quietSeconds',
        label: 'Quiet wait (seconds)',
        hint: '5 to 600. How long the closure waits for the last sessions and transactions.',
      },
      {
        group: 'clone',
        key: 'freeSpacePercent',
        label: 'Free space to keep (percent)',
        hint: '5 to 50 of the data disk, on every server, after the worst-case copy.',
      },
      {
        group: 'clone',
        key: 'maxStandbyReplaySeconds',
        label: 'Longest standby replay (seconds)',
        hint: '5 to 3600. A standby replays the copy after the primary, and a failover waits for it.',
      },
      {
        group: 'clone',
        key: 'templateMaxBytes',
        label: 'Largest structure-only source (bytes)',
        hint: '0 to 100 TiB. A structure-only clone copies the data first; 0 refuses every one.',
      },
    ],
  },
  {
    id: 'databaseSnapshots',
    title: 'Snapshots of a database',
    off: 'While this is off, no snapshot can be taken and none can be gone back to. Snapshots that exist stay, can be listed and can be deleted.',
    limits: [
      {
        group: 'databaseSnapshots',
        key: 'maxPerDatabase',
        label: 'Snapshots of one database',
        hint: '1 to 50, the ones made before a going back included.',
      },
      {
        group: 'databaseSnapshots',
        key: 'maxBytesPercent',
        label: 'Disk share of all snapshots (percent)',
        hint: '5 to 80 of the data disk of the fullest server, worst case.',
      },
      {
        group: 'databaseSnapshots',
        key: 'expireAfterDays',
        label: 'Expire a manual snapshot after (days)',
        hint: '0 to 3650. 0 is never.',
      },
    ],
  },
  {
    id: 'tableSnapshots',
    title: 'Snapshots of a table',
    off: 'While this is off, no table snapshot can be taken and none can be gone back to. Snapshots that exist stay, can be listed and can be deleted.',
    limits: [
      {
        group: 'tableSnapshots',
        key: 'maxPerTable',
        label: 'Snapshots of one table',
        hint: '1 to 20.',
      },
      {
        group: 'tableSnapshots',
        key: 'maxBytes',
        label: 'Largest table (bytes)',
        hint: '1 MiB to 100 TiB.',
      },
      {
        group: 'tableSnapshots',
        key: 'lockWaitSeconds',
        label: 'Lock wait (seconds)',
        hint: '1 to 600. How long a snapshot or a going back keeps retrying for its locks.',
      },
      {
        group: 'tableSnapshots',
        key: 'maxLockHoldSeconds',
        label: 'Longest lock hold (seconds)',
        hint: '5 to 7200. How long a going back holds the table locked.',
      },
      {
        group: 'tableSnapshots',
        key: 'maxCopySeconds',
        label: 'Longest copy (seconds)',
        hint: '30 to 86400. How long the read session of a snapshot may stay open.',
      },
    ],
  },
]

const client = useQueryClient()
const settings = useCloneSnapshotSettings()
const current = computed(() => settings.data.value)
const form = reactive<Record<string, string | boolean>>({})
const dirty = ref(false)
const saved = ref(false)
const unchanged = ref(false)
const path = (g: string, k: string): string => `${g}.${k}`

function load(s: CloneSnapshotSettings): void {
  for (const g of GROUPS) {
    const values = s[g.id] as unknown as Record<string, number | string | boolean>
    form[path(g.id, 'enabled')] = values.enabled as boolean
    for (const l of g.limits) form[path(g.id, l.key)] = String(values[l.key])
  }
  dirty.value = false
}
watch(
  current,
  (s) => {
    if (s && !dirty.value) load(s)
  },
  { immediate: true },
)

const save = useMutation({
  mutationFn: (body: CloneSnapshotSettingsUpdate) => endpoints.updateCloneSnapshotSettings(body),
  onSuccess: async (s) => {
    load(s)
    saved.value = true
    await client.invalidateQueries({ queryKey: keys.cloneSnapshotSettings })
  },
})
const serverErrors = computed(() =>
  save.error.value ? describeProblem(save.error.value).fieldErrors : {},
)
/** The server names a field as a JSON pointer; the form names it as a path. */
const errorFor = (g: string, k: string): string | undefined =>
  serverErrors.value[`/${g}/${k}`] ?? serverErrors.value[path(g, k)]

function submit(): void {
  saved.value = false
  unchanged.value = false
  const s = current.value
  if (!s) return
  const body: Record<string, Record<string, unknown>> = {}
  for (const g of GROUPS) {
    const values = s[g.id] as unknown as Record<string, number | string | boolean>
    const change: Record<string, unknown> = {}
    if (form[path(g.id, 'enabled')] !== values.enabled) change.enabled = form[path(g.id, 'enabled')]
    for (const l of g.limits) {
      const raw = String(form[path(g.id, l.key)] ?? '')
      const was = values[l.key]
      if (raw === String(was)) continue
      // A number that is not a whole number is sent as it is, so that the server names the field; a list value is sent as text.
      change[l.key] = l.options ? raw : /^-?\d+$/.test(raw) ? Number(raw) : raw
    }
    if (Object.keys(change).length > 0) body[g.id] = change
  }
  if (Object.keys(body).length === 0) {
    unchanged.value = true
    return
  }
  save.mutate(body as CloneSnapshotSettingsUpdate)
}
</script>

<template>
  <section class="card stack" aria-labelledby="clonesnap-h" data-testid="clone-snapshot-settings">
    <h2 id="clonesnap-h">Clone and snapshots</h2>
    <p class="muted">
      Clone makes a new database from a copy of another, and a snapshot keeps the state of a
      database or a table on the same servers. <strong>A snapshot is not a backup.</strong> Every
      part is off until it is turned on here. A change applies to the next operation; turning a part
      off leaves what exists.
    </p>
    <ProblemNotice
      v-if="settings.error.value"
      :error="settings.error.value"
      @retry="settings.refetch()"
    />
    <form
      v-else-if="current"
      class="stack"
      novalidate
      @submit.prevent="submit"
      @input="dirty = true"
    >
      <fieldset v-for="g in GROUPS" :key="g.id" class="stack" :data-testid="`cs-${g.id}`">
        <legend>{{ g.title }}</legend>
        <label class="check">
          <input
            v-model="form[path(g.id, 'enabled')]"
            type="checkbox"
            :data-testid="`cs-${g.id}-enabled`"
          />
          Turn on
          <span class="muted">{{ g.off }}</span>
        </label>
        <FormField
          v-for="l in g.limits"
          :key="l.key"
          v-slot="slot"
          :label="l.label"
          :hint="l.hint"
          :error="errorFor(g.id, l.key)"
        >
          <select v-if="l.options" v-bind="slot" v-model="form[path(g.id, l.key)]" class="input">
            <option v-for="o in l.options" :key="o" :value="o">{{ OPTION_LABEL[o] ?? o }}</option>
          </select>
          <input
            v-else
            v-bind="slot"
            v-model="form[path(g.id, l.key)]"
            class="input num"
            inputmode="numeric"
            autocomplete="off"
            :data-testid="`cs-${g.id}-${l.key}`"
          />
        </FormField>
      </fieldset>
      <ProblemNotice v-if="save.error.value" :error="save.error.value" />
      <p v-if="unchanged" class="notice tone-info" role="status">
        <span aria-hidden="true">&#9432;</span> Nothing was changed, so nothing was saved.
      </p>
      <p v-if="saved" class="notice tone-ok" role="status" data-testid="clone-snapshot-saved">
        <span aria-hidden="true">&#10003;</span> Settings saved. They apply to the next operation.
      </p>
      <div class="row">
        <GateButton
          op="updateCloneSnapshotSettings"
          type="submit"
          variant="primary"
          :disabled="save.isPending.value"
          >Save clone and snapshot settings</GateButton
        >
        <button type="button" class="btn" @click="load(current)">Reset</button>
      </div>
    </form>
    <p v-else class="muted" role="status">Loading.</p>
  </section>
</template>
