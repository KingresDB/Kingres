<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The on/off switch of an extension (WAI-ARIA `switch`). A disabled switch stays focusable (`aria-disabled`) and is tied to the
// text that says why and what to do (`describedby`), so that nobody meets a dead control without a reason. A click on a
// disabled switch does nothing; a click on an enabled one asks the page to plan the change (nothing is written by the switch).
defineProps<{ on: boolean; disabled: boolean; label: string; describedby?: string }>()
const emit = defineEmits<{ toggle: [] }>()
</script>

<template>
  <button
    type="button"
    role="switch"
    class="switch"
    :class="{ on }"
    :aria-checked="on"
    :aria-disabled="disabled ? 'true' : undefined"
    :aria-label="label"
    :aria-describedby="describedby"
    @click="disabled ? undefined : emit('toggle')"
  >
    <span class="knob" aria-hidden="true" />
    <span class="word" aria-hidden="true">{{ on ? 'On' : 'Off' }}</span>
  </button>
</template>

<style scoped>
.switch {
  display: inline-flex;
  align-items: center;
  gap: var(--s-2);
  font: inherit;
  font-size: var(--fs-sm);
  font-weight: 600;
  min-width: 4.5rem;
  min-height: 2rem;
  padding: 0 var(--s-2);
  border-radius: 999px;
  border: 2px solid var(--c-border-strong);
  background: var(--c-surface-2);
  color: var(--c-text);
  cursor: pointer;
}
.switch.on {
  border-color: var(--c-accent);
  background: var(--c-surface);
}
.switch[aria-disabled='true'] {
  cursor: not-allowed;
  border-style: dashed;
}
.knob {
  width: 0.9rem;
  height: 0.9rem;
  border-radius: 50%;
  background: var(--c-border-strong);
}
.on .knob {
  background: var(--c-accent);
  order: 2;
}
.on .word {
  order: 1;
}
</style>
