<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The Snapshots tab of a database (phase 23, contract 0.43.0, design section 20): the snapshots of the database with their age, expiry and size, the space meter
// against the two limits, "Take a snapshot" (the same plan and the same confirmation of the closure as a clone), a change of the label, the note and the expiry (empty
// by default: nothing expires unless an administrator gives a date) and the delete. A snapshot is kept on the same servers: it is not a backup, and the tab says so.
// Going back to a snapshot is a later step of the phase and has no button here yet.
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
import { endpoints } from '@/api/endpoints'
import { keys, useCloneSnapshotSettings, useDatabaseSnapshots } from '@/api/queries'
import { formatAgo, formatBytes, formatDateTime, formatNumber } from '@/lib/format'
import type { ClonePlan, DatabaseSnapshot } from '@/api/types'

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
              <td>{{ s.kind === 'beforeGoBack' ? 'Kept before a going back' : 'Manual' }}</td>
              <td>{{ stateText(s.state) }}</td>
              <td :title="formatDateTime(s.takenAt)">{{ formatAgo(s.takenAt) }}</td>
              <td>{{ s.expiresAt ? formatDateTime(s.expiresAt) : 'Never' }}</td>
              <td class="num">{{ formatBytes(s.totalBytes) }}</td>
              <td class="row">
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
