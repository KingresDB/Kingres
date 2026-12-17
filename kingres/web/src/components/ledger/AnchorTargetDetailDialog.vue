<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// One anchor target in full (GET /ledger/anchor-targets/{id}, kingres_readonly): its kind, whether it is used, its state, the newest anchor, every member of its
// non-secret configuration (a credential is never returned: only whether one is stored) and the checks of the last test. Read-only. Every value from the server goes through SafeName.
import { useQuery } from '@tanstack/vue-query'
import AppDialog from '@/components/AppDialog.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import SafeName from '@/components/SafeName.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import { endpoints } from '@/api/endpoints'
import { formatDateTime } from '@/lib/format'
import { checkMeta, kindLabel, targetStateMeta, testSummary, windowText } from '@/lib/ledger-anchor'

const props = defineProps<{ targetId: number }>()
const emit = defineEmits<{ close: [] }>()
const target = useQuery({
  queryKey: ['ledgerAnchorTarget', props.targetId] as const,
  queryFn: () => endpoints.getLedgerAnchorTarget(props.targetId),
})
const show = (v: unknown): string => (typeof v === 'string' ? v : JSON.stringify(v))
</script>

<template>
  <AppDialog title="Anchor target" wide @close="emit('close')">
    <QueryBoundary
      :loading="target.isPending.value"
      :error="target.error.value"
      @retry="target.refetch()"
    >
      <div v-if="target.data.value" class="stack" data-testid="anchor-detail">
        <dl class="kv">
          <dt>Name</dt>
          <dd><SafeName :value="target.data.value.name" kind="text" :max="63" /></dd>
          <dt>Kind</dt>
          <dd>{{ kindLabel(target.data.value.kind) }}</dd>
          <dt>Used</dt>
          <dd>{{ target.data.value.enabled ? 'Used' : 'Not used' }}</dd>
          <dt>State</dt>
          <dd><StatusBadge :meta="targetStateMeta(target.data.value.state)" /></dd>
          <dt>Newest anchor</dt>
          <dd>{{ windowText(target.data.value.newestAnchoredAt) }}</dd>
          <dt>Credentials</dt>
          <dd>{{ target.data.value.credentialsSet ? 'Stored (never shown)' : 'Not set' }}</dd>
        </dl>
        <h3>Configuration</h3>
        <dl
          v-if="Object.keys(target.data.value.config).length > 0"
          class="kv"
          data-testid="anchor-detail-config"
        >
          <template v-for="(v, k) in target.data.value.config" :key="k">
            <dt><SafeName :value="String(k)" kind="text" :max="60" /></dt>
            <dd><SafeName :value="show(v)" kind="text" :max="300" /></dd>
          </template>
        </dl>
        <p v-else class="muted">The target has no configuration.</p>
        <h3>Last test</h3>
        <template v-if="target.data.value.lastTest">
          <p data-testid="anchor-detail-test">
            <StatusBadge :meta="testSummary(target.data.value.lastTest)" />
            <span v-if="target.data.value.lastTest.testedAt" class="muted">
              {{ formatDateTime(target.data.value.lastTest.testedAt) }}</span
            >
          </p>
          <ul class="plain">
            <li v-for="c in target.data.value.lastTest.checks" :key="c.name">
              <StatusBadge :meta="checkMeta(c.status)" />
              <SafeName :value="c.name" kind="text" :max="60" />:
              <SafeName :value="c.detail" kind="text" :max="300" multiline />
            </li>
          </ul>
        </template>
        <p v-else class="muted" data-testid="anchor-detail-no-test">Never tested.</p>
      </div>
    </QueryBoundary>
    <template #footer>
      <button type="button" class="btn btn-primary" @click="emit('close')">Close</button>
    </template>
  </AppDialog>
</template>
