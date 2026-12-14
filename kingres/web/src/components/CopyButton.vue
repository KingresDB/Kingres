<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Copies a value (connection string, id, fingerprint) to the clipboard and says so. Falls back to
// selecting nothing when the clipboard is not available (an insecure page); then it stays silent
// instead of claiming success.
import { onBeforeUnmount, ref } from 'vue'
import AppIcon from './AppIcon.vue'

const props = withDefaults(defineProps<{ value: string; label?: string }>(), { label: 'Copy' })
const done = ref(false)
const failed = ref(false)
let timer: ReturnType<typeof setTimeout> | undefined

async function copy(): Promise<void> {
  failed.value = false
  try {
    await navigator.clipboard.writeText(props.value)
    done.value = true
  } catch {
    failed.value = true
  }
  clearTimeout(timer)
  timer = setTimeout(() => {
    done.value = false
    failed.value = false
  }, 2000)
}
onBeforeUnmount(() => clearTimeout(timer))
</script>

<template>
  <button type="button" class="copy-btn" :aria-label="label" @click="copy">
    <AppIcon :name="done ? 'check' : 'copy'" :size="14" />
    <span class="copy-text" aria-hidden="true">{{
      done ? 'Copied' : failed ? 'Not copied' : ''
    }}</span>
    <span class="sr-only" role="status">{{
      done ? 'Copied to the clipboard' : failed ? 'The clipboard is not available here' : ''
    }}</span>
  </button>
</template>

<style scoped>
.copy-btn {
  display: inline-flex;
  align-items: center;
  gap: var(--s-1);
  min-width: 24px;
  min-height: 24px;
  padding: 0 var(--s-1);
  font: inherit;
  font-size: var(--fs-xs);
  color: var(--c-text-muted);
  background: none;
  border: 1px solid transparent;
  border-radius: var(--radius-sm);
  cursor: pointer;
}
.copy-btn:hover {
  color: var(--c-text);
  background: var(--c-surface-2);
  border-color: var(--c-border);
}
</style>
