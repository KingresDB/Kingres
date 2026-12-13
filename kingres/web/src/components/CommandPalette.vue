<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The command palette (Ctrl+K, Cmd+K or "/"): type a few letters and jump to a page, a database or a
// server, or run one of the few actions. It reads the lists only while it is open. A combobox with a
// listbox: arrows move, Enter opens, Escape closes (the dialog does that).
import { computed, nextTick, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { useQuery } from '@tanstack/vue-query'
import AppDialog from './AppDialog.vue'
import AppIcon from './AppIcon.vue'
import SafeName from './SafeName.vue'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'
import { useNavItems } from '@/composables/useNavItems'
import { useSessionStore } from '@/stores/session'
import { useThemeStore } from '@/stores/theme'
import type { IconName } from '@/lib/icons'

const emit = defineEmits<{ close: []; shortcuts: [] }>()
const router = useRouter()
const session = useSessionStore()
const theme = useThemeStore()
const { clusterItems, serverItems } = useNavItems()

const databases = useQuery({
  queryKey: keys.databases,
  queryFn: endpoints.listDatabases,
  enabled: computed(() => session.can('listDatabases')),
  staleTime: 30_000,
})
const servers = useQuery({
  queryKey: keys.servers,
  queryFn: endpoints.listServers,
  enabled: computed(() => session.can('listServers')),
  staleTime: 30_000,
})

interface Entry {
  id: string
  group: 'Pages' | 'Databases' | 'Servers' | 'Actions'
  label: string
  hint?: string
  icon: IconName
  run: () => void
}

const entries = computed<Entry[]>(() => {
  const out: Entry[] = []
  for (const p of [...clusterItems.value, ...serverItems.value]) {
    out.push({
      id: `page-${p.name}`,
      group: 'Pages',
      label: p.title,
      hint: p.key ? `g ${p.key}` : undefined,
      icon: p.icon,
      run: () => router.push({ name: p.name }),
    })
  }
  for (const d of databases.data.value?.items ?? []) {
    out.push({
      id: `db-${d.name}`,
      group: 'Databases',
      label: d.name,
      icon: 'databases',
      run: () => router.push({ name: 'database', params: { name: d.name } }),
    })
  }
  for (const s of servers.data.value?.items ?? []) {
    out.push({
      id: `srv-${s.id}`,
      group: 'Servers',
      label: s.id,
      hint: s.address,
      icon: 'servers',
      run: () => router.push({ name: 'server', params: { id: s.id } }),
    })
  }
  out.push(
    {
      id: 'act-theme',
      group: 'Actions',
      label: 'Switch theme (system, light, dark)',
      icon: 'sun',
      run: () => theme.cycle(),
    },
    {
      id: 'act-keys',
      group: 'Actions',
      label: 'Show keyboard shortcuts',
      hint: '?',
      icon: 'keyboard',
      run: () => emit('shortcuts'),
    },
  )
  return out
})

const query = ref('')
const active = ref(0)
const matches = computed(() => {
  const words = query.value.toLowerCase().split(/\s+/).filter(Boolean)
  const list = entries.value.filter((e) => {
    const text = `${e.label} ${e.hint ?? ''} ${e.group}`.toLowerCase()
    return words.every((w) => text.includes(w))
  })
  return list.slice(0, 40)
})
watch(matches, () => {
  active.value = 0
})
const listId = 'palette-list'
const activeId = computed(() => {
  const m = matches.value[active.value]
  return m ? `palette-${m.id}` : undefined
})

function choose(e: Entry | undefined): void {
  if (!e) return
  emit('close')
  void nextTick(() => e.run())
}
function onKey(event: KeyboardEvent): void {
  const n = matches.value.length
  if (event.key === 'ArrowDown') {
    event.preventDefault()
    if (n) active.value = (active.value + 1) % n
  } else if (event.key === 'ArrowUp') {
    event.preventDefault()
    if (n) active.value = (active.value - 1 + n) % n
  } else if (event.key === 'Enter') {
    event.preventDefault()
    choose(matches.value[active.value])
  }
}
watch(activeId, async (id) => {
  await nextTick()
  if (id) document.getElementById(id)?.scrollIntoView?.({ block: 'nearest' })
})
</script>

<template>
  <AppDialog title="Go to" @close="emit('close')">
    <div class="field">
      <label for="palette-q" class="sr-only">Search pages, databases and servers</label>
      <div class="palette-input">
        <AppIcon name="search" :size="16" />
        <input
          id="palette-q"
          v-model="query"
          class="palette-q"
          type="text"
          role="combobox"
          autocomplete="off"
          spellcheck="false"
          placeholder="Search pages, databases and servers"
          aria-expanded="true"
          aria-autocomplete="list"
          :aria-controls="listId"
          :aria-activedescendant="activeId"
          data-autofocus
          @keydown="onKey"
        />
      </div>
    </div>
    <ul :id="listId" class="palette-list" role="listbox" aria-label="Results">
      <!-- Options of a combobox are not focusable: the input keeps focus and names the active one (aria-activedescendant). -->
      <!-- eslint-disable-next-line vuejs-accessibility/interactive-supports-focus -->
      <li
        v-for="(e, i) in matches"
        :id="`palette-${e.id}`"
        :key="e.id"
        role="option"
        :aria-selected="i === active"
        class="palette-item"
        :class="{ on: i === active }"
        @mousemove="active = i"
        @click="choose(e)"
        @keydown.enter="choose(e)"
      >
        <AppIcon :name="e.icon" :size="16" />
        <span class="palette-label"><SafeName :value="e.label" kind="text" :max="80" /></span>
        <span v-if="e.hint" class="palette-hint mono"
          ><SafeName :value="e.hint" kind="text" :max="60"
        /></span>
        <span class="palette-group">{{ e.group }}</span>
      </li>
      <li v-if="!matches.length" class="palette-empty muted" role="presentation">
        Nothing matches "{{ query }}". Try a page name, a database or a server.
      </li>
    </ul>
    <p class="muted palette-foot">
      <kbd>↑</kbd> <kbd>↓</kbd> to move, <kbd>Enter</kbd> to open, <kbd>Esc</kbd> to close.
    </p>
  </AppDialog>
</template>

<style scoped>
.palette-input {
  display: flex;
  align-items: center;
  gap: var(--s-2);
  padding: 0 var(--s-3);
  background: var(--c-surface);
  border: 1px solid var(--c-border-strong);
  border-radius: var(--radius-sm);
}
.palette-input:focus-within {
  border-color: var(--c-focus);
  outline: 2px solid var(--c-focus);
}
.palette-q {
  flex: 1;
  min-width: 0;
  min-height: 38px;
  font: inherit;
  color: var(--c-text);
  background: none;
  border: 0;
  outline: none;
}
.palette-list {
  list-style: none;
  margin: 0;
  padding: 0;
  max-height: min(50vh, 380px);
  overflow-y: auto;
}
.palette-item {
  display: flex;
  align-items: center;
  gap: var(--s-3);
  padding: var(--s-2) var(--s-3);
  border-radius: var(--radius-sm);
  cursor: pointer;
}
.palette-item.on {
  background: var(--c-info-bg);
  color: var(--c-info-fg);
}
.palette-label {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.palette-hint {
  font-size: var(--fs-xs);
  color: inherit;
  opacity: 0.85;
}
.palette-group {
  font-size: var(--fs-xs);
  min-width: 5.5em;
  text-align: right;
  color: inherit;
  opacity: 0.85;
}
.palette-empty {
  padding: var(--s-4) var(--s-3);
}
.palette-foot {
  font-size: var(--fs-xs);
}
</style>
