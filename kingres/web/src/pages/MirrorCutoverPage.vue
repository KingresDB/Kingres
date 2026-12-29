<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The cutover of a mirror (decision P25-7, design section 6 and 19) in five steps, each saved on the server so that the page can be left and
// opened again: (1) the plan, (2) stop the writers of the source, (3) the level, (4) the verification and the preparation, (5) the finish,
// which cannot be undone. The product cannot stop the writers of the source: the plan prints the statements for its administrator and the
// administrator confirms in words that it was done. The time of the verification is the time the writers stay stopped, and no choice of
// level skips it.
import { computed, ref, watch } from 'vue'
import { useQuery } from '@tanstack/vue-query'
import { RouterLink } from 'vue-router'
import GateButton from '@/components/GateButton.vue'
import FormField from '@/components/FormField.vue'
import PageHeader from '@/components/PageHeader.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import SafeName from '@/components/SafeName.vue'
import TableWrap from '@/components/TableWrap.vue'
import TaskActionDialog from '@/components/TaskActionDialog.vue'
import TaskProgress from '@/components/TaskProgress.vue'
import TypeToConfirm from '@/components/TypeToConfirm.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import { endpoints } from '@/api/endpoints'
import { ApiError } from '@/api/problem'
import { keys, POLL } from '@/api/queries'
import { useTaskAction } from '@/composables/useTask'
import { formatBytes, formatDateTime, formatDuration } from '@/lib/format'
import { CDC_CONFIRM, readPlan, readVerification, type CutoverPlan } from '@/lib/cdc'
import { CDC_MIRROR_STATE } from '@/lib/status'
import type { CdcCutover } from '@/api/types'

const props = defineProps<{ id: string }>()
const mirrorId = computed(() => Number(props.id))

const mirror = useQuery({
  queryKey: computed(() => keys.cdcMirror(mirrorId.value)),
  queryFn: () => endpoints.getCdcMirror(mirrorId.value),
  refetchInterval: (q) =>
    q.state.data && ['cutover', 'finishing'].includes(q.state.data.state) ? POLL.fast : POLL.normal,
})
const cutoverQuery = useQuery({
  queryKey: computed(() => keys.cdcCutover(mirrorId.value)),
  queryFn: async (): Promise<CdcCutover | null> => {
    try {
      return await endpoints.getCdcCutover(mirrorId.value)
    } catch (e) {
      if (e instanceof ApiError && e.code === 'not_found') return null
      throw e
    }
  },
  // No cutover record is the contract's answer 404 for a mirror that is not planned yet. It is read once and not polled while the mirror only streams: the plan, made here, reads it
  // again, and a mirror that goes on to cutover is polled as before.
  // asked once the state of the mirror is known, so that the first answer already says whether to go on asking
  enabled: computed(() => mirror.data.value !== undefined),
  refetchInterval: (q) =>
    q.state.data === null && mirror.data.value?.state === 'streaming' ? false : POLL.fast,
})
// The interval above is read after each answer, so a cutover started elsewhere (kingres-cli, another tab) would not be seen while it is false: a change of the state
// of the mirror, which is polled, reads the cutover again.
watch(
  () => mirror.data.value?.state,
  (now, before) => {
    if (before !== undefined && now !== before) void cutoverQuery.refetch()
  },
)

const m = computed(() => mirror.data.value)
const cut = computed(() => cutoverQuery.data.value ?? null)
const plan = computed<CutoverPlan | null>(() => (cut.value ? readPlan(cut.value) : null))
const verification = computed(() => (cut.value ? readVerification(cut.value) : []))
const invalidate = computed(() => [
  keys.cdcMirror(mirrorId.value),
  keys.cdcCutover(mirrorId.value),
  keys.cdcMirrors,
])

// Where the cutover is, from what the server holds.
const writersStopped = ref(false)
const step = computed(() => {
  const state = m.value?.state
  const phase = cut.value?.phase
  if (state === 'finishing' || state === 'finished') return 5
  if (state === 'cutover') {
    if (phase === 'ready') return 5
    if (phase && ['verify', 'sequences', 'foreign_keys'].includes(phase)) return 4
    return phase === 'failed' ? 4 : 3
  }
  if (state === 'streaming' && cut.value?.phase === 'plan') return writersStopped.value ? 2 : 1
  return 1
})
watch(
  () => cut.value?.planDigest,
  () => {
    writersStopped.value = false
  },
)
const finished = computed(() => m.value?.state === 'finished')

// 1. the plan
const planning = useTaskAction<void>(() => endpoints.planCdcCutover(mirrorId.value), {
  invalidate: () => invalidate.value,
})
const level = ref<'counts' | 'keys' | 'checksums'>('keys')
const owner = ref('')
const margin = ref<number | null>(null)
watch(
  plan,
  (p) => {
    if (p && !owner.value) owner.value = p.owner
    if (p && margin.value === null) margin.value = p.sequenceMargin
  },
  { immediate: true },
)
const verifyTime = computed(() => {
  const bytes =
    plan.value?.tables.filter((t) => !t.excluded).reduce((a, t) => a + t.estimatedBytes, 0) ?? 0
  return { bytes, seconds: Math.max(1, Math.round(bytes / (100 * 1024 * 1024))) }
})
const required = computed(() => {
  const set = new Set<string>()
  if (level.value === 'counts') set.add('verification_counts_only')
  if (plan.value?.byQuietWindow) set.add('level_by_quiet_window')
  for (const g of plan.value?.generatedNotCarried ?? [])
    set.add(`generated_not_carried:${g.table}.${g.column}`)
  for (const s of plan.value?.sequences ?? []) if (s.needsAck) set.add(s.needsAck)
  for (const f of plan.value?.foreignKeys ?? []) if (f.needsAck) set.add(f.needsAck)
  return [...set].sort()
})
const acked = ref<string[]>([])

// 2. stop the writers
const typed = ref('')
const stopped = computed(() => typed.value === CDC_CONFIRM.cutover)
const cutting = useTaskAction<void>(
  () =>
    endpoints.cutoverCdcMirror(mirrorId.value, {
      confirm: CDC_CONFIRM.cutover,
      planDigest: cut.value!.planDigest,
      verification: level.value,
      owner: owner.value.trim(),
      // An emptied field holds '' (`v-model.number`): the margin of the plan applies, and '' is not sent.
      ...(typeof margin.value === 'number' ? { sequenceMargin: margin.value } : {}),
      acknowledge: acked.value.filter((a) => required.value.includes(a)),
    }),
  {
    invalidate: () => invalidate.value,
    onDone: () => {
      typed.value = ''
    },
  },
)
const ownerError = computed(() =>
  owner.value.trim() ? undefined : 'Name the role that will own the tables.',
)
const missingAcks = computed(() => required.value.filter((a) => !acked.value.includes(a)))

// 3. the level
const reason = computed(() => cut.value?.lastCode ?? null)
const REASON: Record<string, string> = {
  writers_active:
    'A write reached a mirrored table after the writers were said to be stopped. A writer of the source is still running: stop it, then cancel and start the cutover again.',
  open_transaction:
    'A transaction that began before the position is still open on the source. The level is not reached while it lasts.',
  not_reached: 'The mirror has not caught up to the position yet. It is still behind.',
}

// 5. finish
const finishing = ref(false)
const cancelling = ref(false)
const canCancel = computed(() => m.value?.state === 'cutover')
</script>

<template>
  <PageHeader
    :title="m ? `Cutover of ${m.name}` : 'Cutover'"
    subtitle="Turn the mirror into an ordinary database, in five saved steps."
  >
    <template #actions>
      <RouterLink class="btn" :to="{ name: 'mirror', params: { id: mirrorId } }"
        >Back to the mirror</RouterLink
      >
    </template>
  </PageHeader>
  <QueryBoundary
    :loading="mirror.isPending.value || cutoverQuery.isPending.value"
    :error="mirror.error.value ?? cutoverQuery.error.value"
    @retry="mirror.refetch()"
  >
    <div v-if="m" class="stack-lg" data-testid="cutover-page">
      <p>
        State of the mirror:
        <StatusBadge :meta="CDC_MIRROR_STATE[m.state]" />
        <span class="muted"> Step {{ step }} of 5.</span>
      </p>
      <p class="notice tone-warn" role="note" data-testid="cutover-warning">
        <span aria-hidden="true">&#9650;</span>
        The product cannot stop the writers of the source: you or its administrator do that, and you
        confirm it in step 2. The time of the verification is the time the writers stay stopped. No
        choice of verification level skips the verification; a lighter level only makes it shorter
        and sees less.
      </p>
      <p
        v-if="!['streaming', 'cutover', 'finishing', 'finished'].includes(m.state)"
        class="notice tone-info"
        role="status"
      >
        A cutover needs a mirror that is streaming. This one is "{{ m.state }}".
        <RouterLink
          :to="{ name: 'mirror', params: { id: mirrorId } }"
          data-testid="cutover-open-mirror"
          >{{
            ['paused', 'draft', 'ready'].includes(m.state)
              ? m.state === 'paused'
                ? 'Resume it on the mirror page.'
                : 'Check and start it on the mirror page.'
              : 'Open the mirror to see why.'
          }}</RouterLink
        >
      </p>

      <!-- 1 -->
      <section class="card stack" aria-labelledby="cu1" data-testid="cutover-step-1">
        <h2 id="cu1">1. The plan</h2>
        <template v-if="m.state === 'streaming' || cut">
          <p v-if="!cut" class="muted">
            The plan is read-only: it reads the source and the target and changes nothing. It lists
            the foreign keys and the sequences, what is not carried and the statements for the
            administrator of the source.
          </p>
          <ProblemNotice v-if="planning.error.value" :error="planning.error.value" />
          <TaskProgress
            v-if="planning.task.value && planning.isActive.value"
            :task="planning.task.value"
          />
          <div v-if="m.state === 'streaming'" class="row">
            <GateButton
              op="planCdcCutover"
              variant="primary"
              :disabled="planning.isBusy.value"
              data-testid="cutover-plan"
              @click="planning.run()"
            >
              {{ cut ? 'Plan again' : 'Make the plan' }}
            </GateButton>
          </div>
          <div v-if="plan" class="stack" data-testid="cutover-plan-report">
            <h3>Tables and the verification</h3>
            <TableWrap>
              <table class="table">
                <caption class="sr-only">
                  Tables of the cutover
                </caption>
                <thead>
                  <tr>
                    <th scope="col">Table</th>
                    <th scope="col">Level</th>
                    <th scope="col">What the level cannot see</th>
                    <th scope="col" class="num">To read</th>
                  </tr>
                </thead>
                <tbody>
                  <tr v-for="t in plan.tables" :key="t.name">
                    <th scope="row"><SafeName :value="t.name" :max="80" /></th>
                    <td>{{ t.excluded ? 'left out of the migration' : t.verify }}</td>
                    <td>{{ t.cannotSee }}</td>
                    <td class="num">{{ formatBytes(t.estimatedBytes) }}</td>
                  </tr>
                </tbody>
              </table>
            </TableWrap>
            <h3>Foreign keys</h3>
            <ul>
              <li v-for="f in plan.foreignKeys" :key="f.name">
                <SafeName :value="f.name" :max="80" />:
                {{
                  f.disposition === 'create' ? 'will be made' : `only reported (${f.disposition})`
                }}
              </li>
              <li v-if="plan.foreignKeys.length === 0" class="muted">None.</li>
            </ul>
            <h3>Sequences and identity columns</h3>
            <ul>
              <li v-for="s in plan.sequences" :key="s.name">
                <SafeName :value="s.name" :max="80" />:
                {{
                  s.disposition === 'set'
                    ? `set to ${s.value} plus the margin of ${plan.sequenceMargin}`
                    : `only reported ${s.reason}`
                }}
              </li>
              <li v-if="plan.sequences.length === 0" class="muted">None.</li>
            </ul>
            <h3>Column defaults that are set on the target</h3>
            <p v-if="!plan.defaultsPlanned" class="notice tone-warn" role="status">
              This plan was made by an older release and says nothing about the column defaults.
              Make a new plan.
            </p>
            <ul v-else data-testid="cutover-defaults">
              <li v-for="d in plan.columnDefaults" :key="`${d.table}.${d.column}`">
                <SafeName :value="`${d.table}.${d.column}`" :max="80" />:
                <SafeName :value="d.expression" :max="120" />
              </li>
              <li v-if="plan.columnDefaults.length === 0" class="muted">None.</li>
            </ul>
            <h3>Generated columns whose values are not carried</h3>
            <p v-if="!plan.generatedPlanned" class="notice tone-warn" role="status">
              This plan was made by an older release and did not look for generated columns. Make a
              new plan.
            </p>
            <ul v-else data-testid="cutover-generated">
              <li v-for="g in plan.generatedNotCarried" :key="`${g.table}.${g.column}`">
                <SafeName :value="`${g.table}.${g.column}`" :max="120" />: {{ g.reason }}. Compute
                it on the target after the finish.
              </li>
              <li v-if="plan.generatedNotCarried.length === 0" class="muted">None.</li>
            </ul>
            <h3>What is not carried</h3>
            <ul>
              <li v-for="n in plan.notCarried" :key="n">{{ n }}</li>
              <li v-if="plan.notCarried.length === 0" class="muted">Nothing is listed.</li>
            </ul>
            <p data-testid="cutover-estimate">
              The wait for the level is bounded by the setting of the cluster; the quiet window is
              {{ formatDuration(plan.quietSeconds) }}. Reading the tables takes about
              {{ formatDuration(verifyTime.seconds) }} for the level "{{ level }}" ({{
                formatBytes(verifyTime.bytes)
              }}).
              <strong>That is the time the writers stay stopped.</strong>
            </p>
            <p v-if="plan.byQuietWindow" class="notice tone-warn" role="status">
              This kind of source cannot prove the level: the level is taken from a quiet window of
              {{ formatDuration(plan.quietSeconds) }}, which needs the acknowledgement below and the
              level "checksums".
            </p>
            <h3>For the administrator of the source</h3>
            <p class="muted">
              The statements below are printed for the administrator of the source. The product runs
              none of them.
            </p>
            <ul>
              <li v-for="w in plan.writersHowTo" :key="w">{{ w }}</li>
            </ul>
            <template v-if="m.state === 'streaming'">
              <h3>Your choices</h3>
              <FormField
                v-slot="slot"
                label="Verification level"
                hint="No level skips the verification."
              >
                <select v-bind="slot" v-model="level" class="input" data-testid="cutover-level">
                  <option value="counts">
                    counts: the number of rows of each table (the lightest)
                  </option>
                  <option value="keys">keys: the keys of every row</option>
                  <option value="checksums">
                    checksums: a checksum of every row (the longest)
                  </option>
                </select>
              </FormField>
              <FormField
                v-slot="slot"
                label="Role that will own the tables"
                :error="ownerError"
                required
              >
                <input v-bind="slot" v-model="owner" class="input" data-testid="cutover-owner" />
              </FormField>
              <FormField
                v-slot="slot"
                label="Margin added to each sequence"
                hint="Empty uses the margin of the plan."
              >
                <input
                  v-bind="slot"
                  v-model.number="margin"
                  class="input num"
                  type="number"
                  min="0"
                />
              </FormField>
              <fieldset v-if="required.length" class="stack" data-testid="cutover-acks">
                <legend>What you must acknowledge</legend>
                <label v-for="a in required" :key="a" class="check">
                  <input
                    v-model="acked"
                    type="checkbox"
                    :value="a"
                    :data-testid="`cutover-ack-${a}`"
                  />
                  <code>{{ a }}</code>
                </label>
              </fieldset>
              <div class="row">
                <button
                  type="button"
                  class="btn btn-primary"
                  :aria-disabled="ownerError ? 'true' : undefined"
                  data-testid="cutover-next-1"
                  @click="!ownerError && (writersStopped = true)"
                >
                  Next: stop the writers
                </button>
              </div>
            </template>
          </div>
        </template>
      </section>

      <!-- 2 -->
      <section
        v-if="step >= 2"
        class="card stack"
        aria-labelledby="cu2"
        data-testid="cutover-step-2"
      >
        <h2 id="cu2">2. Stop the writers of the source</h2>
        <template v-if="step === 2">
          <p>
            Stop every application that writes to the source database, or revoke its write
            privileges, using the statements of the plan. The product cannot do it for you. Only
            when it is done, type the sentence below and start the cutover.
          </p>
          <TypeToConfirm v-model="typed" :expected="CDC_CONFIRM.cutover" />
          <ProblemNotice v-if="cutting.error.value" :error="cutting.error.value" />
          <p v-if="missingAcks.length" class="field-error" role="alert">
            Acknowledge first: {{ missingAcks.join(', ') }}.
          </p>
          <div class="row">
            <button type="button" class="btn" @click="writersStopped = false">
              Back to the plan
            </button>
            <GateButton
              op="cutoverCdcMirror"
              variant="danger"
              :disabled="!stopped || missingAcks.length > 0 || cutting.isBusy.value"
              data-testid="cutover-start"
              @click="cutting.run()"
            >
              The writers are stopped: start the cutover
            </GateButton>
          </div>
        </template>
        <p v-else data-testid="cutover-confirmed">
          Confirmed by {{ cut?.confirmedBy ?? 'an administrator'
          }}<template v-if="cut?.confirmedAt"> on {{ formatDateTime(cut.confirmedAt) }}</template
          >: the writers of the source are stopped.
        </p>
      </section>

      <!-- 3 -->
      <section
        v-if="step >= 3"
        class="card stack"
        aria-labelledby="cu3"
        data-testid="cutover-step-3"
      >
        <h2 id="cu3">3. The level</h2>
        <TaskProgress
          v-if="cutting.task.value && cutting.isActive.value"
          :task="cutting.task.value"
        />
        <dl class="kv">
          <dt>Position to reach</dt>
          <dd class="mono">{{ JSON.stringify(cut?.levelTarget ?? null) }}</dd>
          <dt>Position reached</dt>
          <dd class="mono" data-testid="cutover-reached">
            {{ cut?.levelReached ? JSON.stringify(cut.levelReached) : 'not reached yet' }}
          </dd>
          <dt>Quiet window</dt>
          <dd>{{ plan ? formatDuration(plan.quietSeconds) : '-' }}</dd>
        </dl>
        <p
          v-if="reason && step === 3"
          class="notice tone-danger"
          role="alert"
          data-testid="cutover-reason"
        >
          <strong>{{ reason }}</strong>: {{ REASON[reason] ?? 'The cutover cannot go on.' }}
        </p>
        <p v-if="m.state === 'cutover' && step === 3" class="muted">
          Waiting for the level. The writers stay stopped until the cutover is finished or
          cancelled.
        </p>
      </section>

      <!-- 4 -->
      <section
        v-if="step >= 4"
        class="card stack"
        aria-labelledby="cu4"
        data-testid="cutover-step-4"
      >
        <h2 id="cu4">4. Verification and preparation</h2>
        <p
          v-if="cut?.phase === 'failed'"
          class="notice tone-danger"
          role="alert"
          data-testid="cutover-failed"
        >
          The verification failed ({{ cut.lastCode }}). The tables are not finished. Cancel the
          cutover, look at the tables, and start again.
        </p>
        <TableWrap v-if="verification.length">
          <table class="table">
            <caption class="sr-only">
              Verification of the tables
            </caption>
            <thead>
              <tr>
                <th scope="col">Table</th>
                <th scope="col">Level</th>
                <th scope="col" class="num">Rows at the source</th>
                <th scope="col" class="num">Rows in the copy</th>
                <th scope="col">Result</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="v in verification" :key="v.name">
                <th scope="row"><SafeName :value="v.name" :max="80" /></th>
                <td>{{ v.level }}</td>
                <td class="num">{{ v.sourceCount ?? '-' }}</td>
                <td class="num">{{ v.targetCount ?? '-' }}</td>
                <td>{{ v.result }}</td>
              </tr>
            </tbody>
          </table>
        </TableWrap>
        <p v-else class="muted">The verification has not produced a result yet.</p>
        <p class="muted">
          The foreign keys and the sequences are made after the verification; the phase now is "{{
            cut?.phase
          }}". No value of a row is shown here.
        </p>
      </section>

      <!-- 5 -->
      <section
        v-if="step >= 5"
        class="card stack"
        aria-labelledby="cu5"
        data-testid="cutover-step-5"
      >
        <h2 id="cu5">5. Finish</h2>
        <p v-if="finished" class="notice tone-ok" role="status" data-testid="cutover-finished">
          <span aria-hidden="true">&#10003;</span> The mirror is finished. The tables are ordinary
          tables of the named owner.
        </p>
        <template v-else>
          <p class="notice tone-danger" role="note">
            <span aria-hidden="true">&#10006;</span> Finishing cannot be undone.
          </p>
          <p>
            Finishing removes the guard of the tables, the applier role, the runner, a PostgreSQL
            slot and, if the product added a rule for the applier role, that rule of pg_hba.conf
            (each instance reloads it). It does not touch the source: it stays as it is, and its
            administrator removes what the mirror needed there (the statements are in the plan).
          </p>
        </template>
        <div v-if="!finished" class="row">
          <GateButton
            op="finishCdcMirror"
            variant="danger"
            :disabled="m.state !== 'cutover' || cut?.phase !== 'ready'"
            :blocked-reason="
              m.state === 'cutover' && cut?.phase !== 'ready'
                ? 'The verification has not finished.'
                : ''
            "
            data-testid="cutover-finish"
            @click="finishing = true"
          >
            Finish the mirror
          </GateButton>
        </div>
      </section>

      <div v-if="canCancel" class="row">
        <GateButton
          op="cancelCdcCutover"
          :disabled="m.state !== 'cutover'"
          data-testid="cutover-cancel"
          @click="cancelling = true"
        >
          Cancel the cutover
        </GateButton>
        <span class="muted"
          >Possible until the finish is committed; the mirror goes back to streaming.</span
        >
      </div>
    </div>
  </QueryBoundary>

  <TaskActionDialog
    v-if="finishing"
    title="Finish the mirror"
    confirm-label="Finish the mirror"
    danger
    :type-to-confirm="CDC_CONFIRM.finish"
    :confirm-disabled="!owner.trim()"
    :start="
      () =>
        endpoints.finishCdcMirror(mirrorId, { confirm: CDC_CONFIRM.finish, owner: owner.trim() })
    "
    :invalidate="invalidate"
    @close="finishing = false"
  >
    <p>
      This cannot be undone. The tables become ordinary tables owned by
      <strong><SafeName :value="owner" :max="60" /></strong>, and the guard, the applier, the runner
      and the slot are removed. The source is not touched.
    </p>
  </TaskActionDialog>

  <TaskActionDialog
    v-if="cancelling"
    title="Cancel the cutover"
    confirm-label="Cancel the cutover"
    :start="() => endpoints.cancelCdcCutover(mirrorId)"
    :invalidate="invalidate"
    @close="cancelling = false"
  >
    <p>
      What the cutover made on the target is removed and the mirror goes back to streaming. You can
      let the writers of the source start again once the mirror says "Streaming".
    </p>
  </TaskActionDialog>
</template>
