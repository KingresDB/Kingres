<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Wraps the content of a page or card and handles the four non-happy states in one place:
// loading (a skeleton), error (including "not available on this server version yet"), and empty
// (what the list is for, and the next action in the `empty-action` slot).
import EmptyArt from './EmptyArt.vue'
import type { IconName } from '@/lib/icons'
import ProblemNotice from './ProblemNotice.vue'

withDefaults(
  defineProps<{
    loading: boolean
    error: unknown
    empty?: boolean
    emptyTitle?: string
    emptyHint?: string
    /** The icon in the picture of the empty list (default: an empty tray). */
    emptyIcon?: IconName
  }>(),
  { empty: false, emptyTitle: 'Nothing here yet', emptyHint: '', emptyIcon: 'inbox' },
)
const emit = defineEmits<{ retry: [] }>()
</script>

<template>
  <div v-if="loading" class="skeleton" role="status" aria-live="polite">
    <span class="sr-only">Loading</span>
    <span class="skeleton-line w-40" />
    <span class="skeleton-line w-92" />
    <span class="skeleton-line w-78" />
    <span class="skeleton-line w-85" />
  </div>
  <ProblemNotice v-else-if="error" :error="error" @retry="emit('retry')" />
  <div v-else-if="empty" class="empty-state">
    <EmptyArt :icon="emptyIcon" />
    <strong>{{ emptyTitle }}</strong>
    <span v-if="emptyHint" class="muted">{{ emptyHint }}</span>
    <slot name="empty-action" />
  </div>
  <slot v-else />
</template>

<style scoped>
.w-40 {
  width: 40%;
}
.w-92 {
  width: 92%;
}
.w-78 {
  width: 78%;
}
.w-85 {
  width: 85%;
}
.skeleton {
  display: flex;
  flex-direction: column;
  gap: var(--s-3);
  padding: var(--s-3) 0;
}
</style>
