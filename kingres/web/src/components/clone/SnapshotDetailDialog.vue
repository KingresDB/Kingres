<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// One snapshot of a database in full (GET /databases/{name}/snapshots/{id}, kingres_readonly): who took it and when, how long the database was closed, the size on each
// instance, the topology it was taken on, and the extensions of the database as they were at the closure (only this answer has them). Read-only.
import { useQuery } from '@tanstack/vue-query'
import AppDialog from '../AppDialog.vue'
import QueryBoundary from '../QueryBoundary.vue'
import SafeName from '../SafeName.vue'
import TableWrap from '../TableWrap.vue'
import { endpoints } from '@/api/endpoints'
import { formatBytes, formatDateTime } from '@/lib/format'

const props = defineProps<{ database: string; snapshotId: number }>()
const emit = defineEmits<{ close: [] }>()
const snapshot = useQuery({
  queryKey: ['databaseSnapshot', props.database, props.snapshotId] as const,
  queryFn: () => endpoints.getDatabaseSnapshot(props.database, props.snapshotId),
})
</script>

<template>
  <AppDialog :title="`Snapshot #${snapshotId}`" wide @close="emit('close')">
    <QueryBoundary
      :loading="snapshot.isPending.value"
      :error="snapshot.error.value"
      @retry="snapshot.refetch()"
    >
      <div v-if="snapshot.data.value" class="stack" data-testid="snapshot-detail">
        <dl class="kv">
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
          <dt>Kind</dt>
          <dd>
            {{
              snapshot.data.value.kind === 'beforeGoBack' ? 'Kept before a going back' : 'Manual'
            }}
          </dd>
          <dt>State</dt>
          <dd data-testid="snapshot-detail-state">{{ snapshot.data.value.state }}</dd>
          <dt>Taken</dt>
          <dd>
            {{ snapshot.data.value.takenAt ? formatDateTime(snapshot.data.value.takenAt) : '-' }},
            by <SafeName :value="snapshot.data.value.takenBy" kind="text" :max="60" />
          </dd>
          <dt>Expires</dt>
          <dd>
            {{
              snapshot.data.value.expiresAt
                ? formatDateTime(snapshot.data.value.expiresAt)
                : 'Never'
            }}
          </dd>
          <dt>Database closed for</dt>
          <dd>
            {{
              snapshot.data.value.closedMilliseconds === null
                ? '-'
                : `${(snapshot.data.value.closedMilliseconds / 1000).toFixed(1)} seconds`
            }}
          </dd>
          <dt>Size on the primaries</dt>
          <dd>{{ formatBytes(snapshot.data.value.totalBytes) }}</dd>
          <dt>Task</dt>
          <dd>{{ snapshot.data.value.taskId ?? '-' }}</dd>
          <dt>Taken on</dt>
          <dd data-testid="snapshot-detail-topology">
            {{ snapshot.data.value.topology.groups }} groups, servers
            <SafeName
              :value="snapshot.data.value.topology.servers.join(', ')"
              kind="text"
              :max="200"
            />, catalog term {{ snapshot.data.value.topology.catalogTerm }}
          </dd>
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
        <h3>Extensions at the closure</h3>
        <ul
          v-if="snapshot.data.value.extensions && snapshot.data.value.extensions.length"
          class="plain"
          data-testid="snapshot-detail-extensions"
        >
          <li v-for="x in snapshot.data.value.extensions" :key="x">
            <SafeName :value="x" kind="text" :max="120" />
          </li>
        </ul>
        <p v-else class="muted" data-testid="snapshot-detail-no-extensions">
          The snapshot records no extension.
        </p>
        <h3>Size on each instance</h3>
        <TableWrap>
          <table class="table">
            <caption class="sr-only">
              Size of the snapshot on each instance
            </caption>
            <thead>
              <tr>
                <th scope="col">Group</th>
                <th scope="col">Instance</th>
                <th scope="col">Server</th>
                <th scope="col" class="num">Size</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="s in snapshot.data.value.sizes" :key="s.instanceId">
                <td>{{ s.groupId }}</td>
                <td>#{{ s.instanceId }}</td>
                <td><SafeName :value="s.serverId" kind="text" :max="60" /></td>
                <td class="num">{{ formatBytes(s.bytes) }}</td>
              </tr>
            </tbody>
          </table>
        </TableWrap>
      </div>
    </QueryBoundary>
    <template #footer>
      <button type="button" class="btn btn-primary" @click="emit('close')">Close</button>
    </template>
  </AppDialog>
</template>
