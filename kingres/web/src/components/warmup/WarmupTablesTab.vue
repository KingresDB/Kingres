<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The warm tables (design section 18, the Tables tab): the list with the state of each table on every instance, the add dialog with the
// preview before it saves (the budget of every instance), pause, warm now and remove. The part "warm tables" must be on.
import WarmupPartOff from './WarmupPartOff.vue'
import { computed, ref, watch } from 'vue'
import { useMutation } from '@tanstack/vue-query'
import { RouterLink } from 'vue-router'
import AppDialog from '../AppDialog.vue'
import ConfirmDialog from '../ConfirmDialog.vue'
import FormField from '../FormField.vue'
import GateButton from '../GateButton.vue'
import ProblemNotice from '../ProblemNotice.vue'
import QueryBoundary from '../QueryBoundary.vue'
import TableWrap from '../TableWrap.vue'
import { endpoints } from '@/api/endpoints'
import { fetchAllPages } from '@/api/queries'
import { formatBytes, formatDateTime } from '@/lib/format'
import {
  useRefreshWarmup,
  useWarmupParts,
  useWarmupQuery,
  warmupKeys,
} from '@/composables/useWarmup'
import type { components } from '@/api/schema'

type Policy = components['schemas']['WarmPolicy']
type Options = components['schemas']['WarmPolicyOptions']

const { part } = useWarmupParts()
const on = part('keeper')
const manual = part('manual')
const list = useWarmupQuery(
  warmupKeys.tables,
  () => fetchAllPages((cursor) => endpoints.listWarmTables({ limit: 200, cursor })),
  on,
)
const refresh = useRefreshWarmup()
const error = ref<unknown>(null)
const open = ref<string | null>(null)

const STATE: Record<string, string> = {
  unknown: 'unknown',
  off: 'paused',
  absent: 'not on this instance',
  warming: 'warming',
  warm: 'warm',
  belowTarget: 'below target',
  overBudget: 'over budget',
  waiting: 'waiting',
  tableMissing: 'table missing',
  tableChanged: 'table changed',
  failed: 'failed',
}

// --- the add and edit dialog
const adding = ref<Policy | 'new' | null>(null)
const form = ref({ database: '', schema: 'public', table: '' })
const opts = ref<Options>({
  enabled: true,
  indexes: true,
  toast: false,
  newestPartitions: null,
  priority: 100,
  targetPercent: 95,
  standbys: null,
})
const preview = ref<Awaited<ReturnType<typeof endpoints.previewWarmPolicy>> | null>(null)
const formError = ref<unknown>(null)

function startAdd(p?: Policy): void {
  adding.value = p ?? 'new'
  preview.value = null
  formError.value = null
  if (p) {
    form.value = { database: p.database, schema: p.schema, table: p.table }
    opts.value = { ...p.options }
  } else {
    form.value = { database: '', schema: 'public', table: '' }
    opts.value = {
      enabled: true,
      indexes: true,
      toast: false,
      newestPartitions: null,
      priority: 100,
      targetPercent: 95,
      standbys: null,
    }
  }
}
// A preview belongs to the options and the table it was made for: when either changes, "Save" waits for a new one.
watch(
  [opts, form],
  () => {
    preview.value = null
  },
  { deep: true },
)
const formReady = computed(
  () => form.value.database !== '' && form.value.schema !== '' && form.value.table !== '',
)

/**
 * The options as the contract takes them. An emptied number field of the form (`v-model.number`) holds '', not null: the
 * field "Newest partitions" says that empty is all, which the contract writes as null.
 */
function optionsToSend(): Options {
  const o = opts.value
  const blank = (v: unknown): boolean => v === '' || v === undefined
  return { ...o, newestPartitions: blank(o.newestPartitions) ? null : o.newestPartitions }
}

const doPreview = useMutation({
  mutationFn: () =>
    endpoints.previewWarmPolicy(form.value.database, form.value.schema, form.value.table, {
      options: optionsToSend(),
    }),
  onSuccess: (r) => {
    preview.value = r
    formError.value = null
  },
  onError: (e) => {
    preview.value = null
    formError.value = e
  },
})
const save = useMutation({
  mutationFn: () => {
    const edit = adding.value !== 'new' && adding.value !== null ? adding.value : null
    return endpoints.putWarmPolicy(form.value.database, form.value.schema, form.value.table, {
      options: optionsToSend(),
      ...(edit ? { revision: edit.revision } : {}),
    })
  },
  onSuccess: () => {
    adding.value = null
    void refresh()
  },
  onError: (e) => {
    formError.value = e
  },
})

// --- pause, warm now, remove
const removing = ref<Policy | null>(null)
/** The table a run was just started for: the run is listed on the Runs tab, and the person is told so. */
const warmedNow = ref<string | null>(null)
const act = useMutation({
  mutationFn: async (a: { kind: 'pause' | 'run' | 'remove'; p: Policy }) => {
    const { p } = a
    if (a.kind === 'remove') return endpoints.deleteWarmPolicy(p.database, p.schema, p.table)
    if (a.kind === 'run') return endpoints.startWarmupRun({ policyIds: [p.id] })
    return endpoints.putWarmPolicy(p.database, p.schema, p.table, {
      options: { ...p.options, enabled: !p.options.enabled },
      revision: p.revision,
    })
  },
  onSuccess: (_result, a) => {
    error.value = null
    removing.value = null
    warmedNow.value = a.kind === 'run' ? `${a.p.schema}.${a.p.table}` : null
    void refresh()
  },
  onError: (e) => {
    error.value = e
    removing.value = null
    warmedNow.value = null
  },
})
</script>

<template>
  <div class="stack-lg" data-testid="warmup-tables">
    <WarmupPartOff
      v-if="!on"
      part="keeper"
      data-testid="tables-off"
      text='The part "Warm tables" is off. Switch it on to keep tables warm.'
    />
    <template v-else>
      <ProblemNotice v-if="error" :error="error" />
      <p v-if="warmedNow" class="notice tone-ok" role="status" data-testid="wt-warmed">
        <span aria-hidden="true">&#10003;</span>
        <span>
          A run was started for {{ warmedNow }}.
          <RouterLink :to="{ name: 'warmup', query: { tab: 'runs' } }"
            >See it on the Runs tab</RouterLink
          >.
        </span>
      </p>
      <WarmupPartOff
        v-if="!manual"
        part="manual"
        data-testid="tables-manual-off"
        text='The part "Manual warm-up" is off, so "Warm now" waits. The tables are still kept warm after a start.'
      />
      <div class="row-between">
        <h2>Warm tables</h2>
        <GateButton
          op="putWarmPolicy"
          variant="primary"
          data-testid="add-table"
          @click="startAdd()"
        >
          Add a table
        </GateButton>
      </div>
      <p
        v-if="list.data.value?.moreNotShown"
        class="notice tone-warn"
        role="status"
        data-testid="tables-more"
      >
        <span aria-hidden="true">&#9650;</span>
        <span
          >The list is longer than this page reads; the tables after the first ones are not
          shown.</span
        >
      </p>
      <QueryBoundary
        :loading="list.isPending.value"
        :error="list.error.value"
        :empty="(list.data.value?.items.length ?? 0) === 0"
        empty-title="No table is kept warm."
        empty-hint="Choose a table."
        @retry="list.refetch()"
      >
        <TableWrap>
          <table class="table" data-testid="tables-table">
            <caption class="sr-only">
              Warm tables
            </caption>
            <thead>
              <tr>
                <th scope="col">Table</th>
                <th scope="col">Priority</th>
                <th scope="col">Target</th>
                <th scope="col">State</th>
                <th scope="col"><span class="sr-only">Actions</span></th>
              </tr>
            </thead>
            <tbody>
              <template v-for="p in list.data.value?.items ?? []" :key="p.id">
                <tr :data-testid="`policy-${p.id}`">
                  <th scope="row">
                    <button
                      type="button"
                      class="link"
                      :aria-expanded="open === String(p.id)"
                      @click="open = open === String(p.id) ? null : String(p.id)"
                    >
                      {{ p.database }}.{{ p.schema }}.{{ p.table }}
                    </button>
                  </th>
                  <td>{{ p.options.priority }}</td>
                  <td>{{ p.options.targetPercent }}%</td>
                  <td>
                    <span class="chip" :data-state="p.state">{{ STATE[p.state] ?? p.state }}</span>
                    <span v-if="p.binding.state !== 'ok'" class="badge tone-warn">{{
                      STATE[p.binding.state]
                    }}</span>
                  </td>
                  <td class="actions">
                    <GateButton op="putWarmPolicy" small @click="startAdd(p)">Edit</GateButton>
                    <GateButton
                      op="startWarmupRun"
                      small
                      :disabled="!manual || act.isPending.value"
                      :blocked-reason="manual ? '' : 'The part Manual warm-up is off.'"
                      @click="act.mutate({ kind: 'run', p })"
                    >
                      Warm now
                    </GateButton>
                    <GateButton
                      op="putWarmPolicy"
                      small
                      :disabled="act.isPending.value"
                      @click="act.mutate({ kind: 'pause', p })"
                    >
                      {{ p.options.enabled ? 'Pause' : 'Resume' }}
                    </GateButton>
                    <GateButton op="deleteWarmPolicy" small variant="danger" @click="removing = p"
                      >Remove</GateButton
                    >
                  </td>
                </tr>
                <tr v-if="open === String(p.id)">
                  <td colspan="5">
                    <p v-if="p.binding.state === 'tableChanged'" role="status">
                      The table was replaced: the policy was made for table
                      {{ p.binding.boundOid }}, the name now means {{ p.binding.nowOid }}. Nothing
                      is warmed for it. Remove the policy and add the table again to keep the new
                      table warm; the console cannot re-bind a policy to it.
                    </p>
                    <p v-else-if="p.binding.state === 'tableMissing'" role="status">
                      The table {{ p.schema }}.{{ p.table }} is not in the database any more.
                    </p>
                    <table class="table">
                      <caption class="sr-only">
                        {{
                          p.table
                        }}
                        on each instance
                      </caption>
                      <thead>
                        <tr>
                          <th scope="col">Server</th>
                          <th scope="col">Role</th>
                          <th scope="col">Resident / expected</th>
                          <th scope="col">State</th>
                          <th scope="col">Read</th>
                        </tr>
                      </thead>
                      <tbody>
                        <tr v-for="i in p.instances" :key="`${i.serverId}/${i.instanceId}`">
                          <td>{{ i.serverId }} / {{ i.instanceId }}</td>
                          <td>{{ i.role }}</td>
                          <td>
                            <progress
                              v-if="i.residentBytes !== null && i.expectedBytes > 0"
                              :value="i.residentBytes"
                              :max="i.expectedBytes"
                              :aria-label="`${i.serverId} resident`"
                            />
                            {{
                              i.residentBytes === null ? 'not read' : formatBytes(i.residentBytes)
                            }}
                            / {{ formatBytes(i.expectedBytes)
                            }}{{ i.expectedExact ? '' : ' (estimated)' }}
                          </td>
                          <td>
                            {{ STATE[i.state] ?? i.state
                            }}<template v-if="i.reason"> ({{ i.reason }})</template>
                          </td>
                          <td>
                            {{ formatDateTime(i.observedAt)
                            }}<span v-if="i.stale" class="badge tone-warn">stale</span>
                          </td>
                        </tr>
                      </tbody>
                    </table>
                  </td>
                </tr>
              </template>
            </tbody>
          </table>
        </TableWrap>
      </QueryBoundary>
    </template>

    <AppDialog
      v-if="adding"
      :title="adding === 'new' ? 'Add a table' : 'Edit the warm table'"
      wide
      :persistent="save.isPending.value"
      @close="adding = null"
    >
      <div class="stack">
        <div class="grid-3">
          <FormField v-slot="f" label="Database" required>
            <input
              :id="f.id"
              v-model="form.database"
              :disabled="adding !== 'new'"
              data-testid="wt-database"
              required
            />
          </FormField>
          <FormField v-slot="f" label="Schema" required>
            <input
              :id="f.id"
              v-model="form.schema"
              :disabled="adding !== 'new'"
              data-testid="wt-schema"
              required
            />
          </FormField>
          <FormField v-slot="f" label="Table" required>
            <input
              :id="f.id"
              v-model="form.table"
              :disabled="adding !== 'new'"
              data-testid="wt-table"
              required
            />
          </FormField>
        </div>
        <div class="grid-3">
          <FormField v-slot="f" label="Priority" hint="1 to 1000; higher is warmed first">
            <input :id="f.id" v-model.number="opts.priority" type="number" min="1" max="1000" />
          </FormField>
          <FormField v-slot="f" label="Target" hint="percent, 50 to 100">
            <input
              :id="f.id"
              v-model.number="opts.targetPercent"
              type="number"
              min="50"
              max="100"
            />
          </FormField>
          <FormField
            v-slot="f"
            label="Newest partitions"
            hint="empty is all (range-partitioned tables)"
          >
            <input :id="f.id" v-model.number="opts.newestPartitions" type="number" min="1" />
          </FormField>
        </div>
        <label class="check"
          ><input v-model="opts.indexes" type="checkbox" /> Warm the indexes</label
        >
        <label class="check"
          ><input v-model="opts.toast" type="checkbox" /> Warm the TOAST tables</label
        >
        <ProblemNotice v-if="formError" :error="formError" />
        <section v-if="preview" aria-labelledby="wt-prev-h" data-testid="wt-preview">
          <h3 id="wt-prev-h">What it costs on each instance</h3>
          <p v-if="!preview.fits" class="notice tone-error" role="alert" data-testid="wt-nofit">
            The table does not fit the budget of at least one instance. It cannot be saved.
          </p>
          <TableWrap>
            <table class="table">
              <caption class="sr-only">
                The budget per instance
              </caption>
              <thead>
                <tr>
                  <th scope="col">Instance</th>
                  <th scope="col">Relations</th>
                  <th scope="col">Size</th>
                  <th scope="col">Budget</th>
                  <th scope="col">Room left</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="i in preview.instances" :key="`${i.serverId}/${i.instanceId}`">
                  <td>{{ i.serverId }} / {{ i.instanceId }}</td>
                  <td>{{ i.relations }}</td>
                  <td>{{ formatBytes(i.bytes) }}{{ i.exact ? '' : ' (estimated)' }}</td>
                  <td>{{ formatBytes(i.budgetBytes) }}</td>
                  <td :class="i.leftBytes < 0 ? 'neg' : ''">{{ formatBytes(i.leftBytes) }}</td>
                </tr>
              </tbody>
            </table>
          </TableWrap>
        </section>
      </div>
      <template #footer>
        <button type="button" class="btn" @click="adding = null">Cancel</button>
        <button
          type="button"
          class="btn"
          :disabled="!formReady || doPreview.isPending.value"
          data-testid="wt-preview-btn"
          @click="doPreview.mutate()"
        >
          Preview
        </button>
        <button
          type="button"
          class="btn btn-primary"
          :disabled="!formReady || !preview?.fits || save.isPending.value"
          data-testid="wt-save"
          @click="save.mutate()"
        >
          Save
        </button>
      </template>
    </AppDialog>

    <ConfirmDialog
      v-if="removing"
      title="Remove the policy"
      confirm-label="Remove"
      danger
      :busy="act.isPending.value"
      @confirm="act.mutate({ kind: 'remove', p: removing })"
      @cancel="removing = null"
    >
      <p>
        {{ removing.database }}.{{ removing.schema }}.{{ removing.table }} is no longer kept warm.
        The table stays as it is and nothing is evicted.
      </p>
    </ConfirmDialog>
  </div>
</template>
