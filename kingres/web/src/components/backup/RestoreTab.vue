<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The restore of one table or one database from a backup (contract 0.42.0, design 15, 21): choose what, the point and the new name, read the plan (the backups of the chain,
// the WAL and the proof that it is all there, the disk and the time with their inputs, what is lost and what is not restored) and start from its digest. The object comes
// back under a new name: nothing that exists is ever overwritten. The restore of an instance (a group that lost every copy) goes to the end of its archive and is typed
// (the word, the group, the time that the plan gives as the end of what survives); it keeps the old data directories until they are removed. The restore of a cluster is
// not part of this build, so the assistant does not offer it.
import { computed, ref } from 'vue'
import { useMutation } from '@tanstack/vue-query'
import SafeName from '@/components/SafeName.vue'
import TableWrap from '@/components/TableWrap.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import GateButton from '@/components/GateButton.vue'
import FormField from '@/components/FormField.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import TaskActionDialog from '@/components/TaskActionDialog.vue'
import { endpoints } from '@/api/endpoints'
import { keys, useRestorePoints, useRestores } from '@/api/queries'
import type { components } from '@/api/schema'
import type { Task } from '@/api/types'
import { formatBytes } from '@/lib/format'

type Req = components['schemas']['BackupRestoreRequest']
type Plan = components['schemas']['RestorePlan']

const points = useRestorePoints()
const restores = useRestores()
const form = ref({
  kind: 'table' as 'table' | 'database' | 'instance',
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
const isInstance = computed(() => form.value.kind === 'instance')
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
  return body
}
const stateWords: Record<string, string> = {
  rolledBack: 'rolled back',
}
const stateWord = (s: string): string => stateWords[s] ?? s
const endAction = ref<{ id: number; what: 'resume' | 'rollback' | 'cleanup' } | null>(null)
const endTitle: Record<string, string> = {
  resume: 'Resume the restore',
  rollback: 'Roll the restore back',
  cleanup: 'Remove the old data directories',
}
function endStart(): Promise<Task> {
  const a = endAction.value!
  return a.what === 'resume'
    ? endpoints.resumeRestore(a.id)
    : a.what === 'rollback'
      ? endpoints.rollbackRestore(a.id)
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
      <h2>Restore a table, a database or an instance</h2>
      <p v-if="isInstance" class="muted" data-testid="restore-instance-words">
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
          </select>
        </FormField>
        <FormField v-if="!isInstance" v-slot="slot" label="Back to">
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
          v-if="!isInstance && form.targetType === 'restorePoint'"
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
              {{ p.name }} ({{ p.takenAt }})
            </option>
          </select>
        </FormField>
        <FormField v-else-if="!isInstance && form.targetType === 'time'" v-slot="slot" label="Time">
          <input
            v-bind="slot"
            v-model="form.time"
            class="input"
            placeholder="2026-12-01T10:30:00Z"
            data-testid="restore-time"
            @input="changed"
          />
        </FormField>
        <FormField v-if="!isInstance" v-slot="slot" label="Database">
          <input
            v-bind="slot"
            v-model="form.database"
            class="input"
            data-testid="restore-database"
            @input="changed"
          />
        </FormField>
        <FormField v-if="form.kind === 'table'" v-slot="slot" label="Table (schema.table)">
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
          v-if="!isInstance"
          v-slot="slot"
          :label="form.kind === 'table' ? 'New table (a name or schema.name)' : 'New database'"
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
          v-slot="slot"
          :label="
            isInstance ? 'Group that lost every copy' : 'Group (when the cluster has several)'
          "
        >
          <input
            v-bind="slot"
            v-model="form.groupId"
            class="input"
            inputmode="numeric"
            data-testid="restore-group"
            @input="changed"
          />
        </FormField>
        <ProblemNotice v-if="planning.error.value" :error="planning.error.value" />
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
                {{ g.estimateInputs.replayMegabytesPerSecond }} MB/s<template
                  v-if="g.estimateInputs.downloadMeasured"
                  >, download {{ g.estimateInputs.downloadMegabytesPerSecond }} MB/s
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
      <p v-for="r in plan.refusals" :key="r.text" class="tone-danger notice" role="alert">
        {{ r.text }}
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
          op="startRestore"
          variant="primary"
          :blocked-reason="plan.refusals.length ? plan.refusals[0]?.text : ''"
          data-testid="restore-start"
          @click="starting = true"
          >{{ isInstance ? 'Restore the group' : 'Restore under the new name' }}</GateButton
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
                <template v-if="r.kind === 'instance'">
                  <GateButton
                    v-if="r.state === 'running'"
                    op="resumeRestore"
                    :data-testid="`restore-resume-${r.id}`"
                    @click="endAction = { id: r.id, what: 'resume' }"
                    >Resume</GateButton
                  >
                  <GateButton
                    v-if="r.state === 'running'"
                    op="rollbackRestore"
                    :data-testid="`restore-rollback-${r.id}`"
                    @click="endAction = { id: r.id, what: 'rollback' }"
                    >Roll back</GateButton
                  >
                  <GateButton
                    v-if="r.state === 'completed'"
                    op="cleanupRestore"
                    :data-testid="`restore-cleanup-${r.id}`"
                    @click="endAction = { id: r.id, what: 'cleanup' }"
                    >Remove the old data directories</GateButton
                  >
                </template>
              </td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
    </QueryBoundary>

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
      <p v-else>The restore goes on from the step that failed. Every step can be repeated.</p>
    </TaskActionDialog>

    <TaskActionDialog
      v-if="starting && plan"
      :title="isInstance ? 'Restore a group that lost every copy' : 'Restore under a new name'"
      confirm-label="Start the restore"
      wide
      :danger="isInstance"
      :type-to-confirm="isInstance ? 'restore' : undefined"
      :confirm-disabled="!instanceReady"
      :start="() => endpoints.startRestore(startBody())"
      :invalidate="[keys.backup]"
      @close="starting = false"
    >
      <template v-if="isInstance">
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
