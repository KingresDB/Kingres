<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The manual runs (design section 18, the Runs tab): the list, the items of a run, pause and resume, and the start of a run of all warm
// tables. A run reads at the read limit, gives way to what the design lists, and never restarts anything.
import WarmupPartOff from './WarmupPartOff.vue'
import { computed, ref } from 'vue'
import { useMutation } from '@tanstack/vue-query'
import GateButton from '../GateButton.vue'
import ProblemNotice from '../ProblemNotice.vue'
import QueryBoundary from '../QueryBoundary.vue'
import TableWrap from '../TableWrap.vue'
import { endpoints } from '@/api/endpoints'
import { formatDateTime } from '@/lib/format'
import {
  useRefreshWarmup,
  useWarmupParts,
  useWarmupQuery,
  warmupKeys,
} from '@/composables/useWarmup'
import { POLL } from '@/api/queries'

const { part } = useWarmupParts()
const on = part('manual')
// The newest 50 runs (the list is newest first and polled fast, so it is not read to its end); the page says when there are older ones.
const runs = useWarmupQuery(
  warmupKeys.runs,
  () => endpoints.listWarmupRuns({ limit: 50 }),
  on,
  POLL.fast,
)
const refresh = useRefreshWarmup()
const error = ref<unknown>(null)
const shown = ref<number | null>(null)
// The key names the run: one key for every run showed the run that was open before until the next poll.
const detail = useWarmupQuery(
  computed(() => [...warmupKeys.runs, 'detail', shown.value]),
  () => endpoints.getWarmupRun(shown.value ?? 0),
  () => on.value && shown.value !== null,
  POLL.fast,
)

const act = useMutation({
  mutationFn: async (a: { kind: 'start' | 'pause' | 'resume'; id?: number }): Promise<void> => {
    if (a.kind === 'start') await endpoints.startWarmupRun({})
    else if (a.kind === 'pause') await endpoints.pauseWarmupRun(a.id ?? 0)
    else await endpoints.resumeWarmupRun(a.id ?? 0)
  },
  onSuccess: () => {
    error.value = null
    void refresh()
  },
  onError: (e) => {
    error.value = e
  },
})
</script>

<template>
  <div class="stack-lg" data-testid="warmup-runs">
    <WarmupPartOff
      v-if="!on"
      part="manual"
      data-testid="runs-off"
      text='The part "Manual warm-up" is off. Switch it on to start a run.'
    />
    <template v-else>
      <ProblemNotice v-if="error" :error="error" />
      <div class="row-between">
        <h2>Runs</h2>
        <GateButton
          op="startWarmupRun"
          variant="primary"
          :disabled="act.isPending.value"
          data-testid="start-run"
          @click="act.mutate({ kind: 'start' })"
        >
          Warm all warm tables
        </GateButton>
      </div>
      <p class="muted">
        A run reads the tables at the read limit of Settings, gives way to user traffic, to an
        unfinished rebalance or table operation and to a standby that lags, and never restarts
        anything. Pausing a run keeps its place.
      </p>
      <p v-if="runs.data.value?.nextCursor" class="muted" data-testid="runs-more">
        The newest 50 runs are shown; older runs are not listed here.
      </p>
      <QueryBoundary
        :loading="runs.isPending.value"
        :error="runs.error.value"
        :empty="(runs.data.value?.items.length ?? 0) === 0"
        empty-title="No run yet."
        @retry="runs.refetch()"
      >
        <TableWrap>
          <table class="table" data-testid="runs-table">
            <caption class="sr-only">
              Runs
            </caption>
            <thead>
              <tr>
                <th scope="col">Run</th>
                <th scope="col">State</th>
                <th scope="col">By</th>
                <th scope="col">Started</th>
                <th scope="col">Blocks read</th>
                <th scope="col"><span class="sr-only">Actions</span></th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="r in runs.data.value?.items ?? []" :key="r.id">
                <th scope="row">
                  <button type="button" class="link" @click="shown = shown === r.id ? null : r.id">
                    {{ r.id }}
                  </button>
                </th>
                <td>{{ r.state }}<template v-if="r.paused"> (paused)</template></td>
                <td>{{ r.startedBy }}</td>
                <td>{{ formatDateTime(r.startedAt) }}</td>
                <td>{{ r.totals.blocksRead }}</td>
                <td class="actions">
                  <GateButton
                    v-if="r.state === 'running' && !r.paused"
                    op="pauseWarmupRun"
                    small
                    :disabled="act.isPending.value"
                    @click="act.mutate({ kind: 'pause', id: r.id })"
                  >
                    Pause
                  </GateButton>
                  <GateButton
                    v-if="r.paused"
                    op="resumeWarmupRun"
                    small
                    :disabled="act.isPending.value"
                    @click="act.mutate({ kind: 'resume', id: r.id })"
                  >
                    Resume
                  </GateButton>
                </td>
              </tr>
            </tbody>
          </table>
        </TableWrap>
        <section
          v-if="shown !== null && detail.data.value"
          aria-labelledby="run-h"
          data-testid="run-detail"
        >
          <h3 id="run-h">Run {{ detail.data.value.id }}</h3>
          <ul>
            <li v-for="i in detail.data.value.items" :key="`${i.serverId}/${i.instanceId}`">
              {{ i.serverId }} / {{ i.instanceId }}: {{ i.state }}, {{ i.blocksRead }} blocks in
              {{ i.millis }} ms<template v-if="i.waitingReason">
                (waiting: {{ i.waitingReason }})</template
              >
            </li>
          </ul>
        </section>
      </QueryBoundary>
    </template>
  </div>
</template>
