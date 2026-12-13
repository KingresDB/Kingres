<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
import { computed } from 'vue'
import SafeName from '@/components/SafeName.vue'
import { RouterLink } from 'vue-router'
import PageHeader from '@/components/PageHeader.vue'
import NextSteps from '@/components/NextSteps.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import NullableValue from '@/components/NullableValue.vue'
import LineChart from '@/components/LineChart.vue'
import AlertSubject from '@/components/AlertSubject.vue'
import ClientEntryPointCharts from '@/components/ClientEntryPointCharts.vue'
import ConfigSummaryCard from '@/components/config/ConfigSummaryCard.vue'
import LedgerSummaryCard from '@/components/ledger/LedgerSummaryCard.vue'
import ExtensionsSummaryCard from '@/components/extensions/ExtensionsSummaryCard.vue'
import PartialNotice from '@/components/PartialNotice.vue'
import { useCompletenessAnnouncement } from '@/composables/useCompletenessAnnouncement'
import { completenessOf, mergeCompleteness, reasonWords } from '@/lib/partial'
import {
  useAlerts,
  useCluster,
  useClusterSummary,
  useMetric,
  useServers,
  useTasks,
} from '@/api/queries'
import { alertTitle, HEALTH, SERVER_STATUS, SEVERITY, TASK_STATE } from '@/lib/status'
import { formatAgo, formatNumber } from '@/lib/format'
import { toChartSeries } from '@/lib/metrics'
import { isUnsupported } from '@/api/problem'
import ProblemNotice from '@/components/ProblemNotice.vue'
import { useSessionStore } from '@/stores/session'

const session = useSessionStore()
// What a kingres_stats account cannot read is left out instead of failing.
const canCluster = computed(() => session.can('getCluster'))
const canAlerts = computed(() => session.can('listAlerts'))
const canTasks = computed(() => session.can('listTasks'))
const canConfig = computed(() => session.can('getConfigSummary'))
const canLedger = computed(() => session.can('listLedgerStatus'))
const cluster = useCluster(canCluster)
// A stats-only account cannot read /cluster; GET /cluster/summary is open to it.
const summary = useClusterSummary(() => !canCluster.value)
const alerts = useAlerts('open', canAlerts)
const tasks = useTasks(5, canTasks)
const cpu = useMetric('cpuUsagePercent', 60, 'server')
const tps = useMetric('transactionsPerSecond', 60)
const lag = useMetric('replicationLagSeconds', 60, 'server')
const memory = useMetric('memoryUsedBytes', 60, 'server')

const c = computed(() => cluster.data.value)
// The servers that are not live, with the time since their last heartbeat (0.7.0). The list is read only while the
// overview says that some server is not live, and only by accounts that may read servers.
const notLive = computed(() => (c.value ? c.value.servers.total - c.value.servers.live : 0))
const servers = useServers(
  () => canCluster.value && session.can('listServers') && notLive.value > 0,
)
const silentServers = computed(() =>
  (servers.data.value?.items ?? []).filter((x) => x.status !== 'live'),
)
// Charts and the alert list are cluster-wide answers: a server that did not answer is named, never
// silently left out (contract 0.5.0).
const metricsCompleteness = computed(() =>
  mergeCompleteness([cpu, tps, lag, memory].map((q) => q.data.value)),
)
const alertsCompleteness = computed(() => completenessOf(alerts.data.value))
const alertCountsCompleteness = computed(() => completenessOf(c.value?.openAlerts))
useCompletenessAnnouncement(metricsCompleteness, 'set of charts')
useCompletenessAnnouncement(alertsCompleteness, 'list of open alerts', canAlerts)
// When the server has no metrics at all, say so once instead of in four cards.
const metricsUnsupported = computed(() =>
  [cpu, tps, lag, memory].every((q) => isUnsupported(q.error.value)),
)
</script>

<template>
  <PageHeader title="Dashboard" subtitle="Cluster health at a glance." />
  <div class="stack-lg">
    <QueryBoundary
      v-if="!canCluster"
      :loading="summary.isPending.value"
      :error="summary.error.value"
      @retry="summary.refetch()"
    >
      <section
        v-if="summary.data.value"
        class="grid-cards"
        aria-label="Summary"
        data-testid="cluster-summary"
      >
        <div class="card kpi">
          <span class="label">Cluster health</span>
          <span class="value"><StatusBadge :meta="HEALTH[summary.data.value.health]" /></span>
          <span class="muted"><NullableValue :value="summary.data.value.name" /></span>
        </div>
        <div class="card kpi">
          <span class="label">Servers</span>
          <span class="value">{{ summary.data.value.serverCount }}</span>
        </div>
        <div class="card kpi">
          <span class="label">Databases</span>
          <span class="value">{{ summary.data.value.databaseCount }}</span>
        </div>
        <div class="card kpi">
          <span class="label">Open alerts</span>
          <span class="value">{{ summary.data.value.openAlerts }}</span>
          <span
            v-if="summary.data.value.openAlertsPartial"
            class="muted"
            data-testid="summary-alerts-partial"
            >May be too low: the count of a server is missing.</span
          >
        </div>
      </section>
    </QueryBoundary>
    <QueryBoundary
      v-if="canCluster"
      :loading="cluster.isPending.value"
      :error="cluster.error.value"
      @retry="cluster.refetch()"
    >
      <NextSteps v-if="c" :servers="c.servers.total" :databases="c.databaseCount" />
      <section v-if="c" class="grid-cards summary" aria-label="Summary">
        <div class="card kpi">
          <span class="label">Cluster health</span>
          <span class="value"><StatusBadge :meta="HEALTH[c.health]" /></span>
          <span class="muted">Map version {{ formatNumber(c.mapVersion) }}</span>
        </div>
        <div class="card kpi">
          <span class="label">Servers</span>
          <span class="value">{{ c.servers.live }} / {{ c.servers.total }} live</span>
          <span class="muted">
            {{ c.servers.suspect }} suspect, {{ c.servers.dead }} dead,
            {{ c.servers.pendingRebalance }} pending rebalance (should hold shards, primary of no
            bucket yet)
          </span>
          <ul v-if="silentServers.length" class="plain-list muted" data-testid="not-live-servers">
            <li v-for="x in silentServers" :key="x.id">
              <RouterLink :to="{ name: 'server', params: { id: x.id } }"
                ><SafeName :value="x.id" kind="text" :max="40"
              /></RouterLink>
              <StatusBadge :meta="SERVER_STATUS[x.status]" />
              <template v-if="x.lastHeartbeatAt"
                >last heartbeat {{ formatAgo(x.lastHeartbeatAt) }}</template
              ><template v-else>no heartbeat on record</template>
            </li>
          </ul>
          <RouterLink :to="{ name: 'servers' }">View servers</RouterLink>
        </div>
        <div class="card kpi" data-testid="kpi-under-replicated">
          <span class="label">Under-replicated buckets</span>
          <span class="value">
            {{ formatNumber(c.buckets.underReplicated) }}
            <StatusBadge
              v-if="c.buckets.underReplicated > 0"
              :meta="{ tone: 'warn', icon: '▲', label: 'Needs attention' }"
            />
          </span>
          <span class="muted">of {{ formatNumber(c.buckets.total) }} buckets</span>
        </div>
        <div class="card kpi" data-testid="kpi-unavailable">
          <span class="label">Unavailable buckets</span>
          <span class="value">
            {{ formatNumber(c.buckets.unavailable) }}
            <StatusBadge
              v-if="c.buckets.unavailable > 0"
              :meta="{ tone: 'danger', icon: '✖', label: 'Data unreachable' }"
            />
          </span>
          <span class="muted">{{ c.buckets.moving }} moving, {{ c.buckets.orphan }} orphan</span>
        </div>
        <div class="card kpi">
          <span class="label">Manager leader</span>
          <span class="value">
            <template v-if="c.managerLeader"
              >Server <SafeName :value="c.managerLeader.serverId" kind="text" :max="60"
            /></template>
            <StatusBadge v-else :meta="{ tone: 'neutral', icon: '○', label: 'Not reported' }" />
          </span>
          <span class="muted mono"
            ><SafeName
              v-if="c.managerLeader"
              :value="c.managerLeader.address"
              kind="text"
              :max="80"
          /></span>
        </div>
        <div class="card kpi" data-testid="kpi-open-alerts">
          <span class="label">Open alerts</span>
          <span class="value">
            {{ c.openAlerts.critical + c.openAlerts.warning + c.openAlerts.info }}
            <StatusBadge
              v-if="c.openAlerts.critical > 0"
              :meta="{ tone: 'danger', icon: '✖', label: 'Critical' }"
            />
            <StatusBadge
              v-else-if="c.openAlerts.warning > 0"
              :meta="{ tone: 'warn', icon: '▲', label: 'Needs attention' }"
            />
          </span>
          <span class="muted"
            >{{ c.openAlerts.critical }} critical, {{ c.openAlerts.warning }} warning,
            {{ c.openAlerts.info }} info, over all servers</span
          >
          <span
            v-if="alertCountsCompleteness.partial"
            class="muted"
            data-testid="kpi-open-alerts-partial"
          >
            The count is incomplete: no count from
            <template v-if="alertCountsCompleteness.missing.length === 0">some servers</template>
            <template
              v-for="(m, i) in alertCountsCompleteness.missing"
              :key="`${m.serverId}-${m.reason}`"
              ><template v-if="i > 0">, </template
              ><SafeName :value="m.serverId" kind="text" :max="60" /> ({{
                reasonWords(m.reason)
              }})</template
            >. Alerts on these servers are not in the numbers.
          </span>
        </div>
        <div class="card kpi" data-testid="kpi-auto-failover">
          <span class="label">Auto-failover</span>
          <span class="value">{{ c.autoFailover.enabled ? 'On' : 'Off' }}</span>
          <span class="muted"
            >{{ c.autoFailover.eventsSinceReset }} of {{ c.autoFailover.maxCount }} events
            used</span
          >
          <span
            v-if="
              c.autoFailover.limitReached ??
              c.autoFailover.eventsSinceReset >= c.autoFailover.maxCount
            "
            class="notice tone-warn"
            data-testid="kpi-auto-failover-limit"
          >
            <span aria-hidden="true">&#9650;</span>
            <span
              >The limit is reached: further failures need an operator.
              <RouterLink v-if="session.can('getClusterSettings')" :to="{ name: 'settings' }"
                >Settings</RouterLink
              ></span
            >
          </span>
        </div>
      </section>
    </QueryBoundary>
    <section aria-labelledby="charts-h" class="stack">
      <h2 id="charts-h">Last hour</h2>
      <ProblemNotice v-if="metricsUnsupported" :error="cpu.error.value" />
      <PartialNotice
        :completeness="metricsCompleteness"
        consequence="The charts show only what the other servers know; the values of these servers are missing."
      />
      <div v-if="!metricsUnsupported" class="charts">
        <div class="card">
          <QueryBoundary :loading="cpu.isPending.value" :error="cpu.error.value">
            <LineChart title="CPU usage" unit="percent" :series="toChartSeries(cpu.data.value)" />
          </QueryBoundary>
        </div>
        <div class="card">
          <QueryBoundary :loading="tps.isPending.value" :error="tps.error.value">
            <LineChart
              title="Transactions per second"
              unit="countPerSecond"
              :series="toChartSeries(tps.data.value)"
            />
          </QueryBoundary>
        </div>
        <div class="card">
          <QueryBoundary :loading="lag.isPending.value" :error="lag.error.value">
            <LineChart
              title="Replication lag"
              unit="seconds"
              :series="toChartSeries(lag.data.value)"
            />
          </QueryBoundary>
        </div>
        <div class="card">
          <QueryBoundary :loading="memory.isPending.value" :error="memory.error.value">
            <LineChart
              title="Memory used"
              unit="bytes"
              :series="toChartSeries(memory.data.value)"
            />
          </QueryBoundary>
        </div>
      </div>
    </section>
    <ClientEntryPointCharts v-if="!metricsUnsupported" />
    <ConfigSummaryCard v-if="canConfig" />
    <LedgerSummaryCard v-if="canLedger" />
    <ExtensionsSummaryCard v-if="canAlerts" />
    <div v-if="canAlerts || canTasks" class="grid-2">
      <section v-if="canAlerts" class="card" aria-labelledby="alerts-h">
        <div class="row-between">
          <h2 id="alerts-h">Open alerts</h2>
          <RouterLink :to="{ name: 'alerts' }">All alerts</RouterLink>
        </div>
        <PartialNotice
          :completeness="alertsCompleteness"
          consequence="Alerts held by these servers are not shown."
        />
        <QueryBoundary
          :loading="alerts.isPending.value"
          :error="alerts.error.value"
          :empty="alerts.data.value?.items.length === 0"
          :empty-title="
            alertsCompleteness.partial
              ? 'No open alerts from the servers that answered'
              : 'No open alerts'
          "
          :empty-hint="
            alertsCompleteness.partial
              ? 'This does not mean there are none: the servers named above did not answer.'
              : 'Everything looks calm.'
          "
        >
          <ul class="plain-list">
            <li v-for="a in alerts.data.value?.items.slice(0, 5)" :key="a.id" class="alert-item">
              <span class="row">
                <StatusBadge :meta="SEVERITY[a.severity]" />
                <span><SafeName :value="alertTitle(a)" kind="text" :max="120" /></span>
                <span class="muted">{{ formatAgo(a.raisedAt) }}</span>
              </span>
              <AlertSubject :alert="a" compact />
            </li>
          </ul>
        </QueryBoundary>
      </section>
      <section v-if="canTasks" class="card" aria-labelledby="tasks-h">
        <div class="row-between">
          <h2 id="tasks-h">Recent tasks</h2>
          <RouterLink :to="{ name: 'tasks' }">All tasks</RouterLink>
        </div>
        <QueryBoundary
          :loading="tasks.isPending.value"
          :error="tasks.error.value"
          :empty="tasks.data.value?.items.length === 0"
          empty-title="No tasks yet"
          empty-hint="Operations such as creating a database appear here."
        >
          <ul class="plain-list">
            <li v-for="t in tasks.data.value?.items" :key="t.id" class="row">
              <StatusBadge :meta="TASK_STATE[t.state]" />
              <span class="mono"><SafeName :value="t.kind" kind="text" :max="40" /></span>
              <span v-if="t.subject" class="muted"
                ><SafeName :value="t.subject.id" kind="text" :max="60"
              /></span>
              <span class="muted">{{ formatAgo(t.updatedAt) }}</span>
            </li>
          </ul>
        </QueryBoundary>
      </section>
    </div>
  </div>
</template>

<style scoped>
/* The six summary cards fill whole rows (6, 3, 2 or 1 per row), so none is left alone on a row. */
.summary {
  grid-template-columns: repeat(6, minmax(0, 1fr));
}
/* The four charts are two rows of two, or one row of four on a very wide screen. */
.charts {
  display: grid;
  gap: var(--s-4);
  grid-template-columns: repeat(2, minmax(0, 1fr));
}
@media (min-width: 1900px) {
  .charts {
    grid-template-columns: repeat(4, minmax(0, 1fr));
  }
}
@media (max-width: 1500px) {
  .summary {
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }
}
@media (max-width: 700px) {
  .summary {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
  .charts {
    grid-template-columns: minmax(0, 1fr);
  }
}
@media (max-width: 460px) {
  .summary {
    grid-template-columns: minmax(0, 1fr);
  }
}
.plain-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: var(--s-2);
}
</style>
