<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The dashboard card "Extensions" (contract 0.30.0): the open alerts of extension management, counted by kind. `extensionDiffers`
// (an extension is not the same on every server), `extensionUnmanaged` (installed outside the registry) and `preloadDiffers`
// (a server's preload list differs). The manager leader raises and clears them; the card only counts what is open and leads to
// the Alerts page and the Extensions page.
import { computed } from 'vue'
import { RouterLink } from 'vue-router'
import { useAlerts } from '@/api/queries'
import { countByKind, EXTENSION_ALERT_KINDS } from '@/lib/extensions'
import { alertKindLabel } from '@/lib/status'
import { useSessionStore } from '@/stores/session'

const session = useSessionStore()
const alerts = useAlerts('open', () => session.can('listAlerts'))
const counts = computed(() => countByKind(alerts.data.value?.items ?? []))
const total = computed(() => EXTENSION_ALERT_KINDS.reduce((n, k) => n + counts.value[k], 0))
</script>

<template>
  <section class="card stack" aria-labelledby="ext-card-h" data-testid="extensions-card">
    <div class="row-between">
      <h2 id="ext-card-h">Extensions</h2>
      <RouterLink v-if="session.can('listExtensionCatalog')" :to="{ name: 'extensions' }"
        >Extensions page</RouterLink
      >
    </div>
    <p v-if="total === 0" class="muted" data-testid="extensions-card-calm">
      <span aria-hidden="true">&#10003;</span> Every extension is the same on every server, and the
      preload lists agree.
    </p>
    <ul v-else class="plain-list" data-testid="extensions-card-counts">
      <li v-for="k in EXTENSION_ALERT_KINDS" :key="k" :data-kind="k">
        <strong>{{ counts[k] }}</strong> {{ alertKindLabel(k) }}
      </li>
    </ul>
    <RouterLink v-if="total > 0" :to="{ name: 'alerts' }">Open the alerts</RouterLink>
  </section>
</template>
