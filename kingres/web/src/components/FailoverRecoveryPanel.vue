<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The recovery of each group of one failover (`getFailoverRecoveryReport`, issue 118, ADR 0089). It keeps three things apart: the
// service (the times the product recorded, and the first read and write that a client reported), the redundancy (when the requested
// standbys were streaming again) and the observations an operator recorded. A time that nobody recorded is "not recorded", never a guess.
import SafeName from './SafeName.vue'
import ProblemNotice from './ProblemNotice.vue'
import TableWrap from './TableWrap.vue'
import { useFailoverRecovery } from '@/api/queries'
import { formatDateTime, formatDuration } from '@/lib/format'

const props = defineProps<{ reportId: number }>()
const q = useFailoverRecovery(() => props.reportId)

const MILESTONE: Record<string, string> = {
  detected: 'Silence detected',
  decided: 'Failover started',
  promoted: 'Standby promoted',
  writesResumed: 'Writes resumed',
  taskFinished: 'Task finished',
  firstClientRead: 'First client read',
  firstClientWrite: 'First client write',
  redundancyRestored: 'Redundancy restored',
}
const SOURCE: Record<string, string> = {
  recorded: 'recorded by KingresDB',
  external: 'reported by a client',
}
const DURATION: Record<string, string> = {
  detected: '',
  decided: '',
  promoted: 'toPromoted',
  writesResumed: 'toWritesResumed',
  taskFinished: 'toTaskFinished',
  firstClientRead: 'toFirstClientRead',
  firstClientWrite: 'toFirstClientWrite',
  redundancyRestored: 'toRedundancyRestored',
}
</script>

<template>
  <section class="stack" aria-label="Recovery" data-testid="recovery-panel">
    <h3>Recovery: service, redundancy and what clients saw</h3>
    <p v-if="q.isPending.value" class="muted" role="status">Reading the recovery records.</p>
    <ProblemNotice v-else-if="q.error.value" :error="q.error.value" @retry="q.refetch()" />
    <template v-else-if="q.data.value">
      <article
        v-for="g in q.data.value.groups"
        :key="g.shardGroupId"
        class="card stack"
        :data-testid="`recovery-group-${g.shardGroupId}`"
      >
        <h4>Group {{ g.shardGroupId }}</h4>
        <p class="muted">
          Times are measured from "{{
            g.reference.kind === 'detected' ? 'silence detected' : 'failover started'
          }}" ({{ formatDateTime(g.reference.at as string) }}).
        </p>
        <TableWrap>
          <table class="table">
            <caption class="sr-only">
              Milestones of group
              {{
                g.shardGroupId
              }}
            </caption>
            <thead>
              <tr>
                <th scope="col">Milestone</th>
                <th scope="col">Time</th>
                <th scope="col">After the start</th>
                <th scope="col">Source</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="m in g.milestones" :key="m.kind" :data-testid="`recovery-${m.kind}`">
                <td>{{ MILESTONE[m.kind] ?? m.kind }}</td>
                <td>{{ m.at ? formatDateTime(m.at) : 'not recorded' }}</td>
                <td>
                  <template v-if="DURATION[m.kind] && g.durations[DURATION[m.kind]!] != null">
                    {{ formatDuration(g.durations[DURATION[m.kind]!]) }}
                  </template>
                  <span v-else class="muted">unknown</span>
                </td>
                <td>
                  <!-- The time column already says "not recorded": here only the reason follows, if there is one. -->
                  <template v-if="m.source !== 'unknown'">{{
                    SOURCE[m.source] ?? m.source
                  }}</template>
                  <template v-else-if="!m.detail">none</template>
                  <template v-if="m.detail"
                    ><template v-if="m.source !== 'unknown'">: </template
                    ><SafeName :value="m.detail" kind="text" :max="200"
                  /></template>
                </td>
              </tr>
            </tbody>
          </table>
        </TableWrap>
        <p data-testid="recovery-redundancy">
          <strong>Redundancy.</strong>
          <template v-if="!g.redundancy.known">
            No period with fewer standbys than requested was recorded for this failover, so the
            redundancy is unknown, not instant.
          </template>
          <template v-else-if="g.redundancy.open">
            Fewer standbys than requested ({{ g.redundancy.requested }}) are streaming since
            {{ formatDateTime(g.redundancy.degradedSince as string) }}.
            <SafeName :value="g.redundancy.outstandingAction" kind="text" :max="300" />
          </template>
          <template v-else-if="!g.redundancy.restoredAt">
            <SafeName :value="g.redundancy.outstandingAction" kind="text" :max="300" />
          </template>
          <template v-else>
            <template v-if="g.redundancy.preExisting"
              >The shortage began before the failover.
            </template>
            Short of the requested {{ g.redundancy.requested }} standbys for
            {{ formatDuration(g.redundancy.degradedSeconds) }} (lowest
            {{ g.redundancy.minStreaming }} streaming), restored
            {{ g.redundancy.restoredAtIsUpperBound ? 'at the latest' : '' }}
            {{ formatDateTime(g.redundancy.restoredAt as string) }}.
          </template>
        </p>
        <ul v-if="g.observations.length > 0" class="plain" data-testid="recovery-observations">
          <li v-for="o in g.observations" :key="o.id">
            {{ formatDateTime(o.observedAt) }}, {{ o.kind
            }}<template v-if="o.name">
              "<SafeName :value="o.name" kind="text" :max="60" />"</template
            >
            <template v-if="o.result"> ({{ o.result }})</template>, reported by
            <SafeName :value="o.recordedBy" kind="text" :max="40" />
            <span v-if="o.outsideWindow" class="muted">
              (before the failover started: not counted)</span
            >
          </li>
        </ul>
      </article>
      <ul class="plain muted" data-testid="recovery-not-claimed">
        <li v-for="n in q.data.value.notClaimed" :key="n">Not claimed: {{ n }}</li>
      </ul>
    </template>
  </section>
</template>

<style scoped>
.plain {
  list-style: none;
  margin: 0;
  padding: 0;
}
</style>
