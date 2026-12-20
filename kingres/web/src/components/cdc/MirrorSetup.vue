<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The guided set-up of a mirror, in steps: (1) the source, saved and tested; (2) the tables and what each becomes; (3) the snapshot, what
// to do with a blocked table and with a truncate (decision P25-6: block by default); (4) the preflight report with its blockers and
// acknowledgements, read before anything is started; (5) the review with the cost in plain words and the start. The mirror is a draft from
// the end of step 3: the choices of step 3 are fixed by then (a truncate choice of a running mirror is changed on its page).
import { isInternalDatabase } from '@/lib/databaseNames'
import { computed, reactive, ref, watch } from 'vue'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { RouterLink } from 'vue-router'
import FormField from '@/components/FormField.vue'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import RemedyLink from '@/components/RemedyLink.vue'
import CreateDatabaseDialog from '@/components/CreateDatabaseDialog.vue'
import SafeName from '@/components/SafeName.vue'
import { safeText } from '@/lib/safe-text'
import TableWrap from '@/components/TableWrap.vue'
import TaskProgress from '@/components/TaskProgress.vue'
import SourceForm from './SourceForm.vue'
import ReferenceNote from './ReferenceNote.vue'
import { endpoints } from '@/api/endpoints'
import { keys, useCdcAsk, useDatabases, useUnmanagedDatabases } from '@/api/queries'
import { useSessionStore } from '@/stores/session'
import { useTaskAction } from '@/composables/useTask'
import { formatBytes, formatDuration } from '@/lib/format'
import {
  HEARTBEAT_TABLE_RE,
  TRUNCATE_EXPLAIN,
  heartbeatStatements,
  kindLabel,
  readPreflight,
  truncatesReported,
} from '@/lib/cdc'
import type { CdcMirror, CdcSource } from '@/api/types'
import type { components } from '@/api/schema'

const props = defineProps<{
  /** A mirror that was saved and not started (a draft, or ready): the guide goes on from its check, with the same steps 4 and 5. */
  resume?: CdcMirror
}>()
const emit = defineEmits<{ close: [] }>()
const client = useQueryClient()

const STEPS = ['Source', 'Tables', 'Choices', 'Check', 'Review and start']
const step = ref(1)

// 1. the source
const ask = useCdcAsk()
const sources = useQuery({
  queryKey: keys.cdcSources,
  queryFn: endpoints.listCdcSources,
  enabled: ask,
})
const sourceId = ref<number | ''>('')
const addingSource = ref(false)
const source = computed<CdcSource | undefined>(() =>
  sources.data.value?.items.find((s) => s.sourceId === sourceId.value),
)
const testResult = ref<components['schemas']['CdcSourceTest'] | null>(null)
const testError = ref<unknown>(null)
const testing = ref(false)
async function runTest(): Promise<void> {
  if (!source.value) return
  testing.value = true
  testError.value = null
  try {
    testResult.value = await endpoints.testCdcSource(source.value.sourceId)
    await client.invalidateQueries({ queryKey: keys.cdcSources })
  } catch (e) {
    testError.value = e
  } finally {
    testing.value = false
  }
}
watch(sourceId, () => {
  testResult.value = null
})
function sourceSaved(s: CdcSource): void {
  addingSource.value = false
  sourceId.value = s.sourceId
}

// 2. the tables
interface Row {
  schema: string
  table: string
  kind: components['schemas']['CdcTableKind']
}
const rows = ref<Row[]>([{ schema: '', table: '', kind: 'local' }])
const filled = computed(() => rows.value.filter((r) => r.schema.trim() && r.table.trim()))
const hasReference = computed(() => filled.value.some((r) => r.kind === 'reference'))
const databases = useDatabases()
const name = ref('')
const target = ref('')
/** The dialog that creates the missing target database without leaving the guide. */
const creatingDb = ref(false)
function databaseCreated(name: string): void {
  creatingDb.value = false
  target.value = name
}
// A database that SQL made is a valid target too (the service role connects to any database by name): the check knows those names when the person may list them;
// otherwise it cannot tell and leaves the answer to the preflight of the server.
const session = useSessionStore()
const unmanaged = useUnmanagedDatabases(() => session.can('listUnmanagedDatabases'))
const targetKnown = computed(() => {
  const n = target.value.trim()
  if (databases.data.value?.items.some((d) => d.name === n)) return true
  if (!session.can('listUnmanagedDatabases') || !unmanaged.data.value) return true
  return unmanaged.data.value.items.some((d) => d.name === n)
})
const nameCase = ref<'lower' | 'exact'>('lower')

// 3. the choices
const choices = reactive({
  snapshotMode: 'auto' as 'auto' | 'initial' | 'incremental',
  onBlockedTable: 'pause' as 'pause' | 'skip',
  onTruncate: 'block' as 'block' | 'apply',
})

// 3b. a Db2 source: the heartbeat table that the administrator of the source made (decision P25-19)
const heartbeat = reactive({ table: '', seconds: '' })
const isDb2 = computed(() => source.value?.kind === 'db2')
const heartbeatTable = computed(() => heartbeat.table.trim())
const heartbeatSeconds = computed(() =>
  heartbeat.seconds.trim() === '' ? null : Number(heartbeat.seconds),
)
const heartbeatError = computed(() => {
  if (!isDb2.value) return ''
  if (heartbeatTable.value && !HEARTBEAT_TABLE_RE.test(heartbeatTable.value))
    return 'Write the heartbeat table as SCHEMA.TABLE in upper case.'
  if (
    heartbeatSeconds.value !== null &&
    (!Number.isInteger(heartbeatSeconds.value) ||
      heartbeatSeconds.value < 1 ||
      heartbeatSeconds.value > 300)
  )
    return 'The seconds between two heartbeat rows are a whole number from 1 to 300.'
  if (heartbeatSeconds.value !== null && !heartbeatTable.value)
    return 'Name the heartbeat table, or leave the seconds empty.'
  return ''
})

// 4. the draft and the preflight
const mirror = ref<CdcMirror | null>(null)
const createError = ref<unknown>(null)
const creating = ref(false)
const mirrorQuery = useQuery({
  queryKey: computed(() => ['cdcSetupMirror', mirror.value?.mirrorId ?? 0]),
  queryFn: () => endpoints.getCdcMirror(mirror.value!.mirrorId),
  enabled: computed(() => mirror.value !== null),
  refetchInterval: 1000,
})
const current = computed(() => mirrorQuery.data.value ?? mirror.value)
const report = computed(() => (current.value ? readPreflight(current.value) : null))
const checking = useTaskAction<void>(() => endpoints.preflightCdcMirror(mirror.value!.mirrorId), {
  invalidate: () => [keys.cdcMirrors, ['cdcSetupMirror']],
})
const acked = ref<string[]>([])
/** The tables of a mirror that is taken up again (the review lists them). */
const resumedTables = ref<string[]>([])
if (props.resume) {
  const r = props.resume
  sourceId.value = r.sourceId
  name.value = r.name
  target.value = r.databaseName
  mirror.value = r
  step.value = 4
  void checking.run()
  endpoints
    .listCdcMirrorTables(r.mirrorId)
    .then((t) => {
      resumedTables.value = t.items.map((x) => `${x.sourceSchema}.${x.sourceTable}`)
    })
    .catch(() => undefined)
}

async function createDraft(): Promise<void> {
  creating.value = true
  createError.value = null
  try {
    const tables = filled.value.map((r) => ({
      sourceSchema: r.schema.trim(),
      sourceTable: r.table.trim(),
      kind: r.kind,
    }))
    mirror.value = await endpoints.createCdcMirror({
      name: name.value.trim(),
      sourceId: Number(sourceId.value),
      databaseName: target.value.trim(),
      nameCase: nameCase.value,
      onTruncate: choices.onTruncate,
      onBlockedTable: choices.onBlockedTable,
      snapshotMode: choices.snapshotMode,
      ...(isDb2.value && heartbeatTable.value
        ? {
            options: {
              heartbeatTable: heartbeatTable.value,
              ...(heartbeatSeconds.value !== null
                ? { heartbeatTableSeconds: heartbeatSeconds.value }
                : {}),
            },
          }
        : {}),
      tables,
    })
    await client.invalidateQueries({ queryKey: keys.cdcMirrors })
    step.value = 4
    await checking.run()
  } catch (e) {
    createError.value = e
  } finally {
    creating.value = false
  }
}
function recheck(): void {
  acked.value = []
  void checking.run()
}

// 5. the start
const starting = useTaskAction<void>(
  () =>
    endpoints.startCdcMirror(mirror.value!.mirrorId, {
      preflightDigest: report.value!.digest,
      acknowledge: acked.value,
    }),
  { invalidate: () => [keys.cdcMirrors, keys.cdcMirror(mirror.value?.mirrorId ?? 0)] },
)
const needed = computed(() => report.value?.acknowledgements.map((a) => a.code) ?? [])
const allAcked = computed(() => needed.value.every((c) => acked.value.includes(c)))
const blocked = computed(() => (report.value?.blockers.length ?? 0) > 0)
const truncateApplies = computed(() =>
  current.value ? truncatesReported(current.value, source.value) : true,
)

const step1Ok = computed(() => Boolean(source.value))
const step2Errors = computed(() => {
  const e: string[] = []
  if (!name.value.trim()) e.push('Give the mirror a name.')
  if (!target.value.trim()) e.push('Choose the target database of this cluster.')
  else if (databases.data.value && !targetKnown.value)
    e.push(
      `The database ${target.value.trim()} does not exist in this cluster. Create it first (the button below opens the form here): the mirror does not create it, and a mirror whose target is missing fails when it starts.`,
    )
  if (filled.value.length === 0) e.push('Name at least one table.')
  return e
})
const submitted2 = ref(false)
function next2(): void {
  submitted2.value = true
  if (step2Errors.value.length === 0) step.value = 3
}
</script>

<template>
  <section class="card stack" aria-labelledby="ms-h" data-testid="mirror-setup">
    <div class="row-between">
      <h2 id="ms-h">Set up a mirror</h2>
      <button type="button" class="btn" data-testid="ms-close" @click="emit('close')">Close</button>
    </div>
    <ol class="row" style="list-style: none; padding: 0; margin: 0" aria-label="Steps">
      <li
        v-for="(s, i) in STEPS"
        :key="s"
        :aria-current="step === i + 1 ? 'step' : undefined"
        :data-testid="`ms-step-${i + 1}`"
      >
        <strong v-if="step === i + 1">{{ i + 1 }}. {{ s }}</strong>
        <span v-else class="muted">{{ i + 1 }}. {{ s }}</span>
      </li>
    </ol>

    <!-- 1 -->
    <div v-if="step === 1" class="stack" data-testid="ms-source">
      <h3>The source</h3>
      <p class="muted">
        Choose a source that you saved, or add one. Its password is typed once and never shown
        again. Test it before you go on.
      </p>
      <SourceForm v-if="addingSource" @cancel="addingSource = false" @saved="sourceSaved" />
      <template v-else>
        <FormField v-slot="slot" label="Source">
          <select v-bind="slot" v-model="sourceId" class="input" data-testid="ms-source-select">
            <option value="">Choose a source</option>
            <option
              v-for="s in sources.data.value?.items ?? []"
              :key="s.sourceId"
              :value="s.sourceId"
            >
              {{ safeText(s.name, 80) }} ({{ kindLabel(s.kind) }})
            </option>
          </select>
        </FormField>
        <div class="row">
          <button
            type="button"
            class="btn"
            data-testid="ms-add-source"
            @click="addingSource = true"
          >
            Add a source
          </button>
          <GateButton
            op="testCdcSource"
            :disabled="!source || testing"
            data-testid="ms-test"
            @click="runTest"
          >
            Test the source
          </GateButton>
        </div>
        <ProblemNotice v-if="testError" :error="testError" />
        <div v-if="testResult" role="status" data-testid="ms-test-result">
          <p>
            Test result: <strong>{{ testResult.code }}</strong>
          </p>
          <ul>
            <li v-for="c in testResult.checks" :key="`${c.name}${c.serverId ?? ''}`">
              {{ c.ok ? 'Passed' : 'Failed' }}: <SafeName :value="c.name" kind="text" :max="80" />
            </li>
          </ul>
        </div>
        <div class="row">
          <button
            type="button"
            class="btn btn-primary"
            :aria-disabled="!step1Ok ? 'true' : undefined"
            data-testid="ms-next-1"
            @click="step1Ok && (step = 2)"
          >
            Next: the tables
          </button>
        </div>
      </template>
    </div>

    <!-- 2 -->
    <div v-else-if="step === 2" class="stack" data-testid="ms-tables">
      <h3>The tables</h3>
      <FormField v-slot="slot" label="Name of the mirror" required>
        <input v-bind="slot" v-model="name" class="input" data-testid="ms-name" />
      </FormField>
      <FormField v-slot="slot" label="Target database of this cluster" required>
        <input
          v-bind="slot"
          v-model="target"
          class="input"
          list="ms-databases"
          data-testid="ms-target"
        />
        <datalist id="ms-databases">
          <option
            v-for="d in (databases.data.value?.items ?? []).filter(
              (x) => !isInternalDatabase(x.name),
            )"
            :key="d.name"
            :value="d.name"
          />
          <option
            v-for="d in unmanaged.data.value?.items ?? []"
            :key="'u-' + d.name"
            :value="d.name"
          />
        </datalist>
      </FormField>
      <FormField v-slot="slot" label="Names in the target">
        <select v-bind="slot" v-model="nameCase" class="input">
          <option value="lower">Fold to lower case</option>
          <option value="exact">Keep the case of the source</option>
        </select>
      </FormField>
      <TableWrap>
        <table class="table">
          <caption>
            Tables to mirror
          </caption>
          <thead>
            <tr>
              <th scope="col">Schema of the source</th>
              <th scope="col">Table of the source</th>
              <th scope="col">Kind in the target</th>
              <th scope="col"><span class="sr-only">Remove</span></th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="(r, i) in rows" :key="i">
              <td>
                <input
                  v-model="r.schema"
                  class="input"
                  :aria-label="`Schema of table ${i + 1}`"
                  :data-testid="`ms-schema-${i}`"
                />
              </td>
              <td>
                <input
                  v-model="r.table"
                  class="input"
                  :aria-label="`Table ${i + 1}`"
                  :data-testid="`ms-table-${i}`"
                />
              </td>
              <td>
                <select
                  v-model="r.kind"
                  class="input"
                  :aria-label="`Kind of table ${i + 1}`"
                  :data-testid="`ms-kind-${i}`"
                >
                  <option value="local">Local table</option>
                  <option value="distributed">Distributed table</option>
                  <option value="reference">Reference table</option>
                  <option value="schema">Table of a distributed schema</option>
                </select>
              </td>
              <td>
                <button
                  type="button"
                  class="btn btn-small"
                  :disabled="rows.length === 1"
                  @click="rows.splice(i, 1)"
                >
                  Remove
                </button>
              </td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
      <ReferenceNote v-if="hasReference" />
      <div class="row">
        <button
          type="button"
          class="btn"
          data-testid="ms-add-row"
          @click="rows.push({ schema: '', table: '', kind: 'local' })"
        >
          Add a table
        </button>
      </div>
      <ul v-if="submitted2 && step2Errors.length" class="field-error" role="alert">
        <li v-for="e in step2Errors" :key="e">{{ e }}</li>
      </ul>
      <p
        v-if="submitted2 && databases.data.value && !targetKnown"
        class="muted"
        data-testid="ms-create-database"
      >
        <!-- the step is taken here, in a dialog over the guide: the guide keeps every answer and the new
             database becomes its target -->
        <GateButton
          op="createDatabase"
          small
          data-testid="ms-create-database-open"
          @click="creatingDb = true"
          >Create the database {{ target.trim() }}</GateButton
        >
        <RemedyLink
          v-if="!session.can('createDatabase')"
          :remedy="{
            label: 'Creating a database',
            to: { name: 'databases' },
            op: 'createDatabase',
          }"
        />
      </p>
      <div class="row">
        <button type="button" class="btn" @click="step = 1">Back</button>
        <button type="button" class="btn btn-primary" data-testid="ms-next-2" @click="next2">
          Next: the choices
        </button>
      </div>
    </div>

    <!-- 3 -->
    <div v-else-if="step === 3" class="stack" data-testid="ms-choices">
      <h3>The copy and the truncate choice</h3>
      <FormField v-slot="slot" label="How the first copy is made">
        <select v-bind="slot" v-model="choices.snapshotMode" class="input">
          <option value="auto">Automatic (incremental for a big table)</option>
          <option value="initial">Initial: one consistent point, then the stream</option>
          <option value="incremental">
            Incremental: chunks between watermarks, the stream goes on
          </option>
        </select>
      </FormField>
      <FormField v-slot="slot" label="When a table gets blocked">
        <select
          v-bind="slot"
          v-model="choices.onBlockedTable"
          class="input"
          data-testid="ms-blocked"
        >
          <option value="pause">Pause the whole mirror (default)</option>
          <option value="skip">
            Skip the events of the table and carry on (the mirror is degraded)
          </option>
        </select>
      </FormField>
      <fieldset class="stack">
        <legend>When the source truncates a table: block it and ask / apply it</legend>
        <label class="check">
          <input
            v-model="choices.onTruncate"
            type="radio"
            value="block"
            data-testid="ms-trunc-block"
          />
          <span>
            <strong>Block it and ask (default).</strong>
            {{ TRUNCATE_EXPLAIN.block }} Choose "apply" for a source that reloads tables.
          </span>
        </label>
        <label class="check">
          <input
            v-model="choices.onTruncate"
            type="radio"
            value="apply"
            data-testid="ms-trunc-apply"
          />
          <span>
            <strong>Apply it.</strong>
            {{ TRUNCATE_EXPLAIN.apply }}
          </span>
        </label>
        <p class="muted">
          You can change this on the mirror's page at any time, also while it runs, and each table
          can have its own value there.
        </p>
      </fieldset>
      <fieldset v-if="isDb2" class="stack" data-testid="ms-heartbeat">
        <legend>The heartbeat table of the Db2 source</legend>
        <p class="muted">
          The Db2 connector ends a transaction only when the next one starts, so on a quiet source
          the newest transaction would not arrive, a first copy would not end, and a cutover could
          not verify the last transaction. The administrator of the source makes a small table with
          capture on; the connector updates one row of it every few seconds. The table is never
          mirrored, never counted as a writer and never compared. The product makes nothing at the
          source.
        </p>
        <FormField v-slot="slot" label="Heartbeat table (SCHEMA.TABLE, upper case)">
          <input
            v-bind="slot"
            v-model="heartbeat.table"
            class="input"
            placeholder="SRC.KINGRES_HB"
            data-testid="ms-hb-table"
          />
        </FormField>
        <FormField v-slot="slot" label="Seconds between two heartbeat rows (1 to 300, default 5)">
          <input
            v-bind="slot"
            v-model="heartbeat.seconds"
            class="input"
            inputmode="numeric"
            data-testid="ms-hb-seconds"
          />
        </FormField>
        <p v-if="heartbeatError" class="field-error" role="alert" data-testid="ms-hb-error">
          {{ heartbeatError }}
        </p>
        <template v-else-if="heartbeatTable">
          <p>
            The administrator of the source runs this once (the check of the next step tells what is
            missing). The start needs the acknowledgement
            <code>connector_writes:db2</code>.
          </p>
          <pre v-for="st in heartbeatStatements(heartbeatTable)" :key="st" class="mono">{{
            st
          }}</pre>
        </template>
        <p v-else class="notice tone-warn" data-testid="ms-hb-none">
          Without a heartbeat table the newest transaction of a quiet Db2 source is not delivered
          until another transaction commits.
        </p>
      </fieldset>
      <ProblemNotice v-if="createError" :error="createError" />
      <div class="row">
        <button type="button" class="btn" :disabled="creating" @click="step = 2">Back</button>
        <GateButton
          op="createCdcMirror"
          variant="primary"
          :disabled="creating || heartbeatError !== ''"
          data-testid="ms-create"
          @click="createDraft"
        >
          Save the draft and check it
        </GateButton>
      </div>
    </div>

    <!-- 4 -->
    <div v-else-if="step === 4" class="stack" data-testid="ms-check">
      <h3>The check of the source and the target</h3>
      <p class="muted">
        The check only reads. The statements below are for the administrator of the source: the
        product never runs them.
      </p>
      <ProblemNotice v-if="checking.error.value" :error="checking.error.value" />
      <TaskProgress v-if="checking.task.value" :task="checking.task.value" />
      <template v-if="report && !checking.isActive.value">
        <div v-if="report.blockers.length" class="stack" data-testid="ms-blockers">
          <h4>Blockers</h4>
          <ul>
            <li v-for="b in report.blockers" :key="b.code" class="notice tone-danger">
              <strong>{{ b.code }}</strong>: {{ b.text }}
              <pre v-for="s in b.statements" :key="s" class="mono">{{ s }}</pre>
            </li>
          </ul>
          <button type="button" class="btn" data-testid="ms-recheck" @click="recheck">
            Check again
          </button>
        </div>
        <p v-else class="notice tone-ok" role="status" data-testid="ms-nothing-blocks">
          <span aria-hidden="true">&#10003;</span> Nothing blocks the mirror.
        </p>
        <fieldset v-if="report.acknowledgements.length" class="stack" data-testid="ms-acks">
          <legend>What you must acknowledge</legend>
          <label v-for="a in report.acknowledgements" :key="a.code" class="check">
            <input
              v-model="acked"
              type="checkbox"
              :value="a.code"
              :data-testid="`ms-ack-${a.code}`"
            />
            <span>
              <code>{{ a.code }}</code>: {{ a.text }}
            </span>
          </label>
        </fieldset>
        <ul v-if="report.notes.length" data-testid="ms-notes">
          <li v-for="n in report.notes" :key="n">{{ n }}</li>
        </ul>
        <p v-if="report.estimates.copyBytes !== null" class="muted">
          The first copy reads about {{ formatBytes(report.estimates.copyBytes)
          }}<template v-if="report.estimates.seconds !== null"
            >, about {{ formatDuration(report.estimates.seconds) }}</template
          >.
        </p>
      </template>
      <div class="row">
        <button
          type="button"
          class="btn btn-primary"
          :aria-disabled="!report || blocked || checking.isActive.value ? 'true' : undefined"
          data-testid="ms-next-4"
          @click="report && !blocked && !checking.isActive.value && (step = 5)"
        >
          Next: review
        </button>
      </div>
    </div>

    <!-- 5 -->
    <div v-else class="stack" data-testid="ms-review">
      <h3>Review and start</h3>
      <dl class="kv">
        <dt>Mirror</dt>
        <dd><SafeName :value="name" :max="60" /></dd>
        <dt>Source</dt>
        <dd>
          <SafeName :value="source?.name ?? ''" :max="60" /> ({{
            source ? kindLabel(source.kind) : ''
          }})
        </dd>
        <dt>Target database</dt>
        <dd><SafeName :value="target" :max="60" /></dd>
        <dt>Tables</dt>
        <dd>
          <template v-for="(r, n) in filled" :key="n"
            ><template v-if="n > 0">, </template
            ><SafeName :value="`${r.schema}.${r.table}`" :max="80"
          /></template>
          <template v-for="(t, n) in filled.length === 0 ? resumedTables : []" :key="t"
            ><template v-if="n > 0">, </template><SafeName :value="t" :max="80"
          /></template>
        </dd>
        <dt>On a truncate</dt>
        <dd>
          <template v-if="truncateApplies">{{
            choices.onTruncate === 'block' ? 'block it and ask' : 'apply it'
          }}</template>
          <template v-else
            >not applicable: the connector of this source reports no truncates</template
          >
        </dd>
      </dl>
      <ReferenceNote v-if="hasReference" />
      <h4>What this costs</h4>
      <ul data-testid="ms-cost">
        <li>
          The four kinds read through Debezium need a Java runtime on every server that can lead; it
          comes with the optional package kingres-cdc.
        </li>
        <li>
          The mirror's tables are read-only for everybody but the mirror, but the guard cannot bind
          a superuser.
        </li>
        <li>
          The log of the source is the clock: if the mirror is paused or behind for longer than the
          source keeps its log, the position is lost and the tables are copied again.
        </li>
        <li>A table of the source that changes its structure is blocked until you decide it.</li>
      </ul>
      <ProblemNotice v-if="starting.error.value" :error="starting.error.value" />
      <TaskProgress v-if="starting.task.value" :task="starting.task.value" />
      <p
        v-if="starting.state.value === 'done'"
        class="notice tone-ok"
        role="status"
        data-testid="ms-started"
      >
        <span aria-hidden="true">&#10003;</span> The mirror is running.
        <RouterLink v-if="mirror" :to="{ name: 'mirror', params: { id: mirror.mirrorId } }"
          >Open it</RouterLink
        >
      </p>
      <div class="row">
        <button type="button" class="btn" :disabled="starting.isBusy.value" @click="step = 4">
          Back
        </button>
        <span v-if="!allAcked" class="muted" data-testid="ms-start-wait">
          Acknowledge every item of the check first (Back).
        </span>
        <GateButton
          op="startCdcMirror"
          variant="primary"
          :disabled="!allAcked || starting.isBusy.value || starting.state.value === 'done'"
          :blocked-reason="allAcked ? '' : 'Acknowledge every item of the check first.'"
          data-testid="ms-start"
          @click="starting.run()"
        >
          Start the mirror
        </GateButton>
      </div>
    </div>
    <CreateDatabaseDialog
      v-if="creatingDb"
      :initial-name="target.trim()"
      @close="creatingDb = false"
      @done="databaseCreated"
    />
  </section>
</template>
