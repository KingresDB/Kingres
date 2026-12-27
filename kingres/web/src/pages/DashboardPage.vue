<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
import { computed } from 'vue'
import SafeName from '@/components/SafeName.vue'
import { RouterLink } from 'vue-router'
import AppIcon from '@/components/AppIcon.vue'
import PageHeader from '@/components/PageHeader.vue'
import SegmentBar from '@/components/SegmentBar.vue'
import Sparkline from '@/components/Sparkline.vue'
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
import { meanPoints, toChartSeries } from '@/lib/metrics'
import { isUnsupported } from '@/api/problem'
import ProblemNotice from '@/components/ProblemNotice.vue'
import RemedyLink from '@/components/RemedyLink.vue'
import { seeGroups, startRebalanceRemedy } from '@/lib/remedies/cluster'
import type { Remedy } from '@/lib/remedies'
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
// The same list as the top bar reads (one request): the running ones are counted, the newest few are listed.
const tasks = useTasks(50, canTasks)
const cpu = useMetric('cpuUsagePercent', 60, 'server')
const tps = useMetric('transactionsPerSecond', 60)
const lag = useMetric('replicationLagSeconds', 60, 'server')
const memory = useMetric('memoryUsedBytes', 60, 'server')

const c = computed(() => cluster.data.value)
const healthyBuckets = computed(() =>
  c.value
    ? Math.max(
        0,
        c.value.buckets.total - c.value.buckets.underReplicated - c.value.buckets.unavailable,
      )
    : 0,
)
/** What a server that is not live needs first: for a dead one, the failover (its page has the button). */
function failoverRemedy(id: string): Remedy {
  return {
    label: 'Open the server to fail it over',
    to: { name: 'server', params: { id } },
    op: 'failoverServer',
  }
}
/** Resetting the counter of the automatic failovers is done in Settings, by an administrator. */
const resetCounterRemedy: Remedy = {
  label: 'Reset the counter in Settings',
  to: { name: 'settings', hash: '#settings-auto-failover' },
  op: 'resetAutoFailoverCounter',
}
const tpsPoints = computed(() => meanPoints(tps.data.value))
const cpuPoints = computed(() => meanPoints(cpu.data.value))
const allTasks = computed(() => tasks.data.value?.items ?? [])
const runningTasks = computed(() =>
  allTasks.value.filter((t) => t.state === 'running' || t.state === 'pending'),
)
const failedTasks = computed(() => allTasks.value.filter((t) => t.state === 'failed').length)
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
  <PageHeader title="Dashboard" subtitle="Cluster health at a glance.">
    <template #actions>
      <RouterLink v-if="session.can('executeQuery')" class="btn" :to="{ name: 'workbench' }"
        >Query workbench</RouterLink
      >
      <RouterLink
        v-if="session.can('createDatabase')"
        class="btn btn-primary"
        :to="{ name: 'databases', query: { new: '1' } }"
        >Create database</RouterLink
      >
    </template>
  </PageHeader>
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
      <section v-if="c" class="hero" aria-label="Summary">
        <article class="card hero-card" data-testid="hero-health">
          <header class="hero-head">
            <AppIcon name="health" :size="16" />
            <h2 class="hero-title">Cluster health</h2>
          </header>
          <div class="hero-value"><StatusBadge :meta="HEALTH[c.health]" /></div>
          <ul v-if="c.healthReasons?.length" class="muted" data-testid="health-reasons">
            <li v-for="r in c.healthReasons" :key="r">
              <SafeName :value="r" kind="text" :max="300" multiline />
            </li>
          </ul>
          <SegmentBar
            name="Buckets"
            :segments="[
              { label: 'healthy', value: healthyBuckets, tone: 'ok' },
              { label: 'under-replicated', value: c.buckets.underReplicated, tone: 'warn' },
              { label: 'unavailable', value: c.buckets.unavailable, tone: 'danger' },
            ]"
          />
          <p v-if="c.buckets.total === 0" class="muted" data-testid="no-buckets">
            No buckets exist yet, so there is nothing to replicate: a sharded database has buckets
            once a table is distributed. Map version {{ formatNumber(c.mapVersion) }}.
          </p>
          <p v-else class="muted">
            {{ formatNumber(healthyBuckets) }} of {{ formatNumber(c.buckets.total) }} buckets fully
            replicated. Map version {{ formatNumber(c.mapVersion) }}.
          </p>
          <div v-if="tpsPoints.length > 1" class="hero-spark">
            <Sparkline :points="tpsPoints" />
            <span class="muted">Transactions per second, last hour</span>
          </div>
        </article>
        <article class="card hero-card" data-testid="hero-servers">
          <header class="hero-head">
            <AppIcon name="servers" :size="16" />
            <h2 class="hero-title">Servers</h2>
          </header>
          <div class="hero-value">{{ c.servers.live }} / {{ c.servers.total }} live</div>
          <SegmentBar
            name="Servers"
            :segments="[
              { label: 'live', value: c.servers.live, tone: 'ok' },
              { label: 'suspect', value: c.servers.suspect, tone: 'warn' },
              { label: 'dead', value: c.servers.dead, tone: 'danger' },
            ]"
          />
          <p class="muted">
            {{ c.servers.suspect }} suspect, {{ c.servers.dead }} dead,
            {{ c.servers.pendingRebalance }} pending rebalance (should hold shards, primary of no
            bucket yet)
          </p>
          <ul v-if="silentServers.length" class="plain-list muted" data-testid="not-live-servers">
            <li v-for="x in silentServers" :key="x.id">
              <RouterLink :to="{ name: 'server', params: { id: x.id } }"
                ><SafeName :value="x.id" kind="text" :max="40"
              /></RouterLink>
              <StatusBadge :meta="SERVER_STATUS[x.status]" />
              <template v-if="x.lastHeartbeatAt"
                >last heartbeat {{ formatAgo(x.lastHeartbeatAt) }}</template
              ><template v-else>no heartbeat on record</template>
              <RemedyLink v-if="x.status === 'dead'" :remedy="failoverRemedy(x.id)" />
            </li>
          </ul>
          <RemedyLink
            v-if="c.servers.pendingRebalance > 0"
            :remedy="startRebalanceRemedy"
            :reason="`${c.servers.pendingRebalance} ${c.servers.pendingRebalance === 1 ? 'server holds' : 'servers hold'} no data yet.`"
          />
          <div v-if="cpuPoints.length > 1" class="hero-spark">
            <Sparkline :points="cpuPoints" />
            <span class="muted">Mean CPU, last hour</span>
          </div>
          <RouterLink :to="{ name: 'servers' }" class="hero-link">View servers</RouterLink>
        </article>
        <article class="card hero-card" data-testid="kpi-open-alerts">
          <header class="hero-head">
            <AppIcon name="alerts" :size="16" />
            <h2 class="hero-title">Open alerts</h2>
          </header>
          <div class="hero-value">
            {{ c.openAlerts.critical + c.openAlerts.warning + c.openAlerts.info }}
            <StatusBadge
              v-if="c.openAlerts.critical > 0"
              :meta="{ tone: 'danger', icon: '✖', label: 'Critical' }"
            />
            <StatusBadge
              v-else-if="c.openAlerts.warning > 0"
              :meta="{ tone: 'warn', icon: '▲', label: 'Needs attention' }"
            />
          </div>
          <SegmentBar
            name="Open alerts"
            :segments="[
              { label: 'critical', value: c.openAlerts.critical, tone: 'danger' },
              { label: 'warning', value: c.openAlerts.warning, tone: 'warn' },
              { label: 'info', value: c.openAlerts.info, tone: 'info' },
            ]"
          />
          <p class="muted">
            {{ c.openAlerts.critical }} critical, {{ c.openAlerts.warning }} warning,
            {{ c.openAlerts.info }} info, over all servers
          </p>
          <p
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
          </p>
          <RouterLink v-if="canAlerts" :to="{ name: 'alerts' }" class="hero-link"
            >View alerts</RouterLink
          >
        </article>
        <article v-if="canTasks" class="card hero-card" data-testid="hero-tasks">
          <header class="hero-head">
            <AppIcon name="tasks" :size="16" />
            <h2 class="hero-title">Running tasks</h2>
          </header>
          <div class="hero-value">{{ runningTasks.length }}</div>
          <ul v-if="runningTasks.length" class="plain-list">
            <li v-for="t in runningTasks.slice(0, 3)" :key="t.id" class="row">
              <StatusBadge :meta="TASK_STATE[t.state]" />
              <span class="mono"><SafeName :value="t.kind" kind="text" :max="40" /></span>
            </li>
          </ul>
          <p v-else class="muted">Nothing is running. Operations such as a rebalance show here.</p>
          <p v-if="failedTasks > 0" class="muted" data-testid="hero-tasks-failed">
            {{ failedTasks }} of the last {{ allTasks.length }} tasks failed.
          </p>
          <RouterLink :to="{ name: 'tasks' }" class="hero-link">View tasks</RouterLink>
        </article>
      </section>
      <section v-if="c" class="grid-cards stat-strip" aria-label="Details">
        <div class="card kpi" data-testid="kpi-under-replicated">
          <span class="label">Under-replicated buckets</span>
          <span class="value">
            {{ formatNumber(c.buckets.underReplicated) }}
            <StatusBadge
              v-if="c.buckets.underReplicated > 0"
              :meta="{ tone: 'warn', icon: '▲', label: 'Needs attention' }"
            />
          </span>
          <span v-if="c.buckets.total === 0" class="muted">No buckets exist yet</span>
          <span v-else class="muted">of {{ formatNumber(c.buckets.total) }} buckets</span>
          <RemedyLink
            v-if="c.buckets.underReplicated > 0"
            :remedy="seeGroups"
            reason="A group is short of standbys."
          />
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
          <RemedyLink
            v-if="c.buckets.unavailable > 0"
            :remedy="seeGroups"
            reason="Some data is unreachable."
          />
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
              <RemedyLink :remedy="resetCounterRemedy"
            /></span>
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
            <li v-for="t in tasks.data.value?.items.slice(0, 5)" :key="t.id" class="row">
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
/* Four summary cards in a row, two on a medium screen, one on a phone; the details strip under them has four small ones. */
.hero {
  display: grid;
  gap: var(--s-4);
  grid-template-columns: repeat(4, minmax(0, 1fr));
}
.hero-card {
  position: relative;
  display: flex;
  flex-direction: column;
  gap: var(--s-3);
  padding: var(--s-5);
  box-shadow: var(--shadow-sm);
  --strip: var(--c-accent);
}
/* A thin strip in the colour of the card's state: it repeats what the badge and the bar say. */
.hero-card::before {
  content: '';
  position: absolute;
  inset: -1px -1px auto -1px;
  height: 4px;
  border-radius: var(--radius-lg) var(--radius-lg) 0 0;
  background: var(--strip);
}
.hero-card:has(.tone-ok, .seg-ok),
.hero-card[data-testid='hero-servers'] {
  --strip: var(--c-ok-fg);
}
.hero-card:has(.tone-warn, .seg-warn) {
  --strip: var(--c-warn-fg);
}
.hero-card:has(.tone-danger, .seg-danger) {
  --strip: var(--c-danger-solid);
}
.hero-card[data-testid='kpi-open-alerts']:not(:has(.tone-warn, .tone-danger)) {
  --strip: var(--c-ok-fg);
}
.hero-card:hover {
  box-shadow: var(--shadow);
  border-color: var(--c-border-strong);
}
.hero-head {
  display: flex;
  align-items: center;
  gap: var(--s-3);
  color: var(--c-text-muted);
}
/* The icon of a card sits in a soft rounded tile. */
.hero-head > :first-child {
  box-sizing: content-box;
  flex: none;
  padding: 7px;
  color: var(--c-accent-soft-fg);
  background: var(--c-accent-soft);
  border-radius: var(--radius-sm);
}
.hero-card .hero-title {
  margin: 0;
  font-size: var(--fs-sm);
  font-weight: 600;
  letter-spacing: 0.01em;
  color: var(--c-text-muted);
}
.hero-value {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--s-2);
  font-size: 2rem;
  line-height: 1.1;
  font-weight: 700;
  letter-spacing: -0.02em;
  font-variant-numeric: tabular-nums;
}
.hero-card p {
  font-size: var(--fs-sm);
}
.hero-spark {
  display: flex;
  flex-direction: column;
  gap: 2px;
  font-size: var(--fs-xs);
}
.hero-link {
  margin-top: auto;
  font-size: var(--fs-sm);
  font-weight: 500;
}

.stat-strip {
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: var(--s-4);
}
.stat-strip {
  gap: var(--s-3);
}
.stat-strip .card {
  padding: var(--s-3) var(--s-4);
  background: var(--c-surface);
  border-left: 3px solid var(--c-accent);
}
.stat-strip .kpi {
  gap: 0;
}
.stat-strip .kpi .label {
  font-size: 0.6875rem;
  font-weight: 700;
  letter-spacing: 0.06em;
  text-transform: uppercase;
}
.stat-strip .kpi .value {
  font-size: var(--fs-xl);
  font-weight: 700;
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
@media (max-width: 1280px) {
  .hero,
  .stat-strip {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}
@media (max-width: 700px) {
  .charts {
    grid-template-columns: minmax(0, 1fr);
  }
}
@media (max-width: 560px) {
  .hero,
  .stat-strip {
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
