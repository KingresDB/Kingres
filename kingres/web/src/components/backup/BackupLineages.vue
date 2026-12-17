<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The lineages of the backups (contract 0.49.0): a lineage is one shard group with one system identifier in one repository, so an instance that
// was made again (a rebuilt primary, a restore of the cluster) starts a new one, and the backups of the old one cannot be combined with those of the
// new one. A lineage whose chain broke needs a full backup before an incremental one can follow it.
import SafeName from '@/components/SafeName.vue'
import TableWrap from '@/components/TableWrap.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import { useBackupLineages } from '@/api/queries'

const lineages = useBackupLineages()
const TEXT: Record<string, string> = {
  new: 'new, no backup archived yet',
  archiving: 'archiving',
  chain_broken: 'chain broken: take a full backup',
  retired: 'retired (the instance was made again)',
}
const tone = (s: string): string =>
  s === 'archiving' ? 'tone-ok' : s === 'chain_broken' ? 'tone-danger' : 'tone-info'
</script>

<template>
  <section class="stack" aria-labelledby="bl-h" data-testid="backup-lineages">
    <h3 id="bl-h">Lineages</h3>
    <p class="muted">
      One line for each shard group, system identifier and repository. When an instance is made
      again it starts a new lineage; a backup is combined only with the backups of its own lineage.
    </p>
    <QueryBoundary
      :loading="lineages.query.isPending.value"
      :error="lineages.query.error.value"
      :empty="lineages.items.value.length === 0"
      empty-title="No lineage yet"
      empty-hint="The first backup of a group starts its lineage."
      @retry="lineages.query.refetch()"
    >
      <TableWrap>
        <table class="table">
          <caption class="sr-only">
            Lineages of the backups
          </caption>
          <thead>
            <tr>
              <th scope="col" class="num">Lineage</th>
              <th scope="col" class="num">Repository</th>
              <th scope="col" class="num">Group</th>
              <th scope="col">System identifier</th>
              <th scope="col">State</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="l in lineages.items.value" :key="l.id" :data-testid="`lineage-${l.id}`">
              <th scope="row" class="num">{{ l.id }}</th>
              <td class="num">{{ l.repositoryId }}</td>
              <td class="num">{{ l.groupId }}</td>
              <td class="mono"><SafeName :value="l.systemIdentifier" :max="40" /></td>
              <td :class="tone(l.state)">{{ TEXT[l.state] ?? l.state }}</td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
      <button
        v-if="lineages.query.hasNextPage.value"
        type="button"
        class="btn"
        :disabled="lineages.query.isFetchingNextPage.value"
        data-testid="lineages-more"
        @click="lineages.query.fetchNextPage()"
      >
        Load more
      </button>
    </QueryBoundary>
  </section>
</template>
