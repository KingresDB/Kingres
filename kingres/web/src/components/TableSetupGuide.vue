<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// "Create a database, then distribute a table", as three steps on the page of a sharded database. The
// database is the step that is already done when you are here. The table is made with SQL (the console has
// no operation that creates a table, so the guide links to the query workbench and says so). Distributing
// opens the dialog the table list already has. It disappears when a table is distributed.
import { computed } from 'vue'
import { RouterLink } from 'vue-router'
import AppIcon from './AppIcon.vue'
import SafeName from './SafeName.vue'
import GateButton from './GateButton.vue'
import Stepper, { type StepItem } from './Stepper.vue'
import { useSessionStore } from '@/stores/session'
import type { Table } from '@/api/types'

const props = defineProps<{
  databaseName: string
  /** The tables of the database. */
  tables: Table[]
}>()
const emit = defineEmits<{ distribute: [table: Table] }>()
const session = useSessionStore()

const plain = computed(() => props.tables.filter((t) => t.classes.includes('plain')))
const distributed = computed(() => props.tables.some((t) => t.classes.includes('distributed')))
const hasTable = computed(() => props.tables.length > 0)
const steps = computed<StepItem[]>(() => [
  { id: 'db', title: 'Database', state: 'done' },
  { id: 'table', title: 'Table', state: hasTable.value ? 'done' : 'current' },
  {
    id: 'distribute',
    title: 'Distribute',
    state: distributed.value ? 'done' : hasTable.value ? 'current' : 'todo',
  },
])
const show = computed(() => !distributed.value)
</script>

<template>
  <section
    v-if="show"
    class="card guide stack"
    aria-labelledby="tsg-h"
    data-testid="table-setup-guide"
  >
    <div class="row-between">
      <h2 id="tsg-h">Next: put data in, and spread it</h2>
    </div>
    <Stepper :steps="steps" label="Steps to distribute a table" />
    <div v-if="!hasTable" class="guide-body">
      <div class="stack guide-text">
        <h3>Create a table</h3>
        <p class="muted">
          Tables are made with SQL. Open the query workbench, choose the database
          <strong><SafeName :value="databaseName" :max="60" /></strong> and run a
          <code>CREATE TABLE</code> with a primary key, for example
          <code>create table orders (id bigint primary key, customer text)</code>. Come back here
          afterwards: the table appears in the list below.
        </p>
      </div>
      <RouterLink
        v-if="session.can('executeQuery')"
        class="btn btn-primary"
        :to="{ name: 'workbench' }"
        >Open the query workbench <AppIcon name="arrowRight" :size="14"
      /></RouterLink>
    </div>
    <div v-else class="guide-body">
      <div class="stack guide-text">
        <h3>Distribute a table</h3>
        <p class="muted">
          A distributed table is cut into buckets that are spread over the servers, so that it can
          grow past one server and use all of them. You see the plan before anything moves.
        </p>
        <p v-if="plain.length === 0" class="muted">
          None of the tables can be distributed here (they may already have another storage or are
          system tables).
        </p>
      </div>
      <GateButton
        v-if="plain.length > 0"
        op="distributeTable"
        variant="primary"
        data-testid="guide-distribute"
        @click="emit('distribute', plain[0]!)"
        >Distribute <SafeName :value="`${plain[0]!.schema}.${plain[0]!.name}`" :max="60" />
        <AppIcon name="arrowRight" :size="14"
      /></GateButton>
    </div>
  </section>
</template>

<style scoped>
.guide {
  border-color: var(--c-accent);
}
.guide-body {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: var(--s-4);
  padding: var(--s-4);
  background: var(--c-surface-2);
  border-radius: var(--radius);
}
.guide-text {
  flex: 1 1 24rem;
  gap: var(--s-1);
}
</style>
