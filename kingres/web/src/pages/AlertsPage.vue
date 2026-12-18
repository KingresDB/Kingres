<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
import PrereqLink from '@/components/PrereqLink.vue'
import { useStoredRef } from '@/composables/useStoredRef'
import { alertFix } from '@/lib/alert-links'
import TableWrap from '@/components/TableWrap.vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import PageHeader from '@/components/PageHeader.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import SafeName from '@/components/SafeName.vue'
import AlertSubject from '@/components/AlertSubject.vue'
import PartialNotice from '@/components/PartialNotice.vue'
import CursorResetNotice from '@/components/CursorResetNotice.vue'
import { useCompletenessAnnouncement } from '@/composables/useCompletenessAnnouncement'
import { safeText } from '@/lib/safe-text'
import { endpoints } from '@/api/endpoints'
import { keys, usePagedQuery } from '@/api/queries'
import { alertKindHint, alertKindLabel, alertTitle, SEVERITY } from '@/lib/status'
import { formatAgo, formatDateTime } from '@/lib/format'

const client = useQueryClient()
type AlertFilter = '' | 'open' | 'acknowledged' | 'resolved'
// The filter is remembered in this browser.
const state = useStoredRef<AlertFilter>('alerts.state', '', (v): v is AlertFilter =>
  ['', 'open', 'acknowledged', 'resolved'].includes(v),
)
type SeverityFilter = '' | 'info' | 'warning' | 'critical'
const severity = useStoredRef<SeverityFilter>('alerts.severity', '', (v): v is SeverityFilter =>
  ['', 'info', 'warning', 'critical'].includes(v),
)
const {
  query: alerts,
  items,
  completeness,
  cursorReset,
  dismissCursorReset,
} = usePagedQuery(
  () => [...keys.alerts, 'page', state.value, severity.value],
  // The server filters, so a state or a severity that is rare among many alerts is not hidden behind pages that are not loaded.
  (cursor) =>
    endpoints.listAlerts({
      cursor,
      limit: 100,
      state: state.value || undefined,
      severity: severity.value || undefined,
    }),
  10_000,
)
const shown = () =>
  items.value.filter(
    (a) =>
      (!state.value || a.state === state.value) &&
      (!severity.value || a.severity === severity.value),
  )
useCompletenessAnnouncement(completeness, 'list of alerts')
/**
 * Alert ids are integers below 2^53 (0.5.0: the high bits name the server that holds the alert), which
 * a JSON number holds exactly. An id at or above 2^53 would already have been rounded when the answer
 * was read, so the panel does not send an acknowledgement for it.
 */
const idIsExact = (id: number): boolean => Number.isSafeInteger(id)
const ack = useMutation({
  mutationFn: (id: number) => endpoints.acknowledgeAlert(id),
  onSettled: () =>
    Promise.all([
      client.invalidateQueries({ queryKey: keys.alerts }),
      client.invalidateQueries({ queryKey: keys.cluster }),
    ]),
})
const STATE_LABEL = { open: 'Open', acknowledged: 'Acknowledged', resolved: 'Resolved' } as const
</script>

<template>
  <PageHeader title="Alerts" subtitle="Conditions that need attention." />
  <div class="row" style="margin-bottom: var(--s-3)">
    <div class="field" style="max-width: 14em">
      <label for="a-state">State</label>
      <select id="a-state" v-model="state">
        <option value="">All</option>
        <option value="open">Open</option>
        <option value="acknowledged">Acknowledged</option>
        <option value="resolved">Resolved</option>
      </select>
    </div>
    <div class="field" style="max-width: 14em">
      <label for="a-severity">Severity</label>
      <select id="a-severity" v-model="severity">
        <option value="">All</option>
        <option value="critical">Critical</option>
        <option value="warning">Warning</option>
        <option value="info">Info</option>
      </select>
    </div>
  </div>
  <ProblemNotice v-if="ack.error.value" :error="ack.error.value" />
  <CursorResetNotice :shown="cursorReset" @dismiss="dismissCursorReset" />
  <PartialNotice
    :completeness="completeness"
    consequence="Alerts held by these servers are not shown."
  />
  <QueryBoundary
    :loading="alerts.isPending.value"
    :error="alerts.error.value"
    :empty="shown().length === 0"
    :empty-title="completeness.partial ? 'No alerts from the servers that answered' : 'No alerts'"
    empty-icon="alerts"
    :empty-hint="
      completeness.partial
        ? 'This does not mean there are none: the servers named above did not answer, so their alerts are not shown.'
        : state || severity
          ? 'Nothing matches this filter.'
          : 'Nothing has been raised.'
    "
    @retry="alerts.refetch()"
  >
    <TableWrap>
      <table class="table">
        <caption class="sr-only">
          Alerts
        </caption>
        <thead>
          <tr>
            <th scope="col">Severity</th>
            <th scope="col">Alert</th>
            <th scope="col">State</th>
            <th scope="col">Raised</th>
            <th scope="col">Actions</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="a in shown()" :key="a.id">
            <td><StatusBadge :meta="SEVERITY[a.severity]" /></td>
            <td>
              <strong><SafeName :value="alertTitle(a)" kind="text" :max="200" /></strong>
              <div class="muted alert-kind">
                <SafeName :value="alertKindLabel(a.kind)" kind="text" :max="80" />
              </div>
              <div class="muted">
                <SafeName :value="a.message" kind="text" :max="600" multiline />
              </div>
              <div v-if="alertKindHint(a.kind)" class="muted" data-testid="alert-kind-hint">
                {{ alertKindHint(a.kind) }}
              </div>
              <AlertSubject :alert="a" />
              <PrereqLink
                v-if="alertFix(a)"
                :to="alertFix(a)!.to"
                class="alert-fix"
                data-testid="alert-fix"
                >{{ alertFix(a)!.label }}</PrereqLink
              >
            </td>
            <td>
              {{ STATE_LABEL[a.state] ?? safeText(String(a.state), 40) }}
              <div v-if="a.acknowledgedBy" class="muted">
                by <SafeName :value="a.acknowledgedBy" :max="60" />
              </div>
            </td>
            <td :title="formatDateTime(a.raisedAt)">{{ formatAgo(a.raisedAt) }}</td>
            <td>
              <template v-if="a.state === 'open'">
                <GateButton
                  v-if="idIsExact(a.id)"
                  op="acknowledgeAlert"
                  small
                  :disabled="ack.isPending.value"
                  :aria-label="`Acknowledge alert ${safeText(alertTitle(a), 80)}`"
                  @click="ack.mutate(a.id)"
                  >Acknowledge</GateButton
                >
                <span v-else class="muted"
                  >This panel cannot acknowledge this alert: its id is too large to be sent
                  exactly.</span
                >
              </template>
            </td>
          </tr>
        </tbody>
      </table>
    </TableWrap>
  </QueryBoundary>
  <p v-if="alerts.hasNextPage.value" class="row">
    <span class="muted">More alerts exist than are shown.</span>
    <button
      type="button"
      class="btn"
      :disabled="alerts.isFetchingNextPage.value"
      @click="alerts.fetchNextPage()"
    >
      Load more
    </button>
  </p>
</template>
