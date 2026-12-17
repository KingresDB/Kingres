<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The scheduled audit of the publication (contract 0.36.0, design 6.7 "ledger.publication.audit"): on or off, how often, a run now, and
// for every database the state of its cycle, the result of the last complete one (with its report) and what is altered, behind or
// unreadable now. The audit reads the published logs again and compares them with the database's own chain, in passes of bounded work.
import { computed, ref, watch } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import AckAuditDialog from '@/components/ledger/AckAuditDialog.vue'
import CheckReportDialog from '@/components/ledger/CheckReportDialog.vue'
import FormField from '@/components/FormField.vue'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import SafeName from '@/components/SafeName.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import TableWrap from '@/components/TableWrap.vue'
import { endpoints } from '@/api/endpoints'
import { keys, useLedgerPublicationAudit } from '@/api/queries'
import {
  AUDIT_NOT_PROVED,
  INTERVAL_RANGE,
  auditFindings,
  auditStateText,
  checkResultMeta,
} from '@/lib/ledger-checks'
import { formatAgo, formatDateTime } from '@/lib/format'

const client = useQueryClient()
const audit = useLedgerPublicationAudit()
const a = computed(() => audit.data.value)

const interval = ref('')
const dirty = ref(false)
watch(
  a,
  (v) => {
    if (v && !dirty.value) interval.value = String(v.intervalSeconds)
  },
  { immediate: true },
)
const intervalError = ref('')
const refresh = () => client.invalidateQueries({ queryKey: keys.ledgerAudit })
const update = useMutation({
  mutationFn: (body: { enabled?: boolean; intervalSeconds?: number }) =>
    endpoints.updateLedgerPublicationAudit(body),
  onSuccess: async () => {
    dirty.value = false
    await refresh()
  },
})
const runNow = useMutation({
  mutationFn: () => endpoints.runLedgerPublicationAudit(),
  onSuccess: refresh,
})
const serverError = computed(() => update.error.value ?? runNow.error.value)

function saveInterval(): void {
  const n = Number(interval.value)
  if (!Number.isInteger(n) || n < INTERVAL_RANGE.min || n > INTERVAL_RANGE.max) {
    intervalError.value = `Enter a whole number of seconds from ${INTERVAL_RANGE.min} to ${INTERVAL_RANGE.max}.`
    return
  }
  intervalError.value = ''
  update.mutate({ intervalSeconds: n })
}
const reportOf = ref<{ db: string; id: number } | null>(null)
const ackOf = ref<string | null>(null)
</script>

<template>
  <section class="card stack" aria-labelledby="sched-h" data-testid="scheduled-audit">
    <div class="row-between">
      <h2 id="sched-h">Scheduled audit</h2>
      <GateButton
        op="runLedgerPublicationAudit"
        :disabled="runNow.isPending.value || !a || a.runRequestedAt !== null"
        @click="runNow.mutate()"
        >Audit the publication now</GateButton
      >
    </div>
    <QueryBoundary
      :loading="audit.isPending.value"
      :error="audit.error.value"
      :empty="false"
      empty-title=""
      @retry="audit.refetch()"
    >
      <template v-if="a">
        <p class="muted" data-testid="audit-schedule">
          <template v-if="a.enabled">
            The server audits the published logs of every database every
            {{ Math.round(a.intervalSeconds / 60) }} minute(s)<template v-if="a.nextRunAt"
              >; the next audit is due {{ formatAgo(a.nextRunAt) }}</template
            >.
          </template>
          <template v-else
            >The scheduled audit is off. "Audit the publication now" still runs one.</template
          >
          <template v-if="a.runRequestedAt">
            An audit was requested {{ formatAgo(a.runRequestedAt) }}.</template
          >
        </p>
        <div class="form-row">
          <GateButton
            op="updateLedgerPublicationAudit"
            small
            :disabled="update.isPending.value"
            data-testid="audit-toggle"
            @click="update.mutate({ enabled: !a.enabled })"
            >{{ a.enabled ? 'Switch the audit off' : 'Switch the audit on' }}</GateButton
          >
          <FormField
            label="Interval (seconds)"
            :error="intervalError"
            hint="300 to 604800. Default 86400 (a day)."
          >
            <template #default="slot">
              <input
                v-bind="slot"
                v-model="interval"
                inputmode="numeric"
                data-testid="audit-interval"
                @input="dirty = true"
              />
            </template>
          </FormField>
          <GateButton
            op="updateLedgerPublicationAudit"
            small
            :disabled="!dirty"
            data-testid="audit-save"
            @click="saveInterval()"
            >Save the interval</GateButton
          >
        </div>
        <ProblemNotice v-if="serverError" :error="serverError" />
        <p v-if="a.databases.length === 0" class="muted" data-testid="audit-no-databases">
          No database has a published ledger yet.
        </p>
        <TableWrap v-else>
          <table class="table" data-testid="audit-databases">
            <caption class="sr-only">
              Audit of the publication by database
            </caption>
            <thead>
              <tr>
                <th scope="col">Database</th>
                <th scope="col">State</th>
                <th scope="col">Last result</th>
                <th scope="col">Last audit</th>
                <th scope="col">Findings now</th>
                <th scope="col"><span class="sr-only">Actions</span></th>
              </tr>
            </thead>
            <tbody>
              <tr
                v-for="d in a.databases"
                :key="d.databaseName"
                :data-testid="`audit-db-${d.databaseName}`"
              >
                <th scope="row"><SafeName :value="d.databaseName" :max="60" /></th>
                <td>{{ auditStateText(d) }}</td>
                <td>
                  <StatusBadge v-if="d.lastResult" :meta="checkResultMeta(d.lastResult)" />
                  <span v-else class="muted">None yet</span>
                </td>
                <td>
                  <template v-if="d.lastFinishedAt">{{
                    formatDateTime(d.lastFinishedAt)
                  }}</template>
                  <span v-else class="muted">Never</span>
                </td>
                <td>
                  <span
                    v-if="auditFindings(d)"
                    class="tone-danger"
                    :data-testid="`audit-findings-${d.databaseName}`"
                    >{{ auditFindings(d) }}</span
                  >
                  <span v-else class="muted">None</span>
                  <p
                    v-if="d.lastAcknowledgedAt"
                    class="muted"
                    :data-testid="`audit-lastack-${d.databaseName}`"
                  >
                    Last acknowledged {{ formatAgo(d.lastAcknowledgedAt) }} by
                    <SafeName :value="d.lastAcknowledgedBy ?? ''" :max="60" />:
                    <SafeName :value="d.lastAcknowledgedReason ?? ''" :max="200" />
                  </p>
                </td>
                <td>
                  <button
                    v-if="d.lastReportId !== null"
                    type="button"
                    class="btn btn-small"
                    :aria-label="`Report of the last audit of ${d.databaseName}`"
                    @click="reportOf = { db: d.databaseName, id: d.lastReportId }"
                  >
                    Report
                  </button>
                  <GateButton
                    v-if="d.altered > 0"
                    op="acknowledgeLedgerPublicationAlteration"
                    small
                    variant="danger"
                    :aria-label="`Acknowledge the altered finding of ${d.databaseName}`"
                    :data-testid="`audit-ack-${d.databaseName}`"
                    @click="ackOf = d.databaseName"
                    >Acknowledge...</GateButton
                  >
                </td>
              </tr>
            </tbody>
          </table>
        </TableWrap>
        <p class="muted" data-testid="audit-not-proved">{{ AUDIT_NOT_PROVED }}</p>
      </template>
    </QueryBoundary>
    <AckAuditDialog v-if="ackOf" :database-name="ackOf" @close="ackOf = null" />
    <CheckReportDialog
      v-if="reportOf"
      :database-name="reportOf.db"
      :report-id="reportOf.id"
      @close="reportOf = null"
    />
  </section>
</template>
