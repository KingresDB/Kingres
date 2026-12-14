<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// One small set of line icons, drawn inline (no font, no request, works offline). Icons are decorative:
// the text next to them carries the meaning, so the svg is hidden from assistive technology.
import { computed } from 'vue'
import { ICONS, type IconName } from '@/lib/icons'

const props = withDefaults(defineProps<{ name: IconName; size?: number }>(), { size: 16 })
const shapes = computed(() => ICONS[props.name] ?? [])
</script>

<template>
  <svg
    class="icon"
    :data-icon="name"
    :width="size"
    :height="size"
    viewBox="0 0 24 24"
    fill="none"
    stroke="currentColor"
    stroke-width="2"
    stroke-linecap="round"
    stroke-linejoin="round"
    aria-hidden="true"
    focusable="false"
  >
    <path v-for="(d, i) in shapes" :key="i" :d="d" />
  </svg>
</template>

<style scoped>
.icon {
  flex: none;
  vertical-align: -0.15em;
}
</style>
