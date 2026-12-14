<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The "..." menu of a table row: the actions of the row in one place, so a table does not need a wide
// column of buttons. A menu button (WAI-ARIA menu button pattern): Enter, Space or the arrow keys open
// it, the arrows, Home and End move, Escape closes and returns to the button, Tab leaves. An action the
// signed-in role may not use stays in the list, marked and with its reason (like GateButton). The
// dangerous actions come last, after a separator, in the danger colour and with a text, not colour alone.
// The list is positioned against the window (fixed), so a scrolling table cannot clip it.
import { computed, nextTick, onBeforeUnmount, ref } from 'vue'
import AppIcon from './AppIcon.vue'
import { denialReason, type OperationId } from '@/api/roles'
import { useSessionStore } from '@/stores/session'

export interface RowMenuItem {
  id: string
  label: string
  /** The operation behind the action; a role below its requirement disables the item and says why. */
  op?: OperationId
  danger?: boolean
  /** Why the action cannot work right now (not a role problem). */
  blockedReason?: string
  testid?: string
}

const props = defineProps<{ label: string; items: RowMenuItem[] }>()
const emit = defineEmits<{ select: [id: string] }>()

const session = useSessionStore()
const open = ref(false)
const button = ref<HTMLButtonElement | null>(null)
const list = ref<HTMLElement | null>(null)
const pos = ref({ top: 0, left: 0 })
const uid = Math.random().toString(36).slice(2, 9)

const entries = computed(() =>
  props.items.map((i) => {
    const denied = i.op && !session.can(i.op) ? denialReason(i.op) : ''
    const reason = denied || i.blockedReason || ''
    return { ...i, reason, blocked: reason !== '' }
  }),
)
const normal = computed(() => entries.value.filter((e) => !e.danger))
const danger = computed(() => entries.value.filter((e) => e.danger))

function itemButtons(): HTMLButtonElement[] {
  return Array.from(list.value?.querySelectorAll<HTMLButtonElement>('[role="menuitem"]') ?? [])
}

function place(): void {
  const r = button.value?.getBoundingClientRect()
  if (!r) return
  const width = 220
  const left = Math.max(8, Math.min(window.innerWidth - width - 8, r.right - width))
  pos.value = { top: r.bottom + 4, left }
}

async function show(focus: 'first' | 'last' = 'first'): Promise<void> {
  place()
  open.value = true
  document.addEventListener('pointerdown', onOutside, true)
  window.addEventListener('resize', hide)
  window.addEventListener('scroll', onScroll, true)
  await nextTick()
  const all = itemButtons()
  ;(focus === 'last' ? all[all.length - 1] : all[0])?.focus()
}

function hide(): void {
  open.value = false
  document.removeEventListener('pointerdown', onOutside, true)
  window.removeEventListener('resize', hide)
  window.removeEventListener('scroll', onScroll, true)
}

// A scroll closes the menu (it is placed against the window). When focus was in the menu, it goes back to the
// button, so the person does not lose their place.
function onScroll(): void {
  close(list.value?.contains(document.activeElement) ?? false)
}

function close(returnFocus: boolean): void {
  hide()
  if (returnFocus) void nextTick(() => button.value?.focus())
}

function onOutside(event: Event): void {
  const t = event.target as Node
  if (list.value?.contains(t) || button.value?.contains(t)) return
  hide()
}

function toggle(): void {
  if (open.value) close(false)
  else void show()
}

function onButtonKey(event: KeyboardEvent): void {
  if (event.key === 'ArrowDown') {
    event.preventDefault()
    void show('first')
  } else if (event.key === 'ArrowUp') {
    event.preventDefault()
    void show('last')
  }
}

function onListKey(event: KeyboardEvent): void {
  const all = itemButtons()
  const at = all.indexOf(document.activeElement as HTMLButtonElement)
  let next: number
  if (event.key === 'ArrowDown') next = at < 0 || at === all.length - 1 ? 0 : at + 1
  else if (event.key === 'ArrowUp') next = at <= 0 ? all.length - 1 : at - 1
  else if (event.key === 'Home') next = 0
  else if (event.key === 'End') next = all.length - 1
  else if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    close(true)
    return
  } else if (event.key === 'Tab') {
    close(false)
    return
  } else return
  event.preventDefault()
  all[next]?.focus()
}

function choose(item: { id: string; blocked: boolean }): void {
  if (item.blocked) return
  hide()
  // The focus goes back to the menu button first: a dialog that the action opens returns to it when it closes.
  button.value?.focus()
  emit('select', item.id)
}

onBeforeUnmount(hide)
</script>

<template>
  <button
    ref="button"
    type="button"
    class="btn btn-small row-menu-btn"
    aria-haspopup="menu"
    :aria-expanded="open"
    :aria-controls="open ? `row-menu-${uid}` : undefined"
    :aria-label="label"
    :title="label"
    @click="toggle"
    @keydown="onButtonKey"
  >
    <AppIcon name="more" :size="18" />
  </button>

  <div
    v-if="open"
    :id="`row-menu-${uid}`"
    ref="list"
    class="row-menu"
    role="menu"
    tabindex="-1"
    :aria-label="label"
    :style="{ top: `${pos.top}px`, left: `${pos.left}px` }"
    @keydown="onListKey"
  >
    <button
      v-for="e in normal"
      :key="e.id"
      type="button"
      role="menuitem"
      class="row-menu-item"
      :aria-disabled="e.blocked ? 'true' : undefined"
      :title="e.reason || undefined"
      :data-testid="e.testid"
      @click="choose(e)"
    >
      {{ e.label }}
      <span v-if="e.reason" class="sr-only">{{ e.reason }}</span>
    </button>
    <div v-if="normal.length && danger.length" class="row-menu-sep" role="separator" />
    <button
      v-for="e in danger"
      :key="e.id"
      type="button"
      role="menuitem"
      class="row-menu-item row-menu-danger"
      :aria-disabled="e.blocked ? 'true' : undefined"
      :title="e.reason || undefined"
      :data-testid="e.testid"
      @click="choose(e)"
    >
      <AppIcon name="warn" :size="14" />
      {{ e.label }}
      <span v-if="e.reason" class="sr-only">{{ e.reason }}</span>
    </button>
  </div>
</template>

<style scoped>
.row-menu-btn {
  min-width: 30px;
  padding: 0 var(--s-1);
  justify-content: center;
}
.row-menu {
  position: fixed;
  z-index: 120;
  width: 220px;
  padding: var(--s-1);
  display: flex;
  flex-direction: column;
  background: var(--c-surface);
  border: 1px solid var(--c-border-strong);
  border-radius: var(--radius);
  box-shadow: var(--shadow);
}
.row-menu-item {
  display: flex;
  align-items: center;
  gap: var(--s-2);
  width: 100%;
  min-height: 32px;
  padding: 0 var(--s-3);
  font: inherit;
  text-align: left;
  color: var(--c-text);
  background: none;
  border: 0;
  border-radius: var(--radius-sm);
  cursor: pointer;
}
.row-menu-item:hover,
.row-menu-item:focus-visible {
  background: var(--c-hover);
}
.row-menu-item:focus-visible {
  outline-offset: -2px;
}
.row-menu-item[aria-disabled='true'] {
  opacity: 0.55;
  cursor: not-allowed;
}
.row-menu-danger {
  color: var(--c-danger-fg);
  font-weight: 500;
}
.row-menu-sep {
  height: 1px;
  margin: var(--s-1) 0;
  background: var(--c-border);
}
</style>
