<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The restore of one table or one database from a backup (contract 0.49.0, design 15, 21): choose what, the point and the new name, read the plan (the backups of the chain,
// the WAL and the proof that it is all there, the disk and the time with their inputs, what is lost and what is not restored) and start from its digest. The object comes
// back under a new name: nothing that exists is ever overwritten. The restore of an instance (a group that lost every copy) goes to the end of its archive and is typed
// (the word, the group, the time that the plan gives as the end of what survives); it keeps the old data directories until they are removed. The restore of a cluster goes
// to a restore point, replaces every group and is typed (the word, the name of the cluster, the name of the restore point) with five acknowledgements: what was written after
// the point is lost, every group is stopped for the length of the estimate, the ledger chains go back, the sequences are issued again above what was handed out, the standbys
// are rebuilt.
import { computed, ref } from 'vue'
import { useMutation } from '@tanstack/vue-query'
import SafeName from '@/components/SafeName.vue'
import TableWrap from '@/components/TableWrap.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import GateButton from '@/components/GateButton.vue'
import FormField from '@/components/FormField.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import RemedyLink from '@/components/RemedyLink.vue'
import RoleNote from '@/components/RoleNote.vue'
import TaskActionDialog from '@/components/TaskActionDialog.vue'
import RestoreEnds from './RestoreEnds.vue'
import RestoreDrillDialog from './RestoreDrillDialog.vue'
import { endpoints } from '@/api/endpoints'
import { keys, useRestorePoints, useRestores, useTopology } from '@/api/queries'
import { groupTitle } from '@/lib/failover'
import type { components } from '@/api/schema'
import type { Task } from '@/api/types'
import { describeProblem } from '@/api/problem'
import { formatBytes, formatDateTime } from '@/lib/format'
import { useSessionStore } from '@/stores/session'

type Req = components['schemas']['BackupRestoreRequest']
type Plan = components['schemas']['RestorePlan']

const session = useSessionStore()
const drillId = ref<number | null>(null)
const points = useRestorePoints()
const restores = useRestores()
const form = ref({
  kind: 'table' as 'table' | 'database' | 'instance' | 'cluster',
  targetType: 'restorePoint' as 'restorePoint' | 'time' | 'latest',
  pointId: 0,
  time: '',
  groupId: '' as string,
  database: '',
  table: '',
  newName: '',
})
const starting = ref(false)
const plan = ref<Plan | null>(null)
// what the person types to confirm the restore of an instance
const typedGroup = ref('')
const typedTime = ref('')
const acknowledged = ref(false)
// what the person types and ticks to confirm the restore of the cluster
const typedCluster = ref('')
const typedUpgrade = ref('')
const typedPoint = ref('')
const acks = ref({
  dataLoss: false,
  downtime: false,
  ledger: false,
  sequences: false,
  standbys: false,
})
const endTransfers = ref(false)
const isInstance = computed(() => form.value.kind === 'instance')
const isCluster = computed(() => form.value.kind === 'cluster')
// The groups of the cluster: a table or a database is restored from the backups of one group, which a select names when there are several (an instance is typed, a group
// that lost every copy may not be in the topology any more).
const topology = useTopology()
const groupChoices = computed(() => topology.data.value?.groups ?? [])
const pickGroup = computed(() => !isInstance.value && groupChoices.value.length > 1)
// a live transfer of phase 24 refuses the restore unless the request ends it: the plan says so with this code
const transferRefusal = computed(
  () => plan.value?.refusals.some((r) => r.code === 'transfer_active') ?? false,
)
// what a finished restore did not make again, as its report says it
const leftOut = (r: { report?: Record<string, unknown> | null }): string[] =>
  (r.report?.report as { notRestored?: string[] } | undefined)?.notRestored ?? []
const blockingRefusals = computed(
  () => plan.value?.refusals.filter((r) => r.code !== 'transfer_active') ?? [],
)
const totalSeconds = computed(() =>
  (plan.value?.groups ?? []).reduce((n, g) => n + g.estimatedSeconds, 0),
)
const clusterReady = computed(
  () =>
    !isCluster.value ||
    (typedCluster.value === (session.session?.clusterName ?? '') &&
      typedPoint.value === (plan.value?.restorePoint ?? '') &&
      (!plan.value?.upgrade || typedUpgrade.value === plan.value.upgrade.name) &&
      Object.values(acks.value).every(Boolean) &&
      (!transferRefusal.value || endTransfers.value)),
)
const lastArchived = computed(() => plan.value?.groups[0]?.lastArchivedAt ?? '')
const instanceReady = computed(
  () =>
    !isInstance.value ||
    (typedGroup.value === String(plan.value?.request.groupId ?? '') &&
      typedTime.value === lastArchived.value &&
      acknowledged.value),
)

const usablePoints = computed(() => points.items.value.filter((p) => p.state === 'taken'))

function request(): Req {
  const f = form.value
  if (f.kind === 'cluster')
    return {
      kind: 'cluster',
      target: { type: 'restorePoint', restorePointId: f.pointId || usablePoints.value[0]?.id },
    }
  if (f.kind === 'instance')
    return { kind: 'instance', target: { type: 'latest' }, groupId: Number(f.groupId) }
  const target: Req['target'] =
    f.targetType === 'restorePoint'
      ? { type: 'restorePoint', restorePointId: f.pointId || usablePoints.value[0]?.id }
      : f.targetType === 'time'
        ? { type: 'time', time: f.time }
        : { type: 'latest' }
  const r: Req = { kind: f.kind, target, database: f.database, newName: f.newName }
  if (f.kind === 'table') r.table = f.table
  if (f.groupId !== '') r.groupId = Number(f.groupId)
  return r
}

/** The refusal of the plan, field by field: the server names a field as `newName` or as the pointer `/newName`. */
const fieldError = (name: string): string | undefined => {
  const errors = planning.error.value ? describeProblem(planning.error.value).fieldErrors : {}
  return errors[`/${name}`] ?? errors[name]
}
const planning = useMutation({
  mutationFn: () => endpoints.planRestore(request()),
  onSuccess: (p) => {
    plan.value = p
  },
  onError: () => {
    plan.value = null
  },
})
function changed(): void {
  plan.value = null
  planning.reset()
  typedGroup.value = typedTime.value = ''
  acknowledged.value = false
  typedCluster.value = typedPoint.value = typedUpgrade.value = ''
  acks.value = {
    dataLoss: false,
    downtime: false,
    ledger: false,
    sequences: false,
    standbys: false,
  }
  endTransfers.value = false
}
function startBody(): components['schemas']['BackupRestoreStartRequest'] {
  const p = plan.value!
  const body: components['schemas']['BackupRestoreStartRequest'] = {
    ...p.request,
    planDigest: p.digest,
  }
  if (p.kind === 'instance') {
    body.confirm = {
      word: 'restore',
      groupId: Number(typedGroup.value),
      lastArchivedTime: typedTime.value,
    }
    body.acknowledgeDataLoss = true
  }
  if (p.kind === 'cluster') {
    body.confirm = {
      word: 'restore',
      clusterName: typedCluster.value,
      restorePoint: typedPoint.value,
      ...(p.upgrade ? { upgrade: typedUpgrade.value } : {}),
    }
    body.acknowledgeDataLoss = acks.value.dataLoss
    body.acknowledgeDowntime = acks.value.downtime
    body.acknowledgeLedger = acks.value.ledger
    body.acknowledgeSequences = acks.value.sequences
    body.acknowledgeStandbys = acks.value.standbys
    if (endTransfers.value) body.endTransfers = true
  }
  return body
}
const stateWords: Record<string, string> = {
  rolledBack: 'rolled back',
}
const stateWord = (s: string): string => stateWords[s] ?? s
const endAction = ref<{ id: number; what: 'resume' | 'rollback' | 'cleanup' | 'takeover' } | null>(
  null,
)
const endTitle: Record<string, string> = {
  resume: 'Resume the restore',
  rollback: 'Roll the restore back',
  cleanup: 'Remove the old data directories',
  takeover: 'Take the restore over on this server',
}
function endStart(): Promise<Task> {
  const a = endAction.value!
  return a.what === 'resume'
    ? endpoints.resumeRestore(a.id)
    : a.what === 'rollback'
      ? endpoints.rollbackRestore(a.id)
      : a.what === 'takeover'
        ? endpoints.takeOverRestore(a.id)
        : endpoints.cleanupRestore(a.id)
}
const tone = (s: string): string =>
  s === 'completed'
    ? 'tone-ok'
    : s === 'failed' || s === 'canceled'
      ? 'tone-danger'
      : s === 'rolledBack'
        ? 'tone-warning'
        : 'tone-info'
/** A rate of the estimate, rounded: the planner sends the measured value as it is. */
const rate = (v: number): string => String(Math.round(v * 10) / 10)
const duration = (s: number): string =>
  s < 90
    ? `${s} seconds`
    : s < 5400
      ? `${Math.round(s / 60)} minutes`
      : `${(s / 3600).toFixed(1)} hours`
</script>

<template>
  <div class="stack" data-testid="backup-restore">
    <section class="card stack">
      <h2>Restore a table, a database, an instance or the cluster</h2>
      <p v-if="isCluster" class="muted" data-testid="restore-cluster-words">
        Use this when the cluster itself must go back to an earlier moment. Every group is stopped,
        restored from its backups and replayed to the restore point, the map group last, and the
        standbys are rebuilt. Everything written after the restore point is lost on every group, the
        clients are kept out for the whole time, and the old data directories are kept until you
        remove them. The point is a moment at which no distributed transaction was half done; the
        groups reach it one after the other, so the restored cluster is "no half-committed
        transaction", not "one instant".
      </p>
      <p v-else-if="isInstance" class="muted" data-testid="restore-instance-words">
        Use this when a group lost every copy of its data. The newest backup of the group and all
        its WAL are restored beside the old data directory, replayed to the end of the archive and
        promoted. What the group wrote after the last archived segment is lost, and a distributed
        transaction that touched this group and another may now be partly there. The old data
        directories are kept until you remove them. The map group is restored with the cluster, not
        alone.
      </p>
      <p v-else class="muted">
        The object is restored from a backup into a scratch instance, read from there and loaded
        into the live cluster under a new name. Nothing that exists is overwritten and nothing of
        the live cluster changes except the new object. You need the right to create it; the load
        runs as the role you are signed in as. A table that was a ledger table comes back as an
        ordinary table: not a ledger.
      </p>
      <form class="stack" novalidate data-testid="restore-form" @submit.prevent="planning.mutate()">
        <FormField v-slot="slot" label="What">
          <select
            v-bind="slot"
            v-model="form.kind"
            class="input"
            data-testid="restore-kind"
            @change="changed"
          >
            <option value="table">One table</option>
            <option value="database">One database</option>
            <option value="instance">A group that lost every copy (an instance)</option>
            <option value="cluster">The whole cluster, to a restore point</option>
          </select>
        </FormField>
        <FormField v-if="!isInstance && !isCluster" v-slot="slot" label="Back to">
          <select
            v-bind="slot"
            v-model="form.targetType"
            class="input"
            data-testid="restore-target"
            @change="changed"
          >
            <option value="restorePoint">A restore point</option>
            <option value="time">A time (a cluster with one group only)</option>
            <option value="latest">The end of the archive (a cluster with one group only)</option>
          </select>
        </FormField>
        <FormField
          v-if="isCluster || (!isInstance && form.targetType === 'restorePoint')"
          v-slot="slot"
          label="Restore point"
        >
          <select
            v-bind="slot"
            v-model.number="form.pointId"
            class="input"
            data-testid="restore-point"
            @change="changed"
          >
            <option :value="0">The newest</option>
            <option v-for="p in usablePoints" :key="p.id" :value="p.id">
              {{ p.name }} ({{ formatDateTime(p.takenAt) }})
            </option>
          </select>
        </FormField>
        <FormField
          v-else-if="!isInstance && !isCluster && form.targetType === 'time'"
          v-slot="slot"
          label="Time"
          :error="fieldError('time')"
        >
          <input
            v-bind="slot"
            v-model="form.time"
            class="input"
            placeholder="2026-12-01T10:30:00Z"
            data-testid="restore-time"
            @input="changed"
          />
        </FormField>
        <FormField
          v-if="!isInstance && !isCluster"
          v-slot="slot"
          label="Database"
          :error="fieldError('database')"
        >
          <input
            v-bind="slot"
            v-model="form.database"
            class="input"
            data-testid="restore-database"
            @input="changed"
          />
        </FormField>
        <FormField
          v-if="form.kind === 'table'"
          v-slot="slot"
          label="Table (schema.table)"
          :error="fieldError('table')"
        >
          <input
            v-bind="slot"
            v-model="form.table"
            class="input"
            placeholder="public.orders"
            data-testid="restore-table"
            @input="changed"
          />
        </FormField>
        <FormField
          v-if="!isInstance && !isCluster"
          v-slot="slot"
          :label="form.kind === 'table' ? 'New table (a name or schema.name)' : 'New database'"
          :error="fieldError('newName')"
        >
          <input
            v-bind="slot"
            v-model="form.newName"
            class="input"
            data-testid="restore-new-name"
            @input="changed"
          />
        </FormField>
        <FormField
          v-if="!isCluster"
          v-slot="slot"
          :label="
            isInstance ? 'Group that lost every copy' : 'Group (when the cluster has several)'
          "
          :error="fieldError('groupId')"
        >
          <select
            v-if="pickGroup"
            v-bind="slot"
            v-model="form.groupId"
            class="input"
            data-testid="restore-group"
            @change="changed"
          >
            <option value="">Choose a group</option>
            <option v-for="g in groupChoices" :key="g.id" :value="String(g.id)">
              {{ groupTitle(g.id, g.isMapGroup) }}
            </option>
          </select>
          <input
            v-else
            v-bind="slot"
            v-model="form.groupId"
            class="input"
            inputmode="numeric"
            data-testid="restore-group"
            @input="changed"
          />
          <p v-if="pickGroup" class="muted" data-testid="restore-group-hint">
            The restore reads the backups of the one group you choose. A distributed table keeps its
            rows in several groups, so read the plan to see what is brought back.
          </p>
        </FormField>
        <RemedyLink
          v-if="
            (isCluster || (!isInstance && form.targetType === 'restorePoint')) &&
            usablePoints.length === 0 &&
            points.query.isSuccess.value
          "
          :remedy="{
            label: 'Take a restore point',
            to: { name: 'backup', query: { tab: 'schedules' } },
            op: 'createRestorePoint',
          }"
          reason="There is no restore point yet, and a cluster is restored only to one."
          data-testid="restore-no-point"
        />
        <ProblemNotice v-if="planning.error.value" :error="planning.error.value" />
        <RoleNote
          v-if="isInstance || isCluster"
          op="resumeRestore"
          what="Starting the restore of an instance or of the cluster (the plan can be read without it)"
        />
        <div class="row">
          <GateButton
            op="planRestore"
            type="submit"
            variant="primary"
            :disabled="planning.isPending.value"
            data-testid="restore-plan"
            >Make the plan</GateButton
          >
        </div>
      </form>
    </section>

    <section v-if="plan" class="card stack" data-testid="restore-plan-view">
      <h2>The plan</h2>
      <p v-if="plan.restorePoint">
        Restore point <SafeName :value="plan.restorePoint" :max="80" />. {{ plan.loses.text }}.
      </p>
      <p v-else>{{ plan.loses.text }}.</p>
      <TableWrap>
        <table class="table">
          <caption class="sr-only">
            What the restore reads, by group
          </caption>
          <thead>
            <tr>
              <th scope="col">Group</th>
              <th scope="col">Backups</th>
              <th scope="col">WAL</th>
              <th scope="col">Download</th>
              <th scope="col">Estimate</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="g in plan.groups" :key="g.groupId">
              <td>{{ g.groupId }}</td>
              <td>
                <SafeName v-for="b in g.backups" :key="b" :value="b" :max="40" />
              </td>
              <td>
                {{ g.walRange.count }} segments, {{ g.walRange.first }} to {{ g.walRange.last }}
                <span v-if="g.archiveComplete" class="badge tone-ok">no gap</span>
              </td>
              <td>{{ formatBytes(g.bytes) }}</td>
              <td data-testid="restore-estimate">
                about {{ duration(g.estimatedSeconds) }} (replay
                {{ rate(g.estimateInputs.replayMegabytesPerSecond) }} MB/s<template
                  v-if="g.estimateInputs.downloadMeasured"
                  >, download {{ rate(g.estimateInputs.downloadMegabytesPerSecond) }} MB/s
                  measured</template
                ><template v-else>, download not measured</template>)
              </td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
      <p v-for="s in plan.servers" :key="s.serverId">
        On {{ s.serverId }} the scratch restore needs {{ formatBytes(s.diskNeededBytes) }} of
        disk<template v-if="s.diskFreeBytes >= 0"
          >; {{ formatBytes(s.diskFreeBytes) }} is free</template
        >.
      </p>
      <p v-if="isInstance && lastArchived" data-testid="restore-last-archived">
        The archive of the group ends at <strong>{{ lastArchived }}</strong>: everything the group
        wrote after that time is lost.
      </p>
      <template v-if="plan.kind === 'cluster'">
        <p data-testid="restore-cluster-total">
          All {{ plan.groups.length }} groups are stopped and the clients are kept out for about
          <strong>{{ duration(totalSeconds) }}</strong> (the groups are restored in turn; an
          estimate, not a promise).
        </p>
        <div v-if="plan.rewinds.ledgerChains.length" data-testid="restore-cluster-ledger">
          <strong>The ledger goes back:</strong>
          <ul>
            <li v-for="c in plan.rewinds.ledgerChains" :key="c">{{ c }}</li>
          </ul>
          <p class="muted">
            The publisher refuses to sign until an administrator accepts the restore on the host of
            the leader; the report names the file to write.
          </p>
        </div>
        <p v-if="plan.reissues.sequences" data-testid="restore-cluster-sequences">
          The sequences are set above what was handed out before the clients were put out, so a
          value is not handed out twice.
        </p>
      </template>
      <p v-for="r in blockingRefusals" :key="r.text" class="tone-danger notice" role="alert">
        {{ r.text }}
      </p>
      <p
        v-if="transferRefusal"
        class="tone-warning notice"
        role="alert"
        data-testid="restore-transfer"
      >
        A live transfer is active. The restore ends it first (you confirm that below), because the
        restored progress would be older than the position its source has already given up.
      </p>
      <div v-if="plan.notRestored?.length">
        <strong>Not restored:</strong>
        <ul>
          <li v-for="n in plan.notRestored" :key="n">{{ n }}</li>
        </ul>
      </div>
      <p v-for="n in plan.notes" :key="n" class="muted">{{ n }}</p>
      <div class="row">
        <GateButton
          :op="isInstance || isCluster ? 'resumeRestore' : 'startRestore'"
          variant="primary"
          :blocked-reason="blockingRefusals.length ? blockingRefusals[0]?.text : ''"
          data-testid="restore-start"
          @click="starting = true"
          >{{
            isCluster
              ? 'Restore the cluster'
              : isInstance
                ? 'Restore the group'
                : 'Restore under the new name'
          }}</GateButton
        >
      </div>
    </section>

    <QueryBoundary
      :loading="restores.query.isPending.value"
      :error="restores.query.error.value"
      :empty="restores.items.value.length === 0"
      empty-title="No restore yet"
      empty-hint="Choose what to restore above and make the plan."
      @retry="restores.query.refetch()"
    >
      <TableWrap>
        <table class="table" data-testid="restore-list">
          <caption class="sr-only">
            Restores, newest first
          </caption>
          <thead>
            <tr>
              <th scope="col">Kind</th>
              <th scope="col">State</th>
              <th scope="col">Requested by</th>
              <th scope="col">Finished</th>
              <th scope="col">Actions</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="r in restores.items.value" :key="r.id" :data-testid="`restore-${r.id}`">
              <td>{{ r.kind }}</td>
              <td>
                <span class="badge" :class="tone(r.state)">{{ stateWord(r.state) }}</span>
              </td>
              <td><SafeName :value="r.requestedBy" :max="40" /></td>
              <td>{{ r.finishedAt ?? '-' }}</td>
              <td>
                <RestoreEnds :restore="r" @act="(what) => (endAction = { id: r.id, what })" />
                <button
                  type="button"
                  class="btn"
                  :aria-label="`Drill report of restore ${r.id}`"
                  @click="drillId = r.id"
                >
                  Drill report
                </button>
                <details v-if="leftOut(r).length" :data-testid="`restore-left-${r.id}`">
                  <summary>Not restored ({{ leftOut(r).length }})</summary>
                  <ul>
                    <li v-for="n in leftOut(r)" :key="n">
                      <SafeName :value="n" kind="text" :max="1000" />
                    </li>
                  </ul>
                </details>
              </td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
      <button
        v-if="restores.query.hasNextPage.value"
        type="button"
        class="btn"
        data-testid="restore-more"
        :disabled="restores.query.isFetchingNextPage.value"
        @click="restores.query.fetchNextPage()"
      >
        Load more restores
      </button>
    </QueryBoundary>

    <RestoreDrillDialog v-if="drillId !== null" :restore-id="drillId" @close="drillId = null" />
    <TaskActionDialog
      v-if="endAction"
      :title="endTitle[endAction.what] ?? ''"
      :confirm-label="endTitle[endAction.what] ?? ''"
      :danger="endAction.what !== 'resume'"
      :start="endStart"
      :invalidate="[keys.backup]"
      @close="endAction = null"
    >
      <p v-if="endAction.what === 'rollback'">
        The restored instance is stopped, the old data directory comes back and the old instances
        start as they were. This is valid only while the restored instance was not promoted.
      </p>
      <p v-else-if="endAction.what === 'cleanup'">
        The old data directories that the restore kept beside the new ones are removed on every
        server. This cannot be undone.
      </p>
      <p v-else-if="endAction.what === 'takeover'">
        Use this only when the server that runs this restore is lost for good. This server reads its
        copy of the journal of the restore, checks that no server that answers holds a newer one,
        becomes the one that runs it and goes on from the journal. It is refused (restore in
        progress) when another server holds a newer journal.
      </p>
      <p v-else>The restore goes on from the step that failed. Every step can be repeated.</p>
    </TaskActionDialog>

    <TaskActionDialog
      v-if="starting && plan"
      :title="
        isCluster
          ? 'Restore the cluster'
          : isInstance
            ? 'Restore a group that lost every copy'
            : 'Restore under a new name'
      "
      confirm-label="Start the restore"
      wide
      :danger="isInstance || isCluster"
      :type-to-confirm="isInstance || isCluster ? 'restore' : undefined"
      :confirm-disabled="!instanceReady || !clusterReady"
      :start="() => endpoints.startRestore(startBody())"
      :invalidate="[keys.backup]"
      @close="starting = false"
    >
      <template v-if="isCluster">
        <p>
          Every group is stopped and its instances are not started again until the restore ends; the
          clients cannot connect, and the standbys are rebuilt from the restored primaries. The old
          data directories are kept beside the new ones. Type the name of the cluster and the name
          of the restore point, and confirm each of the five things that follow.
        </p>
        <FormField v-slot="slot" label="Name of the cluster">
          <input
            v-bind="slot"
            v-model="typedCluster"
            class="input"
            data-testid="restore-type-cluster"
          />
        </FormField>
        <FormField v-slot="slot" label="Name of the restore point (as in the plan)">
          <input
            v-bind="slot"
            v-model="typedPoint"
            class="input mono"
            data-testid="restore-type-point"
          />
        </FormField>
        <template v-if="plan?.upgrade">
          <p class="tone-warning notice" data-testid="restore-upgrade-notice">
            <span aria-hidden="true">&#9650;</span> An upgrade of the cluster is unfinished (state
            {{ plan.upgrade.state }}{{ plan.upgrade.target ? `, to ${plan.upgrade.target}` : '' }}).
            This restore ends it: the state of the cluster is none afterwards, and the servers that
            already run the newer version migrate the restored data when they start.
          </p>
          <FormField v-slot="slot" label="Id of the unfinished upgrade (as in the plan)">
            <input
              v-bind="slot"
              v-model="typedUpgrade"
              class="input mono"
              data-testid="restore-type-upgrade"
            />
          </FormField>
        </template>
        <fieldset class="stack" data-testid="restore-cluster-acks">
          <legend>I confirm that</legend>
          <label class="row">
            <input v-model="acks.dataLoss" type="checkbox" />
            everything written after the restore point is lost, on every group.
          </label>
          <label class="row">
            <input v-model="acks.downtime" type="checkbox" />
            every group is stopped for about {{ duration(totalSeconds) }} and no client can connect.
          </label>
          <label class="row">
            <input v-model="acks.ledger" type="checkbox" />
            the ledger chains go back and the publisher stays silent until an administrator accepts
            the restore.
          </label>
          <label class="row">
            <input v-model="acks.sequences" type="checkbox" />
            the sequences are raised above what was handed out, and a value after the point that was
            printed somewhere else is not handed out again.
          </label>
          <label class="row">
            <input v-model="acks.standbys" type="checkbox" />
            the standbys are rebuilt and are not there until they have been.
          </label>
        </fieldset>
        <label v-if="transferRefusal" class="row">
          <input v-model="endTransfers" type="checkbox" data-testid="restore-end-transfers" />
          End every live transfer that is active before anything is replaced.
        </label>
      </template>
      <template v-else-if="isInstance">
        <p>
          The group is stopped and its instances are not started again until the restore ends. The
          old data directory is kept beside the new one. Type the group number and the time that the
          plan gives as the end of what survives, and confirm that the rest is lost.
        </p>
        <FormField v-slot="slot" label="Group number">
          <input
            v-bind="slot"
            v-model="typedGroup"
            class="input"
            data-testid="restore-type-group"
          />
        </FormField>
        <FormField v-slot="slot" label="End of what survives (as in the plan)">
          <input v-bind="slot" v-model="typedTime" class="input" data-testid="restore-type-time" />
        </FormField>
        <label class="row">
          <input v-model="acknowledged" type="checkbox" data-testid="restore-acknowledge" />
          What the group wrote after the last archived segment is lost, and a distributed
          transaction that touched this group and another may now be partly there.
        </label>
      </template>
      <p>
        The restore starts from the plan above and from nothing else: if a backup, a restore point
        or the topology changed in the meantime the server refuses it and you make the plan again.
        The scratch place is removed in every case.
      </p>
    </TaskActionDialog>
  </div>
</template>
