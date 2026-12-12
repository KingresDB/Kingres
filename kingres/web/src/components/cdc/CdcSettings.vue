<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The settings of mirrors (contract 0.54.0, phase 25) on the Settings page: the switch and the limits an administrator tunes first. The
// other settings are read and changed with the API or kingres-cli. Switching on needs every server that can lead to hold the package and to
// open the key of the credential store; switching off needs every mirror to be stopped, finished or deleted.
import { computed, reactive, ref, watch } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import FormField from '@/components/FormField.vue'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import { endpoints } from '@/api/endpoints'
import { describeProblem } from '@/api/problem'
import { keys, useClusterSettings } from '@/api/queries'
import { compact, firstError, integerBetween } from '@/lib/validators'
import type { ClusterSettingsUpdateRequest } from '@/api/types'

type Update = NonNullable<ClusterSettingsUpdateRequest['cdc']>

const client = useQueryClient()
const settings = useClusterSettings()
const cdc = computed(() => settings.data.value?.cdc)

const form = reactive({
  enabled: false,
  paused: false,
  maxMirrors: 4,
  applyMaxTps: 0,
  lagWarn: 300,
  pauseDisconnect: 10,
  cutoverWait: 30,
  snapshotWorkers: 2,
  snapshotMBps: 100,
  retentionDays: 30,
  drift: 'off' as 'off' | 'sample',
})
const dirty = ref(false)
const saved = ref(false)
const unchanged = ref(false)
const submitted = ref(false)

watch(
  cdc,
  (c) => {
    if (!c || dirty.value) return
    Object.assign(form, {
      enabled: c.enabled,
      paused: c.paused,
      maxMirrors: c.maxMirrors,
      applyMaxTps: c.applyMaxTps,
      lagWarn: c.lagWarnSeconds,
      pauseDisconnect: c.pauseDisconnectMinutes,
      cutoverWait: c.cutoverWaitMinutes,
      snapshotWorkers: c.snapshot.workers,
      snapshotMBps: c.snapshot.maxMBps,
      retentionDays: c.retentionDays,
      drift: c.drift.mode,
    })
  },
  { immediate: true },
)

const errors = computed(() =>
  compact({
    maxMirrors: firstError<number | null>(form.maxMirrors, integerBetween('Mirrors', 1, 16)),
    applyMaxTps: firstError<number | null>(
      form.applyMaxTps,
      integerBetween('The applier limit', 0, 100000),
    ),
    lagWarnSeconds: firstError<number | null>(form.lagWarn, integerBetween('The lag', 10, 86400)),
    pauseDisconnectMinutes: firstError<number | null>(
      form.pauseDisconnect,
      integerBetween('The pause time', 1, 1440),
    ),
    cutoverWaitMinutes: firstError<number | null>(
      form.cutoverWait,
      integerBetween('The wait', 1, 1440),
    ),
    'snapshot.workers': firstError<number | null>(
      form.snapshotWorkers,
      integerBetween('The copy workers', 1, 8),
    ),
    'snapshot.maxMBps': firstError<number | null>(
      form.snapshotMBps,
      integerBetween('The copy speed', 0, 10000),
    ),
    retentionDays: firstError<number | null>(
      form.retentionDays,
      integerBetween('The retention time', 1, 365),
    ),
  }),
)

/** Only what the person changed; a PATCH with an empty group is refused by the contract. */
function changes(): Update {
  const c = cdc.value
  const u: Update = {}
  if (!c) return u
  if (form.enabled !== c.enabled) u.enabled = form.enabled
  if (form.paused !== c.paused) u.paused = form.paused
  if (form.maxMirrors !== c.maxMirrors) u.maxMirrors = form.maxMirrors
  if (form.applyMaxTps !== c.applyMaxTps) u.applyMaxTps = form.applyMaxTps
  if (form.lagWarn !== c.lagWarnSeconds) u.lagWarnSeconds = form.lagWarn
  if (form.pauseDisconnect !== c.pauseDisconnectMinutes)
    u.pauseDisconnectMinutes = form.pauseDisconnect
  if (form.cutoverWait !== c.cutoverWaitMinutes) u.cutoverWaitMinutes = form.cutoverWait
  if (form.snapshotWorkers !== c.snapshot.workers || form.snapshotMBps !== c.snapshot.maxMBps) {
    u.snapshot = {}
    if (form.snapshotWorkers !== c.snapshot.workers) u.snapshot.workers = form.snapshotWorkers
    if (form.snapshotMBps !== c.snapshot.maxMBps) u.snapshot.maxMBps = form.snapshotMBps
  }
  if (form.retentionDays !== c.retentionDays) u.retentionDays = form.retentionDays
  if (form.drift !== c.drift.mode) u.drift = { mode: form.drift }
  return u
}

const save = useMutation({
  mutationFn: (cdcUpdate: Update) => endpoints.updateClusterSettings({ cdc: cdcUpdate }),
  onSuccess: async () => {
    dirty.value = false
    saved.value = true
    await client.invalidateQueries({ queryKey: keys.clusterSettings })
    await client.invalidateQueries({ queryKey: keys.cdcMirrors })
  },
})
const serverErrors = computed(() =>
  save.error.value ? describeProblem(save.error.value).fieldErrors : {},
)
const err = (f: string): string | undefined =>
  (submitted.value ? errors.value[f] : undefined) ?? serverErrors.value[`cdc.${f}`]

function submit(): void {
  submitted.value = true
  saved.value = false
  unchanged.value = false
  if (Object.keys(errors.value).length > 0) return
  const u = changes()
  if (Object.keys(u).length === 0) {
    unchanged.value = true
    return
  }
  save.mutate(u)
}
function reset(): void {
  dirty.value = false
  const c = cdc.value
  if (c) form.enabled = c.enabled
  settings.refetch()
}
</script>

<template>
  <section v-if="cdc" class="card stack" aria-labelledby="cdc-h" data-testid="cdc-settings">
    <h2 id="cdc-h">Mirroring</h2>
    <p class="muted" data-testid="cdc-state">
      <template v-if="cdc.enabled"
        >On. An administrator can keep a read-only mirror of a database of another server in this
        cluster, until the cutover.</template
      >
      <template v-else
        >Off. Nothing of mirroring runs: no job, no connection to any source. Switching it on needs
        every server that can lead to hold the package kingres-cdc and to open the key of the
        credential store; switching it off needs every mirror to be stopped, finished or
        deleted.</template
      >
    </p>
    <form
      class="stack"
      novalidate
      @submit.prevent="submit"
      @input="dirty = true"
      @change="dirty = true"
    >
      <label class="check"
        ><input v-model="form.enabled" type="checkbox" data-testid="cdc-enabled" /> Allow the
        mirroring of databases</label
      >
      <label class="check"
        ><input v-model="form.paused" type="checkbox" /> Pause every mirror at a transaction
        boundary (the position at the source is kept and the log it holds back still counts)</label
      >
      <FormField v-slot="slot" label="Mirrors at once" hint="1 to 16." :error="err('maxMirrors')">
        <input
          v-bind="slot"
          v-model.number="form.maxMirrors"
          class="input num"
          type="number"
          min="1"
          max="16"
        />
      </FormField>
      <FormField
        v-slot="slot"
        label="Applier limit (transactions per second)"
        hint="0 to 100000. 0 is no limit."
        :error="err('applyMaxTps')"
      >
        <input
          v-bind="slot"
          v-model.number="form.applyMaxTps"
          class="input num"
          type="number"
          min="0"
          max="100000"
        />
      </FormField>
      <FormField
        v-slot="slot"
        label="Lag that raises an alert (seconds)"
        hint="10 to 86400."
        :error="err('lagWarnSeconds')"
      >
        <input
          v-bind="slot"
          v-model.number="form.lagWarn"
          class="input num"
          type="number"
          min="10"
          max="86400"
        />
      </FormField>
      <FormField
        v-slot="slot"
        label="Disconnect the runner of a paused mirror after (minutes)"
        hint="1 to 1440."
        :error="err('pauseDisconnectMinutes')"
      >
        <input
          v-bind="slot"
          v-model.number="form.pauseDisconnect"
          class="input num"
          type="number"
          min="1"
          max="1440"
        />
      </FormField>
      <FormField
        v-slot="slot"
        label="Wait for the level of a cutover (minutes)"
        hint="1 to 1440."
        :error="err('cutoverWaitMinutes')"
      >
        <input
          v-bind="slot"
          v-model.number="form.cutoverWait"
          class="input num"
          type="number"
          min="1"
          max="1440"
        />
      </FormField>
      <FormField
        v-slot="slot"
        label="Tables copied at once"
        hint="1 to 8."
        :error="err('snapshot.workers')"
      >
        <input
          v-bind="slot"
          v-model.number="form.snapshotWorkers"
          class="input num"
          type="number"
          min="1"
          max="8"
        />
      </FormField>
      <FormField
        v-slot="slot"
        label="Copy speed limit (MB/s)"
        hint="0 to 10000. 0 is no limit."
        :error="err('snapshot.maxMBps')"
      >
        <input
          v-bind="slot"
          v-model.number="form.snapshotMBps"
          class="input num"
          type="number"
          min="0"
          max="10000"
        />
      </FormField>
      <FormField
        v-slot="slot"
        label="Keep the record of a stopped mirror (days)"
        hint="1 to 365."
        :error="err('retentionDays')"
      >
        <input
          v-bind="slot"
          v-model.number="form.retentionDays"
          class="input num"
          type="number"
          min="1"
          max="365"
        />
      </FormField>
      <FormField
        v-slot="slot"
        label="Comparison of the copy with the source"
        hint="Samples ranges of rows now and then and reports a difference."
      >
        <select v-bind="slot" v-model="form.drift" class="input">
          <option value="off">Off</option>
          <option value="sample">Sample ranges</option>
        </select>
      </FormField>
      <p class="hint muted">
        The other settings (the sizes of frames and of the log held back, the cutover limits, the
        guard audit) are shown and changed with the API or kingres-cli.
      </p>
      <ProblemNotice v-if="save.error.value" :error="save.error.value" />
      <p v-if="unchanged" class="notice tone-info" role="status">
        <span aria-hidden="true">&#9432;</span> Nothing was changed, so nothing was saved.
      </p>
      <p v-if="saved" class="notice tone-ok" role="status" data-testid="cdc-saved">
        <span aria-hidden="true">&#10003;</span> Mirroring settings saved.
      </p>
      <div class="row">
        <GateButton
          op="updateClusterSettings"
          type="submit"
          variant="primary"
          :disabled="save.isPending.value"
          data-testid="cdc-save"
        >
          Save mirroring settings
        </GateButton>
        <button type="button" class="btn" @click="reset">Reset</button>
      </div>
    </form>
  </section>
</template>
