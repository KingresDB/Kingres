<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// "Assess a migration" (issue 115, ADR 0087): one read-only report for a set of proposed distribution keys and, optionally, the statements the migration will
// run later. Nothing is distributed and nothing is run. The report groups the blockers by table and object, shows what each fix keeps and what it gives up
// (the ones that weaken a guarantee are marked for a manual review), and gives each statement a verdict from static rules.
import { computed, reactive, ref } from 'vue'
import AppDialog from './AppDialog.vue'
import FormField from './FormField.vue'
import SafeName from './SafeName.vue'
import ProblemNotice from './ProblemNotice.vue'
import { endpoints } from '@/api/endpoints'
import type {
  AssessedStatementInput,
  AssessedTableProposal,
  DistributionAssessment,
  Table,
} from '@/api/types'
import { splitStatements } from '@/lib/assessment'

const props = defineProps<{ databaseName: string; tables: Table[] }>()
const emit = defineEmits<{ close: [] }>()

interface Row {
  key: number
  table: string // schema.table
  method: 'hash' | 'reference'
  column: string
}
let next = 0
const rows = reactive<Row[]>([{ key: next++, table: '', method: 'hash', column: '' }])
const statementsText = ref('')
const defaultSchema = ref('public')
const result = ref<DistributionAssessment | null>(null)
const error = ref<unknown>(null)
const running = ref(false)

const plain = computed(() =>
  props.tables.filter(
    (t) => !t.classes.includes('distributed') && !t.classes.includes('reference'),
  ),
)
function addPlain(): void {
  const have = new Set(rows.map((r) => r.table))
  for (const t of plain.value) {
    const q = `${t.schema}.${t.name}`
    if (!have.has(q)) rows.push({ key: next++, table: q, method: 'hash', column: '' })
  }
  if (rows.length > 1 && rows[0]?.table === '') rows.shift()
}
function addRow(): void {
  rows.push({ key: next++, table: '', method: 'hash', column: '' })
}
function removeRow(i: number): void {
  rows.splice(i, 1)
}

function proposals(): { items: AssessedTableProposal[]; error: string } {
  const items: AssessedTableProposal[] = []
  for (const r of rows) {
    if (r.table.trim() === '') continue
    const dot = r.table.indexOf('.')
    if (dot < 1 || dot === r.table.length - 1)
      return { items, error: `"${r.table}" is not written as schema.table.` }
    const p: AssessedTableProposal = {
      schema: r.table.slice(0, dot),
      table: r.table.slice(dot + 1),
      method: r.method,
    }
    if (r.method === 'hash') {
      if (r.column.trim() === '')
        return { items, error: `Name the distribution column of ${r.table}.` }
      p.distributionColumn = r.column.trim()
    }
    items.push(p)
  }
  if (items.length === 0) return { items, error: 'Propose at least one table.' }
  return { items, error: '' }
}
const form = computed(() => proposals())

async function run(): Promise<void> {
  if (form.value.error) return
  running.value = true
  error.value = null
  const statements: AssessedStatementInput[] = splitStatements(statementsText.value).map(
    (sql, i) => ({ id: `s${i + 1}`, sql }),
  )
  try {
    result.value = await endpoints.assessDistribution(props.databaseName, {
      tables: form.value.items,
      ...(statements.length > 0 ? { statements } : {}),
      ...(defaultSchema.value !== 'public' && defaultSchema.value !== ''
        ? { defaultSchema: defaultSchema.value }
        : {}),
    })
  } catch (e) {
    result.value = null
    error.value = e
  } finally {
    running.value = false
  }
}

function download(): void {
  if (!result.value) return
  const blob = new Blob([JSON.stringify(result.value, null, 2) + '\n'], {
    type: 'application/json',
  })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = `${props.databaseName}-assessment.json`
  a.click()
  URL.revokeObjectURL(url)
}
</script>

<template>
  <AppDialog title="Assess a migration" wide @close="emit('close')">
    <p>
      Checks a set of proposed distribution keys and the statements that follow, in one pass. It
      <strong>reads only</strong>: no table is distributed and no statement is run. The statement
      check uses static rules: a statement marked <em>unknown</em> needs a rehearsal.
    </p>
    <fieldset class="stack" data-testid="assess-tables">
      <legend>Tables and keys</legend>
      <div v-for="(r, i) in rows" :key="r.key" class="row" :data-testid="`assess-row-${i}`">
        <FormField v-slot="slot" label="Table (schema.table)">
          <input v-bind="slot" v-model="r.table" list="assess-plain" autocomplete="off" />
        </FormField>
        <FormField v-slot="slot" label="Method">
          <select v-bind="slot" v-model="r.method">
            <option value="hash">Hash (distributed)</option>
            <option value="reference">Reference (a copy on every server)</option>
          </select>
        </FormField>
        <FormField v-if="r.method === 'hash'" v-slot="slot" label="Distribution column">
          <input v-bind="slot" v-model="r.column" autocomplete="off" />
        </FormField>
        <button type="button" class="btn" :disabled="rows.length === 1" @click="removeRow(i)">
          Remove
        </button>
      </div>
      <datalist id="assess-plain">
        <option
          v-for="t in plain"
          :key="`${t.schema}.${t.name}`"
          :value="`${t.schema}.${t.name}`"
        />
      </datalist>
      <div class="row">
        <button type="button" class="btn" @click="addRow">Add a table</button>
        <button type="button" class="btn" data-testid="assess-add-plain" @click="addPlain">
          Add every table that is not distributed
        </button>
      </div>
    </fieldset>
    <FormField
      v-slot="slot"
      label="Planned statements (optional, separated by semicolons)"
      hint="The statements the migration will run later. They are judged against the tables as they would be after the migration."
    >
      <textarea v-bind="slot" v-model="statementsText" rows="5" data-testid="assess-statements" />
    </FormField>
    <FormField v-slot="slot" label="Schema of a table written without one">
      <input v-bind="slot" v-model="defaultSchema" autocomplete="off" />
    </FormField>
    <p v-if="form.error" class="muted" data-testid="assess-form-error">{{ form.error }}</p>
    <ProblemNotice v-if="error" :error="error" />

    <section v-if="result" aria-labelledby="assess-h" class="stack" data-testid="assess-result">
      <h3 id="assess-h">
        {{
          result.verdict === 'ready'
            ? 'Ready'
            : result.verdict === 'needsReview'
              ? 'Needs a review: something could not be decided'
              : 'Changes are needed'
        }}
      </h3>
      <p data-testid="assess-summary">
        {{ result.summary.tables }} table(s): {{ result.summary.tablesReady }} ready,
        {{ result.summary.tablesBlocked }} blocked, {{ result.summary.blockers }} blocker(s).
        <span v-if="result.summary.weakeningChanges > 0">
          {{ result.summary.weakeningChanges }} possible fix(es) would weaken a guarantee and need a
          manual review.
        </span>
        <span v-if="result.summary.statements > 0">
          {{ result.summary.statements }} statement(s):
          {{ result.summary.statementsRefused }} refused,
          {{ result.summary.statementsToRehearse }} to rehearse.
        </span>
        <span v-if="result.summary.findingsToReview > 0">
          {{ result.summary.findingsToReview }} finding(s) could not be decided.
        </span>
        Names without a schema were read in {{ result.defaultSchema }}.
      </p>
      <article v-for="t in result.tables" :key="`${t.schema}.${t.table}`" class="stack">
        <h4>
          <SafeName :value="`${t.schema}.${t.table}`" />
          <span class="muted">
            {{ t.method }}{{ t.distributionColumn ? ` on ${t.distributionColumn}` : '' }}:
          </span>
          <strong>{{ t.status }}</strong>
        </h4>
        <ul>
          <template v-for="g in t.groups" :key="g.object">
            <li v-for="(f, fi) in g.findings" :key="`${g.object}/${f.code}/${fi}`">
              <strong>{{ f.severity }}</strong> <code>{{ f.code }}</code> on
              <SafeName :value="g.object" /> ({{ g.objectKind }}): {{ f.message }}
              <span v-if="f.nextStep" class="muted"> Next: {{ f.nextStep }}</span>
            </li>
          </template>
        </ul>
        <ul v-if="t.alternatives.length > 0" :aria-label="`Options for ${t.table}`">
          <li
            v-for="(a, i) in t.alternatives"
            :key="i"
            :data-testid="a.preservesGuarantees ? 'assess-keeps' : 'assess-weakens'"
          >
            <strong v-if="a.preservesGuarantees">Keeps every guarantee:</strong>
            <strong v-else-if="a.weakens.length > 0"
              >Weakens {{ a.weakens.join(', ') }}, needs a manual review:</strong
            >
            <strong v-else>Needs a manual review:</strong>
            {{ a.description }}
          </li>
        </ul>
      </article>
      <table v-if="result.statements.length > 0" data-testid="assess-statement-table">
        <caption>
          Planned statements
        </caption>
        <thead>
          <tr>
            <th scope="col">#</th>
            <th scope="col">Verdict</th>
            <th scope="col">Table</th>
            <th scope="col">Why</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="s in result.statements" :key="s.index">
            <td>{{ s.id ?? s.index + 1 }}</td>
            <td>{{ s.verdict }}</td>
            <td>{{ s.table ?? '' }}</td>
            <td>
              {{ s.message }} <span v-if="s.nextStep" class="muted">{{ s.nextStep }}</span>
            </td>
          </tr>
        </tbody>
      </table>
    </section>

    <template #footer>
      <button type="button" class="btn" @click="emit('close')">Close</button>
      <button
        v-if="result"
        type="button"
        class="btn"
        data-testid="assess-download"
        @click="download"
      >
        Download the report (JSON)
      </button>
      <button
        type="button"
        class="btn primary"
        data-testid="assess-run"
        :disabled="running || form.error !== ''"
        @click="run"
      >
        {{ running ? 'Assessing...' : 'Assess' }}
      </button>
    </template>
  </AppDialog>
</template>
