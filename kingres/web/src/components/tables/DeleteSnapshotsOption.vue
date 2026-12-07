<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The opt-in of the operations that change the structure or the distribution of a table (contract 0.50.0, phase 23, design 14.5): a snapshot of a table is a copy that
// has the structure the table has now, so a table that has snapshots refuses the operation (409 table_has_snapshots) unless the request says `deleteSnapshots`.
// Shown only for a table that has snapshots; the choice is never made for the administrator.
defineProps<{ count: number | undefined }>()
const model = defineModel<boolean>({ default: false })
</script>

<template>
  <div v-if="count" class="notice tone-warn" data-testid="delete-snapshots">
    <label class="check">
      <input v-model="model" type="checkbox" data-testid="delete-snapshots-check" />
      Delete the {{ count }} {{ count === 1 ? 'snapshot' : 'snapshots' }} of this table first
    </label>
    <p class="muted">
      A snapshot has the structure the table has now, so a table with snapshots refuses this
      operation. Deleting them frees their space and cannot be undone.
    </p>
  </div>
</template>
