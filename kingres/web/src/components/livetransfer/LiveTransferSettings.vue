<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The settings of the live transfer of a database (contract 0.52.0, phase 24) on the Settings page: the switch and the limits an
// administrator tunes first. The other settings (the timeouts, the sizes of the chunks and of the spool) are read and changed with
// kingres-cli (`live-transfer settings`, `live-transfer set`) or the API. The block has a form and a button of its own, because it is
// the only part of the page that refuses a change for a reason of its own (a server that cannot open the key of the credential store; an active transfer).
import { computed, reactive, ref, watch } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import FormField from '@/components/FormField.vue'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import { endpoints } from '@/api/endpoints'
import { describeProblem } from '@/api/problem'
import { keys, useClusterSettings } from '@/api/queries'
import { fromGib, toGib } from '@/lib/transfer'
import { compact, firstError, integerBetween } from '@/lib/validators'
import type { ClusterSettingsUpdateRequest } from '@/api/types'

const client = useQueryClient()
const settings = useClusterSettings()
const live = computed(() => settings.data.value?.liveTransfer)

const form = reactive({
  enabled: false,
  paused: false,
  maxActive: 2,
  copyWorkers: 4,
  copyMaxMBps: 200,
  applyMaxTps: 0,
  walGiB: 20,
  idleMinutes: 1440,
  lagWarn: 300,
  maxOutDays: 14,
  retentionDays: 30,
})
const dirty = ref(false)
const saved = ref(false)
const unchanged = ref(false)
const submitted = ref(false)

function fill(l: NonNullable<typeof live.value>): void {
  Object.assign(form, {
    enabled: l.enabled,
    paused: l.paused,
    maxActive: l.maxActive,
    copyWorkers: l.copyWorkers,
    copyMaxMBps: l.copyMaxMBps,
    applyMaxTps: l.applyMaxTps,
    walGiB: toGib(l.maxRetainedWalBytes),
    idleMinutes: l.maxIdleSlotMinutes,
    lagWarn: l.lagWarnSeconds,
    maxOutDays: l.maxOutDays,
    retentionDays: l.retentionDays,
  })
}
watch(
  live,
  (l) => {
    if (!l || dirty.value) return
    fill(l)
  },
  { immediate: true },
)

const errors = computed(() =>
  compact({
    maxActive: firstError<number | null>(form.maxActive, integerBetween('Transfers at once', 1, 8)),
    copyWorkers: firstError<number | null>(
      form.copyWorkers,
      integerBetween('Tables copied at once', 1, 16),
    ),
    copyMaxMBps: firstError<number | null>(
      form.copyMaxMBps,
      integerBetween('The copy speed', 0, 10000),
    ),
    applyMaxTps: firstError<number | null>(
      form.applyMaxTps,
      integerBetween('The applier limit', 0, 100000),
    ),
    maxRetainedWalBytes: firstError<number | null>(form.walGiB, (v) =>
      typeof v !== 'number' || !Number.isFinite(v) || v < 1 || v > 1024
        ? 'Retained WAL is 1 to 1024 GiB.'
        : undefined,
    ),
    maxIdleSlotMinutes: firstError<number | null>(
      form.idleMinutes,
      integerBetween('The idle time', 5, 10080),
    ),
    lagWarnSeconds: firstError<number | null>(form.lagWarn, integerBetween('The lag', 10, 86400)),
    maxOutDays: firstError<number | null>(form.maxOutDays, integerBetween('The life', 1, 90)),
    retentionDays: firstError<number | null>(
      form.retentionDays,
      integerBetween('The retention time', 1, 365),
    ),
  }),
)

/** Only what the person changed; a PATCH with an empty group is refused by the contract. */
function changes(): NonNullable<ClusterSettingsUpdateRequest['liveTransfer']> {
  const l = live.value
  const u: NonNullable<ClusterSettingsUpdateRequest['liveTransfer']> = {}
  if (!l) return u
  if (form.enabled !== l.enabled) u.enabled = form.enabled
  if (form.paused !== l.paused) u.paused = form.paused
  if (form.maxActive !== l.maxActive) u.maxActive = form.maxActive
  if (form.copyWorkers !== l.copyWorkers) u.copyWorkers = form.copyWorkers
  if (form.copyMaxMBps !== l.copyMaxMBps) u.copyMaxMBps = form.copyMaxMBps
  if (form.applyMaxTps !== l.applyMaxTps) u.applyMaxTps = form.applyMaxTps
  if (form.walGiB !== toGib(l.maxRetainedWalBytes)) u.maxRetainedWalBytes = fromGib(form.walGiB)
  if (form.idleMinutes !== l.maxIdleSlotMinutes) u.maxIdleSlotMinutes = form.idleMinutes
  if (form.lagWarn !== l.lagWarnSeconds) u.lagWarnSeconds = form.lagWarn
  if (form.maxOutDays !== l.maxOutDays) u.maxOutDays = form.maxOutDays
  if (form.retentionDays !== l.retentionDays) u.retentionDays = form.retentionDays
  return u
}

const save = useMutation({
  mutationFn: (liveTransfer: NonNullable<ClusterSettingsUpdateRequest['liveTransfer']>) =>
    endpoints.updateClusterSettings({ liveTransfer }),
  onSuccess: async () => {
    dirty.value = false
    saved.value = true
    await client.invalidateQueries({ queryKey: keys.clusterSettings })
  },
})
const serverErrors = computed(() =>
  save.error.value ? describeProblem(save.error.value).fieldErrors : {},
)
const err = (f: string): string | undefined =>
  (submitted.value ? errors.value[f] : undefined) ?? serverErrors.value[`liveTransfer.${f}`]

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
  saved.value = false
  unchanged.value = false
  submitted.value = false
  save.reset()
  // every field goes back, not only the switch: a refetch that finds nothing new does not fire the watch
  if (live.value) fill(live.value)
  settings.refetch()
}
</script>

<template>
  <section
    v-if="live"
    class="card stack"
    aria-labelledby="live-transfer-h"
    data-testid="live-transfer-settings"
  >
    <h2 id="live-transfer-h">Live transfer of a database</h2>
    <p class="muted" data-testid="live-transfer-state">
      <template v-if="live.enabled"
        >On. An administrator can move a database into this cluster from another PostgreSQL, or out
        of it to another PostgreSQL, while the writers go on, until the cutover.</template
      >
      <template v-else
        >Off. Nothing of the live transfer runs: no connection, no slot, no rule in pg_hba.conf.
        Switching it on needs every server that can lead to open the key of the credential store,
        because the logins of other servers are kept there; switching it off needs every transfer to
        be finished or abandoned.</template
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
        ><input v-model="form.enabled" type="checkbox" data-testid="live-transfer-enabled" /> Allow
        the live transfer of databases</label
      >
      <label class="check"
        ><input v-model="form.paused" type="checkbox" /> Pause every transfer at a transaction
        boundary (the slots stay and the caps on retained WAL still run)</label
      >
      <FormField
        v-slot="slot"
        label="Transfers at once"
        hint="1 to 8. Transfers in an active state in the cluster."
        :error="err('maxActive')"
      >
        <input
          v-bind="slot"
          v-model.number="form.maxActive"
          class="input num"
          type="number"
          min="1"
          max="8"
        />
      </FormField>
      <FormField
        v-slot="slot"
        label="Tables copied at once"
        hint="1 to 16. Tables that one transfer copies in parallel."
        :error="err('copyWorkers')"
      >
        <input
          v-bind="slot"
          v-model.number="form.copyWorkers"
          class="input num"
          type="number"
          min="1"
          max="16"
        />
      </FormField>
      <FormField
        v-slot="slot"
        label="Copy speed limit (MB/s)"
        hint="0 to 10000. 0 is no limit."
        :error="err('copyMaxMBps')"
      >
        <input
          v-bind="slot"
          v-model.number="form.copyMaxMBps"
          class="input num"
          type="number"
          min="0"
          max="10000"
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
        label="WAL one slot may hold back (GiB)"
        hint="1 to 1024. A slot that holds back more is dropped, and its transfer is broken."
        :error="err('maxRetainedWalBytes')"
      >
        <input
          v-bind="slot"
          v-model.number="form.walGiB"
          class="input num"
          type="number"
          min="1"
          max="1024"
          step="any"
        />
      </FormField>
      <FormField
        v-slot="slot"
        label="Idle slot (minutes)"
        hint="5 to 10080. How long a slot without a reader is kept."
        :error="err('maxIdleSlotMinutes')"
      >
        <input
          v-bind="slot"
          v-model.number="form.idleMinutes"
          class="input num"
          type="number"
          min="5"
          max="10080"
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
        label="Life of an outgoing transfer (days)"
        hint="1 to 90. The role of an outgoing transfer expires then, and so does the transfer unless it is extended."
        :error="err('maxOutDays')"
      >
        <input
          v-bind="slot"
          v-model.number="form.maxOutDays"
          class="input num"
          type="number"
          min="1"
          max="90"
        />
      </FormField>
      <FormField
        v-slot="slot"
        label="Keep the record of an ended transfer (days)"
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
      <p class="hint muted">
        The other settings (timeouts, the size of a chunk of the copy, the spool) are shown by
        <code>kingres-cli live-transfer settings</code> and changed by
        <code>kingres-cli live-transfer set</code>.
      </p>
      <ProblemNotice v-if="save.error.value" :error="save.error.value" />
      <p v-if="unchanged" class="notice tone-info" role="status">
        <span aria-hidden="true">&#9432;</span> Nothing was changed, so nothing was saved.
      </p>
      <p v-if="saved" class="notice tone-ok" role="status" data-testid="live-transfer-saved">
        <span aria-hidden="true">&#10003;</span> Live transfer settings saved.
      </p>
      <div class="row">
        <GateButton
          op="updateClusterSettings"
          type="submit"
          variant="primary"
          :disabled="save.isPending.value"
          data-testid="live-transfer-save"
          >Save live transfer settings</GateButton
        >
        <button type="button" class="btn" @click="reset">Reset</button>
      </div>
    </form>
  </section>
</template>
