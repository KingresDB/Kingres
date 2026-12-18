<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Each shard group with its primary and standbys: state, sync state and lag of every member, whether a commit now
// needs a standby, and the lease of the group (0.7.0). With chained placement a server runs the primary of one group
// and a standby of a neighbouring group. An administrator changes the replica count here; the manager leader then
// adds or removes standbys in a task.
import { computed, nextTick, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import SafeName from '@/components/SafeName.vue'
import TableWrap from '@/components/TableWrap.vue'
import PageHeader from '@/components/PageHeader.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import RemedyLink from '@/components/RemedyLink.vue'
import { addServerRemedy } from '@/lib/remedies/cluster'
import GroupLeaseInfo from '@/components/GroupLeaseInfo.vue'
import ReplicaCountDialog from '@/components/ReplicaCountDialog.vue'
import { draftKeys } from '@/lib/dialog-drafts'
import { useResumeDialog } from '@/composables/useResumeDialog'
import FailoverHistory from '@/components/FailoverHistory.vue'
import FailoverProgress from '@/components/FailoverProgress.vue'
import FailoverReadiness from '@/components/FailoverReadiness.vue'
import FailoverReportDialog from '@/components/FailoverReportDialog.vue'
import FailoverDialog from '@/components/FailoverDialog.vue'
import RestorePrimariesDialog from '@/components/RestorePrimariesDialog.vue'
import TaskProgress from '@/components/TaskProgress.vue'
import {
  useAlerts,
  useClusterSettings,
  useFailoverStatus,
  useServers,
  useStandbyTask,
  useTopology,
} from '@/api/queries'
import { GROUP_HEALTH, INSTANCE_STATE, SYNC_STATE } from '@/lib/status'
import { KIND_LABEL, outcomeMeta } from '@/lib/failover'
import { groupLabel } from '@/lib/cluster'
import { commitRule, managedStandbyId } from '@/lib/standby'
import { formatAgo, formatBytes, formatLag } from '@/lib/format'
import { useSessionStore } from '@/stores/session'
import type { ShardGroup } from '@/api/types'

const session = useSessionStore()
const route = useRoute()
const topology = useTopology()
const groups = computed(() => topology.data.value?.groups ?? [])
const settings = useClusterSettings()
const servers = useServers()
const canAlerts = computed(() => session.can('listAlerts'))
const alerts = useAlerts('open', canAlerts)
const standbyTask = useStandbyTask()
const lastTask = computed(() => standbyTask.data.value?.items[0] ?? null)
const displaced = computed(() =>
  groups.value.filter((g) => g.primary && !g.primary.isOnPreferredServer),
)
// The last failover (contract 0.10.0): the summary of the newest finished run, with its report.
const failover = useFailoverStatus(() => session.can('getFailoverStatus'))
const lastFailover = computed(() => failover.data.value?.lastReport ?? null)
const reportId = ref<number | null>(null)
const restoring = ref(false)
// "Switch over..." on a group card: the planned switchover of that group (graceful failover of one group).
const switching = ref<number | null>(null)
const switchGroup = computed(() => groups.value.find((g) => g.id === switching.value) ?? null)
const switchServer = computed(() =>
  servers.data.value?.items.find((s) => s.id === switchGroup.value?.primary?.serverId),
)
function switchBlocked(g: ShardGroup): string {
  if (!g.primary) return 'This group has no primary to hand over from.'
  if (g.standbys.length === 0) return 'This group has no standby to hand over to.'
  if (!servers.data.value) return 'The servers are still being read.'
  return ''
}
const changingCount = ref(false)
// The way back from a step the replica-count dialog sent the person to (add a server) opens it again with the number typed.
useResumeDialog(
  () =>
    session.can('updateClusterSettings') && draftKeys.value.includes('replica-count')
      ? 'replica-count'
      : null,
  () => (changingCount.value = true),
)

const replicaCount = computed(() => settings.data.value?.defaultReplicaCount ?? null)
const serverCount = computed(() => servers.data.value?.items.length ?? 0)
/** Groups with fewer standbys than the replica count asks for. */
const underReplicated = computed(() =>
  replicaCount.value === null
    ? 0
    : groups.value.filter((g) => g.standbys.length < (replicaCount.value as number)).length,
)

function membersOf(g: (typeof groups.value)[number]) {
  return [...(g.primary ? [g.primary] : []), ...g.standbys]
}
const rule = (g: (typeof groups.value)[number]) =>
  commitRule(g, canAlerts.value ? (alerts.data.value?.items ?? null) : null)

// A link from an alert (`/replication#g-2`) lands on its group once the groups are drawn: once per arrival,
// so a refresh of the groups does not pull the page back while the person reads further down.
let scrolledFor = ''
watch(
  [() => route.fullPath, groups],
  async ([path]) => {
    const hash = route.hash
    if (!hash || groups.value.length === 0 || scrolledFor === path) return
    await nextTick()
    const el = document.getElementById(hash.slice(1))
    if (!el) return
    scrolledFor = path
    el.scrollIntoView?.({ block: 'start' })
    // the keyboard and the screen reader land there too, not only the eyes
    el.focus({ preventScroll: true })
  },
  { immediate: true },
)
</script>

<template>
  <PageHeader
    title="Replication"
    subtitle="Primary, standbys, leases and commit rule of every group."
  >
    <template #actions>
      <span class="muted" data-testid="displaced-count">
        {{
          displaced.length === 0
            ? 'Every group is on its preferred server.'
            : `${displaced.length} ${displaced.length === 1 ? 'group is' : 'groups are'} away from the preferred server.`
        }}
      </span>
      <GateButton
        op="restorePreferredPrimaries"
        :blocked-reason="
          displaced.length === 0 ? 'Every group is already on its preferred server.' : ''
        "
        @click="restoring = true"
      >
        Restore preferred primaries
      </GateButton>
    </template>
  </PageHeader>

  <div id="failover-top">
    <FailoverProgress />
    <section
      v-if="lastFailover"
      class="card stack"
      style="margin-bottom: var(--s-4)"
      aria-labelledby="lf-h"
      data-testid="last-failover"
    >
      <h2 id="lf-h">Last failover</h2>
      <p class="row">
        <StatusBadge :meta="outcomeMeta(lastFailover.outcome)" />
        <span>
          {{ KIND_LABEL[lastFailover.kind] ?? lastFailover.kind
          }}<template v-if="lastFailover.serverId">
            of server <SafeName :value="lastFailover.serverId" kind="text" :max="60" /></template
          >, {{ formatAgo(lastFailover.finishedAt ?? lastFailover.startedAt) }}.
        </span>
        <button
          type="button"
          class="btn btn-small"
          data-testid="last-failover-report"
          @click="reportId = lastFailover.id"
        >
          Open the report
        </button>
      </p>
    </section>
  </div>

  <FailoverHistory />

  <section class="card stack" style="margin-bottom: var(--s-4)" aria-labelledby="rc-h">
    <h2 id="rc-h">Standbys per shard group</h2>
    <div class="row">
      <span>
        Replica count:
        <strong class="num" data-testid="replica-count">
          <template v-if="replicaCount !== null">{{ replicaCount }}</template>
          <template v-else-if="settings.isPending.value">...</template>
          <template v-else>not available</template>
        </strong>
      </span>
      <GateButton
        op="updateClusterSettings"
        :disabled="replicaCount === null"
        @click="changingCount = true"
      >
        Change replica count
      </GateButton>
    </div>
    <ProblemNotice
      v-if="settings.error.value && replicaCount === null"
      :error="settings.error.value"
      @retry="settings.refetch()"
    />
    <p class="muted">
      Every shard group gets this many standbys, as far as the servers allow. The manager leader
      adds or removes standbys in the task "Add or remove standbys", one group at a time, and checks
      every ten seconds that they still match.
      <span v-if="underReplicated > 0" data-testid="under-replicated-note"
        >{{ underReplicated }} group(s) have fewer standbys than that now.</span
      >
    </p>
    <div v-if="lastTask" class="stack" data-testid="standby-task">
      <h3>{{ lastTask.state === 'running' ? 'Standby task running' : 'Last standby task' }}</h3>
      <TaskProgress :task="lastTask" />
    </div>
  </section>

  <QueryBoundary
    :loading="topology.isPending.value"
    :error="topology.error.value"
    :empty="groups.length === 0"
    empty-title="No shard groups"
    @retry="topology.refetch()"
  >
    <div class="stack-lg">
      <p
        v-if="displaced.length"
        class="notice tone-warn"
        role="status"
        data-testid="displaced-note"
      >
        <span aria-hidden="true">&#9650;</span>
        <span>
          {{ displaced.length }} group(s) run their primary away from the preferred server and
          double up the load on a neighbour. Restore the preferred primaries once the server is
          back.
        </span>
      </p>
      <section
        v-for="g in groups"
        :id="`g-${g.id}`"
        :key="g.id"
        tabindex="-1"
        class="card stack"
        :aria-labelledby="`g-${g.id}-h`"
        :data-testid="`group-${g.id}`"
      >
        <div class="row-between">
          <h2 :id="`g-${g.id}-h`">{{ groupLabel(g.id, g.isMapGroup) }}</h2>
          <span class="row">
            <span class="muted">Preferred primary: server {{ g.preferredPrimaryServerId }}</span>
            <StatusBadge :meta="GROUP_HEALTH[g.health]" />
            <GateButton
              op="failoverServer"
              small
              :blocked-reason="switchBlocked(g)"
              :aria-label="`Switch over ${groupLabel(g.id, g.isMapGroup)}`"
              :data-testid="`switch-${g.id}`"
              @click="switching = g.id"
              >Switch over...</GateButton
            >
          </span>
        </div>
        <div class="grid-2">
          <div class="stack" data-testid="commit-rule" :data-state="rule(g).state">
            <h3>Does a commit wait for a standby?</h3>
            <p class="row">
              <StatusBadge
                :meta="{ tone: rule(g).tone, icon: rule(g).icon, label: rule(g).label }"
              />
            </p>
            <p>{{ rule(g).text }}</p>
          </div>
          <div class="stack">
            <h3>Lease of the primary</h3>
            <GroupLeaseInfo :lease="g.lease" :standby-count="g.standbys.length" />
          </div>
        </div>
        <FailoverReadiness :readiness="g.failover" />
        <TableWrap>
          <table class="table table-cards">
            <caption class="sr-only">
              Members of
              {{
                groupLabel(g.id, g.isMapGroup)
              }}
            </caption>
            <thead>
              <tr>
                <th scope="col">Instance</th>
                <th scope="col">Server</th>
                <th scope="col">Role</th>
                <th scope="col">State</th>
                <th scope="col">Sync state</th>
                <th scope="col" class="num">Lag</th>
                <th scope="col" class="num">Timeline</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="m in membersOf(g)" :key="m.instanceId">
                <th scope="row" class="mono">
                  #{{ m.instanceId }}
                  <div
                    v-if="managedStandbyId(m) !== null"
                    class="muted"
                    data-testid="managed-standby"
                  >
                    standby {{ managedStandbyId(m) }}, managed by kingresd
                  </div>
                </th>
                <td data-label="Server">
                  Server {{ m.serverId }}
                  <span
                    v-if="m.role === 'primary' && !m.isOnPreferredServer"
                    class="badge tone-warn"
                    ><span aria-hidden="true">&#9650;</span> Not preferred</span
                  >
                </td>
                <td data-label="Role">{{ m.role }}</td>
                <td data-label="State"><StatusBadge :meta="INSTANCE_STATE[m.state]" /></td>
                <td data-label="Sync state">
                  <template v-if="m.syncState">
                    <StatusBadge :meta="SYNC_STATE[m.syncState]" />
                    <div class="muted">
                      {{
                        m.syncState === 'sync' || m.syncState === 'quorum'
                          ? 'A commit can wait for it'
                          : 'A commit does not wait for it'
                      }}
                    </div>
                  </template>
                  <span v-else class="muted">-</span>
                </td>
                <td class="num" data-label="Lag">
                  <template v-if="m.role === 'standby'">
                    <template v-if="m.lagSeconds === null && m.lagBytes === null"
                      ><span class="muted">not streaming</span></template
                    >
                    <template v-else>
                      {{ formatLag(m.lagSeconds, m.lagBytes)
                      }}<span v-if="m.lagBytes !== null" class="muted">
                        ({{ formatBytes(m.lagBytes) }})</span
                      >
                    </template>
                  </template>
                  <template v-else>-</template>
                </td>
                <td class="num" data-label="Timeline">{{ m.timeline }}</td>
              </tr>
              <tr v-if="!g.primary">
                <td colspan="7">
                  <StatusBadge :meta="{ tone: 'danger', icon: '✖', label: 'No primary' }" /> This
                  group has no primary and its buckets are unavailable.
                </td>
              </tr>
              <tr v-if="g.primary && g.standbys.length === 0">
                <td colspan="7" data-testid="no-standby">
                  <StatusBadge :meta="{ tone: 'neutral', icon: '○', label: 'No standby' }" /> This
                  group has no standby.
                  <template v-if="replicaCount === 0"
                    >The replica count is 0, so none is created, and a switchover has nothing to
                    hand over to.
                    <GateButton
                      op="updateClusterSettings"
                      small
                      data-testid="no-standby-count"
                      @click="changingCount = true"
                      >Change replica count</GateButton
                    ></template
                  >
                  <template v-else-if="serverCount < 2"
                    >The cluster has one server, and a standby needs a server of its own.
                    <RemedyLink :remedy="addServerRemedy"
                  /></template>
                  <template v-else
                    >The manager leader adds it in a task (see above); a switchover waits for
                    it.</template
                  >
                </td>
              </tr>
            </tbody>
          </table>
        </TableWrap>
        <details v-if="g.slots.length">
          <summary>Replication slots ({{ g.slots.length }})</summary>
          <ul>
            <li v-for="s in g.slots" :key="s.name">
              <code><SafeName :value="s.name" kind="text" :max="80" /></code>, {{ s.type }},
              {{ s.active ? 'active' : 'inactive' }}, retains
              {{ formatBytes(s.retainedWalBytes) }} of WAL
            </li>
          </ul>
        </details>
      </section>
    </div>
  </QueryBoundary>

  <RestorePrimariesDialog v-if="restoring" @close="restoring = false" />
  <FailoverDialog
    v-if="switchGroup && switchServer"
    :server="switchServer"
    :group="switchGroup"
    @close="switching = null"
  />
  <FailoverReportDialog v-if="reportId !== null" :report-id="reportId" @close="reportId = null" />
  <ReplicaCountDialog
    v-if="changingCount && replicaCount !== null"
    :current="replicaCount"
    :server-count="serverCount"
    @close="changingCount = false"
  />
</template>
