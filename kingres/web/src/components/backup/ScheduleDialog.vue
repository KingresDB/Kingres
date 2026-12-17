<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Adds or changes a schedule (contract 0.49.0): a kind, a cron expression of five fields and the zone it is read in. A restore point may run every 5 minutes at the most and a
// backup or an expiry every 15 minutes; the server refuses a faster expression and says so. A time that cannot start (another operation is running) is skipped and tried
// at the next time: a schedule never makes up a backlog.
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
import type { components } from '@/api/schema'

type Schedule = components['schemas']['BackupSchedule']
type Kind = components['schemas']['BackupScheduleKind']
const props = defineProps<{ schedule?: Schedule }>()
const emit = defineEmits<{ close: [] }>()
const client = useQueryClient()
const form = reactive({
  name: props.schedule?.name ?? '',
  kind: (props.schedule?.kind ?? 'incremental') as Kind,
  cron: props.schedule?.cron ?? '0 2 * * *',
  timezone: props.schedule?.timezone ?? 'UTC',
  enabled: props.schedule?.enabled ?? true,
})
// A link in a refusal (switch backup on first) leaves the page: what was typed is kept for the way back.
const draft = useDialogDraft(
  `schedule:${props.schedule?.id ?? 'new'}`,
  props.schedule ? 'Change the schedule' : 'Add a schedule',
  form,
)
const errors = ref<Record<string, string>>({})
const KINDS: { id: Kind; text: string }[] = [
  { id: 'full', text: 'Full backup' },
  { id: 'incremental', text: 'Incremental backup' },
  { id: 'restorePoint', text: 'Restore point' },
  { id: 'expire', text: 'Expiry by the retention policy' },
]

const save = useMutation({
  mutationFn: () => {
    const body = {
      name: form.name.trim(),
      kind: form.kind,
      cron: form.cron.trim(),
      timezone: form.timezone.trim() || 'UTC',
      enabled: form.enabled,
    }
    return props.schedule
      ? endpoints.updateBackupSchedule(props.schedule.id, body)
      : endpoints.createBackupSchedule(body)
  },
  onSuccess: async () => {
    await client.invalidateQueries({ queryKey: keys.backup })
    emit('close')
  },
})
const serverErrors = computed(() =>
  save.error.value ? describeProblem(save.error.value).fieldErrors : {},
)
const errorFor = (f: string): string | undefined =>
  errors.value[f] ?? serverErrors.value[`/${f}`] ?? serverErrors.value[f]

function submit(): void {
  // Enter in a field comes here as well as the button: a save that is on its way is not sent twice.
  if (save.isPending.value) return
  save.reset()
  errors.value = {}
  if (form.name.trim() === '') errors.value.name = 'Give the schedule a name.'
  if (form.cron.trim().split(/\s+/).length !== 5)
    errors.value.cron = 'Give five fields: minute hour day-of-month month day-of-week.'
  if (Object.keys(errors.value).length === 0) save.mutate()
}
</script>

<template>
  <AppDialog
    :title="schedule ? 'Change the schedule' : 'Add a schedule'"
    wide
    :persistent="save.isPending.value"
    @close="emit('close')"
  >
    <form
      id="schedule-form"
      class="stack"
      novalidate
      data-testid="schedule-form"
      @submit.prevent="submit"
    >
      <DraftNotice :show="draft.restored.value" @discard="draft.discard()" />
      <FormField v-slot="slot" label="Name" :error="errorFor('name')" required>
        <input v-bind="slot" v-model="form.name" class="input" autocomplete="off" maxlength="63" />
      </FormField>
      <FormField v-slot="slot" label="What it starts" :error="errorFor('kind')">
        <select v-bind="slot" v-model="form.kind" class="input">
          <option v-for="k in KINDS" :key="k.id" :value="k.id">{{ k.text }}</option>
        </select>
      </FormField>
      <FormField
        v-slot="slot"
        label="When (cron)"
        hint="Minute hour day-of-month month day-of-week, for example 0 2 * * * for two o'clock every night."
        :error="errorFor('cron')"
        required
      >
        <input
          v-bind="slot"
          v-model="form.cron"
          class="input mono"
          autocomplete="off"
          spellcheck="false"
        />
      </FormField>
      <FormField
        v-slot="slot"
        label="Time zone"
        hint="A name of the IANA database, for example Europe/Berlin. UTC when left empty."
        :error="errorFor('timezone')"
      >
        <input
          v-bind="slot"
          v-model="form.timezone"
          class="input"
          autocomplete="off"
          spellcheck="false"
        />
      </FormField>
      <label class="check">
        <input v-model="form.enabled" type="checkbox" />
        <span>The schedule is on.</span>
      </label>
      <ProblemNotice v-if="save.error.value" :error="save.error.value" />
    </form>
    <template #footer>
      <button type="button" class="btn" :disabled="save.isPending.value" @click="emit('close')">
        Cancel
      </button>
      <button
        type="submit"
        form="schedule-form"
        class="btn btn-primary"
        :disabled="save.isPending.value"
      >
        {{ schedule ? 'Save' : 'Add the schedule' }}
      </button>
    </template>
  </AppDialog>
</template>
