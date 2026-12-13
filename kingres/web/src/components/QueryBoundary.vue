<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Wraps the content of a page or card and handles the four non-happy states in one place:
// loading (a skeleton), error (including "not available on this server version yet"), and empty
// (what the list is for, and the next action in the `empty-action` slot).
import AppIcon from './AppIcon.vue'
import ProblemNotice from './ProblemNotice.vue'

withDefaults(
  defineProps<{
    loading: boolean
    error: unknown
    empty?: boolean
    emptyTitle?: string
    emptyHint?: string
  }>(),
  { empty: false, emptyTitle: 'Nothing here yet', emptyHint: '' },
)
const emit = defineEmits<{ retry: [] }>()
</script>

<template>
  <div v-if="loading" class="skeleton" role="status" aria-live="polite">
    <span class="sr-only">Loading</span>
    <span class="skeleton-line" style="width: 40%" />
    <span class="skeleton-line" style="width: 92%" />
    <span class="skeleton-line" style="width: 78%" />
    <span class="skeleton-line" style="width: 85%" />
  </div>
  <ProblemNotice v-else-if="error" :error="error" @retry="emit('retry')" />
  <div v-else-if="empty" class="empty-state">
    <span class="empty-icon"><AppIcon name="inbox" :size="22" /></span>
    <strong>{{ emptyTitle }}</strong>
    <span v-if="emptyHint" class="muted">{{ emptyHint }}</span>
    <slot name="empty-action" />
  </div>
  <slot v-else />
</template>

<style scoped>
.skeleton {
  display: flex;
  flex-direction: column;
  gap: var(--s-3);
  padding: var(--s-3) 0;
}
</style>
