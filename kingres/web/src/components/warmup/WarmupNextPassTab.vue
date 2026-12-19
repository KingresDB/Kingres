<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// What the next pass of the keeper would do (design section 18, the tab "Next pass"): for each warm table on each instance, in words, from what the
// keeper last saw. It reads the list of the warm tables and nothing else, so it needs the part "warm tables" and works from stored figures.
import WarmupPartOff from './WarmupPartOff.vue'
import { computed } from 'vue'
import QueryBoundary from '../QueryBoundary.vue'
import TableWrap from '../TableWrap.vue'
import { endpoints } from '@/api/endpoints'
import { fetchAllPages } from '@/api/queries'
import { formatDateTime } from '@/lib/format'
import { useWarmupParts, useWarmupQuery, warmupKeys } from '@/composables/useWarmup'
import type { components } from '@/api/schema'

type State = components['schemas']['WarmInstanceState']

const { part } = useWarmupParts()
const on = part('keeper')
const list = useWarmupQuery(
  warmupKeys.tables,
  () => fetchAllPages((cursor) => endpoints.listWarmTables({ limit: 200, cursor })),
  on,
)

/** The sentence for one instance: what the next pass does and why, from the state the keeper last saw. */
function plan(s: State): string {
  const when = s.nextPassNotBefore
    ? `not before ${formatDateTime(s.nextPassNotBefore)}`
    : 'at the next pass'
  switch (s.state) {
    case 'warm':
      return `Nothing: the table is at its target of ${s.targetPercent}% of its size in memory.`
    case 'belowTarget':
      return `Reads what is missing to reach ${s.targetPercent}% (re-warming is limited by the hourly allowance), ${when}.`
    case 'warming':
      return 'Goes on from its place: a pass is warming this table now.'
    case 'waiting':
      return `Waits${s.reason ? ` (${s.reason})` : ''}; it starts ${when}.`
    case 'overBudget':
      return 'Skips it: the tables with a higher priority already use the budget of this instance.'
    case 'failed':
      return `Tries again after the back-off, ${when}${s.reason ? `; the last failure: ${s.reason}` : ''}.`
    case 'tableMissing':
      return 'Nothing: the table is not found. Remove the policy or restore the table.'
    case 'tableChanged':
      return 'Nothing: the table is another table than the one that was bound. Remove the policy and add the table again.'
    case 'off':
      return 'Nothing: the policy is paused.'
    case 'absent':
      return 'Nothing: the table is not on this instance.'
    default:
      return 'Nothing is known yet: no pass has looked at it.'
  }
}
const rows = computed(() =>
  (list.data.value?.items ?? []).flatMap((p) =>
    p.instances.map((i) => ({ key: `${p.id}-${i.serverId}-${i.instanceId}`, p, i })),
  ),
)
</script>

<template>
  <div class="stack-lg" data-testid="warmup-nextpass">
    <WarmupPartOff
      v-if="!on"
      part="keeper"
      data-testid="nextpass-off"
      text='The part "Warm tables" is off. Switch it on to see the next pass.'
    />
    <QueryBoundary
      v-else
      :loading="list.isPending.value"
      :error="list.error.value"
      :empty="rows.length === 0"
      empty-title="No warm table."
      empty-hint="Add a table in the tab Tables."
      @retry="list.refetch()"
    >
      <h2>What the next pass would do</h2>
      <p
        v-if="list.data.value?.moreNotShown"
        class="notice tone-warn"
        role="status"
        data-testid="nextpass-more"
      >
        <span aria-hidden="true">&#9650;</span>
        <span
          >The list is longer than this page reads; the tables after the first ones are not
          shown.</span
        >
      </p>
      <p class="muted">
        From what the keeper last saw. A reading older than the interval of the keeper is marked
        stale.
      </p>
      <TableWrap>
        <table class="table" data-testid="nextpass-table">
          <caption class="sr-only">
            The next pass, by table and instance
          </caption>
          <thead>
            <tr>
              <th scope="col">Table</th>
              <th scope="col">Instance</th>
              <th scope="col">What it does</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="r in rows" :key="r.key">
              <th scope="row">{{ r.p.database }}.{{ r.p.schema }}.{{ r.p.table }}</th>
              <td>{{ r.i.serverId }} / {{ r.i.instanceId }} ({{ r.i.role }})</td>
              <td>
                {{ plan(r.i) }}
                <span v-if="r.i.stale" class="badge tone-warn">stale</span>
              </td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
    </QueryBoundary>
  </div>
</template>
