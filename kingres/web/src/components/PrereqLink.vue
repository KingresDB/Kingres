<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// A link to a step that must come first: a RouterLink that carries this page as the way back, so the page of
// the step shows "Back to <this page>" (lib/return-to.ts, ReturnBar.vue). A role that may not open the page of
// the step (its route's operation) gets the words without the link, never a trip to the "forbidden" page; with
// `op` (the operation that takes the step), a role that may open the page but not take the step gets the words
// and the role that takes it.
import { computed } from 'vue'
import { RouterLink, useRoute, useRouter, type RouteLocationRaw } from 'vue-router'
import { requiredRoleFor, type OperationId } from '@/api/roles'
import { withReturn } from '@/lib/return-to'
import { useSessionStore } from '@/stores/session'

const props = defineProps<{ to: RouteLocationRaw; op?: OperationId }>()
const route = useRoute()
const router = useRouter()
const session = useSessionStore()
const target = computed(() => withReturn(props.to, route))
const canOpen = computed(() => {
  try {
    const op = router.resolve(props.to).meta.operation
    return op ? session.can(op) : true
  } catch {
    return false
  }
})
const canTake = computed(() => (props.op ? session.can(props.op) : true))
</script>

<template>
  <RouterLink v-if="canOpen && canTake" :to="target"><slot /></RouterLink>
  <span v-else data-testid="prereq-not-allowed"
    ><slot /><template v-if="op">
      (the {{ requiredRoleFor(op) }} cluster role takes this step)</template
    ></span
  >
</template>
