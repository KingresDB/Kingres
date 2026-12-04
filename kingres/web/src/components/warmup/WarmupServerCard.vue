<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The memory and the WAL of one server on the page of the server (design section 18, "Additions to other pages"): the WAL directory with its move, and a
// link to the memory of the servers. The WAL card reads file metadata only and works while Warm-up is off.
import { RouterLink } from 'vue-router'
import WarmupWalCard from './WarmupWalCard.vue'

defineProps<{ serverId: string }>()
</script>

<template>
  <section class="stack" data-testid="warmup-server-card" aria-labelledby="ws-h">
    <h2 id="ws-h">Memory and WAL</h2>
    <p class="muted">
      <RouterLink :to="{ name: 'warmup', query: { tab: 'servers' } }"
        >The memory of the servers</RouterLink
      >
    </p>
    <WarmupWalCard :server-id="serverId" />
  </section>
</template>
