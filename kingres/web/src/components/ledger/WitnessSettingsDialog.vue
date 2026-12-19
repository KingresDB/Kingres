<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The settings of the witness policy (contract 0.51.0, design 3.3): the threshold k (0 for no policy), the maximum age of a
// cosignature, the skew that is warned about, and the number of colluding witnesses the policy assumes. The server refuses a
// policy that kingres-verify would refuse (`ledger_witness_policy_invalid`); the form says the same before it asks.
import { computed, reactive, ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import AppDialog from '@/components/AppDialog.vue'
import FormField from '@/components/FormField.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import DraftNotice from '@/components/DraftNotice.vue'
import { useDialogDraft } from '@/composables/useDialogDraft'
import { endpoints } from '@/api/endpoints'
import { describeProblem } from '@/api/problem'
import { keys } from '@/api/queries'
import type { LedgerWitnessSettings } from '@/api/types'
import {
  fieldOfWitnessError,
  recommendedThreshold,
  settingsToForm,
  validateSettingsForm,
} from '@/lib/ledger-witness'

const props = defineProps<{ settings: LedgerWitnessSettings; enabled: number }>()
const emit = defineEmits<{ close: []; saved: [] }>()
const client = useQueryClient()

const form = reactive(settingsToForm(props.settings))
// A link in a refusal leaves the page: what was typed is kept for the way back.
const draft = useDialogDraft('witness-settings', 'Settings of the witness policy', form)
const errors = ref<Record<string, string>>({})
const save = useMutation({
  mutationFn: () =>
    endpoints.updateLedgerWitnessSettings({
      threshold: Number(form.threshold),
      maxCosignatureAgeSeconds: Number(form.maxAge),
      maxCosignatureSkewSeconds: Number(form.maxSkew),
      assumedColluding: Number(form.colluding),
    }),
  onSuccess: async () => {
    await client.invalidateQueries({ queryKey: keys.ledgerWitnesses })
    emit('saved')
    emit('close')
  },
})
const serverErrors = computed(() => {
  const out: Record<string, string> = {}
  const e = save.error.value
  if (!e) return out
  for (const [field, msg] of Object.entries(describeProblem(e).fieldErrors))
    out[fieldOfWitnessError(field)] = msg
  return out
})
const errorFor = (key: string): string | undefined => errors.value[key] ?? serverErrors.value[key]
const recommended = computed(() => recommendedThreshold(props.enabled))

function submit(): void {
  // Enter in a field comes here as well as the button: a save that is on its way is not sent twice.
  if (save.isPending.value) return
  save.reset()
  errors.value = validateSettingsForm(form, props.enabled)
  if (Object.keys(errors.value).length > 0) return
  save.mutate()
}
</script>

<template>
  <AppDialog
    title="Witness policy settings"
    :persistent="save.isPending.value"
    @close="emit('close')"
  >
    <form
      id="witness-settings-form"
      class="stack"
      novalidate
      data-testid="witness-settings-form"
      @submit.prevent="submit"
    >
      <DraftNotice :show="draft.restored.value" @discard="draft.discard()" />
      <p class="muted">
        {{ enabled }} {{ enabled === 1 ? 'witness is' : 'witnesses are' }} asked now. The
        recommended threshold for {{ enabled }} is {{ recommended }}.
      </p>
      <FormField
        v-slot="slot"
        label="Threshold (k)"
        hint="How many valid cosignatures a checkpoint needs. It must be more than half of the asked witnesses. 0 means no policy."
        :error="errorFor('threshold')"
      >
        <input
          v-bind="slot"
          v-model="form.threshold"
          class="input"
          inputmode="numeric"
          autocomplete="off"
          data-testid="s-threshold"
        />
      </FormField>
      <FormField
        v-slot="slot"
        label="Maximum age of a cosignature (seconds)"
        hint="An older cosignature does not count for a check of the current state."
        :error="errorFor('maxAge')"
      >
        <input
          v-bind="slot"
          v-model="form.maxAge"
          class="input"
          inputmode="numeric"
          autocomplete="off"
          data-testid="s-age"
        />
      </FormField>
      <FormField
        v-slot="slot"
        label="Maximum skew (seconds)"
        hint="The verifier warns when the times of the counted cosignatures differ by more than this: a witness with a wrong clock."
        :error="errorFor('maxSkew')"
      >
        <input
          v-bind="slot"
          v-model="form.maxSkew"
          class="input"
          inputmode="numeric"
          autocomplete="off"
          data-testid="s-skew"
        />
      </FormField>
      <FormField
        v-slot="slot"
        label="Colluding witnesses assumed (f)"
        hint="With f above 0 the policy needs 2k - n > f. 0 applies only the rule that k is more than half."
        :error="errorFor('colluding')"
      >
        <input
          v-bind="slot"
          v-model="form.colluding"
          class="input"
          inputmode="numeric"
          autocomplete="off"
          data-testid="s-colluding"
        />
      </FormField>
      <ProblemNotice v-if="save.error.value" :error="save.error.value" />
      <p
        v-if="Object.keys(errors).length"
        class="error"
        role="alert"
        data-testid="witness-settings-errors"
      >
        Some fields need your attention.
      </p>
    </form>
    <template #footer>
      <button type="button" class="btn" :disabled="save.isPending.value" @click="emit('close')">
        Cancel
      </button>
      <button
        type="submit"
        form="witness-settings-form"
        class="btn btn-primary"
        :disabled="save.isPending.value"
      >
        Save the settings
      </button>
    </template>
  </AppDialog>
</template>
