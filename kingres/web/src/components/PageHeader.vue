<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
import CopyButton from './CopyButton.vue'
import SafeName from './SafeName.vue'

// `copyValue`: a name or address worth copying (database name, server address); a button beside the title copies it.
defineProps<{ title: string; subtitle?: string; copyValue?: string }>()
</script>

<template>
  <header class="row-between page-head">
    <div class="stack" style="gap: var(--s-1)">
      <div class="row title-row">
        <!-- eslint-disable-next-line vuejs-accessibility/heading-has-content -->
        <h1><SafeName :value="title" kind="text" :max="120" /></h1>
        <CopyButton v-if="copyValue" :value="copyValue" label="Copy to the clipboard" />
      </div>
      <p v-if="subtitle" class="muted"><SafeName :value="subtitle" kind="text" :max="300" /></p>
    </div>
    <div class="row"><slot name="actions" /></div>
  </header>
</template>

<style scoped>
.title-row {
  gap: var(--s-2);
  flex-wrap: nowrap;
}
.page-head {
  margin-bottom: var(--s-5);
  padding-bottom: var(--s-4);
  border-bottom: 1px solid var(--c-border);
}
</style>
