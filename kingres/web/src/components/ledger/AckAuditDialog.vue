<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Acknowledges an altered finding of the audit of the publication (contract 0.36.0). The finding and its critical alert stay whatever a later audit
// finds; this is the only way out. The dialog says what it means before anything is typed and asks for a reason (1 to 200 characters), which is part of
// the audit entry.
import { ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import AppDialog from '@/components/AppDialog.vue'
import FormField from '@/components/FormField.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import SafeName from '@/components/SafeName.vue'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'
import { AUDIT_ACK_RESTORE_TEXT, AUDIT_ACK_TEXT } from '@/lib/ledger-checks'

const props = defineProps<{ databaseName: string }>()
const emit = defineEmits<{ close: [] }>()
const client = useQueryClient()
const reason = ref('')
const error = ref('')

const ack = useMutation({
  mutationFn: () =>
    endpoints.acknowledgeLedgerPublicationAlteration(props.databaseName, {
      reason: reason.value.trim(),
    }),
  onSuccess: async () => {
    await Promise.all([
      client.invalidateQueries({ queryKey: keys.ledgerAudit }),
      client.invalidateQueries({ queryKey: keys.ledger(props.databaseName) }),
      client.invalidateQueries({ queryKey: keys.alerts }),
    ])
    emit('close')
  },
})
function submit(): void {
  // Enter in a field comes here as well as the button: a save that is on its way is not sent twice.
  if (ack.isPending.value) return
  ack.reset()
  const r = reason.value.trim()
  error.value = r.length < 1 || r.length > 200 ? 'Give a reason of 1 to 200 characters.' : ''
  if (!error.value) ack.mutate()
}
</script>

<template>
  <AppDialog
    title="Acknowledge the altered finding"
    wide
    :persistent="ack.isPending.value"
    @close="emit('close')"
  >
    <form id="ack-audit" class="stack" novalidate @submit.prevent="submit">
      <p>
        Database <strong><SafeName :value="databaseName" :max="60" /></strong>.
      </p>
      <ul class="stack" data-testid="audit-ack-text">
        <li v-for="t in AUDIT_ACK_TEXT" :key="t">{{ t }}</li>
      </ul>
      <p class="muted" data-testid="audit-ack-restore">{{ AUDIT_ACK_RESTORE_TEXT }}</p>
      <FormField
        v-slot="slot"
        label="Reason"
        hint="Up to 200 characters. It is part of the audit entry."
        :error="error"
        required
      >
        <input
          v-bind="slot"
          v-model="reason"
          class="input"
          autocomplete="off"
          maxlength="200"
          data-testid="audit-ack-reason"
        />
      </FormField>
      <ProblemNotice v-if="ack.error.value" :error="ack.error.value" />
    </form>
    <template #footer>
      <button type="button" class="btn" :disabled="ack.isPending.value" @click="emit('close')">
        Cancel
      </button>
      <button
        type="submit"
        form="ack-audit"
        class="btn btn-danger"
        :disabled="ack.isPending.value"
        data-testid="audit-ack-submit"
      >
        Acknowledge
      </button>
    </template>
  </AppDialog>
</template>
