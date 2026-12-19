<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Where clone and snapshots are switched on, inside a sentence ("Clone is turned off. <this>"): for a role that may change the setting
// a button that switches the part on right here (RemedyAction: it says what changes and asks first) and the link to the section of
// the Settings page; for a lower role the role that can (the setting needs the administrator; a link to a form it cannot save is a dead end).
import PrereqLink from '@/components/PrereqLink.vue'
import RemedyAction from '@/components/RemedyAction.vue'
import { requiredRoleFor } from '@/api/roles'
import type { SettingFix } from '@/lib/remedies/types'
import { useSessionStore } from '@/stores/session'

defineProps<{ part?: SettingFix['part'] }>()
const emit = defineEmits<{ fixed: [] }>()
const session = useSessionStore()
const role = requiredRoleFor('updateCloneSnapshotSettings')
</script>

<template>
  <template v-if="session.can('updateCloneSnapshotSettings')">
    <RemedyAction :fix="{ kind: 'setting', id: 'cloneSnapshot', part }" @fixed="emit('fixed')" />
    or switch it on in
    <PrereqLink :to="{ name: 'settings', hash: '#settings-clone-snapshot' }"
      >Settings, Clone and snapshots</PrereqLink
    >
  </template>
  <span v-else data-testid="clone-settings-role"
    >Switch it on in Settings, Clone and snapshots (it needs the {{ role }} cluster role: ask
    someone who has it)</span
  >
</template>
