<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The end of a server certificate. An expired or soon-to-expire certificate is flagged with an
// icon and words (never colour alone); an unknown value is shown as "not available".
import { computed } from 'vue'
import NotAvailable from './NotAvailable.vue'
import RemedyLink from './RemedyLink.vue'
import { certificateState, CERTIFICATE_WARN_DAYS } from '@/lib/fingerprint'
import { formatDate, formatDateTime } from '@/lib/format'

/** `serverId`: an expired or expiring certificate then links to the page of that server, where it is renewed. */
const props = defineProps<{ expiresAt: string | null; compact?: boolean; serverId?: string }>()
const state = computed(() => certificateState(props.expiresAt))
</script>

<template>
  <NotAvailable v-if="state === 'unknown'" />
  <span v-else>
    <!-- The date stays in one piece; the flag may wrap below it on a narrow screen (W2-16). -->
    <span class="nowrap" :title="compact ? formatDateTime(expiresAt) : undefined">{{
      compact ? formatDate(expiresAt) : formatDateTime(expiresAt)
    }}</span>
    <span v-if="state === 'expired'" class="badge flag tone-danger" data-testid="cert-flag"
      ><span aria-hidden="true">&#10006;</span> Certificate expired</span
    >
    <span v-else-if="state === 'expiring'" class="badge flag tone-warn" data-testid="cert-flag"
      ><span aria-hidden="true">&#9650;</span> Expires within {{ CERTIFICATE_WARN_DAYS }} days</span
    >
    <RemedyLink
      v-if="serverId && (state === 'expired' || state === 'expiring')"
      data-testid="cert-renew"
      :remedy="{
        label: 'Renew the certificates',
        to: { name: 'server', params: { id: serverId } },
        op: 'renewServerCertificates',
      }"
    />
  </span>
</template>

<style scoped>
/* In a narrow column (the details grid at 320 px) the flag wraps inside itself instead of pushing the page. */
.flag {
  max-width: 100%;
  white-space: normal;
}
</style>
