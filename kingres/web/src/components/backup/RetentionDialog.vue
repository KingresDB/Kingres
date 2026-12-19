<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The retention policy of one repository (contract 0.49.0, getBackupRetention and setBackupRetention): how many chains of full backups are kept, for how many days, how long a
// chain may be, how many days of WAL are kept beyond what the oldest kept backup needs, and how many restore points are kept besides. Saving deletes nothing: the policy applies
// at the next expiry, and "Retention plan" on the repository shows what that would do. The two numbers that belong to the cluster settings are shown and not edited here.
import { computed, reactive, ref, watch } from 'vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import AppDialog from '@/components/AppDialog.vue'
import FormField from '@/components/FormField.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import SafeName from '@/components/SafeName.vue'
import DraftNotice from '@/components/DraftNotice.vue'
import { useDialogDraft } from '@/composables/useDialogDraft'
import { endpoints } from '@/api/endpoints'
import { describeProblem } from '@/api/problem'
import { keys } from '@/api/queries'
import type { components } from '@/api/schema'

type Repo = components['schemas']['BackupRepository']
const props = defineProps<{ repository: Repo }>()
const emit = defineEmits<{ close: [] }>()
const client = useQueryClient()

const current = useQuery({
  queryKey: [...keys.backup, 'retention', props.repository.id],
  queryFn: () => endpoints.getBackupRetention(props.repository.id),
})
const form = reactive({
  fullCount: '',
  fullDays: '',
  incrementalPerFull: '',
  archiveDays: '',
  keepRestorePoints: '',
})
// A link in a refusal leaves the page: what was typed is kept for the way back. The form is empty until the policy is read, so
// the policy read becomes the start (rebase) unless the draft was put back: then what the person typed stays.
const draft = useDialogDraft(
  `retention:${props.repository.id}`,
  `Retention policy of ${props.repository.name}`,
  form,
)
const errors = ref<Record<string, string>>({})
function fill(d: components['schemas']['BackupRetention']): void {
  form.fullCount = String(d.fullCount)
  form.fullDays = String(d.fullDays)
  form.incrementalPerFull = String(d.incrementalPerFull)
  form.archiveDays = String(d.archiveDays)
  form.keepRestorePoints = String(d.keepRestorePoints)
  draft.rebase()
}
watch(
  () => current.data.value,
  (d) => {
    if (d && !draft.restored.value) fill(d)
  },
  { immediate: true },
)
// "Start over" gives the policy that the server holds, not the empty form that the dialog started as.
function startOver(): void {
  draft.discard()
  if (current.data.value) fill(current.data.value)
}

const FIELDS = [
  {
    id: 'fullCount',
    label: 'Full backups kept',
    hint: 'The newest chains of full backups that are kept (1 or more).',
    min: 1,
    max: 1000,
  },
  {
    id: 'fullDays',
    label: 'Days a chain is kept',
    hint: 'A chain younger than this is kept besides (1 or more).',
    min: 1,
    max: 3650,
  },
  {
    id: 'incrementalPerFull',
    label: 'Incremental backups per full',
    hint: 'The longest chain: the next backup is a full one after this many. 0 makes every backup a full one.',
    min: 0,
    max: 1000,
  },
  {
    id: 'archiveDays',
    label: 'Days of WAL beyond the oldest backup',
    hint: '0 keeps WAL from the oldest kept backup on.',
    min: 0,
    max: 3650,
  },
  {
    id: 'keepRestorePoints',
    label: 'Restore points kept besides',
    hint: 'Restore points that belong to no kept backup.',
    min: 0,
    max: 100000,
  },
] as const
type FieldId = (typeof FIELDS)[number]['id']

const save = useMutation({
  mutationFn: () =>
    endpoints.setBackupRetention(props.repository.id, {
      fullCount: Number(form.fullCount),
      fullDays: Number(form.fullDays),
      incrementalPerFull: Number(form.incrementalPerFull),
      archiveDays: Number(form.archiveDays),
      keepRestorePoints: Number(form.keepRestorePoints),
    }),
  onSuccess: async () => {
    await client.invalidateQueries({ queryKey: keys.backup })
    emit('close')
  },
})
const serverErrors = computed(() =>
  save.error.value ? describeProblem(save.error.value).fieldErrors : {},
)
const errorFor = (f: FieldId): string | undefined =>
  errors.value[f] ?? serverErrors.value[`/${f}`] ?? serverErrors.value[f]

function submit(): void {
  // Enter in a field comes here as well as the button: a save that is on its way is not sent twice.
  if (save.isPending.value) return
  save.reset()
  errors.value = {}
  for (const f of FIELDS) {
    const raw = form[f.id].trim()
    const n = Number(raw)
    if (raw === '' || !Number.isInteger(n) || n < f.min || n > f.max)
      errors.value[f.id] = `Give a whole number from ${f.min} to ${f.max}.`
  }
  if (Object.keys(errors.value).length === 0) save.mutate()
}
</script>

<template>
  <AppDialog
    title="Retention policy"
    wide
    :persistent="save.isPending.value"
    @close="emit('close')"
  >
    <p v-if="current.isPending.value" role="status">Reading the policy.</p>
    <ProblemNotice v-else-if="current.error.value" :error="current.error.value" />
    <form
      v-else
      id="retention-form"
      class="stack"
      novalidate
      data-testid="retention-form"
      @submit.prevent="submit"
    >
      <DraftNotice :show="draft.restored.value" @discard="startOver" />
      <p>
        The policy of <SafeName :value="repository.name" :max="60" />
        <template v-if="current.data.value?.default">
          is the default: the repository has none of its own yet.</template
        >
        <template v-else> is its own.</template>
        Saving deletes nothing; the policy applies at the next expiry.
      </p>
      <FormField
        v-for="f in FIELDS"
        :key="f.id"
        v-slot="slot"
        :label="f.label"
        :hint="f.hint"
        :error="errorFor(f.id)"
        required
      >
        <input
          v-bind="slot"
          v-model="form[f.id]"
          class="input"
          inputmode="numeric"
          autocomplete="off"
        />
      </FormField>
      <p class="muted" data-testid="retention-settings">
        Set by the settings of backup: a verified backup is kept
        {{ current.data.value?.keepVerifiedDays }} days after its verification
        (<code>retention.keepVerifiedDays</code>), and the backups of an abandoned branch
        {{ current.data.value?.abandonedBranchDays }} days
        (<code>retention.abandonedBranchDays</code>).
      </p>
      <ProblemNotice v-if="save.error.value" :error="save.error.value" />
    </form>
    <template #footer>
      <button type="button" class="btn" :disabled="save.isPending.value" @click="emit('close')">
        Cancel
      </button>
      <button
        type="submit"
        form="retention-form"
        class="btn btn-primary"
        :disabled="save.isPending.value || !current.data.value"
      >
        Save
      </button>
    </template>
  </AppDialog>
</template>
