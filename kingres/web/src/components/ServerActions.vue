<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The server operations, each with a confirmation that states the consequence: add server, remove
// server, restore preferred primaries, and (0.5.0) renew and revoke the certificates of a server. The failover has a
// dialog of its own (`FailoverDialog.vue`): it needs a plan, and its refusals have words of their own.
import { computed, reactive, ref } from 'vue'
import SafeName from './SafeName.vue'
import type { QueryKey } from '@tanstack/vue-query'
import TaskActionDialog from './TaskActionDialog.vue'
import FormField from './FormField.vue'
import GateButton from './GateButton.vue'
import { endpoints } from '@/api/endpoints'
import { useServers } from '@/api/queries'
import { RouterLink } from 'vue-router'
import PinChoice from './PinChoice.vue'
import FingerprintValue from './FingerprintValue.vue'
import { fingerprintError, normalizeFingerprint } from '@/lib/fingerprint'
import { firstError, nodeAddress, required, compact } from '@/lib/validators'
import type { Server } from '@/api/types'

const props = defineProps<{
  kind: 'add' | 'remove' | 'restore' | 'renew' | 'revoke'
  server?: Server
  invalidate?: QueryKey[]
}>()
// `drain` and `failover`: the step that a removal needs first, offered in the dialog itself (the page swaps the dialog).
const emit = defineEmits<{ close: []; drain: []; failover: [] }>()

const form = reactive({ address: '', setupToken: '', expectedFingerprint: '' })
const unpinned = ref(false)
const submitted = ref(false)
const servers = useServers()
/** The server a finished add task registered, with what the cluster recorded at first contact. */
function addedServer(task: { subject: { id: string } | null } | null) {
  return servers.data.value?.items.find((s) => s.id === task?.subject?.id) ?? null
}

const errors = computed(() =>
  compact({
    address: firstError(form.address, nodeAddress()),
    setupToken: firstError(form.setupToken, required('The setup token')),
    expectedFingerprint: unpinned.value
      ? undefined
      : form.expectedFingerprint.trim() === ''
        ? 'Enter the fingerprint of the new server, or choose below to trust whatever answers at the address.'
        : fingerprintError(form.expectedFingerprint),
  }),
)

function validate(): boolean {
  submitted.value = true
  return props.kind !== 'add' || Object.keys(errors.value).length === 0
}

const config = computed(() => {
  const id = props.server?.id ?? ''
  switch (props.kind) {
    case 'add':
      return {
        title: 'Add server',
        confirmLabel: 'Add server',
        danger: false,
        typeToConfirm: undefined as string | undefined,
        start: () =>
          endpoints.addServer({
            address: form.address,
            setupToken: form.setupToken,
            serverGroup: null,
            // The pin is the normal path; `allowUnpinned` is sent only for the explicit choice.
            ...(unpinned.value
              ? { allowUnpinned: true }
              : { expectedFingerprint: normalizeFingerprint(form.expectedFingerprint) }),
          }),
      }
    case 'remove':
      return {
        title: `Remove server ${props.server?.address ?? ''}`,
        confirmLabel: 'Remove server',
        danger: true,
        typeToConfirm: props.server?.address,
        start: () => endpoints.removeServer(id),
      }
    case 'renew':
      return {
        title: `Renew certificates of server ${props.server?.address ?? ''}`,
        confirmLabel: 'Renew now',
        danger: false,
        typeToConfirm: undefined as string | undefined,
        start: () => endpoints.renewServerCertificates(id),
      }
    case 'revoke':
      return {
        title: `Revoke certificates of server ${props.server?.address ?? ''}`,
        confirmLabel: 'Revoke certificates',
        danger: true,
        // The id, not the address: it is what the operation names and what the audit log records.
        typeToConfirm: props.server?.id,
        start: () => endpoints.revokeServerCertificates(id),
      }
    default:
      return {
        title: 'Restore preferred primaries',
        confirmLabel: 'Restore primaries',
        danger: false,
        typeToConfirm: undefined as string | undefined,
        start: () => endpoints.restorePreferredPrimaries(),
      }
  }
})
</script>

<template>
  <TaskActionDialog
    :title="config.title"
    :confirm-label="config.confirmLabel"
    :danger="config.danger"
    :type-to-confirm="config.typeToConfirm"
    :start="config.start"
    :validate="validate"
    :invalidate="invalidate"
    :wide="kind === 'revoke'"
    @close="emit('close')"
  >
    <template v-if="kind === 'add'" #result="{ task }">
      <div class="stack" data-testid="add-result">
        <template v-if="addedServer(task)">
          <strong>Fingerprint recorded for this server</strong>
          <FingerprintValue
            :fingerprint="addedServer(task)?.seenFingerprint ?? null"
            :pinned="addedServer(task)?.fingerprintPinned ?? false"
          />
        </template>
        <p v-if="task?.state === 'done'" class="notice tone-info" data-testid="add-next">
          <span>
            <strong>Next:</strong> the server holds no data yet. Start a
            <RouterLink :to="{ name: 'rebalance' }">rebalance</RouterLink> to give it its share.
          </span>
        </p>
      </div>
    </template>
    <template #default="{ fieldErrors }">
      <template v-if="kind === 'add'">
        <p>
          The server joins the cluster and shows as <strong>pending rebalance</strong>. No data
          moves until you start a rebalance.
        </p>
        <p class="muted" data-testid="add-prepare">
          Before you start: the new server runs KingresDB and is not yet in a cluster. Open its own
          panel and read two things there: its <strong>setup token</strong> and the
          <strong>fingerprint</strong> of its certificate.
        </p>
        <section class="form-step" aria-labelledby="add-s1">
          <h3 id="add-s1"><span class="step-num" aria-hidden="true">1</span> Where it is</h3>
          <FormField
            v-slot="slot"
            label="Server address"
            hint="host:port of the new server's panel port."
            :error="(submitted ? errors.address : undefined) ?? fieldErrors.address"
            required
          >
            <input v-bind="slot" v-model="form.address" class="input mono" data-autofocus />
          </FormField>
          <FormField
            v-slot="slot"
            label="Setup token of the new server"
            :error="(submitted ? errors.setupToken : undefined) ?? fieldErrors.setupToken"
            required
          >
            <input v-bind="slot" v-model="form.setupToken" class="input mono" autocomplete="off" />
          </FormField>
        </section>
        <section class="form-step" aria-labelledby="add-s2">
          <h3 id="add-s2">
            <span class="step-num" aria-hidden="true">2</span> Make sure it is the right one
          </h3>
          <PinChoice
            v-model:fingerprint="form.expectedFingerprint"
            v-model:unpinned="unpinned"
            purpose="add"
            hint="SHA-256 of the new server's certificate, 64 hex digits; colons are allowed. Read it on the new server's own panel."
            :error="
              (submitted ? errors.expectedFingerprint : undefined) ??
              fieldErrors['/expectedFingerprint'] ??
              fieldErrors.expectedFingerprint
            "
          />
        </section>
        <section class="form-step" aria-labelledby="add-s3">
          <h3 id="add-s3"><span class="step-num" aria-hidden="true">3</span> Where it belongs</h3>
          <p class="muted" data-testid="add-group-note">
            A server cannot be put into a server group while it is added. Add it first, then choose
            its group on the page of the server.
          </p>
        </section>
      </template>

      <template v-else-if="kind === 'remove'">
        <p>
          Server
          <strong><SafeName :value="server?.address ?? ''" kind="text" :max="80" /></strong> is
          unregistered, told to delete its PostgreSQL instance and the data of it on that machine,
          reset to an unconfigured server, and its certificate is revoked (the server shows as
          decommissioning meanwhile). It can join a cluster again afterwards.
        </p>
        <p>
          <strong>The server must not hold any bucket copy.</strong> Removing does not move data. To
          empty a server, drain it (below): it stops taking buckets and a
          <RouterLink :to="{ name: 'rebalance' }">rebalance</RouterLink> moves its buckets away.
          This server holds <strong>{{ server?.buckets.primary }}</strong> primary and
          <strong>{{ server?.buckets.replica }}</strong> replica buckets now.
        </p>
        <div
          v-if="server && server.buckets.primary + server.buckets.replica > 0"
          class="notice tone-warn"
          data-testid="remove-drain"
        >
          <span aria-hidden="true">&#9650;</span>
          <span class="stack" style="gap: var(--s-1)">
            <span
              >This server holds {{ server.buckets.primary + server.buckets.replica }} bucket
              copies, so it is refused now. Drain it first: its buckets move to the other servers,
              and it can be removed when it is empty (or by the drain itself).</span
            >
            <span>
              <GateButton op="drainServer" small @click="emit('drain')"
                >Drain this server...</GateButton
              >
            </span>
          </span>
        </div>
        <div
          v-if="server?.status === 'dead'"
          class="notice tone-warn"
          data-testid="remove-failover"
        >
          <span aria-hidden="true">&#9650;</span>
          <span class="stack" style="gap: var(--s-1)">
            <span>This server is dead: it is refused until it has been failed over.</span>
            <span>
              <GateButton op="failoverServer" small @click="emit('failover')"
                >Fail over this server...</GateButton
              >
            </span>
          </span>
        </div>
        <p class="muted">
          The server is refused while it hosts the cluster metadata (shard group 0) or is the
          manager leader, while it is the only server, while a rebalance runs, and when it is dead
          (fail it over first).
        </p>
        <p v-if="server?.certificateRevokedAt" class="notice tone-info">
          <span aria-hidden="true">&#9432;</span>
          <span>
            The certificates of this server are revoked. Removing it, and then joining it again with
            a new setup token, is the only way back. That works only for a server that holds no
            bucket copy<template v-if="server.buckets.primary + server.buckets.replica > 0"
              >, and this one still holds some</template
            >.
          </span>
        </p>
      </template>

      <template v-else-if="kind === 'renew'">
        <p>
          The manager leader issues a new certificate for server
          <strong><SafeName :value="server?.address ?? ''" kind="text" :max="80" /></strong> now and
          installs it on the server. Nothing is restarted and open connections keep working.
        </p>
        <p class="muted">
          A server renews its own certificate before it expires, so this is for when you do not want
          to wait, for example after the alert <em>Certificate renewal failed</em>. It is also the
          way to renew a certificate that has already expired: the leader can still reach the server
          although the server can no longer call the leader.
        </p>
      </template>

      <template v-else-if="kind === 'revoke'">
        <p class="notice tone-danger" data-testid="revoke-warning">
          <span aria-hidden="true">&#10006;</span>
          <span>
            <strong>This cannot be undone.</strong> Revoking the certificates of server
            <strong><SafeName :value="server?.id ?? ''" kind="text" :max="80" /></strong> makes
            every certificate it has invalid, in the whole cluster, for good.
          </span>
        </p>
        <h3>What happens</h3>
        <ul>
          <li>
            The revocation list is sent to every server and every database instance. The task waits
            for a server that is down, like every task that concerns the whole cluster.
          </li>
          <li>
            From then on every other server and every database instance refuses this server, in both
            directions: its calls to them (the internal API, forwarding, recording tasks, leaving)
            and the connections between the database instances (the sharding connections too) are
            refused, and so are their calls to it.
          </li>
          <li>Connections that are open now keep running until they end. New ones are refused.</li>
          <li>
            The server never gets a new certificate: <em>Renew now</em> answers that the
            certificates are revoked.
          </li>
        </ul>
        <h3>The only way back</h3>
        <p>
          Remove the server and join it again with a new setup token. Removing works
          <strong>only for a server that holds no bucket copy</strong>. A server that holds bucket
          copies can be removed only after it has been drained (its buckets moved to the other
          servers), so until then, for a server that holds data, revocation is a one-way door.
          <template v-if="server">
            Server <SafeName :value="server.id" kind="text" :max="80" /> holds
            <strong>{{ server.buckets.primary }}</strong> primary and
            <strong>{{ server.buckets.replica }}</strong> replica buckets now.
          </template>
        </p>
        <p class="muted">
          The certificates of the manager leader cannot be revoked (the server refuses with
          <em>Server hosts the cluster metadata</em>). If the manager leader does not hold the key
          of the certificate authority, nothing is revoked and nothing is changed.
        </p>
      </template>

      <template v-else>
        <p>
          Every shard group whose primary runs on a server other than its preferred one is switched
          back to its home server. Connections to those primaries are interrupted for a moment.
        </p>
      </template>
    </template>
  </TaskActionDialog>
</template>

<style scoped>
.form-step {
  display: flex;
  flex-direction: column;
  gap: var(--s-3);
  padding: var(--s-3) var(--s-4);
  background: var(--c-surface-2);
  border-radius: var(--radius);
}
.form-step h3 {
  display: flex;
  align-items: center;
  gap: var(--s-2);
  font-size: var(--fs-md);
}
.step-num {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 22px;
  height: 22px;
  font-size: var(--fs-xs);
  color: var(--c-accent-text);
  background: var(--c-accent);
  border-radius: 50%;
}
</style>
