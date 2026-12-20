<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The steps of a guided workflow, in order: done (a check), the one to do now (marked as the current step)
// and the ones that follow. It is a list, so the order and the state are read out; the state is also
// written as a word that only assistive technology hears, never left to colour alone.
import AppIcon from './AppIcon.vue'

export interface StepItem {
  id: string
  title: string
  state: 'done' | 'current' | 'todo'
}
defineProps<{ steps: StepItem[]; label: string }>()
</script>

<template>
  <ol class="stepper" :aria-label="label">
    <li
      v-for="(s, i) in steps"
      :key="s.id"
      class="step"
      :class="`step-${s.state}`"
      :aria-current="s.state === 'current' ? 'step' : undefined"
      :data-testid="`step-${s.id}`"
    >
      <span class="step-mark">
        <AppIcon v-if="s.state === 'done'" name="check" :size="14" />
        <template v-else>{{ i + 1 }}</template>
      </span>
      <span class="step-title">{{ s.title }}</span>
      <span class="sr-only">{{
        s.state === 'done' ? ' (done)' : s.state === 'current' ? ' (current step)' : ' (not yet)'
      }}</span>
    </li>
  </ol>
</template>

<style scoped>
.stepper {
  display: flex;
  flex-wrap: wrap;
  gap: var(--s-2) var(--s-5);
  margin: 0;
  padding: 0;
  list-style: none;
}
.step {
  position: relative;
  display: flex;
  align-items: center;
  gap: var(--s-2);
  color: var(--c-text-muted);
  /* a step moves to the next row as a whole: its title never wraps (the help panel narrows the page) */
  flex: 0 0 auto;
  white-space: nowrap;
  font-weight: 500;
}
.step:not(:last-child)::after {
  content: '';
  width: var(--s-5);
  height: 2px;
  margin-left: var(--s-2);
  background: var(--c-border-strong);
  border-radius: 2px;
}
.step-mark {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 26px;
  height: 26px;
  font-size: var(--fs-sm);
  font-weight: 600;
  border-radius: 50%;
  border: 2px solid var(--c-border-strong);
  background: var(--c-surface);
  color: var(--c-text-muted);
}
.step-current {
  color: var(--c-text);
}
.step-current .step-mark {
  border-color: var(--c-accent);
  background: var(--c-accent);
  color: var(--c-accent-text);
}
.step-done .step-mark {
  border-color: var(--c-ok-fg);
  background: var(--c-ok-bg);
  color: var(--c-ok-fg);
}
.step-done::after {
  background: var(--c-ok-fg);
}
@media (max-width: 640px) {
  .stepper {
    flex-direction: column;
    gap: var(--s-2);
  }
  .step:not(:last-child)::after {
    display: none;
  }
}
</style>
