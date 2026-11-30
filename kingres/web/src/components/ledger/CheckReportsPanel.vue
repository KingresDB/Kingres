<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The stored results of the checks of a database (contract 0.36.0): the check `anchors` of a verification task and the scheduled or
// requested audit of the publication, newest first, each with its evidence in the dialog.
import { ref } from 'vue'
import CheckReportDialog from '@/components/ledger/CheckReportDialog.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import SafeName from '@/components/SafeName.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import TableWrap from '@/components/TableWrap.vue'
import { endpoints } from '@/api/endpoints'
import { keys, usePagedQuery } from '@/api/queries'
import { CHECK_KIND_LABEL, CHECK_SOURCE_LABEL, checkResultMeta } from '@/lib/ledger-checks'
import { formatDateTime } from '@/lib/format'

const props = defineProps<{ databaseName: string }>()
const reports = usePagedQuery(
  () => [...keys.ledger(props.databaseName), 'check-reports'],
  (cursor) => endpoints.listLedgerCheckReports(props.databaseName, { cursor, limit: 10 }),
  5000,
  () => !!props.databaseName,
)
const open = ref<number | null>(null)
</script>

<template>
  <section class="card stack" aria-labelledby="reports-h" data-testid="check-reports">
    <h2 id="reports-h">Check reports</h2>
    <p class="muted">
      The result of the check of the anchors (start a verification with that check) and of the audit
      of the publication, with what each compared. A result of "incomplete" is not a pass.
    </p>
    <QueryBoundary
      :loading="reports.query.isPending.value"
      :error="reports.query.error.value"
      :empty="reports.items.value.length === 0"
      empty-title="No check reports yet"
      empty-hint="Start a verification with the check of the anchors, or wait for the scheduled audit."
      @retry="reports.query.refetch()"
    >
      <TableWrap>
        <table class="table">
          <caption class="sr-only">
            Check reports
          </caption>
          <thead>
            <tr>
              <th scope="col">#</th>
              <th scope="col">Check</th>
              <th scope="col">Result</th>
              <th scope="col">Made by</th>
              <th scope="col">Finished</th>
              <th scope="col">Summary</th>
              <th scope="col"><span class="sr-only">Actions</span></th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="r in reports.items.value" :key="r.id" :data-testid="`report-${r.id}`">
              <th scope="row">{{ r.id }}</th>
              <td>{{ CHECK_KIND_LABEL[r.kind] ?? r.kind }}</td>
              <td><StatusBadge :meta="checkResultMeta(r.result)" /></td>
              <td>{{ CHECK_SOURCE_LABEL[r.source] ?? r.source }}</td>
              <td>{{ formatDateTime(r.finishedAt) }}</td>
              <td><SafeName :value="r.summary" :max="200" /></td>
              <td>
                <button
                  type="button"
                  class="btn btn-small"
                  :aria-label="'Details of check report ' + r.id"
                  @click="open = r.id"
                >
                  Details
                </button>
              </td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
      <button
        v-if="reports.query.hasNextPage.value"
        type="button"
        class="btn"
        :disabled="reports.query.isFetchingNextPage.value"
        @click="reports.query.fetchNextPage()"
      >
        Load more reports
      </button>
    </QueryBoundary>
    <CheckReportDialog
      v-if="open !== null"
      :database-name="databaseName"
      :report-id="open"
      @close="open = null"
    />
  </section>
</template>
