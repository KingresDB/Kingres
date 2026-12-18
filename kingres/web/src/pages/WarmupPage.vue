<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Warm-up (contract 0.41.0, phase 20): memory warm-up of tables, the automatic prewarm, the memory advice. Rule 1 of
// the design: the page asks `getWarmup` first and, while the feature is off, nothing else; every tab asks only for what its part allows.
import { computed } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import PageHeader from '@/components/PageHeader.vue'
import TabBar from '@/components/TabBar.vue'
import { keepReturn } from '@/lib/return-to'
import QueryBoundary from '@/components/QueryBoundary.vue'
import WarmupOverviewTab from '@/components/warmup/WarmupOverviewTab.vue'
import WarmupTablesTab from '@/components/warmup/WarmupTablesTab.vue'
import WarmupServersTab from '@/components/warmup/WarmupServersTab.vue'
import WarmupRunsTab from '@/components/warmup/WarmupRunsTab.vue'
import WarmupAutoPrewarmTab from '@/components/warmup/WarmupAutoPrewarmTab.vue'
import WarmupDatabasesTab from '@/components/warmup/WarmupDatabasesTab.vue'
import WarmupSettingsTab from '@/components/warmup/WarmupSettingsTab.vue'
import WarmupNextPassTab from '@/components/warmup/WarmupNextPassTab.vue'
import { useWarmupOverview } from '@/composables/useWarmup'
import { formatDateTime } from '@/lib/format'

const route = useRoute()
const router = useRouter()
const overview = useWarmupOverview()
const TABS = [
  { id: 'overview', label: 'Overview' },
  { id: 'tables', label: 'Tables' },
  { id: 'servers', label: 'Servers' },
  { id: 'runs', label: 'Runs' },
  { id: 'nextpass', label: 'Next pass' },
  { id: 'autoprewarm', label: 'Automatic prewarm' },
  { id: 'databases', label: 'Databases' },
  { id: 'settings', label: 'Settings' },
]
const tab = computed({
  get: () => {
    const t = route.query.tab
    return TABS.some((x) => x.id === t) ? (t as string) : 'overview'
  },
  set: (id: string) => {
    void router.replace({ query: keepReturn(route.query, id === 'overview' ? {} : { tab: id }) })
  },
})
const o = computed(() => overview.data.value)
</script>

<template>
  <PageHeader
    title="Warm-up"
    subtitle="Keep chosen tables in memory, see the automatic prewarm, and size the memory of the servers."
  />
  <QueryBoundary
    :loading="overview.isPending.value"
    :error="overview.error.value"
    @retry="overview.refetch()"
  >
    <template v-if="o">
      <p
        v-if="o.pausedUntil"
        class="notice tone-warn"
        role="status"
        data-testid="warmup-banner-paused"
      >
        All warming is paused until {{ formatDateTime(o.pausedUntil) }}. The figures below may be
        stale.
      </p>
      <p v-if="!o.enabled" class="notice tone-info" role="status" data-testid="warmup-off">
        Warm-up is off. While it is off KingresDB does nothing for it: no job, no task, no session,
        no change of a setting.
      </p>
      <TabBar v-model="tab" :tabs="TABS" label="Warm-up" />
      <div :id="`panel-${tab}`" role="tabpanel" :aria-labelledby="`tab-${tab}`">
        <WarmupOverviewTab v-if="tab === 'overview'" />
        <WarmupTablesTab v-else-if="tab === 'tables'" />
        <WarmupServersTab v-else-if="tab === 'servers'" />
        <WarmupRunsTab v-else-if="tab === 'runs'" />
        <WarmupNextPassTab v-else-if="tab === 'nextpass'" />
        <WarmupAutoPrewarmTab v-else-if="tab === 'autoprewarm'" />
        <WarmupDatabasesTab v-else-if="tab === 'databases'" />
        <WarmupSettingsTab v-else />
      </div>
    </template>
  </QueryBoundary>
</template>
