<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
import { useRoute } from 'vue-router'
// Modal dialog: traps Tab focus, closes on Escape, and returns focus to the element that opened it.
// Mount it with v-if; it is open for as long as it exists.
import { nextTick, onBeforeUnmount, onMounted, ref, useSlots, watch } from 'vue'
import SafeName from './SafeName.vue'
import LiveRegions from './LiveRegions.vue'
import { createAnnouncer } from '@/composables/useAnnounce'
import { canRefocus, focusMainHeading } from '@/lib/focus-fallback'

const props = withDefaults(
  defineProps<{
    title: string
    /** Blocks Escape and the close button, for example while a request is running. */
    persistent?: boolean
    wide?: boolean
  }>(),
  { persistent: false, wide: false },
)
const emit = defineEmits<{ close: [] }>()

// A link in the dialog that goes somewhere (a step that must come first, even on this same page: another tab,
// a section) closes it: the dialog makes the page behind it inert, so a link that left it open would seem to
// do nothing. A persistent dialog closes too, since the person chose to leave it.
// (a dialog mounted alone, without a router, has no route to watch)
const route = useRoute() as ReturnType<typeof useRoute> | undefined
watch(
  // one string, so that a change of another member of the query (the way back, a request to reopen) does not count
  () => `${route?.path}\n${route?.hash}\n${String(route?.query.tab)}`,
  () => emit('close'),
)

const panel = ref<HTMLElement | null>(null)
const backdrop = ref<HTMLElement | null>(null)
// A dialog has its own announcement regions: the page behind it is inert, and an inert region is silent.
const announcer = createAnnouncer()
/** Parts of the page made inert while this dialog is open, and what to undo on close. */
const madeInert: HTMLElement[] = []
const titleId = `dlg-${Math.random().toString(36).slice(2, 9)}`
let opener: HTMLElement | null = null

const FOCUSABLE =
  'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'

function focusables(): HTMLElement[] {
  return Array.from(panel.value?.querySelectorAll<HTMLElement>(FOCUSABLE) ?? []).filter(
    (el) => el.getAttribute('aria-hidden') !== 'true',
  )
}

function requestClose(): void {
  if (!props.persistent) emit('close')
}

// A click beside the dialog is easy to make by accident: when something was typed in a form with buttons (a footer), it does
// not close the dialog and lose it. Escape, the close button and Cancel are deliberate and still close it.
const slots = useSlots()
const typedIn = ref(false)
function onEdited(event: Event): void {
  const el = event.target
  if (
    (el instanceof HTMLInputElement &&
      !['checkbox', 'radio', 'button', 'search'].includes(el.type)) ||
    el instanceof HTMLTextAreaElement
  )
    typedIn.value = el.value !== ''
}
function onBackdrop(): void {
  if (typedIn.value && slots.footer) return
  requestClose()
}

function onKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape') {
    event.stopPropagation()
    requestClose()
    return
  }
  if (event.key !== 'Tab') return
  const items = focusables()
  if (items.length === 0) {
    event.preventDefault()
    panel.value?.focus()
    return
  }
  const first = items[0] as HTMLElement
  const last = items[items.length - 1] as HTMLElement
  const active = document.activeElement
  if (event.shiftKey && (active === first || active === panel.value)) {
    event.preventDefault()
    last.focus()
  } else if (!event.shiftKey && active === last) {
    event.preventDefault()
    first.focus()
  }
}

onMounted(async () => {
  // Everything else on the page becomes unreachable (keyboard, pointer and screen readers) until
  // the dialog closes. Nested dialogs make the dialog below inert as well.
  for (const child of Array.from(document.body.children)) {
    if (!(child instanceof HTMLElement) || child.contains(backdrop.value)) continue
    if (child.hasAttribute('inert') || child.tagName === 'SCRIPT') continue
    child.setAttribute('inert', '')
    madeInert.push(child)
  }
  opener = document.activeElement instanceof HTMLElement ? document.activeElement : null
  await nextTick()
  // Prefer the first form control; fall back to the first focusable, then the panel itself.
  const target =
    panel.value?.querySelector<HTMLElement>('[data-autofocus], input:not([disabled]), select') ??
    focusables().find((el) => !el.hasAttribute('data-dialog-close')) ??
    panel.value
  target?.focus()
})

onBeforeUnmount(() => {
  for (const el of madeInert) el.removeAttribute('inert')
  madeInert.length = 0
  // The element that opened the dialog may be gone (a row that was removed, a button of a page that was left, a dialog opened by
  // the way back): then the focus goes to the main heading and not to the body.
  if (canRefocus(opener)) opener.focus()
  else focusMainHeading()
})
</script>

<template>
  <Teleport to="body">
    <!-- A click on the dimmed area closes the dialog; keyboard users have Escape and the close button. -->
    <!-- eslint-disable-next-line vuejs-accessibility/no-static-element-interactions -->
    <div ref="backdrop" class="dlg-backdrop" @mousedown.self="onBackdrop">
      <!-- Focus is trapped inside the dialog, so Tab/Escape are handled on its root. -->
      <!-- eslint-disable-next-line vuejs-accessibility/no-static-element-interactions -->
      <div
        ref="panel"
        class="dlg"
        :class="{ wide }"
        role="dialog"
        aria-modal="true"
        :aria-labelledby="titleId"
        tabindex="-1"
        @keydown="onKeydown"
        @input="onEdited"
      >
        <div class="dlg-head">
          <!-- eslint-disable-next-line vuejs-accessibility/heading-has-content -->
          <h2 :id="titleId"><SafeName :value="title" kind="text" :max="200" /></h2>
          <button
            type="button"
            class="btn btn-small"
            data-dialog-close
            :disabled="persistent"
            aria-label="Close dialog"
            @click="requestClose"
          >
            <span aria-hidden="true">&#10005;</span>
          </button>
        </div>
        <LiveRegions :polite="announcer.polite.value" :assertive="announcer.assertive.value" />
        <div class="dlg-body"><slot /></div>
        <div v-if="$slots.footer" class="dlg-foot"><slot name="footer" /></div>
      </div>
    </div>
  </Teleport>
</template>

<style scoped>
.dlg-backdrop {
  position: fixed;
  inset: 0;
  z-index: 100;
  display: flex;
  align-items: flex-start;
  justify-content: center;
  padding: var(--s-6) var(--s-4);
  background: var(--c-overlay);
  backdrop-filter: blur(2px);
  overflow-y: auto;
}
.dlg {
  width: min(540px, 100%);
  background: var(--c-surface);
  color: var(--c-text);
  border: 1px solid var(--c-border-strong);
  border-radius: var(--radius-lg);
  box-shadow: var(--shadow);
  animation: dlg-in 160ms var(--ease);
}
@keyframes dlg-in {
  from {
    opacity: 0;
    transform: translateY(-6px) scale(0.99);
  }
}
@media (prefers-reduced-motion: reduce) {
  .dlg {
    animation: none;
  }
}
.dlg.wide {
  width: min(760px, 100%);
}
.dlg:focus {
  outline: none;
}
.dlg-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--s-3);
  padding: var(--s-4) var(--s-5);
  border-bottom: 1px solid var(--c-border);
}
.dlg-head h2 {
  font-size: var(--fs-lg);
}
.dlg-body {
  padding: var(--s-5);
  display: flex;
  flex-direction: column;
  gap: var(--s-3);
}
.dlg-foot {
  display: flex;
  justify-content: flex-end;
  gap: var(--s-2);
  padding: var(--s-3) var(--s-5);
  border-top: 1px solid var(--c-border);
  background: var(--c-surface-2);
  border-radius: 0 0 var(--radius-lg) var(--radius-lg);
}
</style>
