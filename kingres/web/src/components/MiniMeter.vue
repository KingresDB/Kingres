<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// One line of a resource: a name, a small bar and the percentage, for tables where three resources
// must fit in a cell. The bar is a meter with the details as its name; when the value is not known
// no bar is drawn and "n/a" is shown, never 0. The level is said by the bar's colour and by its
// length, and the number is always written next to it.
import { computed } from 'vue'
import NotAvailable from './NotAvailable.vue'
import { percent as formatPercent } from '@/lib/format'

const props = defineProps<{
  label: string
  /** 0 to 100, or null when the server cannot tell. */
  value: number | null
  /** The details as a sentence ("6.8 GiB of 31.2 GiB"), the title and the meter's name. */
  detail?: string
}>()

const ratio = computed(() => (props.value === null ? 0 : Math.max(0, Math.min(100, props.value))))
const level = computed(() => (ratio.value >= 90 ? 'high' : ratio.value >= 75 ? 'mid' : 'low'))
</script>

<template>
  <div class="mini" :title="detail">
    <span class="mini-label">{{ label }}</span>
    <template v-if="value !== null">
      <span
        class="mini-bar"
        :class="`mini-${level}`"
        role="meter"
        :aria-label="`${label}${detail ? `: ${detail}` : ''}`"
        aria-valuemin="0"
        aria-valuemax="100"
        :aria-valuenow="Math.round(ratio)"
      >
        <span :style="{ width: `${ratio}%` }" />
      </span>
      <span class="mini-value num">{{ formatPercent(value) }}</span>
    </template>
    <NotAvailable v-else />
  </div>
</template>

<style scoped>
.mini {
  display: grid;
  grid-template-columns: 2.6em minmax(3.5rem, 1fr) 3.2em;
  align-items: center;
  gap: var(--s-2);
  font-size: var(--fs-sm);
  white-space: nowrap;
}
.mini-label {
  color: var(--c-text-muted);
}
.mini-bar {
  display: block;
  height: 6px;
  border-radius: 999px;
  background: var(--c-surface-2);
  border: 1px solid var(--c-border);
  overflow: hidden;
}
.mini-bar > span {
  display: block;
  height: 100%;
  border-radius: 999px;
  background: var(--c-accent);
}
.mini-mid > span {
  background: var(--c-warn-fg);
}
.mini-high > span {
  background: var(--c-danger-solid);
}
.mini-value {
  text-align: right;
}
</style>
