<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The epoch of the aggregate log of one database (contract 0.51.0, design phase8-multinode-ledger.md 22): the origin and the origin of the
// next epoch, and, when a start of a new epoch froze the log and did not finish, what to do: send the closing statement again, or give
// the start up (only while no witness recorded it; the server decides and says why not). Starting an epoch (`startLedgerAggregateEpoch`) is
// asked for here too: the answer is 200 with the witnesses that recorded the closing statement, not a task.
import { computed, ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import ConfirmDialog from '@/components/ConfirmDialog.vue'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import SafeName from '@/components/SafeName.vue'
import { endpoints } from '@/api/endpoints'
import AppDialog from '@/components/AppDialog.vue'
import FormField from '@/components/FormField.vue'
import {
  keys,
  useLedgerAggregateEpoch,
  useLedgerStatusList,
  useLedgerWitnesses,
} from '@/api/queries'
import { safeText } from '@/lib/safe-text'

const props = defineProps<{ databaseName: string }>()
const client = useQueryClient()
// The epoch is asked for only when the database publishes: otherwise the server answers 409 ledger_not_published (a red line in the console of the browser).
const statuses = useLedgerStatusList()
const publication = computed(
  () => statuses.data.value?.items.find((s) => s.databaseName === props.databaseName)?.publication,
)
const published = computed(() => publication.value?.enabled === true)
const epoch = useLedgerAggregateEpoch(
  () => props.databaseName,
  () => published.value,
)
const view = computed(() => epoch.data.value)
const notice = ref<string | null>(null)
const abandoning = ref(false)
const reason = ref('abandoned in the console')

async function refresh(): Promise<void> {
  await client.invalidateQueries({ queryKey: keys.ledgerEpoch(props.databaseName) })
}
const resend = useMutation({
  mutationFn: () => endpoints.resendLedgerAggregateEpochClosing(props.databaseName),
  onSuccess: async (r) => {
    notice.value = `The closing statement was sent again: ${r.resent.length} witness(es) have it, ${r.behind.length} still behind.`
    await refresh()
  },
})
const abandon = useMutation({
  mutationFn: () =>
    endpoints.abandonLedgerAggregateEpochStart(props.databaseName, {
      reason: reason.value.trim(),
      confirm: props.databaseName,
    }),
  onSuccess: async () => {
    abandoning.value = false
    notice.value = 'The start was given up. The aggregate log goes on as before.'
    await refresh()
  },
})

// The start of a new epoch (`startLedgerAggregateEpoch`): the answer is 200, not a task, and names the witnesses that recorded the closing statement.
const witnesses = useLedgerWitnesses()
const starting = ref(false)
const kind = ref<'restore' | 'other'>('restore')
const startReason = ref('')
const confirmName = ref('')
const confirmHead = ref('')
const HEAD_RE = /^[0-9]+:[0-9a-f]{64}$/
/** Without a threshold the head must be confirmed by the operator; with one the witnesses decide and a head given must equal theirs. */
const headRequired = computed(() => witnesses.data.value?.settings.threshold === 0)
const headError = computed(() => {
  const h = confirmHead.value.trim()
  if (!h)
    return headRequired.value ? 'The head is required while the policy has no threshold.' : null
  return HEAD_RE.test(h) ? null : 'Write the head as size:root, the root in 64 hex digits.'
})
const startInvalid = computed(
  () =>
    startReason.value.trim() === '' ||
    startReason.value.trim().length > 200 ||
    confirmName.value !== props.databaseName ||
    headError.value !== null,
)
const start = useMutation({
  // Not kept: the request names a head the operator confirmed.
  gcTime: 0,
  mutationFn: () =>
    endpoints.startLedgerAggregateEpoch(props.databaseName, {
      kind: kind.value,
      reason: startReason.value.trim(),
      confirm: confirmName.value,
      ...(confirmHead.value.trim() ? { confirmHead: confirmHead.value.trim() } : {}),
    }),
  onSuccess: async (r) => {
    starting.value = false
    notice.value = `The new epoch ${r.epoch} was started: ${r.accepted.length} witness(es) recorded the closing statement, ${r.behind.length} did not${
      r.behind.length ? ` (${r.behind.join(', ')} stay on the old log)` : ''
    }.`
    await refresh()
    await client.invalidateQueries({ queryKey: keys.ledgerStatus })
  },
})
const tried = ref(false)
function submitStart(): void {
  tried.value = true
  if (!startInvalid.value) start.mutate()
}
function openStart(): void {
  tried.value = false
  start.reset()
  kind.value = 'restore'
  startReason.value = ''
  confirmName.value = ''
  confirmHead.value = ''
  starting.value = true
}
function closeStart(): void {
  starting.value = false
  start.reset()
}
function askResend(): void {
  resend.reset()
  resend.mutate()
}
function closeAbandon(): void {
  abandoning.value = false
  abandon.reset()
}
</script>

<template>
  <section class="card stack" aria-labelledby="epoch-h" data-testid="epoch-card">
    <h2 id="epoch-h">Epoch of the aggregate log</h2>
    <p v-if="!databaseName" class="muted">
      Choose a database on the Overview tab to see its epoch.
    </p>
    <p v-if="notice" class="notice tone-ok" role="status" data-testid="epoch-notice">
      <span aria-hidden="true">&#10003;</span><span>{{ notice }}</span>
    </p>
    <p
      v-if="databaseName && !published && !statuses.isPending.value"
      class="muted"
      data-testid="epoch-not-published"
    >
      The aggregate log has an epoch only while the database publishes its ledger. Publication is
      off for this database (or this server does not report it).
    </p>
    <QueryBoundary
      v-else-if="databaseName"
      :loading="epoch.isPending.value"
      :error="epoch.error.value"
      @retry="epoch.refetch()"
    >
      <template v-if="view">
        <dl class="facts" data-testid="epoch-facts">
          <div>
            <dt>Epoch</dt>
            <dd>{{ view.epoch }}</dd>
          </div>
          <div>
            <dt>Origin</dt>
            <dd class="mono wrap"><SafeName :value="view.origin" kind="text" :max="200" /></dd>
          </div>
          <div>
            <dt>Origin of the next epoch (declare it at every witness first)</dt>
            <dd class="mono wrap"><SafeName :value="view.nextOrigin" kind="text" :max="200" /></dd>
          </div>
        </dl>
        <p v-if="view.frozen" class="notice tone-warn" role="status" data-testid="epoch-frozen">
          <span aria-hidden="true">&#9650;</span>
          <span
            ><strong>Frozen.</strong> A start of a new epoch froze this log at
            <span class="mono"
              ><SafeName :value="view.frozenHead ?? ''" kind="text" :max="120" /></span
            >: nothing new is published for it and the witnesses are not asked about it. Finish the
            start (start the epoch again, with the new origin declared at enough witnesses), send
            the closing statement again, or give the start up. Giving up is possible only while no
            witness recorded the statement; the server says why when it is not.</span
          >
        </p>
        <div class="row">
          <GateButton
            op="resendLedgerAggregateEpochClosing"
            :disabled="resend.isPending.value || (view.epoch < 2 && !view.frozen)"
            @click="askResend"
            >Send the closing statement again</GateButton
          >
          <GateButton
            op="startLedgerAggregateEpoch"
            variant="danger"
            data-testid="epoch-start"
            @click="openStart"
            >Start a new epoch</GateButton
          >
          <GateButton
            v-if="view.frozen"
            op="abandonLedgerAggregateEpochStart"
            variant="danger"
            @click="abandoning = true"
            >Give up the start</GateButton
          >
        </div>
        <ProblemNotice v-if="resend.error.value" :error="resend.error.value" />
      </template>
    </QueryBoundary>
    <AppDialog
      v-if="starting"
      title="Start a new epoch of the aggregate log?"
      :persistent="start.isPending.value"
      @close="closeStart"
    >
      <form id="epoch-start-form" class="stack" novalidate @submit.prevent="submitStart">
        <p class="notice tone-warn" role="note">
          <span aria-hidden="true">&#9650;</span>
          <span
            >The aggregate log of <strong>{{ safeText(databaseName, 63) }}</strong> is closed under
            a statement that names the head the witnesses hold, and a new log begins under the
            origin of the next epoch. The history above that head is declared lost. Declare the next
            origin as a successor at every witness first, or they will refuse the statement.</span
          >
        </p>
        <FormField v-slot="slot" label="What happened">
          <select v-bind="slot" v-model="kind" class="input">
            <option value="restore">The system database was restored</option>
            <option value="other">Something else</option>
          </select>
        </FormField>
        <FormField
          v-slot="slot"
          label="Reason"
          :error="
            tried && startReason.trim() === ''
              ? 'The reason is required (up to 200 characters).'
              : undefined
          "
          required
        >
          <input v-bind="slot" v-model="startReason" class="input" type="text" maxlength="200" />
        </FormField>
        <FormField
          v-slot="slot"
          label="Head to close (size:root)"
          :hint="
            headRequired
              ? 'Required: the policy has no threshold, so every enabled witness must report this head.'
              : 'Optional with a threshold; when given it must equal the head the witnesses hold.'
          "
          :error="(tried ? headError : null) ?? undefined"
          :required="headRequired"
        >
          <input
            v-bind="slot"
            v-model="confirmHead"
            class="input mono"
            type="text"
            spellcheck="false"
            autocomplete="off"
          />
        </FormField>
        <FormField
          v-slot="slot"
          label="Type the name of the database to confirm"
          :error="
            tried && confirmName !== databaseName ? 'Type the name of the database.' : undefined
          "
          required
        >
          <input v-bind="slot" v-model="confirmName" class="input" type="text" autocomplete="off" />
        </FormField>
        <ProblemNotice v-if="start.error.value" :error="start.error.value" />
      </form>
      <template #footer>
        <button type="button" class="btn" :disabled="start.isPending.value" @click="closeStart">
          Cancel
        </button>
        <button
          type="submit"
          form="epoch-start-form"
          class="btn btn-danger"
          :disabled="start.isPending.value"
          data-testid="epoch-start-ok"
        >
          Start the new epoch
        </button>
      </template>
    </AppDialog>
    <ConfirmDialog
      v-if="abandoning"
      title="Give up this start of a new epoch?"
      confirm-label="Give up the start"
      danger
      :type-to-confirm="databaseName"
      :busy="abandon.isPending.value"
      @cancel="closeAbandon"
      @confirm="abandon.mutate()"
    >
      <p>
        The aggregate log of <strong>{{ safeText(databaseName, 63) }}</strong> is unfrozen and goes
        on with new checkpoints as before. This is allowed only while no witness recorded the
        closing statement; otherwise the only way on is to finish the start with the same head.
      </p>
      <label for="epoch-reason">Reason</label>
      <input id="epoch-reason" v-model="reason" type="text" maxlength="200" />
      <ProblemNotice v-if="abandon.error.value" :error="abandon.error.value" />
    </ConfirmDialog>
  </section>
</template>

<style scoped>
.facts {
  display: flex;
  flex-wrap: wrap;
  gap: var(--s-4);
  margin: 0;
}
.facts dt {
  color: var(--c-text-muted);
  font-size: var(--fs-sm);
}
.facts dd {
  margin: 0;
  font-weight: 600;
}
</style>
