<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The page a role may not open. The guard passes the name of that page (`?page=`, a route name, never a path),
// so this page can say which page it was and which cluster role opens it; an unknown name says neither.
import { computed } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import StatePanel from '@/components/StatePanel.vue'
import SafeName from '@/components/SafeName.vue'
import { requiredRoleFor } from '@/api/roles'
import { useSessionStore } from '@/stores/session'

const session = useSessionStore()
const route = useRoute()
const router = useRouter()
const page = computed(() => {
  const name = route.query.page
  if (typeof name !== 'string' || name === 'forbidden' || !router.hasRoute(name)) return null
  const record = router.getRoutes().find((r) => r.name === name)
  const op = record?.meta.operation
  if (!record || !op) return null
  const title = typeof record.meta.title === 'string' ? record.meta.title : null
  return { title, role: requiredRoleFor(op) }
})
</script>

<template>
  <StatePanel title="Not allowed">
    <div class="notice tone-warn" role="status" style="text-align: left">
      <span aria-hidden="true">&#9650;</span>
      <div class="stack" style="gap: var(--s-1)">
        <strong v-if="page?.title" data-testid="forbidden-page"
          >Your account cannot open {{ page.title }}.</strong
        >
        <strong v-else>Your account cannot open this page.</strong>
        <span>
          You are signed in as
          <code><SafeName :value="session.username ?? ''" kind="text" :max="60" /></code> with
          <code>{{ session.role ?? 'no cluster role' }}</code>.
          <template v-if="page"
            >This page needs the <code data-testid="forbidden-role">{{ page.role }}</code> cluster
            role or a higher one: ask an administrator to grant it.</template
          >
          <template v-else
            >Ask an administrator to grant a cluster role that includes this page.</template
          >
        </span>
        <RouterLink :to="{ name: 'dashboard' }">Go to the dashboard</RouterLink>
      </div>
    </div>
  </StatePanel>
</template>
