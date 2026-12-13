<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Two small links in the top bar that are there on every page: the health of the cluster, and the
// number of tasks that are running. Both read what the banners and the pages already read (the same
// cache entries), so they cost no extra requests except the task list.
import { computed } from 'vue'
import { RouterLink } from 'vue-router'
import AppIcon from './AppIcon.vue'
import { useCluster, useClusterSummary, useTasks } from '@/api/queries'
import { useSessionStore } from '@/stores/session'
import { HEALTH } from '@/lib/status'

const session = useSessionStore()
const canCluster = computed(() => session.can('getCluster'))
const cluster = useCluster(() => session.isSignedIn && canCluster.value)
const summary = useClusterSummary(() => session.isSignedIn && !canCluster.value)
const health = computed(() => cluster.data.value?.health ?? summary.data.value?.health ?? null)
const meta = computed(() => (health.value ? HEALTH[health.value] : null))
const servers = computed(() => cluster.data.value?.servers ?? null)

const canTasks = computed(() => session.isSignedIn && session.can('listTasks'))
const tasks = useTasks(50, canTasks)
const running = computed(
  () =>
    (tasks.data.value?.items ?? []).filter((t) => t.state === 'running' || t.state === 'pending')
      .length,
)
</script>

<template>
  <RouterLink
    v-if="meta"
    :to="{ name: 'dashboard' }"
    class="pill"
    :class="`pill-${meta.tone}`"
    data-testid="shell-health"
  >
    <AppIcon
      :name="health === 'healthy' ? 'check' : health === 'critical' ? 'x' : 'warn'"
      :size="14"
    />
    <span>Cluster {{ meta.label.toLowerCase() }}</span>
    <span v-if="servers" class="pill-detail">{{ servers.live }}/{{ servers.total }} servers</span>
  </RouterLink>
  <RouterLink
    v-if="running > 0"
    :to="{ name: 'tasks' }"
    class="pill pill-info"
    data-testid="shell-tasks"
  >
    <AppIcon name="half" :size="14" />
    <span>{{ running }} {{ running === 1 ? 'task' : 'tasks' }} running</span>
  </RouterLink>
</template>

<style scoped>
.pill {
  display: inline-flex;
  align-items: center;
  gap: var(--s-2);
  flex: none;
  min-height: 28px;
  padding: 0 var(--s-3);
  font-size: var(--fs-sm);
  font-weight: 500;
  color: var(--pill-fg);
  text-decoration: none;
  white-space: nowrap;
  border: 1px solid currentcolor;
  border-radius: 999px;
}
.pill:hover {
  background: var(--topbar-hover);
}
.pill-ok {
  --pill-fg: var(--topbar-ok);
}
.pill-warn {
  --pill-fg: var(--topbar-warn);
}
.pill-danger {
  --pill-fg: var(--topbar-danger);
}
.pill-info,
.pill-neutral {
  --pill-fg: var(--topbar-info);
}
.pill-detail {
  color: var(--topbar-muted);
  font-weight: 400;
}
@media (max-width: 1100px) {
  .pill-detail {
    display: none;
  }
}
@media (max-width: 600px) {
  .pill span:not(.pill-detail) {
    position: absolute;
    width: 1px;
    height: 1px;
    margin: -1px;
    overflow: hidden;
    clip: rect(0 0 0 0);
  }
}
</style>
