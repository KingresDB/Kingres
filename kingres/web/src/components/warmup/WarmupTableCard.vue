<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The warm state of one table on the page of the table (design section 18, "Additions to other pages"): whether the table is kept in memory, and how
// much of it is, on each instance. It asks only while Warm-up and the part "warm tables" are on (rule 1), and a table without a policy is not an error.
import { computed } from 'vue'
import { RouterLink } from 'vue-router'
import { useQuery } from '@tanstack/vue-query'
import { endpoints } from '@/api/endpoints'
import { ApiError } from '@/api/problem'
import { formatBytes } from '@/lib/format'
import { useWarmupParts } from '@/composables/useWarmup'

const props = defineProps<{ database: string; schema: string; table: string }>()
const { part } = useWarmupParts()
const on = part('keeper')
const policy = useQuery({
  queryKey: computed(() => ['warmup', 'policy', props.database, props.schema, props.table]),
  queryFn: async () => {
    try {
      return await endpoints.getWarmPolicy(props.database, props.schema, props.table)
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) return null
      throw e
    }
  },
  enabled: on,
  retry: false,
})
const STATE: Record<string, string> = {
  warm: 'warm',
  belowTarget: 'below its target',
  warming: 'warming',
  waiting: 'waiting',
  overBudget: 'over the budget',
  failed: 'failed',
  tableMissing: 'table missing',
  tableChanged: 'table changed',
  off: 'paused',
  absent: 'not on this instance',
  unknown: 'not seen yet',
}
</script>

<template>
  <section v-if="on" class="card stack" data-testid="warmup-table-card" aria-labelledby="wt-h">
    <h2 id="wt-h">In memory</h2>
    <p v-if="policy.data.value === null" data-testid="warmup-table-none">
      This table is not kept in memory.
      <RouterLink :to="{ name: 'warmup', query: { tab: 'tables' } }">Warm tables</RouterLink>
    </p>
    <template v-else-if="policy.data.value">
      <ul>
        <li v-for="i in policy.data.value.instances" :key="`${i.serverId}-${i.instanceId}`">
          {{ i.serverId }} / {{ i.instanceId }} ({{ i.role }}):
          {{ STATE[i.state] ?? i.state }}
          <span v-if="i.residentBytes !== null">
            , {{ formatBytes(i.residentBytes) }} of {{ formatBytes(i.expectedBytes) }} in memory
          </span>
        </li>
      </ul>
      <RouterLink :to="{ name: 'warmup', query: { tab: 'tables' } }">Warm tables</RouterLink>
    </template>
  </section>
</template>
