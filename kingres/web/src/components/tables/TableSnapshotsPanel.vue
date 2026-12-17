<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The snapshots of a table (phase 23, contract 0.50.0, design section 14): the list with the state read from the catalog, the plan (a read of the catalog: no probe), "Take a
// snapshot" (the writers of the table do not wait), a change of the label, the note and the expiry (empty by default: nothing expires unless an administrator gives a date) and
// the delete, and going back (design 15): the table is emptied and filled again from the snapshot in one transaction, under a lock that every reader and writer waits for; the plan
// says how long, what is lost and what refuses it, and the name of the table is typed to confirm. A snapshot is a copy of the rows in the same database: it is not a backup, and the
// panel says so.
import { computed, ref } from 'vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { RouterLink } from 'vue-router'
import TableWrap from '../TableWrap.vue'
import ProblemNotice from '../ProblemNotice.vue'
import SafeName from '../SafeName.vue'
import GateButton from '../GateButton.vue'
import FormField from '../FormField.vue'
import ConfirmDialog from '../ConfirmDialog.vue'
import TableSnapshotDetailDialog from './TableSnapshotDetailDialog.vue'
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

// The detail of one snapshot (read-only).
const detail = ref<number | null>(null)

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
// Going back (design 15): the plan is read when a snapshot is chosen and again when the kept state is switched, the name of the table is typed, and the task is started.
const going = ref<TableSnapshot | null>(null)
const keepBefore = ref(true)
const goConfirm = ref('')
const replaced = ref(false)
const fullName = computed(() => `${props.schema}.${props.table}`)
const goPlan = useQuery({
  queryKey: computed(
    () =>
      [
        'tableGoBackPlan',
        props.database,
        props.schema,
        props.table,
        going.value?.id ?? 0,
        keepBefore.value,
      ] as const,
  ),
  queryFn: () =>
    endpoints.getTableSnapshotGoBackPlan(
      props.database,
      props.schema,
      props.table,
      going.value!.id,
      keepBefore.value,
    ),
  enabled: computed(() => going.value !== null),
  retry: false,
  staleTime: 0,
  gcTime: 0,
  // the plan that was read stays on the screen while the next one is read (the switch of the kept state), and the button waits for it
  placeholderData: (previous) => previous,
})
const needsReplaced = computed(() =>
  (goPlan.data.value?.refusals ?? []).some((r) => r.detail.includes('tableReplaced')),
)
const goRefusals = computed(() =>
  (goPlan.data.value?.refusals ?? []).filter(
    (r) => !(replaced.value && r.detail.includes('tableReplaced')),
  ),
)
const goBlocked = computed(
  () =>
    !goPlan.data.value ||
    goPlan.isPlaceholderData.value ||
    goRefusals.value.length > 0 ||
    goConfirm.value !== fullName.value,
)
function startGoBack(s: TableSnapshot): void {
  going.value = s
  keepBefore.value = true
  goConfirm.value = ''
  replaced.value = false
  goBack.reset() // the notice of an earlier going back is not this one
}
const goBack = useMutation({
  mutationFn: () =>
    endpoints.revertTableToSnapshot(props.database, props.schema, props.table, going.value!.id, {
      confirm: goConfirm.value,
      keepBefore: keepBefore.value,
      ...(replaced.value ? { acknowledge: ['tableReplaced' as const] } : {}),
    }),
  onSuccess: refresh,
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
                op="getTableSnapshot"
                small
                :aria-label="`Details of snapshot ${s.id}`"
                :data-testid="`tsnap-detail-${s.id}`"
                @click="detail = s.id"
                >Details</GateButton
              >
              <GateButton
                op="revertTableToSnapshot"
                small
                :disabled="!s.canGoBack"
                :title="
                  s.canGoBack ? undefined : `Cannot go back: ${s.cannotGoBackBecause.join(', ')}`
                "
                :data-testid="`tsnap-goback-${s.id}`"
                @click="startGoBack(s)"
                >Go back</GateButton
              >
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
    <TableSnapshotDetailDialog
      v-if="detail !== null"
      :database="database"
      :schema="schema"
      :table="table"
      :snapshot-id="detail"
      @close="detail = null"
    />
    <div v-if="going" class="stack" data-testid="tsnap-goback">
      <h3>Go back to snapshot #{{ going.id }}</h3>
      <p class="notice tone-danger" role="note" data-testid="tsnap-goback-warning">
        The table is emptied and filled again from the snapshot. Every change made to it since the
        snapshot was taken is gone. Every reader and writer of the table waits from the lock to the
        commit.
      </p>
      <ProblemNotice v-if="goPlan.error.value" :error="goPlan.error.value" />
      <p v-if="goPlan.isFetching.value" class="muted" role="status">Reading the catalog</p>
      <div v-if="goPlan.data.value" class="stack" data-testid="tsnap-goback-plan">
        <p class="muted" data-testid="tsnap-goback-lock">
          The lock is taken
          {{ goPlan.data.value.lock.scope === 'local' ? 'on this node' : 'on every node' }} and is
          estimated to last {{ goPlan.data.value.lock.estimatedSeconds }} seconds; it is given up if
          it is not got within {{ goPlan.data.value.lock.waitSeconds }} seconds, and a reload that
          runs past {{ goPlan.data.value.lock.maxHoldSeconds }} seconds is stopped with the table as
          it was.
        </p>
        <ul class="stack" data-testid="tsnap-goback-lost">
          <li v-for="(l, i) in goPlan.data.value.lost" :key="i">{{ l }}</li>
        </ul>
        <ul v-if="goPlan.data.value.publications.length" class="stack">
          <li class="notice tone-warn">
            A TRUNCATE and the rows are sent to the subscribers of
            {{ goPlan.data.value.publications.join(', ') }}.
          </li>
        </ul>
        <ul v-if="goPlan.data.value.warnings.length" class="stack">
          <li v-for="(w, i) in goPlan.data.value.warnings" :key="i" class="notice tone-warn">
            {{ w }}
          </li>
        </ul>
        <ul v-if="goRefusals.length" class="stack" data-testid="tsnap-goback-refusals">
          <li v-for="(r, i) in goRefusals" :key="i" class="notice tone-danger">
            <strong>{{ r.code }}</strong>:
            <SafeName :value="r.detail" kind="text" :max="400" multiline />
          </li>
        </ul>
        <label class="check">
          <input v-model="keepBefore" type="checkbox" data-testid="tsnap-goback-keep" />
          Keep the state before as a snapshot (a full copy,
          {{ formatBytes(goPlan.data.value.keepBefore.extraBytes) }} more; it never expires by
          itself)
        </label>
        <label v-if="needsReplaced" class="check">
          <input v-model="replaced" type="checkbox" data-testid="tsnap-goback-replaced" />
          The table was dropped and made again with the same columns: go back anyway
        </label>
        <FormField v-slot="slot" label="Type the name of the table to confirm" :hint="fullName">
          <input
            v-bind="slot"
            v-model="goConfirm"
            class="input"
            autocomplete="off"
            data-testid="tsnap-goback-confirm"
          />
        </FormField>
      </div>
      <div class="row">
        <GateButton
          op="revertTableToSnapshot"
          variant="danger"
          :disabled="goBlocked || goBack.isPending.value"
          data-testid="tsnap-goback-start"
          @click="goBack.mutate()"
          >Go back to the snapshot</GateButton
        >
        <button type="button" class="btn" @click="going = null">Cancel</button>
      </div>
      <ProblemNotice v-if="goBack.error.value" :error="goBack.error.value" />
      <p
        v-else-if="goBack.data.value"
        class="notice tone-ok"
        role="status"
        data-testid="tsnap-goback-started"
      >
        Task {{ goBack.data.value.id }} goes back.
      </p>
    </div>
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
        The rows are copied in one statement; the writers of the table do not wait. An ordinary
        table (also a columnar one, or one partitioned by the user), a reference table and a
        hash-distributed table are supported.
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
            is {{ formatBytes(result.bytes) }} with its indexes; the copy has no index<template
              v-if="result.layout === 'columnar'"
              >, and is a columnar table too</template
            ><template v-if="result.layout === 'partitioned'"
              >, and is one plain table that holds the rows of every partition</template
            >.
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
