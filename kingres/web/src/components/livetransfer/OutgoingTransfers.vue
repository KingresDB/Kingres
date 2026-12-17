<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The outgoing transfers (contract 0.52.0, phase 24): list, start a push, set the sequences, rotate the secret and abandon. A push pours a database of this cluster into
// another PostgreSQL server that an administrator saved as a connection of purpose target. The target's administrators hold the
// replication login of the cluster and see the text of the subscriptions, so every start asks the administrator to confirm that the
// target is trusted, in words, before the request is made.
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
import type { LiveTransfer } from '@/api/types'
import type { components } from '@/api/schema'
import { parseTargetAddresses } from '@/lib/targetAddresses'
import { connectionRequest } from '@/lib/connection-request'

type S = components['schemas']

/** The states that still hold slots, a role and rules on the cluster: only these can be abandoned. */
const ENDED = ['finished', 'abandoned', 'failed', 'expired']
/** The states in which subscriptions exist and stream: only then can the secret be rotated or the sequences be set. */
const FLOWING = ['copying', 'streaming']

const client = useQueryClient()
const list = useQuery({ queryKey: keys.liveTransfers, queryFn: endpoints.listLiveTransfers })
const rows = computed(() => (list.data.value?.items ?? []).filter((t) => t.direction !== 'in'))
const connections = useQuery({
  queryKey: keys.transferConnections,
  queryFn: endpoints.listTransferConnections,
})
const targets = computed(() =>
  (connections.data.value?.items ?? []).filter((c) => c.purpose === 'target'),
)
const connectionName = (id: number | null): string =>
  (connections.data.value?.items ?? []).find((c) => c.connectionId === id)?.name ?? '-'
const refresh = () => client.invalidateQueries({ queryKey: keys.liveTransfers })

const starting = ref(false)
const submitted = ref(false)
const form = ref({
  databaseName: '',
  connectionId: '' as number | '',
  addresses: '',
  trusted: false,
  anyAddress: false,
  wideAck: false,
  mayLog: false,
})
/** The addresses of the target as the field holds them now; the server checks them again. */
const parsed = computed(() => parseTargetAddresses(form.value.addresses))
const addressError = computed(() => parsed.value.errors[0])
const anyAddressError = computed(() =>
  parsed.value.addresses.length === 0 && !form.value.anyAddress
    ? 'Name the addresses of the target, or confirm that it may log in from any address.'
    : undefined,
)
const wideError = computed(() =>
  parsed.value.wide.length > 0 && !form.value.wideAck
    ? 'Confirm the wide network, or write a narrower one.'
    : undefined,
)
const databaseError = computed(() =>
  form.value.databaseName.trim() ? undefined : 'The database is required.',
)
const connectionError = computed(() =>
  form.value.connectionId === '' ? 'Choose the target.' : undefined,
)
const trustError = computed(() =>
  form.value.trusted ? undefined : 'Confirm that the target is trusted.',
)
const start = useMutation({
  mutationFn: () =>
    endpoints.startLiveTransfer({
      databaseName: form.value.databaseName.trim(),
      mode: 'push',
      connectionId: Number(form.value.connectionId),
      ...(parsed.value.addresses.length > 0 ? { targetAddresses: parsed.value.addresses } : {}),
      acknowledge: [
        'trusted_target',
        ...(parsed.value.addresses.length === 0 ? ['transfer_role_any_address'] : []),
        ...(parsed.value.wide.length > 0 ? ['wide_target_network'] : []),
        ...(form.value.mayLog ? ['target_may_log_password'] : []),
      ],
    }),
  onSuccess: () => {
    starting.value = false
    submitted.value = false
  },
  onSettled: refresh,
})
function addTarget(): void {
  starting.value = false
  connectionRequest.value = 'target'
}
function openStart(): void {
  start.reset()
  submitted.value = false
  form.value = {
    databaseName: '',
    connectionId: '',
    addresses: '',
    trusted: false,
    anyAddress: false,
    wideAck: false,
    mayLog: false,
  }
  starting.value = true
}
function submit(): void {
  submitted.value = true
  if (
    !databaseError.value &&
    !connectionError.value &&
    !addressError.value &&
    !anyAddressError.value &&
    !wideError.value &&
    !trustError.value
  )
    start.mutate()
}

// The confirmed setting of the sequences (logical replication does not carry them): after the application stopped, before the switch.
const sequencing = ref<LiveTransfer | null>(null)
const sequenceResult = ref<S['LiveTransferSequences'] | null>(null)
const sequences = useMutation({
  mutationFn: (t: LiveTransfer) => endpoints.setLiveTransferSequences(t.transferId),
  onSuccess: (r) => {
    sequencing.value = null
    sequenceResult.value = r as S['LiveTransferSequences']
  },
  onSettled: refresh,
})
// A new replication role and password for the transfer; the password is never shown.
const rotating = ref<LiveTransfer | null>(null)
const rotated = ref<string | null>(null)
const rotate = useMutation({
  onMutate: () => {
    rotated.value = null // the notice of an earlier rotation does not stay beside the result of this one
  },
  mutationFn: (t: LiveTransfer) => endpoints.rotateLiveTransferSecret(t.transferId),
  onSuccess: (_r, t) => {
    rotating.value = null
    rotated.value = t.databaseName
  },
  onSettled: refresh,
})

const abandoning = ref<LiveTransfer | null>(null)
const removeTables = ref(false)
const abandon = useMutation({
  mutationFn: (t: LiveTransfer) =>
    endpoints.abandonLiveTransfer(t.transferId, { removeTargetTables: removeTables.value }),
  onSuccess: () => {
    abandoning.value = null
    removeTables.value = false
  },
  onSettled: refresh,
})
</script>

<template>
  <section class="card stack" aria-labelledby="ot-h" data-testid="outgoing-transfers">
    <div class="row-between">
      <h2 id="ot-h">Outgoing transfers</h2>
      <GateButton op="startLiveTransfer" data-testid="ot-start" @click="openStart">
        Start a push
      </GateButton>
    </div>
    <p class="muted">
      A push pours a database of this cluster into another PostgreSQL server (16 to 19) that you
      saved as a target connection. The target pulls the changes, so it needs to reach every server
      of this cluster. Nothing is changed on the target apart from the tables and subscriptions of
      the transfer.
    </p>
    <QueryBoundary
      :loading="list.isPending.value"
      :error="list.error.value"
      :empty="rows.length === 0"
      empty-title="No transfers"
      empty-hint="Start a push to copy a database to another server."
      @retry="list.refetch()"
    >
      <TableWrap>
        <table class="table">
          <caption class="sr-only">
            Outgoing transfers
          </caption>
          <thead>
            <tr>
              <th scope="col">Database</th>
              <th scope="col">Mode</th>
              <th scope="col">State</th>
              <th scope="col">Target</th>
              <th scope="col">Started by</th>
              <th scope="col">Actions</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="t in rows" :key="t.transferId" :data-testid="`ot-row-${t.transferId}`">
              <th scope="row"><SafeName :value="t.databaseName" :max="80" /></th>
              <td>{{ t.direction === 'out' ? (t.mode ?? 'out') : 'in' }}</td>
              <td>
                <strong :data-testid="`ot-state-${t.transferId}`">{{ t.state }}</strong>
                <span v-if="t.stateDetail" class="muted"> {{ t.stateDetail }}</span>
              </td>
              <td><SafeName :value="connectionName(t.connectionId)" :max="60" /></td>
              <td><SafeName :value="t.createdBy" :max="60" /></td>
              <td class="row">
                <GateButton
                  op="setLiveTransferSequences"
                  small
                  :disabled="!FLOWING.includes(t.state)"
                  :data-testid="`ot-sequences-${t.transferId}`"
                  @click="sequencing = t"
                >
                  Set the sequences
                </GateButton>
                <GateButton
                  op="rotateLiveTransferSecret"
                  small
                  :disabled="!FLOWING.includes(t.state)"
                  :data-testid="`ot-rotate-${t.transferId}`"
                  @click="rotating = t"
                >
                  New password
                </GateButton>
                <GateButton
                  op="abandonLiveTransfer"
                  small
                  variant="danger"
                  :disabled="ENDED.includes(t.state) || t.state === 'abandoning'"
                  :data-testid="`ot-abandon-${t.transferId}`"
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
    <p v-if="rotated" class="notice tone-ok" role="status" data-testid="ot-rotated">
      The transfer of <SafeName :value="rotated" :max="80" /> uses a new replication role and
      password; the old role is shut and dropped.
    </p>
  </section>

  <AppDialog
    v-if="starting"
    title="Start a push of a database"
    :persistent="start.isPending.value"
    @close="starting = false"
  >
    <form id="ot-form" class="stack" novalidate autocomplete="off" @submit.prevent="submit">
      <ProblemNotice v-if="start.error.value" :error="start.error.value" />
      <FormField
        v-slot="slot"
        label="Database"
        :error="submitted ? databaseError : undefined"
        required
      >
        <input v-bind="slot" v-model="form.databaseName" class="input" data-autofocus />
      </FormField>
      <p
        v-if="connections.isSuccess.value && targets.length === 0"
        class="notice tone-info"
        role="status"
        data-testid="ot-no-target"
      >
        <span>No connection of purpose target is saved yet. A push needs one.</span>
        <GateButton
          op="createTransferConnection"
          small
          data-testid="ot-add-target"
          @click="addTarget"
        >
          Add a target connection
        </GateButton>
      </p>
      <FormField
        v-slot="slot"
        label="Target"
        :error="submitted ? connectionError : undefined"
        hint="A connection of purpose target. Save one under Connections to other servers."
        required
      >
        <select v-bind="slot" v-model="form.connectionId" class="input">
          <option value="">Choose a target</option>
          <option v-for="c in targets" :key="c.connectionId" :value="c.connectionId">
            {{ safeText(c.name, 80) }}
          </option>
        </select>
      </FormField>
      <FormField
        v-slot="slot"
        label="Addresses of the target"
        :error="submitted ? addressError : undefined"
        hint="Addresses or networks (CIDR) that the target connects from, separated by commas or lines, for example 203.0.113.5 or 203.0.113.0/24. The replication login of the transfer is admitted from them only and refused from every other address."
      >
        <textarea
          v-bind="slot"
          v-model="form.addresses"
          class="input"
          rows="2"
          spellcheck="false"
          data-testid="ot-addresses"
        />
      </FormField>
      <template v-if="parsed.addresses.length === 0">
        <label class="check">
          <input v-model="form.anyAddress" type="checkbox" data-testid="ot-anyaddress" /> I
          understand that, without addresses, the login of the transfer is admitted from any address
          that the network rules admit for a password login
        </label>
        <p v-if="submitted && anyAddressError" class="field-error" role="alert">
          {{ anyAddressError }}
        </p>
      </template>
      <template v-if="parsed.wide.length > 0">
        <label class="check">
          <input v-model="form.wideAck" type="checkbox" data-testid="ot-wide" /> I confirm the wide
          network ({{ parsed.wide.join(', ') }}): every address in it may use the login
        </label>
        <p v-if="submitted && wideError" class="field-error" role="alert">{{ wideError }}</p>
      </template>
      <p class="notice tone-warn" role="note">
        The administrators of the target will hold the replication login of this cluster: it is in
        the subscriptions that are made there, in their WAL and backups, and the text of the
        statement can reach their log. Push only to a server that you trust.
      </p>
      <label class="check">
        <input v-model="form.trusted" type="checkbox" data-testid="ot-trusted" /> I confirm that the
        target is trusted
      </label>
      <p v-if="submitted && trustError" class="field-error" role="alert">{{ trustError }}</p>
      <label class="check">
        <input v-model="form.mayLog" type="checkbox" data-testid="ot-maylog" /> The login of the
        target is not a superuser of it: its log may show the replication password
      </label>
      <p class="muted">
        Tick this when the push is refused for it. A login that is not a superuser cannot keep the
        password out of the target's log, and a failed subscription writes its statement there. The
        password is made by the cluster and never shown to anyone.
      </p>
    </form>
    <template #footer>
      <button type="button" class="btn" :disabled="start.isPending.value" @click="starting = false">
        Cancel
      </button>
      <button
        type="submit"
        form="ot-form"
        class="btn btn-primary"
        :disabled="start.isPending.value"
        data-testid="ot-save"
      >
        Start the push
      </button>
    </template>
  </AppDialog>

  <ConfirmDialog
    v-if="sequencing"
    :title="`Set the sequences of ${sequencing.databaseName} on the target?`"
    confirm-label="Set the sequences"
    :busy="sequences.isPending.value"
    @cancel="sequencing = null"
    @confirm="sequences.mutate(sequencing)"
  >
    <p>
      Logical replication does not carry the value of a sequence. Every sequence that the tables of
      the transfer use is set on the target to the largest value any group handed out plus 1000, and
      never lower than the target already is. Do this after the application is stopped and before it
      is switched to the target; switch only when no sequence failed.
    </p>
    <ProblemNotice v-if="sequences.error.value" :error="sequences.error.value" />
  </ConfirmDialog>

  <AppDialog
    v-if="sequenceResult"
    title="The sequences on the target"
    @close="sequenceResult = null"
  >
    <p
      :class="sequenceResult.ok ? 'notice tone-ok' : 'notice tone-danger'"
      role="status"
      data-testid="ot-sequences-ok"
    >
      {{
        sequenceResult.ok
          ? 'Every sequence is set: the application can be switched to the target.'
          : 'A sequence could not be set: do not switch yet. Fix it and set the sequences again.'
      }}
    </p>
    <TableWrap>
      <table class="table" data-testid="ot-sequences-result">
        <caption class="sr-only">
          The outcome of every sequence
        </caption>
        <thead>
          <tr>
            <th scope="col">Sequence</th>
            <th scope="col">Outcome</th>
            <th scope="col" class="num">Value</th>
            <th scope="col">Detail</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="r in sequenceResult.results" :key="r.name">
            <th scope="row"><SafeName :value="r.name" :max="120" /></th>
            <td>{{ r.outcome }}</td>
            <td class="num">{{ r.value ?? '' }}</td>
            <td><SafeName :value="r.detail ?? ''" :max="200" /></td>
          </tr>
        </tbody>
      </table>
    </TableWrap>
    <template #footer>
      <button type="button" class="btn" @click="sequenceResult = null">Close</button>
    </template>
  </AppDialog>

  <ConfirmDialog
    v-if="rotating"
    :title="`A new password for the transfer of ${rotating.databaseName}?`"
    confirm-label="Rotate"
    :busy="rotate.isPending.value"
    @cancel="rotating = null"
    @confirm="rotate.mutate(rotating)"
  >
    <p>
      A new replication role with a new password is made on every group with the same rights, every
      subscription on the target is moved to it, and only then is the old role shut and dropped. The
      password is never shown. The target must answer; if it does not, nothing is changed.
    </p>
    <ProblemNotice v-if="rotate.error.value" :error="rotate.error.value" />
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
      The target is stopped from reconnecting, the slots of the transfer are dropped on every group
      and the subscriptions on the target are removed. The tables on the target are kept unless you
      tick the box below.
    </p>
    <label class="check">
      <input v-model="removeTables" type="checkbox" data-testid="ot-remove-tables" /> Also drop the
      tables on the target that this transfer made
    </label>
    <ProblemNotice v-if="abandon.error.value" :error="abandon.error.value" />
  </ConfirmDialog>
</template>
