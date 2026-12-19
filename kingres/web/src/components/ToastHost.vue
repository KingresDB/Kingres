<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Where the toasts appear: bottom right, above the page, inside one polite live region.
import { RouterLink } from 'vue-router'
import AppIcon from './AppIcon.vue'
import SafeName from './SafeName.vue'
import { useToastStore } from '@/stores/toasts'
import type { IconName } from '@/lib/icons'

const store = useToastStore()
const ICON: Record<string, IconName> = { ok: 'check', info: 'info', warn: 'warn', danger: 'x' }
</script>

<template>
  <div class="toast-host" role="region" aria-label="Notifications">
    <div aria-live="polite">
      <div
        v-for="t in store.toasts"
        :key="t.id"
        class="toast"
        :class="`tone-${t.kind}`"
        :role="t.kind === 'danger' ? 'alert' : 'status'"
        data-testid="toast"
      >
        <AppIcon :name="ICON[t.kind] ?? 'info'" :size="16" />
        <span class="toast-text">
          <SafeName :value="t.message" kind="text" :max="200" />
          <RouterLink v-if="t.to" :to="t.to">{{ t.toLabel ?? 'Open' }}</RouterLink>
        </span>
        <button type="button" class="toast-close" aria-label="Dismiss" @click="store.dismiss(t.id)">
          <AppIcon name="x" :size="14" />
        </button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.toast-host {
  position: fixed;
  right: var(--s-4);
  bottom: var(--s-4);
  z-index: 150;
  width: min(380px, calc(100vw - 2 * var(--s-4)));
  pointer-events: none;
}
.toast-host > div {
  display: flex;
  flex-direction: column;
  gap: var(--s-2);
}
.toast {
  pointer-events: auto;
  display: flex;
  align-items: flex-start;
  gap: var(--s-3);
  padding: var(--s-3) var(--s-3) var(--s-3) var(--s-4);
  border-radius: var(--radius);
  border: 1px solid currentcolor;
  border-left-width: 4px;
  box-shadow: var(--shadow-lg);
  animation: toast-in 180ms var(--ease);
}
.toast-text {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-wrap: wrap;
  gap: 0 var(--s-2);
  color: var(--c-text);
  overflow-wrap: anywhere;
}
.toast-text a {
  color: inherit;
  font-weight: 600;
}
.toast-close {
  flex: none;
  display: inline-flex;
  min-width: 24px;
  min-height: 24px;
  align-items: center;
  justify-content: center;
  color: inherit;
  background: none;
  border: 0;
  border-radius: var(--radius-sm);
  cursor: pointer;
}
@keyframes toast-in {
  from {
    opacity: 0;
    transform: translateY(8px);
  }
}
@media (prefers-reduced-motion: reduce) {
  .toast {
    animation: none;
  }
}
</style>
