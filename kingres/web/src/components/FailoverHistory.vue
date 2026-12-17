<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The failovers of the past (GET /failover/reports, kingres_readonly): one row for each finished or paused run, newest first, with when it ran, what kind and who started it,
// the server it was about, how many groups it moved and its outcome. The list holds the summary of a run only: which group went from which primary to which is in the report
// of the run, opened with a button. A failed read says so with a retry; it does not hide the rest of the page.
import { computed, ref } from 'vue'
import SafeName from './SafeName.vue'
import TableWrap from './TableWrap.vue'
import StatusBadge from './StatusBadge.vue'
import ProblemNotice from './ProblemNotice.vue'
import FailoverReportDialog from './FailoverReportDialog.vue'
import { useFailoverReports } from '@/api/queries'
import { KIND_LABEL, TRIGGER_LABEL, outcomeMeta } from '@/lib/failover'
import { formatDateTime, formatDuration } from '@/lib/format'
import { useSessionStore } from '@/stores/session'

const session = useSessionStore()
const reports = useFailoverReports(() => session.can('listFailoverReports'))
const items = computed(() => reports.data.value?.items ?? [])
const reportId = ref<number | null>(null)
</script>

<template>
  <section
    v-if="session.can('listFailoverReports')"
    class="card stack"
    style="margin-bottom: var(--s-4)"
    aria-labelledby="fh-h"
    data-testid="failover-history"
  >
    <h2 id="fh-h">Failover history</h2>
    <div v-if="reports.error.value" data-testid="failover-history-error">
      <ProblemNotice :error="reports.error.value" @retry="reports.refetch()" />
    </div>
    <p
      v-else-if="reports.isPending.value"
      class="muted"
      role="status"
      data-testid="failover-history-loading"
    >
      Reading the failovers.
    </p>
    <p v-else-if="items.length === 0" class="muted" data-testid="failover-history-empty">
      No failover has run yet.
    </p>
    <template v-else>
      <TableWrap>
        <table class="table table-cards" data-testid="failover-history-table">
          <caption class="sr-only">
            Past failovers, newest first
          </caption>
          <thead>
            <tr>
              <th scope="col">Started</th>
              <th scope="col">Kind</th>
              <th scope="col">Server</th>
              <th scope="col">Groups</th>
              <th scope="col">Outcome</th>
              <th scope="col"><span class="sr-only">Report</span></th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="r in items" :key="r.id" :data-testid="`failover-run-${r.id}`">
              <th scope="row" :title="formatDateTime(r.startedAt)">
                {{ formatDateTime(r.startedAt) }}
                <div class="muted">
                  {{ TRIGGER_LABEL[r.trigger] ?? r.trigger }}, by
                  <SafeName :value="r.requestedBy" :max="60" />
                </div>
              </th>
              <td data-label="Kind">{{ KIND_LABEL[r.kind] ?? r.kind }}</td>
              <td data-label="Server">
                <SafeName v-if="r.serverId" :value="r.serverId" kind="text" :max="60" />
                <span v-else class="muted">-</span>
              </td>
              <td data-label="Groups">
                {{ r.totals.groupsDone }} of {{ r.totals.groupsTotal }}
                <span v-if="r.totals.groupsFailed > 0" class="muted">
                  , {{ r.totals.groupsFailed }} failed</span
                >
                <div class="muted">{{ formatDuration(r.totals.durationSeconds) }}</div>
              </td>
              <td data-label="Outcome">
                <StatusBadge :meta="outcomeMeta(r.outcome)" />
                <div v-if="r.dataLossPossible" class="muted" data-testid="failover-run-loss">
                  Data may have been lost.
                </div>
                <div v-if="r.error" class="muted">
                  <SafeName :value="r.error" kind="text" :max="200" multiline />
                </div>
              </td>
              <td>
                <button
                  type="button"
                  class="btn btn-small"
                  :aria-label="`Open the report of failover ${r.id}`"
                  :data-testid="`failover-run-report-${r.id}`"
                  @click="reportId = r.id"
                >
                  Open the report
                </button>
              </td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
      <p v-if="reports.data.value?.moreNotShown" class="muted" data-testid="failover-history-more">
        Older failovers exist; the newest {{ items.length }} are shown.
      </p>
    </template>
    <FailoverReportDialog v-if="reportId !== null" :report-id="reportId" @close="reportId = null" />
  </section>
</template>
