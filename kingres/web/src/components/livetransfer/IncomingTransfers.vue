<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The incoming transfers (contract 0.55.0, phase 24): copy a database of another PostgreSQL (15 to 19) into this cluster and follow it until the
// cutover. The assistant reads the source first (nothing is changed on any server by that), shows the report with the acknowledgements it asks for
// and proposes a distribution per table that the administrator may change; the cutover asks the person to say that the writers of the source are
// stopped, in words, and has no way to skip the verification.
import { computed, ref } from 'vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import TableWrap from '@/components/TableWrap.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import GateButton from '@/components/GateButton.vue'
import ConfirmDialog from '@/components/ConfirmDialog.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import AppDialog from '@/components/AppDialog.vue'
import FormField from '@/components/FormField.vue'
import SafeName from '@/components/SafeName.vue'
import { safeText } from '@/lib/safe-text'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'
import { connectionRequest } from '@/lib/connection-request'
import type {
  LiveTransfer,
  LiveTransferIncomingChoice,
  LiveTransferIncomingPreview,
  LiveTransferIncomingStart,
} from '@/api/types'

/** What the person has to say before the cutover (rule R7); the server compares it exactly. */
const CONFIRM_TEXT = 'the writers of the source are stopped'
const ENDED = ['finished', 'abandoned', 'failed', 'expired']

const client = useQueryClient()
const list = useQuery({ queryKey: keys.liveTransfers, queryFn: endpoints.listLiveTransfers })
const rows = computed(() => (list.data.value?.items ?? []).filter((t) => t.direction === 'in'))
const connections = useQuery({
  queryKey: keys.transferConnections,
  queryFn: endpoints.listTransferConnections,
})
const sources = computed(() =>
  (connections.data.value?.items ?? []).filter((c) => c.purpose === 'source'),
)
const connectionName = (id: number | null): string =>
  (connections.data.value?.items ?? []).find((c) => c.connectionId === id)?.name ?? '-'
const refresh = () => client.invalidateQueries({ queryKey: keys.liveTransfers })

// --- the assistant: source, preview, choices, start
const starting = ref(false)
const submitted = ref(false)
const form = ref({ databaseName: '', connectionId: '' as number | '', sourceDatabase: '' })
const preview = ref<LiveTransferIncomingPreview | null>(null)
const choices = ref<Record<string, LiveTransferIncomingChoice>>({})
const acks = ref<Record<string, boolean>>({})
const key = (t: { schema: string; name: string }) => `${t.schema}.${t.name}`

const databaseError = computed(() =>
  form.value.databaseName.trim() ? undefined : 'The database is required.',
)
const connectionError = computed(() =>
  form.value.connectionId === '' ? 'Choose the source.' : undefined,
)
function requestBody(): LiveTransferIncomingStart {
  const body: LiveTransferIncomingStart = {
    databaseName: form.value.databaseName.trim(),
    connectionId: Number(form.value.connectionId),
  }
  if (form.value.sourceDatabase.trim()) body.sourceDatabase = form.value.sourceDatabase.trim()
  if (preview.value) {
    body.tables = preview.value.tables.map((t) => {
      const c = choices.value[key(t)]
      return c ? { ...c, schema: t.schema, name: t.name } : { schema: t.schema, name: t.name }
    })
    body.acknowledge = Object.keys(acks.value).filter((k) => acks.value[k])
    body.preflightDigest = preview.value.report.digest
  }
  return body
}
const read = useMutation({
  mutationFn: () => endpoints.previewIncomingTransfer(requestBody()),
  onSuccess: (p) => {
    preview.value = p
    choices.value = Object.fromEntries(
      p.tables.map((t) => [key(t), t.proposal ?? { schema: t.schema, name: t.name, kind: t.kind }]),
    )
    acks.value = {}
  },
})
const start = useMutation({
  mutationFn: () => endpoints.startIncomingTransfer(requestBody()),
  onSuccess: () => {
    starting.value = false
    submitted.value = false
  },
  onSettled: refresh,
})
function addSource(): void {
  starting.value = false
  connectionRequest.value = 'source'
}
function openStart(): void {
  read.reset()
  start.reset()
  preview.value = null
  submitted.value = false
  form.value = { databaseName: '', connectionId: '', sourceDatabase: '' }
  starting.value = true
}
function readSource(): void {
  submitted.value = true
  if (!databaseError.value && !connectionError.value) read.mutate()
}
const openAcks = computed(
  () =>
    preview.value?.report.items.filter((i) => i.severity === 'acknowledge' && !acks.value[i.id]) ??
    [],
)
const blockers = computed(
  () => preview.value?.report.items.filter((i) => i.severity === 'blocker') ?? [],
)
/** What is wrong with the distribution column of a table, or undefined. The cluster refuses a unique key that lacks the distribution column, and it says so only after the copy has begun. */
function columnError(t: {
  schema: string
  name: string
  hasKey: boolean
  keyColumns?: string[]
}): string | undefined {
  const c = choices.value[key(t)]
  if (!c || c.excluded || c.kind !== 'distributed') return undefined
  if (!t.hasKey) return 'A table without a primary key cannot be distributed.'
  const column = (c.distribution?.column ?? '').trim()
  const keys = t.keyColumns ?? []
  if (column === '')
    return keys.length
      ? `Enter a column of the key: ${keys.join(', ')}.`
      : 'Enter the distribution column.'
  if (keys.length > 0 && !keys.includes(column))
    return `The distribution column must be part of the primary key (${keys.join(', ')}).`
  return undefined
}
const columnProblems = computed(
  () => (preview.value?.tables ?? []).filter((t) => columnError(t) !== undefined).length,
)
const canStart = computed(
  () =>
    !!preview.value &&
    blockers.value.length === 0 &&
    openAcks.value.length === 0 &&
    columnProblems.value === 0,
)
function setKind(t: { schema: string; name: string }, kind: string): void {
  const c = choices.value[key(t)]
  if (!c) return
  c.kind = kind as LiveTransferIncomingChoice['kind']
  c.excluded = false
  if (kind !== 'distributed') delete c.distribution
  else c.distribution ??= { column: '' }
}
function setLedger(t: { schema: string; name: string }, mode: string): void {
  const c = choices.value[key(t)]
  if (!c) return
  if (mode === '') delete c.ledger
  else c.ledger = mode as LiveTransferIncomingChoice['ledger']
}
function setExcluded(t: { schema: string; name: string }, excluded: boolean): void {
  const c = choices.value[key(t)]
  if (c) c.excluded = excluded
}
function setColumn(t: { schema: string; name: string }, column: string): void {
  const c = choices.value[key(t)]
  if (c) c.distribution = { ...(c.distribution ?? {}), column }
}
const GiB = 2 ** 30
const size = (n: number): string =>
  n >= GiB ? `${(n / GiB).toFixed(1)} GiB` : `${(n / 2 ** 20).toFixed(1)} MiB`

// --- the report of a running transfer
const reporting = ref<LiveTransfer | null>(null)
const report = useQuery({
  queryKey: computed(() => keys.incomingReport(reporting.value?.transferId ?? 0)),
  queryFn: () => endpoints.getIncomingTransferReport(reporting.value!.transferId),
  enabled: computed(() => reporting.value !== null),
  refetchInterval: 5000,
})
const pathLabel = (path?: string): string =>
  path === 'net'
    ? 'net (batched by key)'
    : path === 'rowwise'
      ? 'rowwise (every row in source order)'
      : '-'

// --- the cutover
const cutting = ref<LiveTransfer | null>(null)
const verification = ref<'counts' | 'checksums'>('counts')
const ledger = ref(false)
// the keys that may stay NOT VALID when the copied rows violate them: names separated by commas
const notValidAcks = (): string[] | undefined => {
  const names = notValid.value
    .split(',')
    .map((n) => n.trim())
    .filter((n) => n !== '')
  return names.length ? names.map((n) => `not_valid_constraints:${n}`) : undefined
}
const cutover = useMutation({
  mutationFn: (t: LiveTransfer) =>
    endpoints.cutoverIncomingTransfer(t.transferId, {
      confirm: CONFIRM_TEXT,
      verification: verification.value,
      acknowledgeLedgerRestart: ledger.value || undefined,
      acknowledge: notValidAcks(),
    }),
  onSuccess: () => {
    cutting.value = null
  },
  onSettled: refresh,
})
function openCutover(t: LiveTransfer): void {
  cutover.reset()
  verification.value = 'counts'
  ledger.value = false
  notValid.value = ''
  cutting.value = t
}

// --- pause and resume (the copy or the stream stops; the slot stays on the source)
const pause = useMutation({
  mutationFn: (t: LiveTransfer) => endpoints.pauseLiveTransfer(t.transferId),
  onSettled: refresh,
})
const resume = useMutation({
  mutationFn: (t: LiveTransfer) => endpoints.resumeLiveTransfer(t.transferId),
  onSettled: refresh,
})
const PAUSABLE = ['copying', 'streaming']
const notValid = ref('')

// --- abandon
const abandoning = ref<LiveTransfer | null>(null)
const abandon = useMutation({
  mutationFn: (t: LiveTransfer) => endpoints.abandonLiveTransfer(t.transferId, {}),
  onSuccess: () => {
    abandoning.value = null
  },
  onSettled: refresh,
})
</script>

<template>
  <section class="card stack" aria-labelledby="it-h" data-testid="incoming-transfers">
    <div class="row-between">
      <h2 id="it-h">Incoming transfers</h2>
      <GateButton op="startIncomingTransfer" data-testid="it-start" @click="openStart">
        Start an incoming transfer
      </GateButton>
    </div>
    <p class="muted">
      An incoming transfer copies a database of another PostgreSQL server (15 to 19) into this
      cluster and follows its changes until you cut over. The source keeps working while it copies;
      the new database gets its final name only at the finish. The source needs
      <code>wal_level = logical</code> and a login with <code>REPLICATION</code>.
    </p>
    <ProblemNotice
      v-if="pause.error.value"
      :error="pause.error.value"
      data-testid="it-pause-error"
    />
    <ProblemNotice
      v-if="resume.error.value"
      :error="resume.error.value"
      data-testid="it-resume-error"
    />
    <QueryBoundary
      :loading="list.isPending.value"
      :error="list.error.value"
      :empty="rows.length === 0"
      empty-title="No incoming transfers"
      empty-hint="Save a connection of purpose source, then start a transfer."
      @retry="list.refetch()"
    >
      <TableWrap>
        <table class="table">
          <caption class="sr-only">
            Incoming transfers
          </caption>
          <thead>
            <tr>
              <th scope="col">Database</th>
              <th scope="col">State</th>
              <th scope="col">Source</th>
              <th scope="col">Started by</th>
              <th scope="col">Actions</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="t in rows" :key="t.transferId" :data-testid="`it-row-${t.transferId}`">
              <th scope="row"><SafeName :value="t.databaseName" :max="80" /></th>
              <td>
                <strong :data-testid="`it-state-${t.transferId}`">{{ t.state }}</strong>
                <span v-if="t.stateDetail" class="muted"> {{ t.stateDetail }}</span>
                <p
                  v-if="t.state === 'failed'"
                  class="muted"
                  :data-testid="`it-failed-${t.transferId}`"
                >
                  A failed transfer cannot be abandoned: it is over. The server removes what it left
                  on the source and in the cluster by itself, and raises an alert if it cannot.
                </p>
              </td>
              <td><SafeName :value="connectionName(t.connectionId)" :max="60" /></td>
              <td><SafeName :value="t.createdBy" :max="60" /></td>
              <td class="row">
                <button
                  type="button"
                  class="btn btn-small"
                  :data-testid="`it-report-${t.transferId}`"
                  @click="reporting = t"
                >
                  Progress
                </button>
                <GateButton
                  op="cutoverIncomingTransfer"
                  small
                  :disabled="t.state !== 'streaming'"
                  :data-testid="`it-cutover-${t.transferId}`"
                  @click="openCutover(t)"
                >
                  Cut over
                </GateButton>
                <GateButton
                  v-if="t.stateDetail?.startsWith('paused_by_admin:')"
                  op="resumeLiveTransfer"
                  small
                  :disabled="resume.isPending.value"
                  :data-testid="`it-resume-${t.transferId}`"
                  @click="resume.mutate(t)"
                >
                  Resume
                </GateButton>
                <GateButton
                  v-else
                  op="pauseLiveTransfer"
                  small
                  :disabled="!PAUSABLE.includes(t.state) || pause.isPending.value"
                  :data-testid="`it-pause-${t.transferId}`"
                  @click="pause.mutate(t)"
                >
                  Pause
                </GateButton>
                <GateButton
                  op="abandonLiveTransfer"
                  small
                  variant="danger"
                  :disabled="ENDED.includes(t.state) || t.state === 'abandoning'"
                  :data-testid="`it-abandon-${t.transferId}`"
                  @click="abandoning = t"
                >
                  Abandon
                </GateButton>
              </td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
    </QueryBoundary>
  </section>

  <AppDialog
    v-if="starting"
    title="Start an incoming transfer"
    wide
    :persistent="start.isPending.value || read.isPending.value"
    @close="starting = false"
  >
    <form id="it-form" class="stack" novalidate autocomplete="off" @submit.prevent="readSource">
      <ProblemNotice v-if="read.error.value" :error="read.error.value" />
      <ProblemNotice v-if="start.error.value" :error="start.error.value" />
      <FormField
        v-slot="slot"
        label="New database"
        :error="submitted ? databaseError : undefined"
        hint="The final name. It is made under a private name and renamed at the finish."
        required
      >
        <input v-bind="slot" v-model="form.databaseName" class="input" data-autofocus />
      </FormField>
      <p
        v-if="connections.isSuccess.value && sources.length === 0"
        class="notice tone-info"
        role="status"
        data-testid="it-no-source"
      >
        <span>No connection of purpose source is saved yet. An incoming transfer needs one.</span>
        <GateButton
          op="createTransferConnection"
          small
          data-testid="it-add-source"
          @click="addSource"
        >
          Add a source connection
        </GateButton>
      </p>
      <FormField
        v-slot="slot"
        label="Source"
        :error="submitted ? connectionError : undefined"
        hint="A connection of purpose source. Save one under Connections to other servers."
        required
      >
        <select v-bind="slot" v-model="form.connectionId" class="input">
          <option value="">Choose a source</option>
          <option v-for="c in sources" :key="c.connectionId" :value="c.connectionId">
            {{ safeText(c.name, 80) }}
          </option>
        </select>
      </FormField>
      <FormField
        v-slot="slot"
        label="Source database"
        hint="Leave empty to use the database that the connection names."
      >
        <input v-bind="slot" v-model="form.sourceDatabase" class="input" />
      </FormField>
      <button type="submit" class="btn" :disabled="read.isPending.value" data-testid="it-read">
        {{ preview ? 'Read the source again' : 'Read the source' }}
      </button>
      <p class="muted">Reading the source changes nothing on it or on this cluster.</p>

      <template v-if="preview">
        <h3>The report</h3>
        <p class="muted">Source version {{ preview.sourceVersion }}.</p>
        <ul class="stack" data-testid="it-items">
          <li v-for="(i, n) in preview.report.items" :key="`${i.id}-${n}`">
            <template v-if="i.severity === 'acknowledge'">
              <label class="check">
                <input v-model="acks[i.id]" type="checkbox" :data-testid="`it-ack-${i.id}`" />
                <strong><SafeName :value="i.subject ?? i.id" :max="80" /></strong>:
                <SafeName :value="i.detail ?? ''" kind="text" :max="200" />
              </label>
            </template>
            <template v-else>
              <span :class="i.severity === 'blocker' ? 'notice tone-danger' : 'muted'">
                <strong>{{ i.severity === 'blocker' ? 'Blocker' : 'Note' }}</strong>
                <SafeName :value="i.subject ?? ''" :max="80" />
                <SafeName :value="i.detail ?? ''" kind="text" :max="200" />
              </span>
              <pre v-if="i.statement" class="code">{{ safeText(i.statement, 2000) }}</pre>
            </template>
          </li>
          <li v-if="preview.report.items.length === 0" class="muted">Nothing to acknowledge.</li>
        </ul>
        <h3>The tables</h3>
        <p class="muted">
          The distribution is made while the tables are empty and is for the whole transfer. A table
          that is not distributed is a local table on the first group.
        </p>
        <TableWrap>
          <table class="table it-tables" data-testid="it-tables">
            <caption class="sr-only">
              Tables of the source
            </caption>
            <thead>
              <tr>
                <th scope="col">Table</th>
                <th scope="col">Size</th>
                <th scope="col">Kind</th>
                <th scope="col">Distribution column</th>
                <th scope="col">Ledger</th>
                <th scope="col">Leave out</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="t in preview.tables" :key="key(t)">
                <th scope="row">
                  <SafeName :value="key(t)" :max="80" />
                  <span v-if="!t.hasKey" class="muted"> (no key)</span>
                </th>
                <td>{{ size(t.sizeBytes) }}</td>
                <td>
                  <select
                    class="input"
                    :aria-label="`Kind of ${key(t)}`"
                    :value="choices[key(t)]?.kind"
                    :disabled="choices[key(t)]?.excluded"
                    @change="setKind(t, ($event.target as HTMLSelectElement).value)"
                  >
                    <option value="local">local</option>
                    <option value="reference">reference</option>
                    <option value="distributed">distributed</option>
                  </select>
                </td>
                <td>
                  <template v-if="choices[key(t)]?.kind === 'distributed'">
                    <input
                      class="input"
                      :aria-label="`Distribution column of ${key(t)}`"
                      :aria-invalid="columnError(t) ? 'true' : undefined"
                      :value="choices[key(t)]?.distribution?.column ?? ''"
                      :disabled="choices[key(t)]?.excluded"
                      @input="setColumn(t, ($event.target as HTMLInputElement).value)"
                    />
                    <span
                      v-if="columnError(t)"
                      class="error"
                      role="alert"
                      :data-testid="`it-column-error-${key(t)}`"
                    >
                      {{ columnError(t) }}
                    </span>
                  </template>
                </td>
                <td>
                  <select
                    class="input"
                    :aria-label="`Ledger mode of ${key(t)}`"
                    :value="choices[key(t)]?.ledger ?? ''"
                    :disabled="choices[key(t)]?.excluded"
                    @change="setLedger(t, ($event.target as HTMLSelectElement).value)"
                  >
                    <option value="">not a ledger table</option>
                    <option value="append_only">ledger, append only</option>
                    <option value="updatable">ledger, updatable</option>
                  </select>
                </td>
                <td>
                  <input
                    type="checkbox"
                    :aria-label="`Leave out ${key(t)}`"
                    :checked="choices[key(t)]?.excluded"
                    @change="setExcluded(t, ($event.target as HTMLInputElement).checked)"
                  />
                </td>
              </tr>
            </tbody>
          </table>
        </TableWrap>
      </template>
    </form>
    <template #footer>
      <button type="button" class="btn" :disabled="start.isPending.value" @click="starting = false">
        Cancel
      </button>
      <button
        type="button"
        class="btn btn-primary"
        :disabled="!canStart || start.isPending.value"
        data-testid="it-save"
        @click="start.mutate()"
      >
        Start the transfer
      </button>
    </template>
  </AppDialog>

  <AppDialog
    v-if="reporting"
    :title="`Progress of ${reporting.databaseName}`"
    @close="reporting = null"
  >
    <QueryBoundary
      :loading="report.isPending.value"
      :error="report.error.value"
      :empty="false"
      @retry="report.refetch()"
    >
      <div v-if="report.data.value" class="stack" data-testid="it-progress">
        <p>
          State <strong>{{ report.data.value.summary.state }}</strong>
          <span v-if="report.data.value.lagBytes !== undefined" data-testid="it-lag">
            , behind by {{ report.data.value.lagBytes }} bytes<template
              v-if="report.data.value.lagSeconds !== undefined"
            >
              ({{ report.data.value.lagSeconds }} s)</template
            ></span
          >.
          <span v-if="report.data.value.retainedBytes !== undefined">
            The source retains {{ report.data.value.retainedBytes }} bytes of WAL for this transfer.
          </span>
        </p>
        <p v-if="report.data.value.verification" data-testid="it-verification">
          Verification ({{ report.data.value.verification }}):
          <template v-if="(report.data.value.differing ?? []).length > 0">
            differs in {{ (report.data.value.differing ?? []).join(', ') }}
          </template>
          <template v-else>no difference</template>
        </p>
        <TableWrap>
          <table class="table">
            <caption class="sr-only">
              Tables of the transfer
            </caption>
            <thead>
              <tr>
                <th scope="col">Table</th>
                <th scope="col">State</th>
                <th scope="col">Rows copied</th>
                <th scope="col">Rows applied</th>
                <th scope="col">Written by</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="t in report.data.value.tables" :key="key(t)">
                <th scope="row">
                  <SafeName :value="key(t)" :max="80" />
                </th>
                <td>
                  {{ t.state ?? '-' }}<span v-if="t.lastCode" class="muted"> {{ t.lastCode }}</span>
                </td>
                <td>{{ t.rowsCopied ?? 0 }}</td>
                <td>{{ t.rowsApplied ?? 0 }}</td>
                <td>
                  {{ pathLabel(t.path) }}
                  <span v-if="t.pathReason" class="muted"> because {{ t.pathReason }}</span>
                </td>
              </tr>
            </tbody>
          </table>
        </TableWrap>
        <p class="muted">
          A table that other tables point at with a foreign key, or that has triggers, is written
          row by row in source order (rowwise); the others are written by key in batches (net).
        </p>
      </div>
    </QueryBoundary>
    <template #footer>
      <button type="button" class="btn" @click="reporting = null">Close</button>
    </template>
  </AppDialog>

  <ConfirmDialog
    v-if="cutting"
    :title="`Cut ${cutting.databaseName} over?`"
    confirm-label="Cut over"
    :busy="cutover.isPending.value"
    :type-to-confirm="CONFIRM_TEXT"
    @cancel="cutting = null"
    @confirm="cutover.mutate(cutting)"
  >
    <p>
      Stop every application that writes to the source first. The transfer then catches up to the
      point where the source stopped, makes the foreign keys, compares the source with this cluster
      and finishes. The database gets its final name only if the comparison agrees.
    </p>
    <fieldset class="stack">
      <legend>Verification (it cannot be skipped)</legend>
      <label class="check">
        <input v-model="verification" type="radio" value="counts" data-testid="it-v-counts" />
        Counts: the rows of every table are counted on both sides.
      </label>
      <label class="check">
        <input v-model="verification" type="radio" value="checksums" data-testid="it-v-checksums" />
        Checksums: also a checksum of every row.
      </label>
      <p v-if="verification === 'checksums'" class="notice tone-warn" role="note">
        Checksums read the whole database twice, on the source and on this cluster. That time is
        downtime: the writers stay stopped until it ends.
      </p>
    </fieldset>
    <label class="check">
      <input v-model="ledger" type="checkbox" data-testid="it-ledger" /> The history of the ledger
      tables starts at the finish (needed when the transfer enables ledger tables)
    </label>
    <label class="stack">
      Foreign keys that may stay NOT VALID when copied rows violate them (names, comma separated)
      <input v-model="notValid" class="input" data-testid="it-notvalid" />
    </label>
    <ProblemNotice v-if="cutover.error.value" :error="cutover.error.value" />
  </ConfirmDialog>

  <ConfirmDialog
    v-if="abandoning"
    :title="`Abandon the transfer of ${abandoning.databaseName}?`"
    confirm-label="Abandon transfer"
    danger
    :busy="abandon.isPending.value"
    @cancel="abandoning = null"
    @confirm="abandon.mutate(abandoning)"
  >
    <p>
      The slot of the transfer on the source is dropped, the publication it made is removed, and the
      private database in this cluster is dropped. The source is not changed otherwise.
    </p>
    <ProblemNotice v-if="abandon.error.value" :error="abandon.error.value" />
  </ConfirmDialog>
</template>

<style scoped>
/* The tables of the dialog can be wider than it is: the name of the table stays in view while the rest scrolls (it was cut off at the left, since a column that took the focus scrolled the box). */
.it-tables th[scope='row'] {
  position: sticky;
  left: 0;
  z-index: 1;
  background: var(--c-surface);
  white-space: nowrap;
}
.it-tables td {
  white-space: nowrap;
}
.it-tables td .error {
  display: block;
  white-space: normal;
  min-width: 14rem;
}
</style>
