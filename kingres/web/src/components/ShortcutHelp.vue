<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The keyboard shortcuts of the console, in one dialog ("?").
import AppDialog from './AppDialog.vue'
import { GO_KEYS } from '@/composables/useNavItems'
import { useSingleKeyShortcuts } from '@/composables/useSingleKeyShortcuts'

const emit = defineEmits<{ close: [] }>()
const singleKeys = useSingleKeyShortcuts()
function choose(event: Event): void {
  singleKeys.value = (event.target as HTMLInputElement).checked ? 'on' : 'off'
}
const GENERAL: [string, string][] = [
  ['Ctrl K or /', 'Open the search: pages, databases, servers'],
  ['?', 'Show this list'],
  ['h', 'Show or hide the help for the page you are on'],
  ['Esc', 'Close a dialog or the search'],
]
</script>

<template>
  <AppDialog title="Keyboard shortcuts" @close="emit('close')">
    <label class="check">
      <input
        type="checkbox"
        :checked="singleKeys === 'on'"
        data-testid="single-key-shortcuts"
        @change="choose($event)"
      />
      Use the shortcuts of one key (<kbd>g</kbd>, <kbd>/</kbd>, <kbd>h</kbd> and <kbd>?</kbd>)
    </label>
    <p class="muted">
      Switch them off if a single key triggers something by accident (for example with speech
      input).
      <kbd>Ctrl K</kbd> and the buttons on the page keep working. Kept in this browser only.
    </p>
    <dl class="kv">
      <template v-for="[keys, what] in GENERAL" :key="keys">
        <dt>
          <kbd>{{ keys }}</kbd>
        </dt>
        <dd>{{ what }}</dd>
      </template>
    </dl>
    <h3>Go to a page</h3>
    <p class="muted">Press <kbd>g</kbd>, then one more key.</p>
    <dl class="kv">
      <template v-for="(page, key) in GO_KEYS" :key="key">
        <dt>
          <kbd>g</kbd> <kbd>{{ key }}</kbd>
        </dt>
        <dd>{{ page }}</dd>
      </template>
    </dl>
    <template #footer>
      <button type="button" class="btn" @click="emit('close')">Close</button>
    </template>
  </AppDialog>
</template>
