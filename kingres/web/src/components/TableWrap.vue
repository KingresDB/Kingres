<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The scrolling box around a table. A box that scrolls must be reachable and scrollable by
// keyboard and must have a name, so it is a focusable region named after the table's caption.
import { onBeforeUnmount, onMounted, onUpdated, ref } from 'vue'

const props = defineProps<{ label?: string }>()
const root = ref<HTMLElement | null>(null)
const name = ref<string | undefined>(props.label)

function readCaption(): void {
  if (props.label) {
    name.value = props.label
    return
  }
  name.value = root.value?.querySelector('caption')?.textContent?.trim() || 'Table'
}
// A table wider than its box scrolls sideways; on a small screen a line says so, because the edge shadow is easy to miss.
const overflows = ref(false)
function measure(): void {
  const el = root.value
  overflows.value = !!el && el.scrollWidth > el.clientWidth + 1
}
onMounted(() => {
  readCaption()
  measure()
  window.addEventListener('resize', measure)
})
onUpdated(() => {
  readCaption()
  measure()
})
onBeforeUnmount(() => window.removeEventListener('resize', measure))
</script>

<template>
  <div>
    <!-- A scrollable region has to be focusable so that the keyboard can scroll it. -->
    <!-- eslint-disable-next-line vuejs-accessibility/no-noninteractive-tabindex -->
    <div ref="root" class="table-wrap" role="group" tabindex="0" :aria-label="name">
      <slot />
    </div>
    <p v-if="overflows" class="scroll-hint muted" aria-hidden="true">
      <span>&#8596;</span> Swipe or scroll sideways to see every column
    </p>
  </div>
</template>

<style scoped>
.scroll-hint {
  display: none;
  margin-top: var(--s-1);
  font-size: var(--fs-xs);
}
@media (max-width: 640px) {
  .scroll-hint {
    display: block;
  }
}
</style>
