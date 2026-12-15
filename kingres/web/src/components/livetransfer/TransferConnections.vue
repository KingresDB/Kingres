<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The connections to other servers of the live transfer (contract 0.52.0, phase 24): list, add, test and delete. A source is read by an
// incoming transfer, a target is written to by an outgoing push. A password is typed here, goes to the server once over TLS and is never
// shown again: the list says only whether one is held. The test answers with a code and the checks it made, never the text of the other
// server.
import { computed, ref, watch } from 'vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import TableWrap from '@/components/TableWrap.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import GateButton from '@/components/GateButton.vue'
import ConfirmDialog from '@/components/ConfirmDialog.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import AppDialog from '@/components/AppDialog.vue'
import FormField from '@/components/FormField.vue'
import SafeName from '@/components/SafeName.vue'
import { endpoints } from '@/api/endpoints'
import { describeProblem } from '@/api/problem'
import { keys } from '@/api/queries'
import type { ConnectionTest, TransferConnection } from '@/api/types'

const NAME_RE = /^[a-z0-9][a-z0-9_-]{0,62}$/

/** What each code of a test says, in words. */
const TEST_TEXT: Record<string, string> = {
  ok: 'Everything the transfer needs from this server is there.',
  address_refused: 'The cluster does not connect to this address.',
  unreachable: 'The server did not answer.',
  tls_failed:
    'TLS failed: the certificate does not chain to the root that is pinned, or does not name this host.',
  auth_failed: 'The server refused the login.',
  no_database: 'The server has no such database.',
  version_unsupported:
    'The version of the server is not supported (a source 15 to 19, a target 16 to 19).',
  wal_level_not_logical: 'The source runs with wal_level below logical.',
  role_lacks_rights: 'The role lacks a right that the transfer needs.',
}

const client = useQueryClient()
const list = useQuery({
  queryKey: keys.transferConnections,
  queryFn: endpoints.listTransferConnections,
})
const rows = computed(() => list.data.value?.items ?? [])
const refresh = () => client.invalidateQueries({ queryKey: keys.transferConnections })

const creating = ref(false)
const submitted = ref(false)
const form = ref({
  name: '',
  purpose: 'source' as 'source' | 'target',
  host: '',
  port: 5432 as number | string,
  databaseName: '',
  userName: '',
  sslmode: 'verify-full' as 'verify-full' | 'verify-ca',
  singleUse: false,
  password: '',
  rootCertificate: '',
})
// A password that was typed does not stay in the page: it is dropped when the dialog closes, however it closes.
watch(creating, (open) => {
  if (!open) {
    form.value.password = ''
    form.value.rootCertificate = ''
  }
})
const nameError = computed(() =>
  NAME_RE.test(form.value.name)
    ? undefined
    : 'Use lower-case letters, digits, "-" and "_", starting with a letter or digit (up to 63 characters).',
)
const portError = computed(() => {
  const p = Number(form.value.port)
  return Number.isInteger(p) && p >= 1 && p <= 65535 ? undefined : 'The port is 1 to 65535.'
})
const requiredError = (v: string, what: string) => (v.trim() ? undefined : `${what} is required.`)

const create = useMutation({
  // The request holds a secret: nothing of it stays in the mutation cache.
  gcTime: 0,
  mutationFn: () => {
    const f = form.value
    return endpoints.createTransferConnection({
      name: f.name,
      purpose: f.purpose,
      host: f.host.trim(),
      port: Number(f.port),
      databaseName: f.databaseName,
      userName: f.userName,
      sslmode: f.sslmode,
      singleUse: f.singleUse,
      password: f.password,
      ...(f.rootCertificate.trim() ? { rootCertificate: f.rootCertificate } : {}),
    })
  },
  onSuccess: () => {
    creating.value = false
    form.value.password = '' // the password is not kept in the page once it has gone
    submitted.value = false
  },
  onSettled: refresh,
})
const serverErrors = computed(() =>
  create.error.value ? describeProblem(create.error.value).fieldErrors : {},
)
const hasLocalError = computed(
  () =>
    !!nameError.value ||
    !!portError.value ||
    !!requiredError(form.value.host, 'The host') ||
    !!requiredError(form.value.databaseName, 'The database') ||
    !!requiredError(form.value.userName, 'The user') ||
    !form.value.password,
)

function submit(): void {
  submitted.value = true
  if (!hasLocalError.value) create.mutate()
}
function openCreate(): void {
  create.reset()
  form.value = {
    ...form.value,
    name: '',
    host: '',
    databaseName: '',
    userName: '',
    singleUse: false,
  }
  creating.value = true
}

const deleting = ref<TransferConnection | null>(null)
const remove = useMutation({
  mutationFn: (c: TransferConnection) => endpoints.deleteTransferConnection(c.connectionId),
  onSuccess: () => {
    deleting.value = null
  },
  onSettled: refresh,
})

const testing = ref<number | null>(null)
const results = ref<Record<number, ConnectionTest>>({})
const test = useMutation({
  mutationFn: (c: TransferConnection) => endpoints.testTransferConnection(c.connectionId),
  onMutate: (c) => {
    testing.value = c.connectionId
  },
  onSuccess: (r, c) => {
    results.value = { ...results.value, [c.connectionId]: r }
  },
  onSettled: () => {
    testing.value = null
    return refresh()
  },
})
const lastCode = (c: TransferConnection): string | null =>
  results.value[c.connectionId]?.code ?? c.lastTest?.code ?? null
</script>

<template>
  <section class="card stack" aria-labelledby="tc-h" data-testid="transfer-connections">
    <div class="row-between">
      <h2 id="tc-h">Connections to other servers</h2>
      <GateButton op="createTransferConnection" data-testid="tc-add" @click="openCreate">
        Add connection
      </GateButton>
    </div>
    <p class="muted">
      A target is written to by an outgoing push. A source is for the incoming direction, which is
      not built in this release, so nothing reads a saved source yet. The login is kept in the
      credential store, sealed on every server that can lead, and is never shown again. It is bound
      to the address it was saved for: a changed host, port, database, user or TLS mode stores it
      again, and a new password is asked for when the host, port or user changes. Every server that
      can lead needs to open the key of the store for that. Only
      <code>verify-full</code> and <code>verify-ca</code> are offered: a connection that does not
      check who answers would give the password to whoever stands in between.
    </p>
    <QueryBoundary
      :loading="list.isPending.value"
      :error="list.error.value"
      :empty="rows.length === 0"
      empty-title="No connections"
      empty-hint="Add the other server that a transfer reads from or writes to."
      @retry="list.refetch()"
    >
      <TableWrap>
        <table class="table">
          <caption class="sr-only">
            Connections to other servers
          </caption>
          <thead>
            <tr>
              <th scope="col">Name</th>
              <th scope="col">Purpose</th>
              <th scope="col">Server</th>
              <th scope="col">TLS</th>
              <th scope="col">Last test</th>
              <th scope="col">Actions</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="c in rows" :key="c.connectionId" :data-testid="`tc-row-${c.name}`">
              <th scope="row"><SafeName :value="c.name" :max="80" /></th>
              <td>{{ c.purpose }}</td>
              <td>
                <SafeName
                  :value="`${c.userName}@${c.host}:${c.port}/${c.databaseName}`"
                  :max="120"
                />
              </td>
              <td>{{ c.sslmode }}</td>
              <td>
                <template v-if="lastCode(c)">
                  <strong :data-testid="`tc-code-${c.name}`">{{ lastCode(c) }}</strong>
                  <span class="muted"> {{ TEST_TEXT[lastCode(c) ?? ''] ?? '' }}</span>
                </template>
                <span v-else class="muted">Not tested</span>
              </td>
              <td>
                <GateButton
                  op="testTransferConnection"
                  small
                  :disabled="testing === c.connectionId"
                  :data-testid="`tc-test-${c.name}`"
                  @click="test.mutate(c)"
                >
                  Test
                </GateButton>
                <GateButton
                  op="deleteTransferConnection"
                  small
                  variant="danger"
                  @click="deleting = c"
                >
                  Delete
                </GateButton>
              </td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
    </QueryBoundary>
    <ProblemNotice v-if="test.error.value" :error="test.error.value" />
  </section>

  <AppDialog
    v-if="creating"
    title="Add a connection to another server"
    :persistent="create.isPending.value"
    @close="creating = false"
  >
    <form id="tc-form" class="stack" novalidate autocomplete="off" @submit.prevent="submit">
      <ProblemNotice v-if="create.error.value" :error="create.error.value" />
      <p class="notice tone-warn" role="note">
        The password is sent once, over TLS, and stored sealed on every server of the cluster. The
        people who administer the other server can already read it there; the console never shows it
        again.
      </p>
      <FormField
        v-slot="slot"
        label="Name"
        :error="(submitted ? nameError : undefined) ?? serverErrors['name']"
        required
      >
        <input v-bind="slot" v-model="form.name" class="input" data-autofocus />
      </FormField>
      <FormField
        v-slot="slot"
        label="Purpose"
        hint="A target is written to by a push (PostgreSQL 16 to 19). A source is kept for the incoming direction (a transfer into this cluster)."
      >
        <select v-bind="slot" v-model="form.purpose" class="input">
          <option value="source">Source</option>
          <option value="target">Target</option>
        </select>
      </FormField>
      <FormField
        v-slot="slot"
        label="Host"
        :error="
          (submitted ? requiredError(form.host, 'The host') : undefined) ?? serverErrors['host']
        "
        required
      >
        <input v-bind="slot" v-model="form.host" class="input" />
      </FormField>
      <FormField
        v-slot="slot"
        label="Port"
        :error="(submitted ? portError : undefined) ?? serverErrors['port']"
        required
      >
        <input v-bind="slot" v-model="form.port" class="input num" inputmode="numeric" />
      </FormField>
      <FormField
        v-slot="slot"
        label="Database"
        :error="
          (submitted ? requiredError(form.databaseName, 'The database') : undefined) ??
          serverErrors['databaseName']
        "
        required
      >
        <input v-bind="slot" v-model="form.databaseName" class="input" />
      </FormField>
      <FormField
        v-slot="slot"
        label="User"
        :error="
          (submitted ? requiredError(form.userName, 'The user') : undefined) ??
          serverErrors['userName']
        "
        required
      >
        <input v-bind="slot" v-model="form.userName" class="input" />
      </FormField>
      <FormField
        v-slot="slot"
        label="Password"
        :error="
          (submitted && !form.password ? 'The password is required.' : undefined) ??
          serverErrors['password']
        "
        required
      >
        <input
          v-bind="slot"
          v-model="form.password"
          class="input"
          type="password"
          autocomplete="new-password"
        />
      </FormField>
      <FormField
        v-slot="slot"
        label="Check the certificate"
        hint="verify-full checks the chain and the name; verify-ca checks the chain only."
      >
        <select v-bind="slot" v-model="form.sslmode" class="input">
          <option value="verify-full">verify-full</option>
          <option value="verify-ca">verify-ca</option>
        </select>
      </FormField>
      <FormField
        v-slot="slot"
        label="Root certificate (PEM, optional)"
        hint="Needed when the other server's certificate is not signed by a public authority."
        :error="serverErrors['rootCertificate']"
      >
        <textarea
          v-bind="slot"
          v-model="form.rootCertificate"
          class="input"
          rows="4"
          spellcheck="false"
        ></textarea>
      </FormField>
      <label class="check">
        <input v-model="form.singleUse" type="checkbox" /> Single use: remove this connection and
        its secrets when the transfer that uses it ends
      </label>
    </form>
    <template #footer>
      <button
        type="button"
        class="btn"
        :disabled="create.isPending.value"
        @click="creating = false"
      >
        Cancel
      </button>
      <button
        type="submit"
        form="tc-form"
        class="btn btn-primary"
        :disabled="create.isPending.value"
        data-testid="tc-save"
      >
        Save connection
      </button>
    </template>
  </AppDialog>

  <ConfirmDialog
    v-if="deleting"
    :title="`Delete connection ${deleting.name}?`"
    confirm-label="Delete connection"
    danger
    :busy="remove.isPending.value"
    @cancel="deleting = null"
    @confirm="remove.mutate(deleting)"
  >
    <p>
      The connection and its stored login are removed from every server. A connection that an active
      transfer uses cannot be deleted.
    </p>
    <ProblemNotice v-if="remove.error.value" :error="remove.error.value" />
  </ConfirmDialog>
</template>
