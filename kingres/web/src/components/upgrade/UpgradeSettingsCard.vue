<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The settings of the check for a newer release (contract 0.39.0): whether the manager leader asks GitHub for one, how often, and
// whether it fetches the files of a release that a check found. All three are off by default, so a new cluster finds no release
// until someone turns them on here (or checks by hand, or uploads the files). Reading needs kingres_readonly, changing kingres_admin.
import { computed, reactive, ref, watch } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import FormField from '@/components/FormField.vue'
import { endpoints } from '@/api/endpoints'
import { describeProblem } from '@/api/problem'
import { upgradeKeys, useUpgradeSettings } from '@/api/queries'
import { firstError, integerBetween } from '@/lib/validators'

const client = useQueryClient()
const settings = useUpgradeSettings()
const form = reactive({ checkEnabled: false, days: 1, fetchEnabled: false })
const dirty = ref(false)
const saved = ref(false)

const DAY = 86400
/** The interval in words: hours below two days, else days, rounded (3600 seconds is "1 hour", never 0.0416666 days). */
function intervalText(seconds: number): string {
  const round = (n: number): number => Math.round(n * 100) / 100
  if (seconds < 2 * DAY) {
    const h = round(seconds / 3600)
    return `${h} ${h === 1 ? 'hour' : 'hours'}`
  }
  const d = round(seconds / DAY)
  return `${d} days`
}
function load(): void {
  const s = settings.data.value
  if (!s) return
  Object.assign(form, {
    checkEnabled: s.checkEnabled,
    days: s.checkIntervalSeconds / DAY,
    fetchEnabled: s.fetchEnabled,
  })
  dirty.value = false
}
watch(
  () => settings.data.value,
  () => {
    if (!dirty.value) load()
  },
  { immediate: true },
)

// 3600 to 2592000 seconds (1 hour to 30 days); the field is in days, with a fraction for hours.
const error = computed(() =>
  firstError<number | null>(
    Math.round(form.days * DAY),
    integerBetween('The interval', 3600, 2592000),
  ),
)
const save = useMutation({
  mutationFn: () =>
    endpoints.updateUpgradeSettings({
      checkEnabled: form.checkEnabled,
      checkIntervalSeconds: Math.round(form.days * DAY),
      fetchEnabled: form.fetchEnabled,
    }),
  onSuccess: async () => {
    saved.value = true
    dirty.value = false
    await client.invalidateQueries({ queryKey: upgradeKeys.settings })
  },
})
function submit(): void {
  saved.value = false
  if (!error.value) save.mutate()
}
const serverError = computed(() =>
  save.error.value ? describeProblem(save.error.value).fieldErrors['/checkIntervalSeconds'] : '',
)
</script>

<template>
  <section aria-labelledby="up-set-h" class="stack" data-testid="upgrade-settings">
    <h2 id="up-set-h">Check for a newer release</h2>
    <QueryBoundary
      :loading="settings.isPending.value"
      :error="settings.error.value"
      @retry="settings.refetch()"
    >
      <form
        v-if="settings.data.value"
        class="stack"
        novalidate
        @submit.prevent="submit"
        @input="dirty = true"
        @change="dirty = true"
      >
        <p class="muted" data-testid="upgrade-settings-state">
          <template v-if="settings.data.value.checkEnabled"
            >On. The manager leader asks GitHub for a newer release about every
            {{ intervalText(settings.data.value.checkIntervalSeconds) }}.</template
          >
          <template v-else
            >Off. Nothing asks GitHub by itself: use "Check for a newer release" below, or upload
            the files of a release.</template
          >
        </p>
        <label class="check"
          ><input v-model="form.checkEnabled" type="checkbox" data-testid="upgrade-set-check" />
          Look for a newer release by itself</label
        >
        <FormField
          v-slot="slot"
          label="Days between two checks"
          hint="From 1 hour (0.042) to 30 days. A day is the default."
          :error="error ?? serverError"
        >
          <input
            v-bind="slot"
            v-model.number="form.days"
            class="input num"
            type="number"
            min="0.0417"
            max="30"
            step="any"
            :disabled="!form.checkEnabled"
          />
        </FormField>
        <label class="check"
          ><input v-model="form.fetchEnabled" type="checkbox" data-testid="upgrade-set-fetch" />
          Fetch the files of a release that a check found (nothing is installed)</label
        >
        <ProblemNotice v-if="save.error.value && !serverError" :error="save.error.value" />
        <p v-if="saved" class="notice tone-ok" role="status">
          <span aria-hidden="true">&#10003;</span> Saved.
        </p>
        <div class="row">
          <GateButton
            op="updateUpgradeSettings"
            type="submit"
            small
            :disabled="save.isPending.value"
            data-testid="upgrade-settings-save"
            >Save</GateButton
          >
        </div>
      </form>
    </QueryBoundary>
  </section>
</template>
