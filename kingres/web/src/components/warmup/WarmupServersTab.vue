<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The memory of the servers (design section 18, the Servers tab): the stored size report, the memory advice with its apply (which STAGES: nothing
// changes in a running instance and nothing restarts) and the revert of a staged change, which works while Warm-up is off.
import PrereqLink from '@/components/PrereqLink.vue'
import WarmupPartOff from './WarmupPartOff.vue'
import { computed, ref } from 'vue'
import { useMutation } from '@tanstack/vue-query'
import GateButton from '../GateButton.vue'
import ProblemNotice from '../ProblemNotice.vue'
import QueryBoundary from '../QueryBoundary.vue'
import TableWrap from '../TableWrap.vue'
import TaskActionDialog from '../TaskActionDialog.vue'
import AppDialog from '../AppDialog.vue'
import WarmupHugePagesCard from './WarmupHugePagesCard.vue'
import WarmupWalCard from './WarmupWalCard.vue'
import WarmupCalculatorDialog from './WarmupCalculatorDialog.vue'
import { useServers } from '@/api/queries'
import { endpoints } from '@/api/endpoints'
import { formatBytes, formatDateTime } from '@/lib/format'
import {
  useRefreshWarmup,
  useWarmupParts,
  useWarmupQuery,
  warmupKeys,
} from '@/composables/useWarmup'
import type { components } from '@/api/schema'

type Advice = components['schemas']['MemoryAdvice']

const { part, overview, on } = useWarmupParts()
const manual = part('manual')
const advicePart = part('advice')
const report = useWarmupQuery(warmupKeys.report, endpoints.getWarmupReport, manual)
const refresh = useRefreshWarmup()
const error = ref<unknown>(null)

const servers = useServers()
const serverIds = computed(() => (servers.data.value?.items ?? []).map((s) => s.id))
const calculating = ref(false)
const staged = computed(() => overview.data.value?.unfinished.stagedMemory ?? [])

const refreshing = useMutation({
  mutationFn: () => endpoints.refreshWarmupReport({}),
  onSuccess: () => {
    error.value = null
    void refresh()
  },
  onError: (e) => {
    error.value = e
  },
})

const advice = ref<Advice | null>(null)
const compute = useMutation({
  mutationFn: () => endpoints.computeMemoryAdvice({}),
  onSuccess: (a) => {
    advice.value = a
    error.value = null
  },
  onError: (e) => {
    error.value = e
  },
})
const applying = ref(false)
const reverting = ref(false)
function closeApply(): void {
  applying.value = false
  advice.value = null
}
const fitting = computed(() => advice.value?.servers.filter((s) => s.canFit) ?? [])
const lowers = computed(() => fitting.value.some((s) => (s.lowered?.length ?? 0) > 0))
const acknowledged = ref(false)

const CANNOT: Record<string, string> = {
  exceeds_physical_memory: 'needs more memory than the machine has',
  exceeds_ceiling: 'needs more than the memory ceiling allows',
  overcommitted: 'the instances together take more than the machine has',
  single_instance_too_large: 'one instance alone does not fit',
  unreachable: 'the server could not be read',
  override_present: 'a memory setting is overridden on the Configuration page',
  quota_range: 'the quota would be out of its range',
}
</script>

<template>
  <div class="stack-lg" data-testid="warmup-servers">
    <ProblemNotice v-if="error" :error="error" />

    <section
      v-if="staged.length"
      aria-labelledby="sv-staged-h"
      class="stack"
      data-testid="staged-banner"
    >
      <h2 id="sv-staged-h">Staged memory</h2>
      <p>
        The memory of {{ staged.length }} instance(s) is staged. Nothing changed in a running
        instance; the values are used by the next restart you start from the
        <PrereqLink :to="{ name: 'configuration' }" op="restartPendingInstances"
          >Configuration page</PrereqLink
        >.
      </p>
      <GateButton op="revertStagedMemory" data-testid="revert-staged" @click="reverting = true">
        Revert the staged change
      </GateButton>
    </section>

    <WarmupPartOff
      v-if="!manual"
      part="manual"
      data-testid="servers-off"
      text='The part "Manual warm-up" is off. Switch it on to read the memory of the servers.'
    />
    <template v-else>
      <WarmupPartOff
        v-if="!advicePart"
        part="advice"
        data-testid="servers-advice-off"
        text='The part "Memory advice" is off, so "Advise" waits.'
      />
      <div class="row-between">
        <h2>Servers</h2>
        <div class="row">
          <GateButton
            op="refreshWarmupReport"
            small
            :disabled="refreshing.isPending.value"
            data-testid="report-refresh"
            @click="refreshing.mutate()"
          >
            Read the servers now
          </GateButton>
          <GateButton
            op="calculateMemory"
            small
            data-testid="calculator"
            @click="calculating = true"
          >
            Calculator...
          </GateButton>
          <GateButton
            op="computeMemoryAdvice"
            small
            :disabled="!advicePart || compute.isPending.value"
            :blocked-reason="advicePart ? '' : 'The part Memory advice is off.'"
            data-testid="advise"
            @click="compute.mutate()"
          >
            Advise
          </GateButton>
        </div>
      </div>
      <QueryBoundary
        :loading="report.isPending.value"
        :error="report.error.value"
        :empty="(report.data.value?.servers.length ?? 0) === 0"
        empty-title="No report yet."
        empty-hint="Read the servers now."
        @retry="report.refetch()"
      >
        <p class="muted">Read {{ formatDateTime(report.data.value?.generatedAt) }}.</p>
        <section
          v-for="s in report.data.value?.servers ?? []"
          :key="s.serverId"
          class="card stack"
          :data-testid="`server-${s.serverId}`"
        >
          <h3>{{ s.serverId }}</h3>
          <p v-if="!s.reachable" role="status">
            This server could not be read; the last known figures are not shown.
          </p>
          <p v-else>
            Quota {{ s.quotaMegabytes ?? '-' }} MiB, profile {{ s.profile }}, memory
            {{ s.physicalMemoryMegabytes ?? '-' }} MiB<span
              v-if="s.restartPending"
              class="badge tone-warn"
              >restart pending</span
            >
          </p>
          <TableWrap v-if="s.instances.length">
            <table class="table">
              <caption class="sr-only">
                Instances of
                {{
                  s.serverId
                }}
              </caption>
              <thead>
                <tr>
                  <th scope="col">Instance</th>
                  <th scope="col">shared_buffers</th>
                  <th scope="col">Budget</th>
                  <th scope="col">Warm set</th>
                  <th scope="col">Fits</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="i in s.instances" :key="i.instanceId">
                  <td>{{ i.instanceId }} ({{ i.role }})</td>
                  <td>{{ formatBytes(i.sharedBuffersBytes) }}</td>
                  <td>{{ formatBytes(i.budgetBytes) }}</td>
                  <td>
                    <progress
                      :value="i.warmSetBytes"
                      :max="Math.max(i.budgetBytes, 1)"
                      :aria-label="`warm set ${i.instanceId}`"
                    />
                    {{ formatBytes(i.warmSetBytes) }}{{ i.warmSetExact ? '' : ' (estimated)' }}
                  </td>
                  <td>{{ i.fits ? 'yes' : 'no' }}</td>
                </tr>
              </tbody>
            </table>
          </TableWrap>
        </section>
      </QueryBoundary>
    </template>

    <WarmupHugePagesCard v-if="on" />

    <section
      v-if="serverIds.length"
      aria-labelledby="sv-wal-h"
      class="stack"
      data-testid="wal-section"
    >
      <h2 id="sv-wal-h">WAL directory</h2>
      <p class="muted">
        The WAL of the instances of a server can live on a device of its own, mounted at
        /var/lib/kingres/wal. This reads file metadata only and works while Warm-up is off.
      </p>
      <WarmupWalCard v-for="id in serverIds" :key="id" :server-id="id" />
    </section>

    <WarmupCalculatorDialog v-if="calculating" :servers="serverIds" @close="calculating = false" />

    <AppDialog v-if="advice && !applying" title="Memory advice" wide @close="advice = null">
      <p data-testid="advice-summary">{{ advice.summary }}</p>
      <TableWrap>
        <table class="table" data-testid="advice-table">
          <caption class="sr-only">
            The proposed memory of each server
          </caption>
          <thead>
            <tr>
              <th scope="col">Server</th>
              <th scope="col">Quota now</th>
              <th scope="col">Proposed</th>
              <th scope="col">Result</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="s in advice.servers" :key="s.serverId">
              <th scope="row">{{ s.serverId }}</th>
              <td>{{ s.current.quotaMegabytes ?? '-' }} MiB</td>
              <td>{{ s.proposed.quotaMegabytes ?? '-' }} MiB, {{ s.proposed.profile }}</td>
              <td>
                <span v-if="s.canFit" class="badge tone-ok">fits</span>
                <ul v-else>
                  <li v-for="c in s.cannotFit" :key="c.reason">
                    <span class="badge tone-error">cannot fit</span>
                    {{ CANNOT[c.reason] ?? c.reason }}: {{ c.detail }}
                  </li>
                </ul>
                <p v-if="s.lowered?.length" class="muted">
                  Makes the shared buffers of {{ s.lowered.length }} instance(s) smaller.
                </p>
              </td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
      <template #footer>
        <button type="button" class="btn" @click="advice = null">Close</button>
        <GateButton
          op="applyMemoryAdvice"
          variant="primary"
          :disabled="fitting.length === 0"
          data-testid="advice-apply"
          @click="applying = true"
        >
          Apply to the servers that fit...
        </GateButton>
      </template>
    </AppDialog>

    <TaskActionDialog
      v-if="advice && applying"
      title="Stage the memory advice"
      confirm-label="Stage"
      :confirm-disabled="lowers && !acknowledged"
      :start="
        () =>
          endpoints.applyMemoryAdvice({
            adviceId: advice!.adviceId,
            servers: fitting.map((s) => s.serverId),
            acknowledgeLowering: acknowledged,
          })
      "
      :invalidate="[warmupKeys.all as unknown as string[]]"
      @close="closeApply"
    >
      <p>
        This stages the memory settings of {{ fitting.length }} server(s).
        <strong>Nothing changes in a running instance and nothing restarts.</strong> The new memory
        is used when you restart them; until then you can revert the change. An applied advice makes
        the quota of each server a total divided among its instances, and the local quota change of
        This server is then refused until the shares are removed.
      </p>
      <label v-if="lowers" class="check">
        <input v-model="acknowledged" type="checkbox" data-testid="advice-ack" />
        I accept that the shared buffers of some instances become smaller.
      </label>
    </TaskActionDialog>

    <TaskActionDialog
      v-if="reverting"
      title="Revert the staged memory change"
      confirm-label="Revert"
      :start="() => endpoints.revertStagedMemory({})"
      :invalidate="[warmupKeys.all as unknown as string[]]"
      @close="reverting = false"
    >
      <p>
        The staged values are removed from every instance. Nothing changes in a running instance.
      </p>
    </TaskActionDialog>
  </div>
</template>
