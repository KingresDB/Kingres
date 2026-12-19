<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// A button for an operation in the contract. When the signed-in role is below the operation's
// `x-required-role`, the button is aria-disabled (still focusable, so the reason can be read) and
// says why. The role requirement comes from the generated operation table.
import { computed, ref } from 'vue'
import { denialReason, type OperationId } from '@/api/roles'
import { useSessionStore } from '@/stores/session'

const props = withDefaults(
  defineProps<{
    op: OperationId
    variant?: 'default' | 'primary' | 'danger'
    small?: boolean
    disabled?: boolean
    /** Why the action cannot work right now (not a role problem); makes the button aria-disabled and says why. */
    blockedReason?: string
    type?: 'button' | 'submit'
  }>(),
  { variant: 'default', small: false, disabled: false, blockedReason: '', type: 'button' },
)
const emit = defineEmits<{ click: [event: MouseEvent] }>()

const session = useSessionStore()
const allowed = computed(() => session.can(props.op))
const reason = computed(() => (allowed.value ? props.blockedReason : denialReason(props.op)))
const reasonId = `gate-${Math.random().toString(36).slice(2, 9)}`
const blocked = computed(() => !allowed.value || props.disabled || props.blockedReason !== '')

// The reason is read by a screen reader at once (aria-describedby); for a sighted person who reaches the button with the keyboard
// it is shown below the button while it has the focus (a title is shown for the pointer only). Escape hides it (it can be dismissed
// without moving the focus); a pointer that only hovers sees the title as before.
const showReason = ref(false)
function onFocus(event: FocusEvent): void {
  let visible = true
  try {
    visible = (event.target as HTMLElement).matches(':focus-visible')
  } catch {
    // a browser without :focus-visible: show it
  }
  showReason.value = visible
}
function onKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape' && showReason.value) {
    showReason.value = false
    event.stopPropagation()
  }
}

function onClick(event: MouseEvent): void {
  if (blocked.value) {
    event.preventDefault()
    return
  }
  emit('click', event)
}
</script>

<template>
  <button
    :type="type"
    class="btn"
    :class="[
      variant === 'default' ? '' : `btn-${variant}`,
      { 'btn-small': small, 'gate-blocked': reason !== '' },
    ]"
    :aria-disabled="blocked ? 'true' : undefined"
    :aria-describedby="reason ? reasonId : undefined"
    :title="reason || undefined"
    @click="onClick"
    @focus="onFocus"
    @blur="showReason = false"
    @keydown="onKeydown"
  >
    <slot />
    <span
      v-if="reason"
      :id="reasonId"
      :class="showReason ? 'gate-reason' : 'sr-only'"
      data-testid="gate-reason"
      >{{ reason }}</span
    >
  </button>
</template>

<style scoped>
.gate-blocked {
  position: relative;
}
.gate-reason {
  position: absolute;
  top: calc(100% + 4px);
  left: 0;
  z-index: 30;
  width: max-content;
  max-width: min(22rem, 80vw);
  padding: var(--s-2) var(--s-3);
  border: 1px solid var(--c-border-strong);
  border-radius: var(--radius-sm);
  background: var(--c-surface);
  color: var(--c-text);
  box-shadow: var(--shadow);
  font-weight: normal;
  text-align: left;
  white-space: normal;
  pointer-events: none;
}
</style>
