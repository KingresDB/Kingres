<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The warm state of one table on the page of the table (design section 18, "Additions to other pages"): whether the table is kept in memory, and how
// much of it is, on each instance. It asks only while Warm-up and the part "warm tables" are on (rule 1), and a table without a policy is not an error.
import { computed } from 'vue'
import { RouterLink } from 'vue-router'
import { useQuery } from '@tanstack/vue-query'
import { endpoints } from '@/api/endpoints'
import { fetchAllPages } from '@/api/queries'
import { formatBytes } from '@/lib/format'
import { useWarmupParts, warmupKeys } from '@/composables/useWarmup'

const props = defineProps<{ database: string; schema: string; table: string }>()
const { part } = useWarmupParts()
const on = part('keeper')
// The policies of the database are read once for all its tables (a table page asks for its own policy with a read of one policy, which answers 404 for the table
// that has none, and the browser reports every one of those as an error). `select` picks this table; a table without a policy is null.
const policy = useQuery({
  queryKey: computed(() => [...warmupKeys.tables, 'of-database', props.database]),
  queryFn: () =>
    fetchAllPages((cursor) =>
      endpoints.listWarmTables({ database: props.database, limit: 200, cursor }),
    ),
  select: (all) =>
    all.items.find((p) => p.schema === props.schema && p.table === props.table) ?? null,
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
