<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The settings of backup and restore (contract 0.49.0), by group. A group is changed as a whole document of its own members; the server checks every value against its range and
// the values against each other, and answers with a pointer for each refusal. The settings can be read and changed while the feature is off.
import { computed, ref, watch } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import QueryBoundary from '@/components/QueryBoundary.vue'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import FormField from '@/components/FormField.vue'
import ServerSettingsPanel from '@/components/backup/ServerSettingsPanel.vue'
import { endpoints } from '@/api/endpoints'
import { keys, useBackupSettings } from '@/api/queries'

const settings = useBackupSettings()
const client = useQueryClient()
const groups = computed(() =>
  // "servers" is the overrides of the servers, shown in the answer only: it is changed per server, below
  Object.keys(settings.data.value ?? {}).filter(
    (k) =>
      k !== 'servers' && typeof (settings.data.value as Record<string, unknown>)[k] === 'object',
  ),
)
const group = ref('')
const text = ref('')
const parseError = ref('')
watch(
  groups,
  (g) => {
    if (!g.includes(group.value)) group.value = g[0] ?? ''
  },
  { immediate: true },
)
watch(
  [group, () => settings.data.value],
  () => {
    const d = settings.data.value as Record<string, unknown> | undefined
    text.value = d && group.value ? JSON.stringify(d[group.value], null, 2) : ''
    parseError.value = ''
  },
  { immediate: true },
)
const save = useMutation({
  mutationFn: (body: Record<string, unknown>) => endpoints.updateBackupSettings(body),
  onSuccess: () => client.invalidateQueries({ queryKey: keys.backup }),
})
function submit(): void {
  save.reset()
  parseError.value = ''
  let parsed: unknown
  try {
    parsed = JSON.parse(text.value)
  } catch {
    parseError.value = 'The text is not valid JSON.'
    return
  }
  if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) {
    parseError.value = 'A group is an object of its settings.'
    return
  }
  save.mutate({ [group.value]: parsed })
}
</script>

<template>
  <div class="stack" data-testid="backup-settings">
    <QueryBoundary
      :loading="settings.isPending.value"
      :error="settings.error.value"
      @retry="settings.refetch()"
    >
      <p class="muted">
        Choose a group, change its members and save. Only the members that you name change. A value
        outside its range, or two values that do not go together (a critical level not above the
        warning level, a barrier budget above its allowance), is refused with the member named.
      </p>
      <form class="stack" novalidate data-testid="settings-form" @submit.prevent="submit">
        <FormField v-slot="slot" label="Group">
          <select v-bind="slot" v-model="group" class="input" data-testid="settings-group">
            <option v-for="g in groups" :key="g" :value="g">{{ g }}</option>
          </select>
        </FormField>
        <FormField v-slot="slot" label="Settings of the group (JSON)" :error="parseError">
          <textarea
            v-bind="slot"
            v-model="text"
            class="input mono"
            rows="12"
            spellcheck="false"
            data-testid="settings-text"
          />
        </FormField>
        <ProblemNotice v-if="save.error.value" :error="save.error.value" />
        <p v-if="save.isSuccess.value" class="tone-ok notice" role="status">
          <span aria-hidden="true">&#10003;</span> Saved.
        </p>
        <div class="row">
          <GateButton
            op="updateBackupSettings"
            type="submit"
            variant="primary"
            :disabled="save.isPending.value"
            >Save</GateButton
          >
        </div>
      </form>
      <ServerSettingsPanel />
    </QueryBoundary>
  </div>
</template>
