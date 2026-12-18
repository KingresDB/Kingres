<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The stored LDAP bind passwords of the search-and-bind rules (contract 0.40.0, phase 16, increment 9b). The password is written once (it is staged: nothing
// changes for the logins), the directory is changed by the administrator, then the staged generation is activated. The password field has
// autocomplete="new-password", is cleared after the request, is never put in the URL or in the browser storage and is never shown again.
import { computed, ref } from 'vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import TaskActionDialog from '../TaskActionDialog.vue'
import QueryBoundary from '../QueryBoundary.vue'
import GateButton from '../GateButton.vue'
import TableWrap from '../TableWrap.vue'
import SafeName from '../SafeName.vue'
import ProblemNotice from '../ProblemNotice.vue'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'
import type { LdapBindSecret } from '@/api/types'
import { vBlockEnterSubmit } from '@/lib/forms'
import {
  CLEAR_PASSWORD_TEXT,
  HELD_OUT_TEXT,
  describeSecretState,
  ldapSecretsGate,
  passwordProblem,
} from '@/lib/ldap-secrets'

const client = useQueryClient()
const available = ldapSecretsGate.available
const list = useQuery({
  queryKey: keys.ldapSecrets,
  queryFn: endpoints.listLdapBindSecrets,
  enabled: available,
})

const reference = ref('')
const servers = ref('')
const startTls = ref(false)
const port = ref('')
const bindDn = ref('')
const baseDn = ref('')
const password = ref('')
const acknowledged = ref(false)
const localProblem = ref<string | null>(null)
const done = ref('')

const serverList = computed(() =>
  servers.value
    .split(',')
    .map((x) => x.trim())
    .filter((x) => x !== ''),
)

const set = useMutation({
  // The request holds a secret: nothing of it stays in the mutation cache.
  gcTime: 0,
  mutationFn: () =>
    endpoints.setLdapBindSecret(reference.value, {
      password: password.value,
      servers: serverList.value,
      scheme: startTls.value ? 'ldap' : 'ldaps',
      ...(port.value !== '' ? { port: Number(port.value) } : {}),
      startTls: startTls.value,
      bindDn: bindDn.value,
      baseDn: baseDn.value,
      acknowledgeClearPassword: acknowledged.value,
    }),
  // The value is cleared whether the request worked or not: it is never kept in the page.
  onSettled: () => {
    password.value = ''
  },
  onSuccess: async () => {
    done.value = `The new password of ${reference.value} is stored on every server as the staged generation. Nothing has changed for the logins yet: change the password in the directory, then activate it.`
    acknowledged.value = false
    await client.invalidateQueries({ queryKey: keys.ldapSecrets })
  },
})

function submit(): void {
  done.value = ''
  localProblem.value =
    passwordProblem(password.value) ??
    (!/^[A-Za-z0-9_-]{1,64}$/.test(reference.value)
      ? 'The reference is 1 to 64 letters, digits, - and _.'
      : null) ??
    (serverList.value.length === 0 ? 'Name at least one directory server.' : null) ??
    (bindDn.value === '' ? 'Enter the DN of the service account.' : null)
  if (localProblem.value) {
    password.value = ''
    return
  }
  set.mutate()
}

const activateGeneration = ref<Record<string, string>>({})
// Activating changes the password every login of a rule uses, and deleting removes it. Both start a task: each is confirmed in a
// dialog that follows the task, and a refusal (a rule still names the password, a server is down) is told there.
const activating = ref<{ id: string; generation: number } | null>(null)
const deleting = ref<string | null>(null)
// The status of one reference, read from every server now (the list above is the state as the manager last knew it). The answer is shown under the row.
const status = ref<Record<string, LdapBindSecret>>({})
const checkStatus = useMutation({
  mutationFn: (id: string) => endpoints.getLdapBindSecretStatus(id),
  onSuccess: (s, id) => {
    status.value = { ...status.value, [id]: s }
  },
})
const confirmChanged = useMutation({
  mutationFn: (id: string) => endpoints.confirmLdapBindPasswordChanged(id),
  onSuccess: () => client.invalidateQueries({ queryKey: keys.ldapSecrets }),
})
</script>

<template>
  <section class="stack" aria-labelledby="ldap-secrets-title" data-testid="ldap-secrets">
    <h2 id="ldap-secrets-title">Stored LDAP bind passwords</h2>
    <p v-if="!available" class="muted" data-testid="ldap-secrets-held-out">
      {{ HELD_OUT_TEXT }}
    </p>
    <template v-else>
      <p class="muted">
        A search-and-bind rule logs in to the directory with a service account. Its password is
        stored here and a rule names it by its reference. The password is never shown again.
      </p>
      <QueryBoundary
        :loading="list.isPending.value"
        :error="list.error.value"
        @retry="list.refetch()"
      >
        <TableWrap v-if="list.data.value && list.data.value.items.length > 0">
          <table class="table">
            <caption class="sr-only">
              Stored LDAP bind passwords
            </caption>
            <thead>
              <tr>
                <th scope="col">Reference</th>
                <th scope="col">Active</th>
                <th scope="col">Staged</th>
                <th scope="col">Rules</th>
                <th scope="col">Servers</th>
                <th scope="col">Actions</th>
              </tr>
            </thead>
            <tbody>
              <tr
                v-for="r in list.data.value.items"
                :key="r.secretId"
                :data-testid="`secret-${r.secretId}`"
              >
                <th scope="row"><SafeName :value="r.secretId" kind="text" :max="64" /></th>
                <td>{{ r.activeGeneration || 'none' }}</td>
                <td>{{ r.stagedGeneration || 'none' }}</td>
                <td>{{ r.referencedBy }}</td>
                <td>
                  <ul class="plain">
                    <li v-for="s in r.servers" :key="s.serverId">
                      <SafeName :value="s.serverId" kind="text" :max="60" />:
                      {{ describeSecretState(s.state) }}
                    </li>
                  </ul>
                </td>
                <td class="row">
                  <template v-if="r.stagedGeneration > 0">
                    <label>
                      <span class="sr-only">Staged generation to activate</span>
                      <input
                        v-model="activateGeneration[r.secretId]"
                        type="number"
                        min="1"
                        :placeholder="String(r.stagedGeneration)"
                        class="input-small"
                      />
                    </label>
                    <GateButton
                      op="activateLdapBindSecret"
                      small
                      :disabled="!activateGeneration[r.secretId]"
                      @click="
                        activating = {
                          id: r.secretId,
                          generation: Number(activateGeneration[r.secretId]),
                        }
                      "
                    >
                      Activate
                    </GateButton>
                  </template>
                  <GateButton
                    op="getLdapBindSecretStatus"
                    small
                    :disabled="checkStatus.isPending.value"
                    :aria-label="`Check the servers for ${r.secretId}`"
                    :data-testid="`secret-check-${r.secretId}`"
                    @click="checkStatus.mutate(r.secretId)"
                  >
                    Check the servers
                  </GateButton>
                  <GateButton
                    op="deleteLdapBindSecret"
                    small
                    variant="danger"
                    @click="deleting = r.secretId"
                  >
                    Delete
                  </GateButton>
                  <GateButton
                    v-if="r.pendingReminders && r.pendingReminders.length > 0"
                    op="confirmLdapBindPasswordChanged"
                    small
                    :disabled="confirmChanged.isPending.value"
                    @click="confirmChanged.mutate(r.secretId)"
                  >
                    The directory password was changed
                  </GateButton>
                </td>
              </tr>
              <tr
                v-for="r in list.data.value.items.filter((x) => status[x.secretId])"
                :key="`status-${r.secretId}`"
                :data-testid="`secret-status-${r.secretId}`"
              >
                <td colspan="6">
                  <strong>Read from the servers just now:</strong>
                  active {{ status[r.secretId]!.activeGeneration || 'none' }}, staged
                  {{ status[r.secretId]!.stagedGeneration || 'none' }}.
                  <ul class="plain">
                    <li v-for="s in status[r.secretId]!.servers" :key="s.serverId">
                      <SafeName :value="s.serverId" kind="text" :max="60" />:
                      {{ describeSecretState(s.state) }} (active generation
                      {{ s.activeGeneration }}, staged {{ s.stagedGeneration }})
                    </li>
                  </ul>
                </td>
              </tr>
            </tbody>
          </table>
        </TableWrap>
        <p v-else class="muted">No bind password is stored.</p>
      </QueryBoundary>
      <ProblemNotice
        v-if="checkStatus.error.value"
        :error="checkStatus.error.value"
        data-testid="secret-check-error"
      />
      <ProblemNotice v-if="confirmChanged.error.value" :error="confirmChanged.error.value" />

      <form
        v-block-enter-submit
        class="stack"
        autocomplete="off"
        data-testid="ldap-secret-form"
        @submit.prevent="submit"
      >
        <h3>Store a new password</h3>
        <p class="notice tone-warn" role="note" data-testid="clear-password-text">
          <span aria-hidden="true">&#9650;</span>
          <span>{{ CLEAR_PASSWORD_TEXT }}</span>
        </p>
        <label class="field"
          ><span>Reference (a new reference for another directory or account)</span>
          <input v-model="reference" type="text" maxlength="64" autocomplete="off" />
        </label>
        <label class="field"
          ><span>Directory servers, comma separated</span>
          <input v-model="servers" type="text" autocomplete="off" />
        </label>
        <label class="field row"
          ><input v-model="startTls" type="checkbox" /><span
            >Upgrade a plain connection with STARTTLS (otherwise ldaps)</span
          >
        </label>
        <label class="field"
          ><span>Port (the default of the scheme when empty)</span>
          <input v-model="port" type="number" min="1" max="65535" autocomplete="off" />
        </label>
        <label class="field"
          ><span>DN of the service account</span>
          <input v-model="bindDn" type="text" autocomplete="off" />
        </label>
        <label class="field"
          ><span>Base DN of the search</span>
          <input v-model="baseDn" type="text" autocomplete="off" />
        </label>
        <label class="field"
          ><span>Password of the service account</span>
          <input
            v-model="password"
            type="password"
            name="ldap-bind-secret"
            autocomplete="new-password"
            spellcheck="false"
            data-testid="ldap-secret-password"
          />
        </label>
        <label class="field row"
          ><input v-model="acknowledged" type="checkbox" data-testid="ldap-secret-ack" /><span
            >I have read this: the password is sealed in the store of every server and read from
            there at login, and code that runs as the server user can still read it.</span
          >
        </label>
        <p v-if="localProblem" class="notice tone-bad" role="alert" data-testid="ldap-secret-local">
          {{ localProblem }}
        </p>
        <ProblemNotice v-if="set.error.value" :error="set.error.value" />
        <p v-if="done" class="notice tone-ok" role="status" data-testid="ldap-secret-done">
          {{ done }}
        </p>
        <div class="row">
          <GateButton
            op="setLdapBindSecret"
            variant="primary"
            type="submit"
            :disabled="!acknowledged || set.isPending.value"
            :blocked-reason="acknowledged ? '' : 'Confirm that you have read the text above.'"
          >
            Store as the staged password
          </GateButton>
        </div>
      </form>
    </template>
  </section>

  <TaskActionDialog
    v-if="activating"
    title="Activate the staged password"
    confirm-label="Activate"
    :start="() => endpoints.activateLdapBindSecret(activating!.id, activating!.generation)"
    :invalidate="[keys.ldapSecrets]"
    @close="activating = null"
  >
    <p>
      Generation {{ activating.generation }} of {{ activating.id }} becomes the password that the
      logins of every rule that names it use. Change the password in the directory first, or those
      logins fail. The servers reload at slightly different moments, so for some seconds a server
      can still use the old password.
    </p>
  </TaskActionDialog>
  <TaskActionDialog
    v-if="deleting"
    title="Delete the stored password"
    confirm-label="Delete"
    danger
    :start="() => endpoints.deleteLdapBindSecret(deleting!)"
    :invalidate="[keys.ldapSecrets]"
    @close="deleting = null"
  >
    <p>
      The stored password {{ deleting }} is removed from every server and cannot be brought back. It
      is refused while a network rule names it. Afterwards the password of the directory account
      must be changed: old copies of the files may still hold it.
    </p>
  </TaskActionDialog>
</template>
