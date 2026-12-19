<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The step that must come first, next to the action it blocks or under the refusal: a link to where it is
// done for a role that may take it, and for a lower role the role that takes it. With `reason` it also says
// why the action waits (a GateButton's blockedReason is only read by a screen reader and a tooltip).
import { computed } from 'vue'
import { RouterLink, useRoute } from 'vue-router'
import RemedyAction from './RemedyAction.vue'
import { requiredRoleFor } from '@/api/roles'
import { remedyForPage, type Remedy } from '@/lib/remedies'
import { withReturn } from '@/lib/return-to'
import { useSessionStore } from '@/stores/session'

const props = withDefaults(defineProps<{ remedy: Remedy | null; reason?: string }>(), {
  reason: '',
})
const emit = defineEmits<{ fixed: [] }>()
const session = useSessionStore()
const allowed = computed(() => (props.remedy ? session.can(props.remedy.op) : false))
const route = useRoute()
/** The step's page, with this page as the way back (lib/return-to.ts). */
const target = computed(() =>
  props.remedy ? withReturn(remedyForPage(props.remedy, route).to, route) : '/',
)
const role = computed(() => (props.remedy ? requiredRoleFor(props.remedy.op) : ''))
</script>

<template>
  <p v-if="remedy || reason" class="remedy muted" data-testid="remedy">
    <span v-if="reason">{{ reason }} </span>
    <template v-if="remedy">
      <template v-if="allowed">
        <RemedyAction v-if="remedy.fix" :fix="remedy.fix" @fixed="emit('fixed')" />
        <template v-if="remedy.fix"> or </template>
        <RouterLink :to="target" data-testid="remedy-link">{{ remedy.label }}</RouterLink>
      </template>
      <span v-else data-testid="remedy-role"
        >{{ remedy.label }} needs the {{ role }} cluster role: ask someone who has it.</span
      >
    </template>
  </p>
</template>

<style scoped>
.remedy {
  margin: var(--s-1) 0 0;
  font-size: 0.875rem;
}
</style>
