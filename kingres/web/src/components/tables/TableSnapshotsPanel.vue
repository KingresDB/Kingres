<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The snapshots of a table (phase 23, contract 0.43.0, design section 14): the list with the state read from the catalog, the plan (a read of the catalog: no probe), "Take a
// snapshot" (the writers of the table do not wait), a change of the label, the note and the expiry (empty by default: nothing expires unless an administrator gives a date) and
// the delete. A snapshot is a copy of the rows in the same database: it is not a backup, and the panel says so. Only an ordinary table is supported in this release.
import { computed, ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import { RouterLink } from 'vue-router'
import TableWrap from '../TableWrap.vue'
import ProblemNotice from '../ProblemNotice.vue'
import SafeName from '../SafeName.vue'
import GateButton from '../GateButton.vue'
import FormField from '../FormField.vue'
import ConfirmDialog from '../ConfirmDialog.vue'
import { endpoints } from '@/api/endpoints'
import { keys, useCloneSnapshotSettings, useTableSnapshots } from '@/api/queries'
import { formatAgo, formatBytes, formatDateTime, formatNumber } from '@/lib/format'
import type { TableSnapshot, TableSnapshotPlan } from '@/api/types'

const props = defineProps<{ database: string; schema: string; table: string }>()

const qc = useQueryClient()
const settings = useCloneSnapshotSettings()
const enabled = computed(() => settings.data.value?.tableSnapshots.enabled === true)
const list = useTableSnapshots(
  () => props.database,
  () => props.schema,
  () => props.table,
)
const items = computed(() => list.data.value?.items ?? [])
const limits = computed(() => list.data.value?.limits)
const refresh = (): Promise<void> =>
  qc.invalidateQueries({
    queryKey: keys.tableSnapshots(props.database, props.schema, props.table),
  })

const plan = useMutation({
  mutationFn: () => endpoints.getTableSnapshotPlan(props.database, props.schema, props.table),
})
const result = computed<TableSnapshotPlan | null>(() => plan.data.value ?? null)
const refused = computed(() => (result.value?.refusals.length ?? 0) > 0)

const label = ref('')
const note = ref('')
const days = ref('')
const create = useMutation({
  mutationFn: () =>
    endpoints.createTableSnapshot(props.database, props.schema, props.table, {
      label: label.value,
      note: note.value,
      ...(days.value !== '' ? { expireAfterDays: Number(days.value) } : {}),
    }),
  onSuccess: refresh,
})

const editing = ref<TableSnapshot | null>(null)
const editLabel = ref('')
const editNote = ref('')
const editExpires = ref('')
function startEdit(s: TableSnapshot): void {
  editing.value = s
  editLabel.value = s.label
  editNote.value = s.note
  editExpires.value = s.expiresAt ? s.expiresAt.slice(0, 10) : ''
}
const update = useMutation({
  mutationFn: () => {
    const s = editing.value!
    return endpoints.updateTableSnapshot(props.database, props.schema, props.table, s.id, {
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

const removing = ref<TableSnapshot | null>(null)
const remove = useMutation({
  mutationFn: (s: TableSnapshot) =>
    endpoints.deleteTableSnapshot(
      props.database,
      props.schema,
      props.table,
      s.id,
      s.label || String(s.id),
    ),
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
    sourceMissing: 'The table is gone',
    sourceChanged: 'The table has changed',
  })[s] ?? s
</script>

<template>
  <section class="stack" aria-labelledby="tsnap-h" data-testid="table-snapshots">
    <h2 id="tsnap-h">Snapshots</h2>
    <p class="notice tone-warn" role="note" data-testid="tsnap-not-backup">
      A snapshot is a copy of the rows of the table in the same database. It is not a backup: a lost
      disk takes it too. It costs the size of the rows again and stays until someone deletes it.
    </p>
    <p v-if="!enabled" class="notice tone-info" role="status" data-testid="tsnap-off">
      <span aria-hidden="true">&#9432;</span>
      Snapshots of tables are turned off. Switch them on in
      <RouterLink :to="{ name: 'settings' }">Settings, Clone and snapshots</RouterLink>. The
      snapshots that exist can still be listed, changed and deleted.
    </p>
    <p v-if="limits" class="muted" data-testid="tsnap-meter">
      {{ limits.count }} of {{ limits.maxPerTable }} snapshots,
      {{ formatBytes(limits.totalBytes) }} held. Tables above {{ formatBytes(limits.maxBytes) }} are
      not snapshotted.
    </p>
    <p v-if="items.length === 0" class="muted" data-testid="tsnap-empty">No snapshots yet.</p>
    <TableWrap v-else>
      <table class="table" data-testid="tsnap-table">
        <caption class="sr-only">
          Snapshots of the table
        </caption>
        <thead>
          <tr>
            <th scope="col">Snapshot</th>
            <th scope="col">State</th>
            <th scope="col">Taken</th>
            <th scope="col">Expires</th>
            <th scope="col">Rows</th>
            <th scope="col">Size</th>
            <th scope="col">Actions</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="s in items" :key="s.id" :data-testid="`tsnap-${s.id}`">
            <th scope="row">
              #{{ s.id }} <SafeName :value="s.label || '(no label)'" kind="text" :max="80" />
            </th>
            <td>{{ stateText(s.state) }}</td>
            <td :title="formatDateTime(s.takenAt)">{{ formatAgo(s.takenAt) }}</td>
            <td>{{ s.expiresAt ? formatDateTime(s.expiresAt) : 'Never' }}</td>
            <td class="num">{{ s.rows === null ? '' : formatNumber(s.rows) }}</td>
            <td class="num">{{ s.bytes === null ? '' : formatBytes(s.bytes) }}</td>
            <td class="row">
              <GateButton
                op="updateTableSnapshot"
                small
                :data-testid="`tsnap-edit-${s.id}`"
                @click="startEdit(s)"
                >Change</GateButton
              >
              <GateButton
                op="deleteTableSnapshot"
                small
                variant="danger"
                :data-testid="`tsnap-delete-${s.id}`"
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
      data-testid="tsnap-edit-form"
      @submit.prevent="update.mutate()"
    >
      <h3>Change snapshot #{{ editing.id }}</h3>
      <FormField v-slot="slot" label="Label">
        <input
          v-bind="slot"
          v-model="editLabel"
          class="input"
          maxlength="80"
          data-testid="tsnap-edit-label"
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
        <input v-bind="slot" v-model="editExpires" type="date" class="input" />
      </FormField>
      <div class="row">
        <GateButton
          op="updateTableSnapshot"
          type="submit"
          variant="primary"
          :disabled="update.isPending.value"
          data-testid="tsnap-edit-save"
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
      <p>The table of the snapshot is dropped and its record is removed. This cannot be undone.</p>
      <ProblemNotice v-if="remove.error.value" :error="remove.error.value" />
    </ConfirmDialog>

    <div v-if="enabled" class="stack" data-testid="tsnap-take">
      <h3>Take a snapshot</h3>
      <p class="muted">
        The rows are copied in one statement; the writers of the table do not wait. Only an ordinary
        table is supported in this release.
      </p>
      <div>
        <GateButton
          op="getTableSnapshotPlan"
          variant="primary"
          :disabled="plan.isPending.value"
          data-testid="tsnap-plan-button"
          @click="plan.mutate()"
        >
          {{ plan.isPending.value ? 'Reading the catalog' : 'Make the plan' }}
        </GateButton>
      </div>
      <ProblemNotice v-if="plan.error.value" :error="plan.error.value" />
      <div v-if="result" class="stack" data-testid="tsnap-plan">
        <p
          class="notice"
          :class="refused ? 'tone-danger' : 'tone-ok'"
          role="status"
          data-testid="tsnap-plan-verdict"
        >
          <template v-if="refused"
            >The snapshot cannot be taken: {{ result.refusals.length }} refusal{{
              result.refusals.length === 1 ? '' : 's'
            }}.</template
          >
          <template v-else>
            The table has
            {{ result.rows === null ? 'an unknown number of' : formatNumber(result.rows) }} rows and
            is {{ formatBytes(result.bytes) }} with its indexes; the copy has no index.
          </template>
        </p>
        <ul v-if="refused" class="stack" data-testid="tsnap-refusals">
          <li v-for="(r, i) in result.refusals" :key="i" class="notice tone-danger">
            <strong>{{ r.code }}</strong>:
            <SafeName :value="r.detail" kind="text" :max="400" multiline />
          </li>
        </ul>
        <ul v-if="result.warnings.length" class="stack" data-testid="tsnap-warnings">
          <li v-for="(w, i) in result.warnings" :key="i" class="notice tone-warn">{{ w }}</li>
        </ul>
        <form
          v-if="!refused"
          class="stack"
          novalidate
          data-testid="tsnap-start"
          @submit.prevent="create.mutate()"
        >
          <FormField v-slot="slot" label="Label">
            <input
              v-bind="slot"
              v-model="label"
              class="input"
              maxlength="80"
              data-testid="tsnap-label"
            />
          </FormField>
          <FormField v-slot="slot" label="Note">
            <input v-bind="slot" v-model="note" class="input" maxlength="500" />
          </FormField>
          <FormField
            v-slot="slot"
            label="Delete after (days)"
            hint="Empty or 0 keeps the snapshot until it is deleted by hand."
          >
            <input v-bind="slot" v-model="days" type="number" min="0" max="3650" class="input" />
          </FormField>
          <div>
            <GateButton
              op="createTableSnapshot"
              type="submit"
              variant="primary"
              :disabled="create.isPending.value"
              data-testid="tsnap-start-button"
            >
              Take the snapshot
            </GateButton>
          </div>
          <ProblemNotice v-if="create.error.value" :error="create.error.value" />
          <p
            v-else-if="create.data.value"
            class="notice tone-ok"
            role="status"
            data-testid="tsnap-started"
          >
            Task {{ create.data.value.id }} takes the snapshot.
          </p>
        </form>
      </div>
    </div>
  </section>
</template>
