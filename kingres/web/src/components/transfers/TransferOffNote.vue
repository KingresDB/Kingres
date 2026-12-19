<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The export and import buttons of a header are blocked while data transfer is turned off, and a button says why only in a
// tooltip. This says it in words, next to them, with the way to the switch (Settings, Data transfer) for a role that may flip it.
import PrereqLink from '@/components/PrereqLink.vue'
import { requiredRoleFor } from '@/api/roles'
import { useSessionStore } from '@/stores/session'

const session = useSessionStore()
</script>

<template>
  <span class="muted" data-testid="transfer-off-note">
    Data transfer is turned off for this cluster:
    <PrereqLink
      v-if="session.can('updateClusterSettings')"
      :to="{ name: 'settings', hash: '#settings-data-transfer' }"
      :fix="{ kind: 'setting', id: 'dataTransfer' }"
      >Settings, Data transfer</PrereqLink
    >
    <template v-else
      >Turning it on needs the {{ requiredRoleFor('updateClusterSettings') }} cluster role: ask
      someone who has it.</template
    >
  </span>
</template>
