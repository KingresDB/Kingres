<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The witness policy as the member `witness_policy` of the trust file of kingres-verify (contract 0.51.0): shown as text with
// a copy button and a download, with the note of the server and its warnings. It changes no trust file.
import { computed, ref } from 'vue'
import { useMutation, useQuery } from '@tanstack/vue-query'
import AppDialog from '@/components/AppDialog.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import SafeName from '@/components/SafeName.vue'
import { endpoints } from '@/api/endpoints'
import { saveTextFile } from '@/lib/download'
import { POLICY_NOTE_TEXT } from '@/lib/ledger-witness'

defineEmits<{ close: [] }>()
const query = useQuery({
  queryKey: ['ledgerWitnessPolicy'],
  queryFn: endpoints.getLedgerWitnessPolicy,
  retry: false,
})
const policy = computed(() => query.data.value)
const copied = ref<'' | 'done' | 'failed'>('')

async function copy(): Promise<void> {
  try {
    await navigator.clipboard.writeText(policy.value?.member ?? '')
    copied.value = 'done'
  } catch {
    copied.value = 'failed'
  }
}
// The whole trust file of the signing keys with this policy added by the server (contract 0.51.0: `witnessPolicy`), saved as sent.
const wholeFile = useMutation({
  mutationFn: () => endpoints.getLedgerTrustFile({ witnessPolicy: true }),
  onSuccess: (text) => saveTextFile('trust.json', text),
})
function download(): void {
  if (policy.value) saveTextFile('witness-policy.json', policy.value.member, 'application/json')
}
</script>

<template>
  <AppDialog title="Witness policy for a trust file" wide @close="$emit('close')">
    <p v-if="query.isPending.value" role="status">Loading the policy ...</p>
    <ProblemNotice v-else-if="query.error.value" :error="query.error.value" />
    <div v-else-if="policy" class="stack" data-testid="witness-policy">
      <p class="notice tone-info" data-testid="witness-policy-note">
        <span aria-hidden="true">&#9432;</span>
        <span
          >{{ POLICY_NOTE_TEXT }} <SafeName :value="policy.note" kind="text" :max="500" multiline
        /></span>
      </p>
      <ul v-if="policy.warnings.length" class="plain" data-testid="witness-policy-warnings">
        <li v-for="w in policy.warnings" :key="w" class="notice tone-warn">
          <span aria-hidden="true">&#9650;</span
          ><span><SafeName :value="w" kind="text" :max="400" /></span>
        </li>
      </ul>
      <pre class="note mono" tabindex="0" aria-label="The witness policy member">{{
        policy.member
      }}</pre>
      <div class="row">
        <button type="button" class="btn btn-small" @click="copy">Copy the member</button>
        <button type="button" class="btn btn-small" @click="download">Download</button>
        <button
          type="button"
          class="btn btn-small"
          :disabled="wholeFile.isPending.value"
          @click="wholeFile.mutate()"
        >
          Download the trust file with this policy
        </button>
        <span v-if="copied === 'done'" role="status">Copied.</span>
        <span v-else-if="copied === 'failed'" role="status"
          >The browser did not allow copying. Select the text instead.</span
        >
      </div>
      <ProblemNotice v-if="wholeFile.error.value" :error="wholeFile.error.value" />
      <p
        v-if="wholeFile.isSuccess.value"
        class="muted"
        role="status"
        data-testid="trust-with-policy-saved"
      >
        The trust file with the policy was saved as trust.json.
      </p>
    </div>
    <template #footer>
      <button type="button" class="btn btn-primary" @click="$emit('close')">Close</button>
    </template>
  </AppDialog>
</template>

<style scoped>
.note {
  margin: 0;
  padding: var(--s-3);
  overflow-x: auto;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  direction: ltr;
  unicode-bidi: isolate-override;
  background: var(--c-surface-2);
  border-radius: var(--radius-sm);
}
.plain {
  list-style: none;
  margin: 0;
  padding: 0;
}
</style>
