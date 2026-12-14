<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// One bar split into parts (servers that are live, suspect and dead; alerts by severity). The meaning is
// in the text next to the bar and in the name of the image; the colours only repeat it.
import { computed } from 'vue'

export interface Segment {
  label: string
  value: number
  tone: 'ok' | 'warn' | 'danger' | 'info' | 'neutral'
}
const props = defineProps<{ segments: Segment[]; name: string }>()
const total = computed(() => props.segments.reduce((n, s) => n + s.value, 0))
const shown = computed(() => props.segments.filter((s) => s.value > 0))
const summary = computed(() =>
  total.value === 0
    ? `${props.name}: none`
    : `${props.name}: ${shown.value.map((s) => `${s.value} ${s.label}`).join(', ')}`,
)
</script>

<template>
  <div class="seg" role="img" :aria-label="summary">
    <span
      v-for="s in shown"
      :key="s.label"
      class="seg-part"
      :class="`seg-${s.tone}`"
      :style="{ flexGrow: s.value }"
    />
  </div>
</template>

<style scoped>
.seg {
  display: flex;
  gap: 2px;
  height: 8px;
  border-radius: 999px;
  overflow: hidden;
  background: var(--c-surface-2);
  border: 1px solid var(--c-border);
}
.seg-part {
  flex-basis: 0;
  min-width: 4px;
}
.seg-ok {
  background: var(--c-ok-fg);
}
.seg-warn {
  background: var(--c-warn-fg);
}
.seg-danger {
  background: var(--c-danger-solid);
}
.seg-info {
  background: var(--c-info-fg);
}
.seg-neutral {
  background: var(--c-border-strong);
}
</style>
