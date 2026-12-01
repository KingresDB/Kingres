<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The compatibility chip of an extension: green, amber or red, always icon and text. The limits (amber) and the conflicts (red)
// are lines of text from the registry, listed under the chip; they come from the server and go through SafeName.
import SafeName from '../SafeName.vue'
import { CHIP_ICON, CHIP_LABEL, CHIP_TONE } from '@/lib/extensions'
import type { ExtensionCompatibility } from '@/api/types'

defineProps<{ compatibility: ExtensionCompatibility }>()
</script>

<template>
  <div class="stack" style="gap: var(--s-1)">
    <span
      class="badge"
      :class="`tone-${CHIP_TONE[compatibility.colour]}`"
      :data-colour="compatibility.colour"
      data-testid="compat-chip"
    >
      <span aria-hidden="true">{{ CHIP_ICON[compatibility.colour] }}</span>
      <span>{{ CHIP_LABEL[compatibility.colour] }}</span>
    </span>
    <ul
      v-if="compatibility.limits.length > 0 || compatibility.conflicts.length > 0"
      class="plain-list"
      data-testid="compat-lines"
    >
      <li v-for="l in compatibility.limits" :key="l">
        <SafeName :value="l" kind="text" :max="300" multiline />
      </li>
      <li v-for="c in compatibility.conflicts" :key="c.feature + c.text">
        <SafeName :value="c.text" kind="text" :max="300" multiline />
      </li>
    </ul>
  </div>
</template>

<style scoped>
.plain-list {
  margin: 0;
  padding-left: 1.1em;
  font-size: var(--fs-sm);
  color: var(--c-text-muted);
}
</style>
