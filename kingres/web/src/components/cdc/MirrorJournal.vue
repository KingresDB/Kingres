<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The journal of a mirror: what happened, newest first. An entry never holds a secret or a value of a row.
import QueryBoundary from '@/components/QueryBoundary.vue'
import SafeName from '@/components/SafeName.vue'
import TableWrap from '@/components/TableWrap.vue'
import { formatDateTime } from '@/lib/format'
import type { CdcEvent } from '@/api/types'

defineProps<{ events: CdcEvent[]; loading: boolean; error: unknown; more: boolean }>()
defineEmits<{ retry: [] }>()

const detailText = (e: CdcEvent): string => (e.detail ? JSON.stringify(e.detail) : '')
</script>

<template>
  <section class="card stack" aria-labelledby="mj-h" data-testid="mirror-journal">
    <h2 id="mj-h">Journal</h2>
    <QueryBoundary
      :loading="loading"
      :error="error"
      :empty="events.length === 0"
      empty-title="Nothing has happened yet"
      @retry="$emit('retry')"
    >
      <TableWrap>
        <table class="table">
          <caption class="sr-only">
            Journal of the mirror
          </caption>
          <thead>
            <tr>
              <th scope="col">When</th>
              <th scope="col">Event</th>
              <th scope="col">Table</th>
              <th scope="col">Detail</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="e in events" :key="e.eventId">
              <td>{{ formatDateTime(e.at) }}</td>
              <th scope="row">{{ e.code }}</th>
              <td><SafeName v-if="e.table" :value="e.table" :max="80" /><span v-else>-</span></td>
              <td class="mono"><SafeName :value="detailText(e)" kind="text" :max="120" /></td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
      <p v-if="more" class="muted">Older entries exist: the newest are shown.</p>
    </QueryBoundary>
  </section>
</template>
