<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The Snapshots tab of a database (phase 23, contract 0.50.0, design section 20): the snapshots of the database with their age, expiry and size, the space meter
// against the two limits, "Take a snapshot" (the same plan and the same confirmation of the closure as a clone), a change of the label, the note and the expiry (empty
// by default: nothing expires unless an administrator gives a date) and the delete. A snapshot is kept on the same servers: it is not a backup, and the tab says so.
// Going back to a snapshot (design 13): the plan shows the three methods side by side, none is preselected, and the typed name of the database confirms it.
import { computed, ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import { RouterLink } from 'vue-router'
import TableWrap from '../TableWrap.vue'
import ProblemNotice from '../ProblemNotice.vue'
import SafeName from '../SafeName.vue'
import GateButton from '../GateButton.vue'
import FormField from '../FormField.vue'
import QueryBoundary from '../QueryBoundary.vue'
import ConfirmDialog from '../ConfirmDialog.vue'
import SnapshotDetailDialog from './SnapshotDetailDialog.vue'
import { endpoints } from '@/api/endpoints'
import { keys, useCloneSnapshotSettings, useDatabaseSnapshots } from '@/api/queries'
import { useTaskAction } from '@/composables/useTask'
import { formatAgo, formatBytes, formatDateTime, formatNumber } from '@/lib/format'
import type { ClonePlan, DatabaseSnapshot, GoBackMethodPlan } from '@/api/types'

const props = defineProps<{ name: string }>()

const qc = useQueryClient()
const settings = useCloneSnapshotSettings()
const enabled = computed(() => settings.data.value?.databaseSnapshots.enabled === true)
const list = useDatabaseSnapshots(() => props.name)
function retry(): void {
  void settings.refetch()
  void list.refetch()
}
const items = computed(() => list.data.value?.items ?? [])
const limits = computed(() => list.data.value?.limits)
const refresh = (): Promise<void> =>
  qc.invalidateQueries({ queryKey: keys.databaseSnapshots(props.name) })

// The plan of the snapshot: a GET with a side effect, so it is asked for with a button.
const plan = useMutation({
  mutationFn: () => endpoints.getDatabaseClonePlan(props.name, { for: 'snapshot' }),
})
const result = computed<ClonePlan | null>(() => plan.data.value ?? null)
const refused = computed(() => (result.value?.refusals.length ?? 0) > 0)
const minutes = (s: number): string =>
  s < 90 ? `${formatNumber(s)} seconds` : `${formatNumber(Math.ceil(s / 60))} minutes`

const label = ref('')
const note = ref('')
const days = ref('')
const acknowledged = ref(false)
const create = useMutation({
  mutationFn: () =>
    endpoints.createDatabaseSnapshot(props.name, {
      label: label.value,
      note: note.value,
      ...(days.value !== '' ? { expireAfterDays: Number(days.value) } : {}),
      acknowledgeClosure: acknowledged.value,
      expectedClosedSecondsMax: Math.ceil(result.value?.closure.estimatedSeconds ?? 0),
    }),
  onSuccess: refresh,
})

// A change of one snapshot: its label, note and expiry.
const editing = ref<DatabaseSnapshot | null>(null)
const editLabel = ref('')
const editNote = ref('')
const editExpires = ref('')
function startEdit(s: DatabaseSnapshot): void {
  editing.value = s
  editLabel.value = s.label
  editNote.value = s.note
  editExpires.value = s.expiresAt ? s.expiresAt.slice(0, 10) : ''
}
const update = useMutation({
  mutationFn: () => {
    const s = editing.value!
    return endpoints.updateDatabaseSnapshot(props.name, s.id, {
      label: editLabel.value,
      note: editNote.value,
      expiresAt:
        editExpires.value === '' ? null : new Date(`${editExpires.value}T00:00:00Z`).toISOString(),
    })
  },
  onSuccess: async () => {
    editing.value = null
    await refresh()
  },
})

// The detail of one snapshot (read-only, with the extensions at the closure).
const detail = ref<number | null>(null)

const removing = ref<DatabaseSnapshot | null>(null)
const remove = useMutation({
  mutationFn: (s: DatabaseSnapshot) =>
    endpoints.deleteDatabaseSnapshot(props.name, s.id, s.label || String(s.id)),
  onSuccess: async () => {
    removing.value = null
    await refresh()
  },
})
const stateText = (s: string): string =>
  ({
    creating: 'Being made',
    ready: 'Ready',
    failed: 'Failed',
    deleting: 'Being deleted',
    incomplete: 'Incomplete',
  })[s] ?? s

// Going back to a snapshot: the plan (the checks, what is lost, the three methods), the method chosen at every going back (none is preselected), and the typed name.
const goingBack = ref<DatabaseSnapshot | null>(null)
const method = ref<GoBackMethodPlan['method'] | ''>('')
const typedName = ref('')
const goPlan = useMutation({
  mutationFn: (s: DatabaseSnapshot) => endpoints.getDatabaseSnapshotGoBackPlan(props.name, s.id),
})
function startGoBack(s: DatabaseSnapshot): void {
  goingBack.value = s
  method.value = ''
  typedName.value = ''
  goRun.reset()
  goPlan.mutate(s)
}
const failedChecks = computed(() => goPlan.data.value?.checks.filter((c) => !c.ok) ?? [])
const chosen = computed(() => goPlan.data.value?.methods.find((m) => m.method === method.value))
const canGoBack = computed(
  () =>
    chosen.value?.available === true &&
    failedChecks.value.length === 0 &&
    typedName.value === props.name,
)
const goRun = useMutation({
  mutationFn: () =>
    endpoints.revertDatabaseToSnapshot(props.name, goingBack.value!.id, {
      method: method.value as GoBackMethodPlan['method'],
      confirm: typedName.value,
    }),
  onSuccess: refresh,
})
const methodTitle = (m: string): string =>
  ({
    swap: 'Swap names, keep the old state',
    copy: 'Copy the snapshot into place (the database is closed for the copy)',
    copyOpen: 'Copy while the database is open, then a short closure',
  })[m] ?? m

// A clone from a snapshot (design 12.5): a new database made from the snapshot. Nothing is closed and the live database is not touched, so there is no plan to ask for and no
// confirmation of a closure; the part of clone must be on.
const cloning = ref<DatabaseSnapshot | null>(null)
const cloneName = ref('')
const cloneMode = ref<'data' | 'structure'>('data')
const cloneEnabled = computed(() => settings.data.value?.clone.enabled === true)
// The clone is a task: it is followed, and the databases are read again when it ends.
const cloneRun = useTaskAction(
  () =>
    endpoints.cloneDatabaseFromSnapshot(props.name, cloning.value!.id, {
      name: cloneName.value,
      mode: cloneMode.value,
    }),
  {
    invalidate: () => [keys.databases, keys.database(props.name)],
    label: () => `Clone of ${props.name} from a snapshot`,
  },
)
function startClone(s: DatabaseSnapshot): void {
  cloning.value = s
  cloneName.value = ''
  cloneMode.value = 'data'
  cloneRun.reset()
}

const spacePercent = computed(() =>
  limits.value && limits.value.maxPerDatabase > 0
    ? Math.round((limits.value.count / limits.value.maxPerDatabase) * 100)
    : 0,
)
</script>

<template>
  <section class="stack" aria-labelledby="snapshots-h" data-testid="snapshots-tab">
    <h2 id="snapshots-h">Snapshots</h2>
    <p class="notice tone-warn" role="note" data-testid="snapshots-not-backup">
      A snapshot is kept on the same servers as the database. It is not a backup: a lost disk takes
      it too. It costs up to the size of the database on every server and every standby, and it
      stays there until someone deletes it.
    </p>
    <QueryBoundary
      :loading="settings.isPending.value || list.isPending.value"
      :error="settings.error.value ?? list.error.value"
      @retry="retry"
    >
      <p v-if="!enabled" class="notice tone-info" role="status" data-testid="snapshots-off">
        <span aria-hidden="true">&#9432;</span>
        Snapshots are turned off. Switch them on in
        <RouterLink :to="{ name: 'settings' }">Settings, Clone and snapshots</RouterLink>; nothing
        is asked of the servers until then. The snapshots that exist can still be listed, changed
        and deleted.
      </p>
      <p v-if="limits" class="muted" data-testid="snapshots-meter">
        {{ limits.count }} of {{ limits.maxPerDatabase }} snapshots ({{ spacePercent }} percent),
        {{ formatBytes(limits.totalBytes) }} on each server. The snapshots of all databases may hold
        {{ limits.maxBytesPercent }} percent of the disk of the fullest server.
      </p>
      <p v-if="items.length === 0" class="muted" data-testid="snapshots-empty">No snapshots yet.</p>
      <TableWrap v-else>
        <table class="table" data-testid="snapshots-table">
          <caption class="sr-only">
            Snapshots of the database
          </caption>
          <thead>
            <tr>
              <th scope="col">Snapshot</th>
              <th scope="col">Kind</th>
              <th scope="col">State</th>
              <th scope="col">Taken</th>
              <th scope="col">Expires</th>
              <th scope="col">Size</th>
              <th scope="col">Actions</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="s in items" :key="s.id" :data-testid="`snapshot-${s.id}`">
              <th scope="row">
                #{{ s.id }} <SafeName :value="s.label || '(no label)'" kind="text" :max="80" />
              </th>
              <td>
                {{ s.kind === 'beforeGoBack' ? 'Kept before a going back' : 'Manual' }}
                <span
                  v-if="s.kind === 'beforeGoBack'"
                  class="muted"
                  :data-testid="`snapshot-kept-${s.id}`"
                  >kept since {{ formatDateTime(s.takenAt) }}, {{ formatBytes(s.totalBytes) }} on
                  every server, until it is deleted</span
                >
              </td>
              <td>{{ stateText(s.state) }}</td>
              <td :title="formatDateTime(s.takenAt)">{{ formatAgo(s.takenAt) }}</td>
              <td>{{ s.expiresAt ? formatDateTime(s.expiresAt) : 'Never' }}</td>
              <td class="num">{{ formatBytes(s.totalBytes) }}</td>
              <td class="row">
                <GateButton
                  op="getDatabaseSnapshot"
                  small
                  :aria-label="`Details of snapshot ${s.id}`"
                  :data-testid="`snapshot-detail-${s.id}`"
                  @click="detail = s.id"
                  >Details</GateButton
                >
                <GateButton
                  v-if="s.state === 'ready'"
                  op="revertDatabaseToSnapshot"
                  small
                  :data-testid="`snapshot-goback-${s.id}`"
                  @click="startGoBack(s)"
                  >Go back to this</GateButton
                >
                <GateButton
                  v-if="s.state === 'ready'"
                  op="cloneDatabaseFromSnapshot"
                  small
                  :data-testid="`snapshot-clone-${s.id}`"
                  @click="startClone(s)"
                  >Clone from this</GateButton
                >
                <GateButton
                  op="updateDatabaseSnapshot"
                  small
                  :data-testid="`snapshot-edit-${s.id}`"
                  @click="startEdit(s)"
                  >Change</GateButton
                >
                <GateButton
                  op="deleteDatabaseSnapshot"
                  small
                  variant="danger"
                  :data-testid="`snapshot-delete-${s.id}`"
                  @click="removing = s"
                  >Delete</GateButton
                >
              </td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
      <SnapshotDetailDialog
        v-if="detail !== null"
        :database="name"
        :snapshot-id="detail"
        @close="detail = null"
      />
      <section v-if="goingBack" class="stack" data-testid="goback" aria-labelledby="goback-h">
        <h3 id="goback-h">Go back to snapshot #{{ goingBack.id }}</h3>
        <p v-if="goPlan.isPending.value" class="muted" role="status">Asking the servers</p>
        <ProblemNotice v-if="goPlan.error.value" :error="goPlan.error.value" />
        <template v-if="goPlan.data.value">
          <ul v-if="failedChecks.length" class="stack" data-testid="goback-refusals">
            <li v-for="c in failedChecks" :key="c.code" class="notice tone-danger">
              <strong>{{ c.code }}</strong>:
              <SafeName :value="c.detail" kind="text" :max="400" multiline />
            </li>
          </ul>
          <fieldset class="stack" data-testid="goback-methods">
            <legend>How should the snapshot become the database? Choose one.</legend>
            <label
              v-for="m in goPlan.data.value.methods"
              :key="m.method"
              class="stack"
              :data-testid="`goback-method-${m.method}`"
            >
              <span class="row">
                <input
                  v-model="method"
                  type="radio"
                  name="goback-method"
                  :value="m.method"
                  :disabled="!m.available"
                />
                <strong>{{ methodTitle(m.method) }}</strong>
              </span>
              <span class="muted">
                Extra disk on every server: {{ formatBytes(m.extraBytesPerServer) }}; snapshots
                added: {{ m.extraSnapshots }}; closed for about
                {{ minutes(m.estimatedClosedSeconds) }}; the snapshot is {{ m.snapshotAfter }}
                afterwards.
              </span>
              <span
                v-for="r in m.refusals"
                :key="r.code"
                class="notice tone-danger"
                :data-testid="`goback-refusal-${m.method}-${r.code}`"
              >
                <strong>{{ r.code }}</strong>:
                <SafeName :value="r.detail" kind="text" :max="400" multiline />
              </span>
            </label>
          </fieldset>
          <div v-if="chosen" class="stack" data-testid="goback-confirm">
            <p class="notice tone-warn" role="note" data-testid="goback-text">{{ chosen.text }}</p>
            <ul class="stack" data-testid="goback-lost">
              <li v-for="(l, i) in goPlan.data.value.lost" :key="i">{{ l }}</li>
            </ul>
            <p class="muted">
              The state before is kept as the snapshot "{{ goPlan.data.value.keptAs.label }}". It
              does not expire by itself; it stays on every server until you delete it.
            </p>
            <FormField v-slot="slot" label="Type the name of the database to confirm">
              <input
                v-bind="slot"
                v-model="typedName"
                class="input"
                autocomplete="off"
                data-testid="goback-name"
              />
            </FormField>
            <div class="row">
              <GateButton
                op="revertDatabaseToSnapshot"
                variant="danger"
                :disabled="!canGoBack || goRun.isPending.value"
                data-testid="goback-start"
                @click="goRun.mutate()"
                >Go back</GateButton
              >
              <button type="button" class="btn" @click="goingBack = null">Cancel</button>
            </div>
            <ProblemNotice v-if="goRun.error.value" :error="goRun.error.value" />
            <p
              v-else-if="goRun.data.value"
              class="notice tone-ok"
              role="status"
              data-testid="goback-started"
            >
              Going back is running as a task.
            </p>
          </div>
        </template>
      </section>
      <section v-if="cloning" class="stack" data-testid="snapshot-clone" aria-labelledby="sclone-h">
        <h3 id="sclone-h">Clone from snapshot #{{ cloning.id }}</h3>
        <p v-if="!cloneEnabled" class="notice tone-info" role="status" data-testid="sclone-off">
          Clone is turned off. Switch it on in
          <RouterLink :to="{ name: 'settings' }">Settings, Clone and snapshots</RouterLink>.
        </p>
        <form v-else class="stack" novalidate @submit.prevent="cloneRun.run()">
          <p class="muted">
            The new database is the database as it was when the snapshot was taken. Nothing is
            closed and <SafeName :value="name" kind="name" /> is not touched. The cluster must be as
            it was at the snapshot.
          </p>
          <FormField v-slot="slot" label="Name of the new database">
            <input
              v-bind="slot"
              v-model="cloneName"
              class="input"
              autocomplete="off"
              data-testid="sclone-name"
            />
          </FormField>
          <FormField v-slot="slot" label="What the clone has">
            <select v-bind="slot" v-model="cloneMode" class="input" data-testid="sclone-mode">
              <option value="data">Structure and data</option>
              <option value="structure">Structure only</option>
            </select>
          </FormField>
          <div class="row">
            <GateButton
              op="cloneDatabaseFromSnapshot"
              type="submit"
              variant="primary"
              :disabled="cloneRun.isBusy.value || !cloneName"
              data-testid="sclone-start"
              >Clone from the snapshot</GateButton
            >
            <button type="button" class="btn" @click="cloning = null">Cancel</button>
          </div>
          <ProblemNotice v-if="cloneRun.error.value" :error="cloneRun.error.value" />
          <p
            v-else-if="cloneRun.task.value"
            class="notice tone-ok"
            role="status"
            data-testid="sclone-started"
          >
            Task {{ cloneRun.task.value.id }}
            {{ cloneRun.task.value.state === 'done' ? 'cloned' : 'clones' }} the database from the
            snapshot.
          </p>
        </form>
      </section>
      <form
        v-if="editing"
        class="stack"
        novalidate
        data-testid="snapshot-edit-form"
        @submit.prevent="update.mutate()"
      >
        <h3>Change snapshot #{{ editing.id }}</h3>
        <FormField v-slot="slot" label="Label">
          <input
            v-bind="slot"
            v-model="editLabel"
            class="input"
            maxlength="80"
            data-testid="edit-label"
          />
        </FormField>
        <FormField v-slot="slot" label="Note">
          <input v-bind="slot" v-model="editNote" class="input" maxlength="500" />
        </FormField>
        <FormField
          v-slot="slot"
          label="Delete on (UTC date)"
          hint="Empty keeps the snapshot until it is deleted by hand."
        >
          <input
            v-bind="slot"
            v-model="editExpires"
            type="date"
            class="input"
            data-testid="edit-expires"
          />
        </FormField>
        <div class="row">
          <GateButton
            op="updateDatabaseSnapshot"
            type="submit"
            variant="primary"
            :disabled="update.isPending.value"
            data-testid="edit-save"
            >Save</GateButton
          >
          <button type="button" class="btn" @click="editing = null">Cancel</button>
        </div>
        <ProblemNotice v-if="update.error.value" :error="update.error.value" />
      </form>
      <ConfirmDialog
        v-if="removing"
        title="Delete this snapshot?"
        confirm-label="Delete the snapshot"
        danger
        :type-to-confirm="removing.label || String(removing.id)"
        :busy="remove.isPending.value"
        @cancel="removing = null"
        @confirm="remove.mutate(removing!)"
      >
        <p>
          The snapshot is dropped on every server and every standby, and its record is removed. This
          cannot be undone. A snapshot that is being gone back to or cloned from cannot be deleted
          until that task ends.
        </p>
        <ProblemNotice v-if="remove.error.value" :error="remove.error.value" />
      </ConfirmDialog>

      <div v-if="enabled" class="stack" data-testid="snapshot-take">
        <h3>Take a snapshot</h3>
        <p class="muted">
          The database is closed to every connection while its files are copied. The plan shows how
          long. Asking for it makes each server write and remove a few files below its data
          directory, so it can be asked for once in ten seconds.
        </p>
        <div>
          <GateButton
            op="getDatabaseClonePlan"
            variant="primary"
            :disabled="plan.isPending.value"
            data-testid="snapshot-plan-button"
            @click="plan.mutate()"
          >
            {{ plan.isPending.value ? 'Asking the servers' : 'Make the plan' }}
          </GateButton>
        </div>
        <ProblemNotice v-if="plan.error.value" :error="plan.error.value" />
        <div v-if="result" class="stack" data-testid="snapshot-plan">
          <p
            class="notice"
            :class="refused ? 'tone-danger' : 'tone-ok'"
            role="status"
            data-testid="snapshot-plan-verdict"
          >
            <template v-if="refused"
              >The snapshot cannot be taken: {{ result.refusals.length }} refusal{{
                result.refusals.length === 1 ? '' : 's'
              }}.</template
            >
            <template v-else>
              The database would be closed for about
              {{ minutes(result.closure.estimatedSeconds) }} (the limit is
              {{ minutes(result.closure.deadlineSeconds) }}).
            </template>
          </p>
          <ul v-if="refused" class="stack" data-testid="snapshot-refusals">
            <li v-for="(r, i) in result.refusals" :key="i" class="notice tone-danger">
              <strong>{{ r.code }}</strong>:
              <SafeName :value="r.detail" kind="text" :max="400" multiline />
            </li>
          </ul>
          <form
            v-if="!refused"
            class="stack"
            novalidate
            data-testid="snapshot-start"
            @submit.prevent="create.mutate()"
          >
            <FormField v-slot="slot" label="Label">
              <input
                v-bind="slot"
                v-model="label"
                class="input"
                maxlength="80"
                data-testid="snapshot-label"
              />
            </FormField>
            <FormField v-slot="slot" label="Note">
              <input v-bind="slot" v-model="note" class="input" maxlength="500" />
            </FormField>
            <FormField
              v-slot="slot"
              label="Delete after (days)"
              hint="Empty follows the setting; 0 keeps the snapshot until it is deleted by hand."
            >
              <input
                v-bind="slot"
                v-model="days"
                type="number"
                min="0"
                max="3650"
                class="input"
                data-testid="snapshot-days"
              />
            </FormField>
            <label class="row">
              <input v-model="acknowledged" type="checkbox" data-testid="snapshot-ack" />
              The database is closed to every client on every server for about
              {{ minutes(result.closure.estimatedSeconds) }} while its files are copied.
            </label>
            <div>
              <GateButton
                op="createDatabaseSnapshot"
                type="submit"
                variant="primary"
                :disabled="create.isPending.value || !acknowledged"
                data-testid="snapshot-start-button"
              >
                Close the database on every server and take the snapshot
              </GateButton>
            </div>
            <ProblemNotice v-if="create.error.value" :error="create.error.value" />
            <p
              v-else-if="create.data.value"
              class="notice tone-ok"
              role="status"
              data-testid="snapshot-started"
            >
              Task {{ create.data.value.id }} takes the snapshot.
            </p>
          </form>
        </div>
      </div>
    </QueryBoundary>
  </section>
</template>
