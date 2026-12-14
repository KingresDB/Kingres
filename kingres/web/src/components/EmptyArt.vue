<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The picture of an empty list: a soft disc, two sheets leaning on it and the icon of the subject in front.
// It is drawn from shapes and the console's own icons, so it needs no file and no request, takes the
// colours of the theme, and is hidden from assistive technology (the text under it says it all).
import AppIcon from './AppIcon.vue'
import type { IconName } from '@/lib/icons'

withDefaults(defineProps<{ icon?: IconName }>(), { icon: 'inbox' })
</script>

<template>
  <div class="art" aria-hidden="true">
    <svg viewBox="0 0 132 88" width="132" height="88" focusable="false">
      <circle class="disc" cx="66" cy="46" r="36" />
      <rect
        class="sheet"
        x="16"
        y="24"
        width="34"
        height="44"
        rx="6"
        transform="rotate(-9 33 46)"
      />
      <rect class="sheet" x="82" y="24" width="34" height="44" rx="6" transform="rotate(9 99 46)" />
      <path class="lines" d="M24 40h18M24 48h12M90 40h18M90 48h12" />
      <circle class="spark" cx="108" cy="14" r="3" />
      <circle class="spark" cx="20" cy="12" r="2" />
    </svg>
    <span class="art-icon"><AppIcon :name="icon" :size="26" /></span>
  </div>
</template>

<style scoped>
.art {
  position: relative;
  width: 132px;
  height: 88px;
  margin-bottom: var(--s-1);
}
.disc {
  fill: var(--c-info-bg);
}
.sheet {
  fill: var(--c-surface);
  stroke: var(--c-border-strong);
  stroke-width: 1.5;
}
.lines {
  stroke: var(--c-border-strong);
  stroke-width: 2;
  stroke-linecap: round;
  fill: none;
}
.spark {
  fill: var(--c-info-fg);
  opacity: 0.5;
}
.art-icon {
  position: absolute;
  left: 50%;
  top: 46px;
  display: flex;
  align-items: center;
  justify-content: center;
  width: 52px;
  height: 52px;
  transform: translate(-50%, -50%);
  color: var(--c-info-fg);
  background: var(--c-surface);
  border: 1.5px solid var(--c-info-fg);
  border-radius: 16px;
  box-shadow: var(--shadow-sm);
}
</style>
