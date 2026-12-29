<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The warnings of the cluster settings (issue 123). The one there is today says that the escrow of the key of the certificate
// authority is off in a cluster that can lose its manager leader: the escrow can be switched on right here, after the same
// confirmation as on the Security page. All text from the server is shown as text.
import { computed, ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import GateButton from '../GateButton.vue'
import ConfirmDialog from '../ConfirmDialog.vue'
import ProblemNotice from '../ProblemNotice.vue'
import SafeName from '../SafeName.vue'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'

const props = defineProps<{ warnings: string[] }>()
const client = useQueryClient()
const escrow = computed(() => props.warnings.some((w) => w.includes('setCaEscrow')))
const asked = ref(false)

const on = useMutation({
  mutationFn: () => endpoints.setCaEscrow(true),
  onSettled: () => {
    asked.value = false
    return Promise.all([
      client.invalidateQueries({ queryKey: keys.clusterSettings }),
      client.invalidateQueries({ queryKey: keys.caEscrow }),
    ])
  },
})
</script>

<template>
  <div v-if="warnings.length > 0" class="stack" data-testid="settings-warnings">
    <p v-for="w in warnings" :key="w" class="notice tone-warn" role="status">
      <span aria-hidden="true">&#9650;</span>
      <SafeName :value="w" kind="text" :max="600" multiline />
    </p>
    <span v-if="escrow" class="row">
      <GateButton
        op="setCaEscrow"
        variant="primary"
        data-testid="settings-escrow-on"
        :blocked-reason="on.isPending.value ? 'Working ...' : ''"
        @click="asked = true"
        >Switch escrow on</GateButton
      >
    </span>
    <ProblemNotice v-if="on.error.value" :error="on.error.value" />
    <ConfirmDialog
      v-if="asked"
      title="Switch the escrow on"
      confirm-label="Switch escrow on"
      danger
      :busy="on.isPending.value"
      @confirm="on.mutate()"
      @cancel="asked = false"
    >
      <p>
        The leader seals the CA key and the revocation list to every server that hosts a ready
        standby of the map group. <strong>A server that holds a copy can become the CA</strong>:
        switch this on only when those servers are as trusted as the leader.
      </p>
    </ConfirmDialog>
  </div>
</template>
