<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Changes the secrets of a source (contract 0.56.0, updateCdcSource): the password of the account when it was changed at the source, and the
// certificates. Nothing else changes (a new address or account is a new source), so the request never needs the secret "again" and the old
// values are never shown. A mirror that is running takes the new password at its next connection.
import { computed, reactive, ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import AppDialog from '@/components/AppDialog.vue'
import FormField from '@/components/FormField.vue'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import SafeName from '@/components/SafeName.vue'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'
import type { CdcSource } from '@/api/types'

const props = defineProps<{ source: CdcSource }>()
const emit = defineEmits<{ close: [] }>()
const client = useQueryClient()
const form = reactive({ password: '', rootCertificate: '', clientCertificate: '', clientKey: '' })
const submitted = ref(false)
const empty = computed(() => Object.values(form).every((v) => v.trim() === ''))
const pairError = computed(() =>
  Boolean(form.clientCertificate.trim()) !== Boolean(form.clientKey.trim())
    ? 'Give the client certificate and its key together.'
    : undefined,
)
const save = useMutation({
  // The request holds secrets: nothing of it stays in the mutation cache.
  gcTime: 0,
  mutationFn: () =>
    endpoints.updateCdcSource(props.source.sourceId, {
      ...(form.password ? { password: form.password } : {}),
      ...(form.rootCertificate.trim() ? { rootCertificate: form.rootCertificate.trim() } : {}),
      ...(form.clientCertificate.trim() && form.clientKey.trim()
        ? { clientCertificate: form.clientCertificate.trim(), clientKey: form.clientKey.trim() }
        : {}),
    }),
  onSuccess: async () => {
    form.password = ''
    form.clientKey = ''
    form.clientCertificate = ''
    form.rootCertificate = ''
    await client.invalidateQueries({ queryKey: keys.cdcSources })
    emit('close')
  },
})
function submit(): void {
  // Enter in a field comes here as well as the button: a save that is on its way is not sent twice.
  if (save.isPending.value) return
  submitted.value = true
  if (empty.value || pairError.value) return
  save.mutate()
}
</script>

<template>
  <AppDialog
    :title="`Change the secrets of ${source.name}`"
    :persistent="save.isPending.value"
    @close="emit('close')"
  >
    <form
      id="source-secrets-form"
      class="stack"
      novalidate
      autocomplete="off"
      @submit.prevent="submit"
    >
      <p>
        Change what the account of <SafeName :value="source.name" :max="60" /> proves: a new
        password (after it was changed at the source) or new certificates. Give only what changes.
        The old values are not shown, and the new ones are not shown again.
      </p>
      <ProblemNotice v-if="save.error.value" :error="save.error.value" />
      <FormField v-slot="slot" label="New password">
        <input
          v-bind="slot"
          v-model="form.password"
          class="input"
          type="password"
          autocomplete="new-password"
          data-testid="ss-password"
        />
      </FormField>
      <FormField v-slot="slot" label="Root certificate (PEM)">
        <textarea v-bind="slot" v-model="form.rootCertificate" class="input mono" rows="3" />
      </FormField>
      <FormField v-slot="slot" label="Client certificate (PEM)">
        <textarea v-bind="slot" v-model="form.clientCertificate" class="input mono" rows="2" />
      </FormField>
      <FormField v-slot="slot" label="Client key (PEM)" :error="submitted ? pairError : undefined">
        <textarea v-bind="slot" v-model="form.clientKey" class="input mono" rows="2" />
      </FormField>
      <p v-if="submitted && empty" class="field-error" role="alert" data-testid="ss-empty">
        Give at least one thing to change.
      </p>
    </form>
    <template #footer>
      <button type="button" class="btn" :disabled="save.isPending.value" @click="emit('close')">
        Cancel
      </button>
      <GateButton
        op="updateCdcSource"
        type="submit"
        form="source-secrets-form"
        variant="primary"
        :disabled="save.isPending.value"
        data-testid="ss-save"
      >
        Save
      </GateButton>
    </template>
  </AppDialog>
</template>
