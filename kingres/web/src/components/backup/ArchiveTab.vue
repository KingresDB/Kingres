<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// What the WAL archive of each lineage holds (contract 0.49.0): the newest archived segment, the timelines and the gaps. A gap means a restore past it is impossible until a
// new full backup is taken, so it is shown as a failure and not as a number.
import { computed } from 'vue'
import TableWrap from '@/components/TableWrap.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import { useBackupArchive } from '@/api/queries'

const archive = useBackupArchive()
const lineages = computed(() => archive.data.value?.lineages ?? [])
</script>

<template>
  <div class="stack" data-testid="backup-archive">
    <QueryBoundary
      :loading="archive.isPending.value"
      :error="archive.error.value"
      :empty="lineages.length === 0"
      empty-title="No archive yet"
      empty-hint="A lineage appears when an instance has archived its first segment or a backup was taken."
      @retry="archive.refetch()"
    >
      <TableWrap>
        <table class="table">
          <caption class="sr-only">
            The WAL archive of each lineage
          </caption>
          <thead>
            <tr>
              <th scope="col">Group</th>
              <th scope="col">Newest segment</th>
              <th scope="col">Timelines</th>
              <th scope="col">Gaps</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="l in lineages" :key="l.lineageId">
              <td>{{ l.groupId }}</td>
              <td>
                <code v-if="l.lastArchived">{{ l.lastArchived }}</code><template v-else
                  >none</template
                >
              </td>
              <td>
                <span v-for="t in l.timelines" :key="t.timeline" class="chip">
                  timeline {{ t.timeline }}: {{ t.count }} segment{{ t.count === 1 ? '' : 's' }}
                </span>
              </td>
              <td>
                <span v-if="l.hasGap" class="badge tone-danger" data-testid="archive-gap"
                  ><span aria-hidden="true">&#10006;</span> a gap</span
                >
                <span v-else class="badge tone-ok"
                  ><span aria-hidden="true">&#10003;</span> none</span
                >
              </td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
    </QueryBoundary>
  </div>
</template>
