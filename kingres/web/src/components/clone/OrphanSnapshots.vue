<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// "Orphan snapshots" (phase 23, design 25): the snapshots of databases that no longer exist, for example a database dropped by SQL. They are intact on the servers, still hold
// disk space and the roles they name, and can only be deleted. The section shows nothing while there are none.
import { computed, ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import TableWrap from '../TableWrap.vue'
import ProblemNotice from '../ProblemNotice.vue'
import SafeName from '../SafeName.vue'
import GateButton from '../GateButton.vue'
import ConfirmDialog from '../ConfirmDialog.vue'
import { endpoints } from '@/api/endpoints'
import { keys, useOrphanSnapshots } from '@/api/queries'
import { formatAgo, formatBytes } from '@/lib/format'
import type { DatabaseSnapshot } from '@/api/types'

const qc = useQueryClient()
const list = useOrphanSnapshots()
const items = computed(() => list.data.value?.items ?? [])
const removing = ref<DatabaseSnapshot | null>(null)
const remove = useMutation({
  mutationFn: (s: DatabaseSnapshot) =>
    endpoints.deleteDatabaseSnapshot(s.databaseName, s.id, s.label || String(s.id)),
  onSuccess: async () => {
    removing.value = null
    await qc.invalidateQueries({ queryKey: keys.orphanSnapshots })
  },
})
</script>

<template>
  <section
    v-if="items.length > 0"
    class="stack"
    data-testid="orphan-snapshots"
    aria-labelledby="orphan-h"
  >
    <h2 id="orphan-h">Orphan snapshots</h2>
    <p class="muted">
      These snapshots belong to databases that no longer exist. They still hold disk space on every
      server and the roles they name, and they can only be deleted.
    </p>
    <TableWrap>
      <table class="table">
        <caption class="sr-only">
          Snapshots of databases that no longer exist
        </caption>
        <thead>
          <tr>
            <th scope="col">Snapshot</th>
            <th scope="col">Database</th>
            <th scope="col">Taken</th>
            <th scope="col" class="num">Size</th>
            <th scope="col"><span class="sr-only">Actions</span></th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="s in items" :key="s.id" :data-testid="`orphan-${s.id}`">
            <th scope="row">
              #{{ s.id }} <SafeName :value="s.label || '(no label)'" kind="text" :max="80" />
            </th>
            <td><SafeName :value="s.databaseName" /></td>
            <td>{{ formatAgo(s.takenAt) }}</td>
            <td class="num">{{ formatBytes(s.totalBytes) }}</td>
            <td>
              <GateButton
                op="deleteDatabaseSnapshot"
                small
                variant="danger"
                :data-testid="`orphan-delete-${s.id}`"
                @click="removing = s"
                >Delete</GateButton
              >
            </td>
          </tr>
        </tbody>
      </table>
    </TableWrap>
    <ConfirmDialog
      v-if="removing"
      title="Delete this snapshot?"
      confirm-label="Delete the snapshot"
      danger
      :type-to-confirm="removing.label || String(removing.id)"
      :busy="remove.isPending.value"
      @cancel="removing = null"
      @confirm="remove.mutate(removing!)"
    >
      <p>
        The snapshot is dropped on every server and every standby, and its record is removed. This
        cannot be undone.
      </p>
      <ProblemNotice v-if="remove.error.value" :error="remove.error.value" />
    </ConfirmDialog>
  </section>
</template>
