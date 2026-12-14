<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The keyboard shortcuts of the console, in one dialog ("?").
import AppDialog from './AppDialog.vue'
import { GO_KEYS } from '@/composables/useNavItems'

const emit = defineEmits<{ close: [] }>()
const GENERAL: [string, string][] = [
  ['Ctrl K or /', 'Open the search: pages, databases, servers'],
  ['?', 'Show this list'],
  ['Esc', 'Close a dialog or the search'],
]
</script>

<template>
  <AppDialog title="Keyboard shortcuts" @close="emit('close')">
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
