<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Where clone and snapshots are switched on, inside a sentence: a link for a role that may change the setting, and for a lower
// role the role that can (the setting needs the administrator; a link to a form it cannot save is a dead end).
import PrereqLink from '@/components/PrereqLink.vue'
import { requiredRoleFor } from '@/api/roles'
import { useSessionStore } from '@/stores/session'

const session = useSessionStore()
const role = requiredRoleFor('updateCloneSnapshotSettings')
</script>

<template>
  <PrereqLink
    v-if="session.can('updateCloneSnapshotSettings')"
    :to="{ name: 'settings', hash: '#settings-clone-snapshot' }"
    >Settings, Clone and snapshots</PrereqLink
  >
  <span v-else data-testid="clone-settings-role"
    >Settings, Clone and snapshots (it needs the {{ role }} cluster role: ask someone who has
    it)</span
  >
</template>
