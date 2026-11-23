<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Installs, updates, removals and preload changes with who and when, from the audit trail (the actions are the operation ids of
// contract 0.30.0). The audit list has one action filter, so the list is read as a whole and filtered here.
import { computed } from 'vue'
import { RouterLink } from 'vue-router'
import SafeName from '../SafeName.vue'
import TableWrap from '../TableWrap.vue'
import QueryBoundary from '../QueryBoundary.vue'
import { endpoints } from '@/api/endpoints'
import { keys, usePagedQuery } from '@/api/queries'
import { formatDateTime } from '@/lib/format'
import { auditActionLabel } from '@/lib/status'

const EXTENSION_ACTIONS: string[] = [
  'installDatabaseExtension',
  'updateDatabaseExtension',
  'removeDatabaseExtension',
  'setPreloadLibraries',
  'checkPreloadLibraries',
]
const { query, items } = usePagedQuery(
  () => [...keys.audit, 'extensions'],
  (cursor) => endpoints.listAuditEvents({ cursor, limit: 100 }),
  15_000,
)
const rows = computed(() => items.value.filter((e) => EXTENSION_ACTIONS.includes(e.action)))
</script>

<template>
  <div class="stack" data-testid="extension-history">
    <QueryBoundary
      :loading="query.isPending.value"
      :error="query.error.value"
      :empty="rows.length === 0 && !query.hasNextPage.value"
      empty-title="No extension changes yet"
      empty-hint="Installs, updates, removals and preload changes appear here."
      @retry="query.refetch()"
    >
      <TableWrap>
        <table class="table">
          <caption class="sr-only">
            Extension history
          </caption>
          <thead>
            <tr>
              <th scope="col">Time</th>
              <th scope="col">Who</th>
              <th scope="col">What</th>
              <th scope="col">Subject</th>
              <th scope="col">Task</th>
              <th scope="col">Result</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="e in rows" :key="e.id">
              <td>{{ formatDateTime(e.timestamp) }}</td>
              <td><SafeName :value="e.actor" :max="60" /></td>
              <td><SafeName :value="auditActionLabel(e.action)" kind="text" :max="80" /></td>
              <td>
                <SafeName
                  v-if="e.resourceType"
                  :value="`${e.resourceType} ${e.resourceId ?? ''}`"
                  :max="120"
                />
                <template v-else>-</template>
              </td>
              <td data-testid="history-task">
                <RouterLink
                  v-if="e.taskId !== null && e.taskId !== undefined"
                  :to="{ name: 'tasks', query: { task: String(e.taskId) } }"
                  >Task {{ e.taskId }}</RouterLink
                >
                <template v-else>-</template>
              </td>
              <td>
                <span class="badge" :class="e.outcome === 'success' ? 'tone-ok' : 'tone-danger'">
                  {{
                    e.outcome === 'success'
                      ? 'Success'
                      : e.outcome === 'denied'
                        ? 'Denied'
                        : 'Failure'
                  }}
                </span>
              </td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
      <button
        v-if="query.hasNextPage.value"
        type="button"
        class="btn"
        :disabled="query.isFetchingNextPage.value"
        @click="query.fetchNextPage()"
      >
        Load older events
      </button>
    </QueryBoundary>
  </div>
</template>
