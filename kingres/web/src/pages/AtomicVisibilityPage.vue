<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Database -> Atomic visibility (contract 0.51.0; phase 8, part 1, NOT RELEASED). The stage of the database (off, record, observe, enforce), the
// readiness of the cluster per node, the group and node that block, the metrics, and the kill switch with its confirmation. What the feature
// gives and does not give is in the help panel; the page never says "global snapshot".
import { computed, ref, watch } from 'vue'
import { RouterLink } from 'vue-router'
import PageHeader from '@/components/PageHeader.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import GateButton from '@/components/GateButton.vue'
import SafeName from '@/components/SafeName.vue'
import RemedyLink from '@/components/RemedyLink.vue'
import { tasksRemedy } from '@/lib/remedies/data'
import TableWrap from '@/components/TableWrap.vue'
import AtomicVisibilityDialog from '@/components/AtomicVisibilityDialog.vue'
import KillSwitchDialog from '@/components/KillSwitchDialog.vue'
import { useAtomicVisibility } from '@/api/queries'
import {
  AV_MODES,
  MODE_BADGE,
  MODE_LABEL,
  MODE_SUMMARY,
  SCOPE_LABEL,
  blockingLabel,
  headline,
  metricTitle,
  nodeBadge,
  rankOf,
  readyFor,
} from '@/lib/atomic-visibility'
import { formatDateTime } from '@/lib/format'

const props = defineProps<{ name: string }>()
const query = useAtomicVisibility(() => props.name)
const av = computed(() => query.data.value)
const dialog = ref<'set' | 'kill' | 'unkill' | null>(null)
watch(
  () => props.name,
  () => {
    dialog.value = null
  },
)
/** Why the stage cannot be changed from here right now; empty when it can. */
const setBlocked = computed(() => {
  const a = av.value
  if (!a) return 'Reading the state.'
  if (a.taskId !== null) return 'A change of this database is running. Wait for it to end.'
  if (!a.supported && a.mode === 'off') return 'A node lacks objects that atomic visibility needs.'
  return ''
})
</script>

<template>
  <PageHeader
    :title="`Atomic visibility of ${name}`"
    subtitle="Keeps a statement from seeing a distributed transaction on one shard group and not on another. Off by default, and raised one stage at a time."
  >
    <template #actions>
      <GateButton
        op="setAtomicVisibility"
        variant="primary"
        :blocked-reason="setBlocked"
        data-testid="av-change"
        @click="dialog = 'set'"
      >
        Change the stage
      </GateButton>
      <GateButton
        v-if="av && !av.kill.active"
        op="killAtomicVisibility"
        variant="danger"
        data-testid="av-kill"
        @click="dialog = 'kill'"
      >
        Kill switch
      </GateButton>
      <GateButton
        v-else-if="av"
        op="unkillAtomicVisibility"
        data-testid="av-unkill"
        @click="dialog = 'unkill'"
      >
        Take the kill switch off
      </GateButton>
    </template>
  </PageHeader>
  <p>
    <RouterLink :to="{ name: 'database', params: { name } }">&larr; Database {{ name }}</RouterLink>
  </p>

  <!-- Why the stage cannot be changed now: a button's reason is only a tooltip. -->
  <RemedyLink
    v-if="av && setBlocked"
    :remedy="av.taskId !== null ? tasksRemedy : null"
    :reason="`The stage cannot be changed now. ${setBlocked}`"
    data-testid="av-blocked"
  />

  <QueryBoundary
    :loading="query.isPending.value"
    :error="query.error.value"
    @retry="query.refetch()"
  >
    <div v-if="av" class="stack-lg">
      <section class="card stack" aria-labelledby="av-state-h" data-testid="av-state">
        <h2 id="av-state-h">State</h2>
        <p data-testid="av-headline">{{ headline(av) }}</p>
        <dl class="kv">
          <dt>Stage</dt>
          <dd>
            <StatusBadge :meta="MODE_BADGE[av.mode]" data-testid="av-mode" />
            <span v-if="av.mode === 'enforce'" class="muted"> {{ SCOPE_LABEL[av.scope] }}</span>
          </dd>
          <dt>Cluster ready</dt>
          <dd data-testid="av-cluster-ready">
            <StatusBadge
              :meta="
                av.mode === 'off'
                  ? { tone: 'neutral', icon: '○', label: 'Not needed' }
                  : av.clusterReady
                    ? { tone: 'ok', icon: '✓', label: 'Ready' }
                    : { tone: 'warn', icon: '▲', label: 'Not ready' }
              "
            />
            <span v-if="av.gapReason" class="muted">
              <SafeName :value="av.gapReason" kind="text" :max="300"
            /></span>
          </dd>
          <dt>Kill switch</dt>
          <dd data-testid="av-kill-state">
            <StatusBadge
              :meta="
                av.kill.active
                  ? { tone: 'danger', icon: '✖', label: 'On' }
                  : { tone: 'ok', icon: '✓', label: 'Off' }
              "
            />
            <span v-if="av.kill.active && av.kill.since" class="muted">
              since {{ formatDateTime(av.kill.since)
              }}<template v-if="av.kill.by">
                by <SafeName :value="av.kill.by" kind="text" :max="60"
              /></template>
            </span>
            <span
              v-if="av.kill.pendingServerIds.length"
              class="muted"
              data-testid="av-kill-pending"
            >
              Not applied yet on {{ av.kill.pendingServerIds.join(', ') }}; the manager repeats it.
            </span>
          </dd>
          <dt>Task</dt>
          <dd>
            <RouterLink v-if="av.taskId !== null" :to="{ name: 'tasks' }" data-testid="av-task"
              >Task {{ av.taskId }} is running</RouterLink
            >
            <span v-else class="muted">None</span>
          </dd>
        </dl>
        <ol class="stages" aria-label="Stages" data-testid="av-stages">
          <li
            v-for="m in AV_MODES"
            :key="m"
            :aria-current="m === av.mode ? 'step' : undefined"
            :class="{ current: m === av.mode, done: rankOf(m) < rankOf(av.mode) }"
          >
            <strong>{{ MODE_LABEL[m] }}</strong>
            <span class="muted">{{ MODE_SUMMARY[m] }}</span>
          </li>
        </ol>
      </section>

      <section
        v-if="av.blocking"
        class="card stack"
        aria-labelledby="av-block-h"
        data-testid="av-blocking"
      >
        <h2 id="av-block-h">What blocks reads</h2>
        <p class="notice tone-warn">
          <span aria-hidden="true">&#9650;</span>
          <span>
            <strong>{{ blockingLabel(av.blocking.reason) }}</strong>
            <template v-if="av.blocking.shardGroupId !== null">
              - shard group {{ av.blocking.shardGroupId }}</template
            >
            <template v-if="av.blocking.nodeId !== null">, node {{ av.blocking.nodeId }}</template>
            <template v-if="av.blocking.serverId">
              on <SafeName :value="av.blocking.serverId" kind="text" :max="60" /></template
            >.
            <SafeName :value="av.blocking.message" kind="text" :max="400" />
          </span>
        </p>
      </section>

      <section class="card stack" aria-labelledby="av-next-h" data-testid="av-next">
        <h2 id="av-next-h">Next stage</h2>
        <p v-if="av.switch.nextMode === null" class="muted">Enforce is the last stage.</p>
        <template v-else>
          <p>
            <StatusBadge
              :meta="
                av.switch.allowed
                  ? { tone: 'ok', icon: '✓', label: 'Allowed now' }
                  : { tone: 'warn', icon: '▲', label: 'Not allowed yet' }
              "
            />
            <span class="muted">
              {{ MODE_LABEL[av.switch.nextMode as keyof typeof MODE_LABEL] }}</span
            >
          </p>
          <ul v-if="av.switch.reasons.length" data-testid="av-next-reasons">
            <li v-for="(r, i) in av.switch.reasons" :key="i">
              <code><SafeName :value="r.object" kind="text" :max="40" /></code>:
              <SafeName :value="r.message" kind="text" :max="400" />
            </li>
          </ul>
        </template>
      </section>

      <section class="stack" aria-labelledby="av-nodes-h">
        <h2 id="av-nodes-h">Nodes</h2>
        <p v-if="av.partial" class="notice tone-warn" data-testid="av-partial">
          <span aria-hidden="true">&#9650;</span>
          <span>Some nodes did not answer. The rows say which.</span>
        </p>
        <TableWrap>
          <table class="table" data-testid="av-nodes">
            <caption class="sr-only">
              Readiness of every node
            </caption>
            <thead>
              <tr>
                <th scope="col">Node</th>
                <th scope="col">Group</th>
                <th scope="col">Server</th>
                <th scope="col">Role</th>
                <th scope="col">State</th>
                <th scope="col">Version</th>
                <th scope="col">Mode</th>
                <th scope="col">Ready for</th>
                <th scope="col">On overrun</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="n in av.nodes" :key="n.nodeId">
                <th scope="row" class="num">{{ n.nodeId }}</th>
                <td class="num">{{ n.shardGroupId }}</td>
                <td class="mono"><SafeName :value="n.serverId" kind="text" :max="60" /></td>
                <td>{{ n.role }}</td>
                <td>
                  <StatusBadge :meta="nodeBadge(n)" />
                  <span v-if="n.detail" class="muted">
                    <SafeName :value="n.detail" kind="text" :max="120"
                  /></span>
                </td>
                <td>{{ n.version ?? '-' }}</td>
                <td>{{ n.mode ?? '-' }}</td>
                <td>{{ readyFor(n.readySeconds) }}</td>
                <td>{{ n.dtxWindowAction ?? '-' }}</td>
              </tr>
            </tbody>
          </table>
        </TableWrap>
      </section>

      <section class="grid-2">
        <div class="card stack" aria-labelledby="av-set-h" data-testid="av-settings">
          <h2 id="av-set-h">Settings</h2>
          <dl class="kv">
            <dt>Prepare window</dt>
            <dd>
              {{ av.settings.dtxWindowMs }} ms (on overrun: {{ av.settings.dtxWindowAction }})
            </dd>
            <dt>Slop, window of the report</dt>
            <dd>{{ av.settings.slopMs }} ms, {{ av.settings.wtMs }} ms</dd>
            <dt>Wait, rounds</dt>
            <dd>{{ av.settings.waitTimeoutMs }} ms, {{ av.settings.maxRounds }}</dd>
            <dt>Young wait</dt>
            <dd>{{ av.settings.youngWaitMs }} ms</dd>
            <dt>Evidence kept</dt>
            <dd>
              {{ av.settings.memberRetentionMs }} ms, at most {{ av.settings.memberMaxRows }} rows
            </dd>
            <dt>Settings hash</dt>
            <dd class="mono">{{ av.settings.expectedSettingsHash || '-' }}</dd>
          </dl>
          <ul
            v-if="av.settings.settingsProblems.length"
            class="notice tone-warn"
            data-testid="av-settings-problems"
          >
            <li v-for="(p, i) in av.settings.settingsProblems" :key="i">
              <code>{{ p.object }}</code>: {{ p.message }}
            </li>
          </ul>
          <p class="muted">Change them with the configuration page (kingres_shard settings).</p>
        </div>
        <div class="card stack" aria-labelledby="av-met-h" data-testid="av-metrics">
          <h2 id="av-met-h">Metrics</h2>
          <p v-if="av.metrics.length === 0" class="muted">No counters yet.</p>
          <TableWrap v-else>
            <table class="table">
              <caption class="sr-only">
                Counters of the nodes, summed
              </caption>
              <thead>
                <tr>
                  <th scope="col">Metric</th>
                  <th scope="col">Value</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="(m, i) in av.metrics" :key="i">
                  <th scope="row"><SafeName :value="metricTitle(m)" kind="text" :max="120" /></th>
                  <td class="num">{{ m.value }}</td>
                </tr>
              </tbody>
            </table>
          </TableWrap>
          <p class="muted">Counters count from the start of each node.</p>
        </div>
      </section>

      <details class="card" data-testid="av-help">
        <summary>What this gives and what it does not</summary>
        <div class="stack">
          <p>
            For a read-only statement that reads more than one shard group, atomic visibility is
            designed so that it never sees a distributed transaction on one group and not on
            another, and sees each group in one state for the whole statement. Where the protocol
            cannot be sure, the statement fails with a clear error.
          </p>
          <ul>
            <li>
              <strong>Fractured read - gone.</strong> A transfer from account 1 (group A) to account
              2 (group B) is seen on both or on neither.
            </li>
            <li>
              <strong>Two states of one group in one statement - gone.</strong> A join that reads
              one group twice sees it once.
            </li>
            <li>
              <strong>Causal order across transactions - remains.</strong> A reply written in a
              separate transaction can be seen before its post on another group. Write dependent
              rows in one transaction or keep related data in one group.
            </li>
            <li><strong>Write skew across groups - remains.</strong></li>
            <li>
              <strong>A lost part after an asynchronous failover - remains.</strong> It is partial
              in the database itself and is read as it is.
            </li>
          </ul>
          <p>
            Until the model, the test harness and a review have closed the conditions of the design,
            this is a design goal, not a promise.
          </p>
        </div>
      </details>
    </div>
  </QueryBoundary>

  <AtomicVisibilityDialog
    v-if="dialog === 'set' && av"
    :database-name="name"
    :current="av"
    @close="dialog = null"
  />
  <KillSwitchDialog
    v-if="dialog === 'kill' || dialog === 'unkill'"
    :database-name="name"
    :on="dialog === 'kill'"
    @close="dialog = null"
  />
</template>

<style scoped>
.kv {
  display: grid;
  grid-template-columns: fit-content(45%) minmax(0, 1fr);
  gap: var(--s-1) var(--s-4);
  margin: 0;
}
.kv dt {
  color: var(--c-text-muted);
}
.kv dd {
  margin: 0;
}
.stages {
  display: grid;
  gap: var(--s-2);
  padding-left: 1.4em;
  margin: 0;
}
.stages li {
  display: grid;
  gap: var(--s-1);
}
.stages li.current strong::after {
  content: ' (now)';
}
</style>
