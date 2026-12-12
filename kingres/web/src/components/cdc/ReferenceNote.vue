<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Decision P25-16: wherever a reference table of a mirror is shown, the console says in plain words that nothing but its privileges protects it.
import { REFERENCE_TABLE_NOTE } from '@/lib/cdc'
</script>

<template>
  <p class="notice tone-warn" role="note" data-testid="cdc-reference-note">
    <span aria-hidden="true">&#9650;</span> {{ REFERENCE_TABLE_NOTE }}
  </p>
</template>
