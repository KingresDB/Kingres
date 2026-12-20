<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The shared credential store (contract 0.43.0; ADR 0067). The page shows the STATE of the secrets that KingresDB keeps for other systems:
// the kind, the owner, the generations and what every server holds. It has no field that takes a secret and none that shows one: a secret is written where its owner
// is made (a backup repository, a transfer connection), and no operation of the store returns it.
import { computed, ref } from 'vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import ConfirmDialog from '../ConfirmDialog.vue'
import QueryBoundary from '../QueryBoundary.vue'
import GateButton from '../GateButton.vue'
import TableWrap from '../TableWrap.vue'
import SafeName from '../SafeName.vue'
import ProblemNotice from '../ProblemNotice.vue'
import TaskActionDialog from '../TaskActionDialog.vue'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'
import {
  MAP_GROUP_AUDIENCE_TEXT,
  PROTECTION_TEXT,
  describeStoredSecretKind,
  describeStoredSecretState,
} from '@/lib/stored-secrets'

const client = useQueryClient()
const list = useQuery({ queryKey: keys.storedSecrets, queryFn: endpoints.listSecrets })
const refresh = () => client.invalidateQueries({ queryKey: keys.storedSecrets })

// The servers that hold a secret: the root key is the server's, so it is moved per server.
const serverIds = computed(() => [
  ...new Set((list.data.value?.items ?? []).flatMap((r) => r.servers.map((s) => s.serverId))),
])
const rekeying = ref<string | null>(null)

// A staged generation that is discarded is gone: the person confirms it first.
const discarding = ref<{ id: string; generation: number } | null>(null)
const discard = useMutation({
  mutationFn: (v: { id: string; generation: number }) =>
    endpoints.discardStagedSecret(v.id, v.generation),
  onSuccess: async () => {
    discarding.value = null
    await refresh()
  },
})
const confirm = useMutation({
  mutationFn: (id: string) => endpoints.confirmSecretRotated(id),
  onSuccess: refresh,
})
</script>

<template>
  <section class="stack" aria-labelledby="stored-secrets-title" data-testid="stored-secrets">
    <h2 id="stored-secrets-title">Stored secrets</h2>
    <p class="muted">
      The secrets that KingresDB keeps for other systems: the access keys of backups, the logins of
      data transfers and the LDAP bind password. This page shows their state. No page and no
      operation shows a secret again.
    </p>
    <p class="notice tone-warn" role="note" data-testid="stored-secrets-protection">
      <span aria-hidden="true">&#9650;</span>
      <span>{{ PROTECTION_TEXT }}</span>
    </p>
    <QueryBoundary
      :loading="list.isPending.value"
      :error="list.error.value"
      @retry="list.refetch()"
    >
      <TableWrap v-if="list.data.value && list.data.value.items.length > 0">
        <table class="table">
          <caption class="sr-only">
            Stored secrets
          </caption>
          <thead>
            <tr>
              <th scope="col">Secret</th>
              <th scope="col">Kind</th>
              <th scope="col">Owner</th>
              <th scope="col">Active</th>
              <th scope="col">Staged</th>
              <th scope="col">Servers</th>
              <th scope="col">Actions</th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="r in list.data.value.items"
              :key="r.secretId"
              :data-testid="`stored-secret-${r.secretId}`"
            >
              <th scope="row"><SafeName :value="r.secretId" kind="text" :max="64" /></th>
              <td>{{ describeStoredSecretKind(r.kind) }}</td>
              <td><SafeName :value="`${r.owner.kind} ${r.owner.id}`" kind="text" :max="80" /></td>
              <td>{{ r.activeGeneration || 'none' }}</td>
              <td>{{ r.stagedGeneration || 'none' }}</td>
              <td>
                <ul class="secret-servers">
                  <li v-for="s in r.servers" :key="s.serverId">
                    <SafeName :value="s.serverId" kind="text" :max="60" />:
                    {{ describeStoredSecretState(s.state) }}
                  </li>
                </ul>
                <p
                  v-if="r.audience === 'mapgroup'"
                  class="muted"
                  :data-testid="`stored-secret-audience-${r.secretId}`"
                >
                  {{ MAP_GROUP_AUDIENCE_TEXT }}
                </p>
              </td>
              <td>
                <div class="row">
                  <GateButton
                    v-if="r.stagedGeneration > 0"
                    op="discardStagedSecret"
                    small
                    @click="
                      (discard.reset(),
                      (discarding = { id: r.secretId, generation: r.stagedGeneration }))
                    "
                  >
                    Discard the staged generation
                  </GateButton>
                  <GateButton
                    v-if="r.pendingReminders && r.pendingReminders.length > 0"
                    op="confirmSecretRotated"
                    small
                    :disabled="confirm.isPending.value"
                    @click="confirm.mutate(r.secretId)"
                  >
                    It was changed at the external system
                  </GateButton>
                </div>
              </td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
      <p v-else class="muted">No secret is stored.</p>
    </QueryBoundary>
    <ProblemNotice v-if="confirm.error.value" :error="confirm.error.value" />

    <section
      v-if="serverIds.length > 0"
      class="stack"
      aria-labelledby="stored-secrets-rekey-h"
      data-testid="stored-secrets-rekey"
    >
      <h3 id="stored-secrets-rekey-h">Root key of a server</h3>
      <p class="muted">
        Each server seals its secrets under a root key of its own. A new root key is made and every
        sealed file of that server is sealed again under it; no secret travels to another server. A
        crash in the middle leaves both keys, and the next call finishes the work.
      </p>
      <ul class="plain">
        <li v-for="id in serverIds" :key="id" class="row">
          <SafeName :value="id" kind="text" :max="60" />
          <GateButton
            op="rekeyServerStore"
            small
            :data-testid="`rekey-${id}`"
            @click="rekeying = id"
          >
            Move to a new root key
          </GateButton>
        </li>
      </ul>
    </section>
  </section>

  <TaskActionDialog
    v-if="rekeying"
    title="Move the secrets to a new root key"
    confirm-label="Make the new key"
    :start="() => endpoints.rekeyServerStore(rekeying!)"
    :invalidate="[keys.storedSecrets]"
    @close="rekeying = null"
  >
    <p>
      The secrets of server <SafeName :value="rekeying" kind="text" :max="60" /> are sealed again
      under a new root key, and the old key is removed once every file carries the new one. A server
      whose key comes from a key file that you provide is not rekeyed by itself: you supply a key
      file that holds both keys, and the task says when the old key can be dropped from the file.
    </p>
  </TaskActionDialog>

  <ConfirmDialog
    v-if="discarding"
    title="Discard the staged generation"
    confirm-label="Discard"
    danger
    :busy="discard.isPending.value"
    @confirm="discard.mutate(discarding)"
    @cancel="discarding = null"
  >
    <p>
      Generation {{ discarding.generation }} of this secret is removed from every server. The active
      generation stays as it is. A discarded generation cannot be brought back.
    </p>
    <ProblemNotice v-if="discard.error.value" :error="discard.error.value" />
  </ConfirmDialog>
</template>

<style scoped>
.secret-servers {
  list-style: none;
  margin: 0;
  padding: 0;
}
.secret-servers + .muted {
  margin: var(--s-1) 0 0;
  font-size: 0.875em;
  max-width: 32ch;
}
</style>
