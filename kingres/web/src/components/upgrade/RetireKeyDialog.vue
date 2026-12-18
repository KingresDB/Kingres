<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Retire a release key (retireUpgradeKey, contract 0.39.0). A request alone retires nothing: the project signs a retirement statement
// with another trusted key, and the servers accept the retirement only with it. The statement is pasted here; a refusal (422
// `statement_invalid`) is shown as it is.
import { computed, ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import AppDialog from '@/components/AppDialog.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import { endpoints } from '@/api/endpoints'
import { upgradeKeys } from '@/api/queries'

const props = defineProps<{ fingerprint: string }>()
const emit = defineEmits<{ close: [] }>()

const client = useQueryClient()
const statement = ref('')
const tooLong = computed(() => statement.value.length > 8192)
/** The state the servers report for the key after the request, when it is not "retired" (the dialog then stays open and says so). */
const stillState = ref<string | null>(null)
const retire = useMutation({
  mutationFn: () => endpoints.retireUpgradeKey(props.fingerprint, statement.value.trim()),
  onSuccess: async (key) => {
    await client.invalidateQueries({ queryKey: upgradeKeys.keys })
    const state = (key as { state?: string } | undefined)?.state
    if (state === undefined || state === 'retired') emit('close')
    else stillState.value = state
  },
})
</script>

<template>
  <AppDialog
    title="Retire a release key"
    :persistent="retire.isPending.value"
    @close="emit('close')"
  >
    <p>
      The key <code>{{ fingerprint }}</code> is retired on every server. The project publishes a
      retirement statement, signed by another key that the servers trust; without it a request
      retires nothing, and root retires the key on each server by hand.
    </p>
    <label for="retire-statement">Retirement statement</label>
    <textarea
      id="retire-statement"
      v-model="statement"
      rows="6"
      maxlength="8192"
      data-testid="retire-statement"
    />
    <p v-if="tooLong" class="error" role="alert">The statement is at most 8192 characters.</p>
    <p v-if="stillState" class="notice tone-warn" role="status" data-testid="retire-still">
      <span aria-hidden="true">&#9650;</span> The request was accepted, but the key is
      <strong>{{ stillState }}</strong> now, not retired.
    </p>
    <ProblemNotice v-if="retire.error.value" :error="retire.error.value" />
    <template #footer>
      <button type="button" class="btn" :disabled="retire.isPending.value" @click="emit('close')">
        Cancel
      </button>
      <button
        type="button"
        class="btn btn-danger"
        :disabled="statement.trim() === '' || tooLong || retire.isPending.value"
        data-testid="retire-confirm"
        @click="retire.mutate()"
      >
        Retire the key
      </button>
    </template>
  </AppDialog>
</template>
