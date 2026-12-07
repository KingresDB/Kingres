<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The card "Trusted table owners" of the cluster settings (issue 57): the roles whose tables the analytics operations may touch, with
// whether each role exists, can log in, is still the role that was listed, and who can become it. Empty by default. Adding a role asks
// for the typed name (TrustOwnerDialog); removing asks plainly.
import { ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import ConfirmDialog from '@/components/ConfirmDialog.vue'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import SafeName from '@/components/SafeName.vue'
import TrustOwnerDialog from './TrustOwnerDialog.vue'
import { endpoints } from '@/api/endpoints'
import { useClusterSettings } from '@/api/queries'

const client = useQueryClient()
const settings = useClusterSettings()
const adding = ref(false)
const removing = ref<string | null>(null)

const remove = useMutation({
  mutationFn: (name: string) =>
    endpoints.updateClusterSettings({ analytics: { trustedOwners: { remove: [name] } } }),
  onSuccess: async () => {
    removing.value = null
    await client.invalidateQueries()
  },
})

const IDENTITY: Record<string, string> = {
  ok: 'ok',
  renamed: 'renamed (still trusted)',
  missing: 'missing: no such role, trusted nowhere',
  changed: 'changed: not the role that was listed, trusted nowhere',
  pending: 'pending: no identity recorded yet for a server group, trusted nowhere there',
}
</script>

<template>
  <fieldset data-testid="trusted-owners-card">
    <legend>Trusted table owners</legend>
    <p class="hint muted" data-testid="trusted-owners-text">
      A conversion of a table between rows and columns and the runs of a time-partitioning policy
      run the code of the owner of the table as the service role. Tables of a superuser and of the
      roles listed here are allowed. The list is empty by default. A listed role can, through the
      objects it owns on its tables, run statements with the rights of the service role, which is a
      superuser. List only a role that you would give superuser access to. A listed role is trusted
      together with everyone who can become it.
    </p>
    <p
      v-if="settings.data.value?.analytics?.allowNonSuperuserOwners"
      class="notice tone-warn"
      role="status"
      data-testid="trusted-owners-switch-on"
    >
      <span aria-hidden="true">&#9650;</span>
      <span>The global switch is on: every owner is trusted, the list has no effect.</span>
    </p>
    <p
      v-if="(settings.data.value?.analytics?.trustedOwners ?? []).length === 0"
      class="muted"
      data-testid="trusted-owners-empty"
    >
      No role is listed. Only the tables of superusers are allowed.
    </p>
    <ul v-else class="stack" data-testid="trusted-owners-list">
      <li
        v-for="o in settings.data.value?.analytics?.trustedOwnersInfo ?? []"
        :key="o.name"
        :data-testid="`trusted-owner-${o.name}`"
      >
        <div class="row">
          <strong><SafeName :value="o.name" kind="name" :max="60" /></strong>
          <span class="muted">
            {{
              o.exists ? (o.canLogin ? 'can log in' : 'cannot log in (a group)') : 'does not exist'
            }}
            &middot; identity {{ IDENTITY[o.identity] ?? o.identity }}
          </span>
          <GateButton
            op="updateClusterSettings"
            type="button"
            :data-testid="`trusted-owner-remove-${o.name}`"
            @click="removing = o.name"
            >Remove</GateButton
          >
        </div>
        <p v-if="o.members.length" class="hint muted">
          Also trusted, because they can become this role: {{ o.members.join(', ')
          }}<template v-if="o.membersMore"> and more</template>.
        </p>
      </li>
    </ul>
    <div class="row">
      <GateButton
        op="updateClusterSettings"
        type="button"
        data-testid="trusted-owner-add"
        @click="adding = true"
        >Add owner</GateButton
      >
    </div>
    <TrustOwnerDialog v-if="adding" @close="adding = false" @done="adding = false" />
    <ConfirmDialog
      v-if="removing"
      :title="`Stop trusting ${removing}?`"
      confirm-label="Remove"
      :busy="remove.isPending.value"
      @cancel="removing = null"
      @confirm="remove.mutate(removing as string)"
    >
      <p data-testid="trusted-owner-remove-text">
        The tables of this role can no longer be converted, and its policies no longer run, from the
        next action on. An action that is running is not interrupted.
      </p>
      <ProblemNotice v-if="remove.error.value" :error="remove.error.value" />
    </ConfirmDialog>
  </fieldset>
</template>
