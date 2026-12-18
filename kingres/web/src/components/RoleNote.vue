<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// A page that a role may read but whose actions need a higher role says so once, in words that a sighted person sees
// (a GateButton says it only in a tooltip and to a screen reader): "<what> needs the <role> cluster role".
import { computed } from 'vue'
import { requiredRoleFor, type OperationId } from '@/api/roles'
import { useSessionStore } from '@/stores/session'

const props = defineProps<{ op: OperationId; what: string }>()
const session = useSessionStore()
const missing = computed(() => !session.can(props.op))
const role = computed(() => requiredRoleFor(props.op))
</script>

<template>
  <p v-if="missing" class="muted" data-testid="role-note">
    {{ what }} needs the {{ role }} cluster role: ask someone who has it.
  </p>
</template>
