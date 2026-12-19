<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Adds or edits a witness of the ledger (contract 0.51.0, design 5.1). The verifier key is public information and cannot be
// changed on an edit (a witness with another key is another witness). The checkbox "independent" is the statement of the
// person who will read the trust file; it is explained next to it and nothing checks it.
import { computed, reactive, ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import AppDialog from '@/components/AppDialog.vue'
import FormField from '@/components/FormField.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import DraftNotice from '@/components/DraftNotice.vue'
import { useDialogDraft } from '@/composables/useDialogDraft'
import { endpoints } from '@/api/endpoints'
import { ApiError, describeProblem } from '@/api/problem'
import { keys } from '@/api/queries'
import type { LedgerWitness, LedgerWitnessUpdate } from '@/api/types'
import {
  fieldOfWitnessError,
  INDEPENDENT_HELP_TEXT,
  validateWitnessForm,
  type WitnessForm,
} from '@/lib/ledger-witness'

const props = defineProps<{ witness: LedgerWitness | null }>()
const emit = defineEmits<{ close: []; saved: [witness: LedgerWitness] }>()
const client = useQueryClient()

const editing = computed(() => props.witness !== null)
const form = reactive<WitnessForm>({
  name: props.witness?.name ?? '',
  submissionUrl: props.witness?.submissionUrl ?? '',
  monitorUrl: props.witness?.monitorUrl ?? '',
  vkey: props.witness?.vkey ?? '',
  operator: props.witness?.operator ?? '',
  independent: props.witness?.independentOfLogOperator ?? false,
  enabled: props.witness?.enabled ?? false,
})
// A link in a refusal leaves the page: what was typed is kept for the way back. The statement of independence is a claim
// the person makes about the witness: it is asked again, like an acknowledgement.
const draft = useDialogDraft(
  `witness:${props.witness?.id ?? 'new'}`,
  props.witness ? 'Edit the witness' : 'Add a witness',
  form,
  ['independent'],
)
const errors = ref<Record<string, string>>({})
const unchanged = ref(false)

const save = useMutation({
  mutationFn: async (): Promise<LedgerWitness | null> => {
    if (!props.witness)
      return endpoints.addLedgerWitness({
        name: form.name.trim(),
        submissionUrl: form.submissionUrl.trim(),
        ...(form.monitorUrl.trim() ? { monitorUrl: form.monitorUrl.trim() } : {}),
        vkey: form.vkey.trim(),
        operator: form.operator.trim(),
        independentOfLogOperator: form.independent,
        enabled: form.enabled,
      })
    const w = props.witness
    const body: LedgerWitnessUpdate = {}
    if (form.name.trim() !== w.name) body.name = form.name.trim()
    if (form.submissionUrl.trim() !== w.submissionUrl)
      body.submissionUrl = form.submissionUrl.trim()
    if (form.monitorUrl.trim() !== (w.monitorUrl ?? '')) body.monitorUrl = form.monitorUrl.trim()
    if (form.operator.trim() !== w.operator) body.operator = form.operator.trim()
    if (form.independent !== w.independentOfLogOperator)
      body.independentOfLogOperator = form.independent
    if (form.enabled !== w.enabled) body.enabled = form.enabled
    if (Object.keys(body).length === 0) return null
    return endpoints.updateLedgerWitness(w.id, body)
  },
  onSuccess: async (w) => {
    await client.invalidateQueries({ queryKey: keys.ledgerWitnesses })
    if (w) {
      emit('saved', w)
      emit('close')
    } else unchanged.value = true
  },
})

const serverErrors = computed(() => {
  const out: Record<string, string> = {}
  const e = save.error.value
  if (!e) return out
  for (const [field, msg] of Object.entries(describeProblem(e).fieldErrors))
    out[fieldOfWitnessError(field)] = msg
  if (e instanceof ApiError && e.code === 'already_exists')
    out.name = 'A witness with this name or this key exists.'
  return out
})
const errorFor = (key: string): string | undefined => errors.value[key] ?? serverErrors.value[key]
const notice = computed(() => {
  const e = save.error.value
  if (!e || (e instanceof ApiError && e.code === 'already_exists')) return null
  return e
})

function submit(): void {
  // Enter in a field comes here as well as the button: a save that is on its way is not sent twice.
  if (save.isPending.value) return
  unchanged.value = false
  save.reset()
  errors.value = validateWitnessForm(form, editing.value)
  if (Object.keys(errors.value).length > 0) return
  save.mutate()
}
</script>

<template>
  <AppDialog
    :title="editing ? 'Edit the witness' : 'Add a witness'"
    wide
    :persistent="save.isPending.value"
    @close="emit('close')"
  >
    <form
      id="witness-form"
      class="stack"
      novalidate
      data-testid="witness-form"
      @submit.prevent="submit"
    >
      <DraftNotice :show="draft.restored.value" acknowledgements @discard="draft.discard()" />
      <FormField
        v-slot="slot"
        label="Name"
        hint="A label for this list."
        :error="errorFor('name')"
        required
      >
        <input
          v-bind="slot"
          v-model="form.name"
          class="input"
          autocomplete="off"
          data-testid="w-name"
        />
      </FormField>
      <FormField
        v-slot="slot"
        label="Submission address"
        hint="The prefix of the add-checkpoint call of the witness. https; http only for localhost."
        :error="errorFor('submissionUrl')"
        required
      >
        <input
          v-bind="slot"
          v-model="form.submissionUrl"
          class="input mono"
          autocomplete="off"
          spellcheck="false"
          data-testid="w-submission"
        />
      </FormField>
      <FormField
        v-slot="slot"
        label="Monitoring address"
        hint="Leave empty when it is the submission address."
        :error="errorFor('monitorUrl')"
      >
        <input
          v-bind="slot"
          v-model="form.monitorUrl"
          class="input mono"
          autocomplete="off"
          spellcheck="false"
          data-testid="w-monitor"
        />
      </FormField>
      <FormField
        v-if="!editing"
        v-slot="slot"
        label="Verifier key"
        hint="The public key the witness publishes, as name+id+key. It is public information."
        :error="errorFor('vkey')"
        required
      >
        <input
          v-bind="slot"
          v-model="form.vkey"
          class="input mono"
          autocomplete="off"
          spellcheck="false"
          data-testid="w-vkey"
        />
      </FormField>
      <p v-else class="stack" style="gap: var(--s-1)">
        <span
          >Verifier key:
          <code class="mono wrap" data-testid="w-fixed-vkey">{{ witness?.vkey }}</code></span
        >
        <span class="muted"
          >The key of a witness cannot change: another key is another witness.</span
        >
      </p>
      <FormField
        v-slot="slot"
        label="Operator"
        hint="Who runs the witness (free text)."
        :error="errorFor('operator')"
      >
        <input
          v-bind="slot"
          v-model="form.operator"
          class="input"
          autocomplete="off"
          data-testid="w-operator"
        />
      </FormField>
      <label class="check">
        <input
          v-model="form.independent"
          type="checkbox"
          data-testid="w-independent"
          aria-describedby="w-independent-help"
        />
        Independent of the operator of the log
      </label>
      <span id="w-independent-help" class="hint" data-testid="w-independent-help">{{
        INDEPENDENT_HELP_TEXT
      }}</span>
      <label class="check">
        <input v-model="form.enabled" type="checkbox" data-testid="w-enabled" />
        {{ editing ? 'This witness is asked' : 'Ask this witness as soon as it is saved' }}
      </label>

      <ProblemNotice v-if="notice" :error="notice" />
      <p v-if="unchanged" class="notice tone-info" role="status" data-testid="witness-unchanged">
        <span aria-hidden="true">&#9432;</span> Nothing was changed, so nothing was saved.
      </p>
      <p
        v-if="Object.keys(errors).length"
        class="error"
        role="alert"
        data-testid="witness-form-errors"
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
        form="witness-form"
        class="btn btn-primary"
        :disabled="save.isPending.value"
      >
        {{ editing ? 'Save the witness' : 'Add the witness' }}
      </button>
    </template>
  </AppDialog>
</template>
