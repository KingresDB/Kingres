<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// What a new cluster still needs, on the dashboard: shown only while the cluster has fewer than two
// servers or no database, and gone as soon as both are done. Every step links to the page where it is done.
import { computed } from 'vue'
import { RouterLink } from 'vue-router'
import AppIcon from './AppIcon.vue'
import { requiredRoleFor, type OperationId } from '@/api/roles'
import { useSessionStore } from '@/stores/session'

const props = defineProps<{ servers: number; databases: number }>()
const session = useSessionStore()

interface Step {
  key: string
  title: string
  why: string
  to: { name: string }
  done: boolean
  /** The operation that does the step: a role below it is told who can instead of being shown nothing. */
  op: OperationId
  allowed: boolean
}
const steps = computed<Step[]>(() => [
  {
    key: 'servers',
    title: 'Add a second server',
    why: 'With one server a shard group has no standby to take over when it fails.',
    to: { name: 'servers' },
    done: props.servers >= 2,
    op: 'addServer',
    allowed: session.can('addServer'),
  },
  {
    key: 'database',
    title: 'Create a database',
    why: 'Your tables live in databases; a table can be spread over all servers later.',
    to: { name: 'databases' },
    done: props.databases >= 1,
    op: 'createDatabase',
    allowed: session.can('createDatabase'),
  },
  {
    key: 'backup',
    title: 'Switch on backup',
    why: 'Add a repository and a schedule, so that the data can be restored.',
    to: { name: 'backup' },
    done: false,
    op: 'enableBackup',
    allowed: session.can('enableBackup'),
  },
])
const open = computed(() => steps.value.filter((s) => !s.done))
const show = computed(() => props.servers < 2 || props.databases < 1)
</script>

<template>
  <section
    v-if="show && open.length"
    class="card next"
    aria-labelledby="next-h"
    data-testid="next-steps"
  >
    <h2 id="next-h">Set up your cluster</h2>
    <ol class="next-list">
      <li v-for="s in open" :key="s.key">
        <AppIcon name="circle" :size="18" />
        <span class="next-text">
          <strong>{{ s.title }}</strong>
          <span class="muted">{{ s.why }}</span>
        </span>
        <RouterLink v-if="s.allowed" :to="s.to" class="btn btn-small">Open</RouterLink>
        <span v-else class="muted" :data-testid="`next-role-${s.key}`"
          >Needs the {{ requiredRoleFor(s.op) }} cluster role</span
        >
      </li>
    </ol>
  </section>
</template>

<style scoped>
.next-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: var(--s-3);
}
.next-list li {
  display: flex;
  align-items: center;
  gap: var(--s-3);
  color: var(--c-text-muted);
}
.next-text {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  color: var(--c-text);
}
</style>
