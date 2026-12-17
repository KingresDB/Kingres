<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// One snapshot of a table in full (GET .../tables/{table}/snapshots/{id}, kingres_readonly): the table it copies, the table that holds the rows, the class of the table, rows
// and bytes, who took it and when, and why a going back is not possible when it is not. Read-only.
import { useQuery } from '@tanstack/vue-query'
import AppDialog from '../AppDialog.vue'
import QueryBoundary from '../QueryBoundary.vue'
import SafeName from '../SafeName.vue'
import { endpoints } from '@/api/endpoints'
import { formatBytes, formatDateTime, formatNumber } from '@/lib/format'

const props = defineProps<{ database: string; schema: string; table: string; snapshotId: number }>()
const emit = defineEmits<{ close: [] }>()
const snapshot = useQuery({
  queryKey: ['tableSnapshot', props.database, props.schema, props.table, props.snapshotId] as const,
  queryFn: () =>
    endpoints.getTableSnapshot(props.database, props.schema, props.table, props.snapshotId),
})
const CLASS_TEXT: Record<string, string> = {
  ordinary: 'Ordinary table',
  reference: 'Reference table',
  distributed: 'Hash-distributed table',
}
</script>

<template>
  <AppDialog :title="`Table snapshot #${snapshotId}`" wide @close="emit('close')">
    <QueryBoundary
      :loading="snapshot.isPending.value"
      :error="snapshot.error.value"
      @retry="snapshot.refetch()"
    >
      <dl v-if="snapshot.data.value" class="kv" data-testid="tsnap-detail">
        <dt>Label</dt>
        <dd>
          <SafeName :value="snapshot.data.value.label || '(no label)'" kind="text" :max="80" />
        </dd>
        <dt>Note</dt>
        <dd>
          <SafeName
            v-if="snapshot.data.value.note"
            :value="snapshot.data.value.note"
            kind="text"
            :max="500"
            multiline
          />
          <span v-else class="muted">none</span>
        </dd>
        <dt>Of the table</dt>
        <dd>
          <SafeName
            :value="`${snapshot.data.value.schema}.${snapshot.data.value.table}`"
            kind="text"
            :max="200"
          />
          ({{ CLASS_TEXT[snapshot.data.value.tableClass] ?? snapshot.data.value.tableClass }})
        </dd>
        <dt>Rows are held in</dt>
        <dd data-testid="tsnap-detail-copy">
          <code
            ><SafeName :value="snapshot.data.value.snapshotTable" kind="text" :max="200"
          /></code>
        </dd>
        <dt>State</dt>
        <dd data-testid="tsnap-detail-state">{{ snapshot.data.value.state }}</dd>
        <dt>Rows</dt>
        <dd>
          {{ snapshot.data.value.rows === null ? '-' : formatNumber(snapshot.data.value.rows) }}
        </dd>
        <dt>Size of the copy</dt>
        <dd>
          {{ snapshot.data.value.bytes === null ? '-' : formatBytes(snapshot.data.value.bytes) }}
        </dd>
        <dt>Taken</dt>
        <dd>
          {{ snapshot.data.value.takenAt ? formatDateTime(snapshot.data.value.takenAt) : '-' }}, by
          <SafeName :value="snapshot.data.value.takenBy" kind="text" :max="60" />
        </dd>
        <dt>Expires</dt>
        <dd>
          {{
            snapshot.data.value.expiresAt ? formatDateTime(snapshot.data.value.expiresAt) : 'Never'
          }}
        </dd>
        <dt>Task</dt>
        <dd>{{ snapshot.data.value.taskId ?? '-' }}</dd>
        <dt>Going back</dt>
        <dd>
          <template v-if="snapshot.data.value.canGoBack"
            >Possible by the checks of the list.</template
          >
          <template v-else
            >Not possible now:
            <SafeName
              :value="snapshot.data.value.cannotGoBackBecause.join(', ')"
              kind="text"
              :max="300"
          /></template>
        </dd>
      </dl>
    </QueryBoundary>
    <template #footer>
      <button type="button" class="btn btn-primary" @click="emit('close')">Close</button>
    </template>
  </AppDialog>
</template>
