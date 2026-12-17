<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The Clone tab of a database (phase 23, contract 0.50.0, design section 20): the plan of a clone, before anything is closed. The plan is a
// GET with a side effect (every server probes its file system), so nothing here asks for it by itself: it is asked for with a button, and a
// second plan of one database within ten seconds is refused by the server (429) and said so. A plan with a refusal cannot be started; the
// refusals are in red with their reasons. The part is off until an administrator turns it on, and then the tab only says where.
import { computed, ref } from 'vue'
import { useMutation } from '@tanstack/vue-query'
import { RouterLink } from 'vue-router'
import TableWrap from '../TableWrap.vue'
import ProblemNotice from '../ProblemNotice.vue'
import SafeName from '../SafeName.vue'
import GateButton from '../GateButton.vue'
import FormField from '../FormField.vue'
import QueryBoundary from '../QueryBoundary.vue'
import { endpoints } from '@/api/endpoints'
import { keys, useCloneSnapshotSettings } from '@/api/queries'
import { useTaskAction } from '@/composables/useTask'
import { formatBytes, formatNumber } from '@/lib/format'
import type { ClonePlan } from '@/api/types'

const props = defineProps<{ name: string }>()

const settings = useCloneSnapshotSettings()
const enabled = computed(() => settings.data.value?.clone.enabled === true)
const mode = ref<'data' | 'structure'>('data')
const strategy = ref<'auto' | 'fileCopy' | 'walLog'>('auto')

const plan = useMutation({
  mutationFn: () =>
    endpoints.getDatabaseClonePlan(props.name, { mode: mode.value, strategy: strategy.value }),
})
const result = computed<ClonePlan | null>(() => plan.data.value ?? null)
const refused = computed(() => (result.value?.refusals.length ?? 0) > 0)
const strategyText = (s: string, m: string): string =>
  s === 'walLog' ? 'WAL log' : m === 'clone' ? 'File copy, sharing blocks' : 'File copy'
const shareText = (s: string): string =>
  s === 'yes' ? 'shares blocks' : s === 'no' ? 'does not share blocks' : 'not known'
const newName = ref('')
const acknowledged = ref(false)
// Both start a task: it is followed, and the databases are read again when it ends (the clone is a new database;
// a reopened database changes its state), here and in the notice that outlives the tab.
const clone = useTaskAction(
  () =>
    endpoints.cloneDatabase(props.name, {
      name: newName.value,
      mode: mode.value,
      acknowledgeClosure: acknowledged.value,
      expectedClosedSecondsMax: Math.ceil(result.value?.closure.estimatedSeconds ?? 0),
    }),
  {
    invalidate: () => [keys.databases, keys.database(props.name)],
    label: () => `Clone of ${props.name}`,
  },
)
const reopen = useTaskAction(() => endpoints.reopenDatabase(props.name), {
  invalidate: () => [keys.databases, keys.database(props.name)],
  label: () => `Reopen ${props.name}`,
})
const minutes = (s: number): string =>
  s < 90 ? `${formatNumber(s)} seconds` : `${formatNumber(Math.ceil(s / 60))} minutes`
</script>

<template>
  <section class="stack" aria-labelledby="clone-h" data-testid="clone-tab">
    <h2 id="clone-h">Clone</h2>
    <QueryBoundary
      :loading="settings.isPending.value"
      :error="settings.error.value"
      @retry="settings.refetch()"
    >
      <p v-if="!enabled" class="notice tone-info" role="status" data-testid="clone-off">
        <span aria-hidden="true">&#9432;</span>
        Clone is turned off. Switch it on in
        <RouterLink :to="{ name: 'settings' }">Settings, Clone and snapshots</RouterLink>; nothing
        is asked of the servers until then.
      </p>
      <div v-else class="stack">
        <p class="muted">
          A clone is a copy of <SafeName :value="name" kind="name" /> under a new name. The source
          is closed to every connection while the files are copied. The plan below shows what the
          copy would do on each server and how long the source would stay closed. Asking for it
          makes each server write and remove a few files below its data directory, so it can be
          asked for once in ten seconds.
        </p>
        <form class="row" novalidate @submit.prevent="plan.mutate()">
          <FormField v-slot="slot" label="What the clone has">
            <select v-bind="slot" v-model="mode" class="input" data-testid="clone-mode">
              <option value="data">Structure and data</option>
              <option value="structure">Structure only</option>
            </select>
          </FormField>
          <FormField
            v-slot="slot"
            label="Strategy"
            hint="Automatic follows the settings and the probe of each file system."
          >
            <select v-bind="slot" v-model="strategy" class="input" data-testid="clone-strategy">
              <option value="auto">Automatic</option>
              <option value="fileCopy">File copy</option>
              <option value="walLog">WAL log</option>
            </select>
          </FormField>
          <GateButton
            op="getDatabaseClonePlan"
            type="submit"
            variant="primary"
            :disabled="plan.isPending.value"
            data-testid="clone-plan-button"
          >
            {{ plan.isPending.value ? 'Asking the servers' : 'Make the plan' }}
          </GateButton>
        </form>
        <ProblemNotice v-if="plan.error.value" :error="plan.error.value" />
        <div v-if="result" class="stack" data-testid="clone-plan">
          <p
            class="notice"
            :class="refused ? 'tone-danger' : 'tone-ok'"
            role="status"
            data-testid="clone-plan-verdict"
          >
            <template v-if="refused"
              >The clone cannot be started: {{ result.refusals.length }} refusal{{
                result.refusals.length === 1 ? '' : 's'
              }}.</template
            >
            <template v-else-if="result.closure.willClose">
              The source would be closed for about
              {{ minutes(result.closure.estimatedSeconds) }} (the limit is
              {{ minutes(result.closure.deadlineSeconds) }}; the estimate rests on:
              {{ result.closure.estimateBasis.join(', ') }}).
            </template>
            <template v-else>Nothing would be closed.</template>
          </p>
          <ul v-if="refused" class="stack" data-testid="clone-refusals">
            <li v-for="(r, i) in result.refusals" :key="i" class="notice tone-danger">
              <strong>{{ r.code }}</strong>:
              <SafeName :value="r.detail" kind="text" :max="400" multiline />
            </li>
          </ul>
          <ul v-if="result.warnings.length" class="stack" data-testid="clone-warnings">
            <li v-for="(w, i) in result.warnings" :key="i" class="notice tone-warn">
              <SafeName :value="w.detail" kind="text" :max="400" multiline />
            </li>
          </ul>
          <TableWrap>
            <table class="table" data-testid="clone-servers">
              <caption class="sr-only">
                What a clone would do on each instance
              </caption>
              <thead>
                <tr>
                  <th scope="col">Server</th>
                  <th scope="col">Instance</th>
                  <th scope="col">Size</th>
                  <th scope="col">File system</th>
                  <th scope="col">Strategy</th>
                  <th scope="col">Free after the copy</th>
                  <th scope="col">Estimate</th>
                </tr>
              </thead>
              <tbody>
                <template v-for="s in result.servers" :key="s.serverId">
                  <tr v-for="i in s.instances" :key="`${s.serverId}-${i.instanceId}`">
                    <th scope="row"><SafeName :value="s.serverId" kind="name" /></th>
                    <td>{{ i.instanceId }} ({{ i.role }}, group {{ i.groupId }})</td>
                    <td class="num">{{ formatBytes(i.databaseBytes) }}</td>
                    <td>{{ shareText(i.blocksShare) }}</td>
                    <td>{{ strategyText(i.strategy, i.method) }}</td>
                    <td class="num">{{ formatBytes(i.freeBytesAfterWorstCase) }}</td>
                    <td>{{ minutes(i.estimatedSeconds) }} ({{ i.estimateBasis }})</td>
                  </tr>
                </template>
              </tbody>
            </table>
          </TableWrap>
          <form
            v-if="!refused"
            class="stack"
            novalidate
            data-testid="clone-start"
            @submit.prevent="clone.run()"
          >
            <FormField v-slot="slot" label="Name of the new database">
              <input
                v-bind="slot"
                v-model="newName"
                class="input"
                autocomplete="off"
                data-testid="clone-name"
              />
            </FormField>
            <label class="row">
              <input v-model="acknowledged" type="checkbox" data-testid="clone-ack" />
              The source is closed to every client on every server for about
              {{ minutes(result.closure.estimatedSeconds) }} while its files are copied.
              <template v-if="mode === 'structure'"
                >The copy is then emptied: the new database has the structure and no rows.</template
              >
            </label>
            <div>
              <GateButton
                op="cloneDatabase"
                type="submit"
                variant="primary"
                :disabled="clone.isBusy.value || !acknowledged || !newName"
                data-testid="clone-start-button"
              >
                Close the database on every server and clone
              </GateButton>
            </div>
            <ProblemNotice v-if="clone.error.value" :error="clone.error.value" />
            <p
              v-else-if="clone.task.value"
              class="notice tone-ok"
              role="status"
              data-testid="clone-started"
            >
              Task {{ clone.task.value.id }}
              {{ clone.task.value.state === 'done' ? 'cloned' : 'clones' }} the database.
            </p>
          </form>
          <h3>The clone has</h3>
          <ul>
            <li v-for="(c, i) in result.carries" :key="i">{{ c }}</li>
          </ul>
          <h3>The clone does not have</h3>
          <ul>
            <li v-for="(c, i) in result.leavesOut" :key="i">{{ c }}</li>
          </ul>
        </div>
      </div>
    </QueryBoundary>
    <section class="stack" aria-labelledby="reopen-h" data-testid="reopen-box">
      <h3 id="reopen-h">A database that stays closed</h3>
      <p class="muted">
        A clone or a snapshot closes its source for a short time. When the task that closed it ends
        and a server could not be reached, the database can stay closed (every ordinary role is
        refused). This puts the connection limit and the comment back on every group. It is always
        allowed, also while clone is off.
      </p>
      <div>
        <GateButton
          op="reopenDatabase"
          :disabled="reopen.isBusy.value"
          data-testid="reopen-button"
          @click="reopen.run()"
        >
          Reopen the database
        </GateButton>
      </div>
      <ProblemNotice v-if="reopen.error.value" :error="reopen.error.value" />
      <p
        v-else-if="reopen.task.value"
        class="notice tone-ok"
        role="status"
        data-testid="reopen-started"
      >
        Task {{ reopen.task.value.id }}
        {{ reopen.task.value.state === 'done' ? 'reopened' : 'reopens' }} the database.
      </p>
    </section>
  </section>
</template>
