<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The drill report of one restore (`getRestoreDrill`, issue 118, ADR 0089): the recovery point that was asked for and the one the restore
// reports, the backup it used, the last transaction the clients had confirmed and the checks an operator recorded, and one status. A verified
// backup alone is "untested", and a completed restore with nothing recorded about its data is "completed, data not verified".
import AppDialog from '@/components/AppDialog.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import SafeName from '@/components/SafeName.vue'
import { useRestoreDrill } from '@/api/queries'
import { formatDateTime } from '@/lib/format'

const props = defineProps<{ restoreId: number }>()
const emit = defineEmits<{ close: [] }>()
const q = useRestoreDrill(() => props.restoreId)

const STATUS: Record<string, string> = {
  untested: 'Untested',
  inProgress: 'In progress',
  completedUnchecked: 'Completed, data not verified',
  passed: 'Passed',
  failed: 'Failed',
}
const show = (v: unknown): string =>
  v === null || v === undefined ? 'not known' : typeof v === 'string' ? v : JSON.stringify(v)
</script>

<template>
  <AppDialog :title="`Drill report of restore ${restoreId}`" wide @close="emit('close')">
    <p v-if="q.isPending.value" class="muted" role="status">Reading the restore.</p>
    <ProblemNotice v-else-if="q.error.value" :error="q.error.value" @retry="q.refetch()" />
    <template v-else-if="q.data.value">
      <p data-testid="drill-status" role="status">
        <strong>{{ STATUS[q.data.value.status] ?? q.data.value.status }}</strong>
        <span class="muted"> (restore state: {{ q.data.value.state }})</span>
      </p>
      <dl class="kv">
        <dt>Recovery point asked for</dt>
        <dd data-testid="drill-requested">
          <code
            ><SafeName :value="show(q.data.value.requestedRecoveryPoint)" kind="text" :max="300"
          /></code>
        </dd>
        <dt>Restored to</dt>
        <dd><SafeName :value="show(q.data.value.restoredTo)" kind="text" :max="200" /></dd>
        <dt>Backup</dt>
        <dd>
          <template v-if="q.data.value.backup">
            <SafeName :value="q.data.value.backup.label" kind="text" :max="80" />, verification:
            {{ q.data.value.backup.state }}
          </template>
          <template v-else>not known</template>
        </dd>
        <dt>Last confirmed transaction</dt>
        <dd data-testid="drill-last">
          <template v-if="q.data.value.lastConfirmedTransaction">
            <SafeName :value="q.data.value.lastConfirmedTransaction.name" kind="text" :max="80" />
            at {{ formatDateTime(q.data.value.lastConfirmedTransaction.observedAt) }}, reported by
            <SafeName
              :value="q.data.value.lastConfirmedTransaction.recordedBy"
              kind="text"
              :max="40"
            />
          </template>
          <template v-else>not recorded</template>
        </dd>
      </dl>
      <ul v-if="q.data.value.checks.length > 0" data-testid="drill-checks">
        <li v-for="(c, i) in q.data.value.checks" :key="i">
          <SafeName :value="c.name" kind="text" :max="80" /> ({{ c.kind }}): {{ c.result }},
          {{ formatDateTime(c.observedAt) }}
          <span v-if="c.outsideWindow" class="muted">
            (before the restore finished: not counted)</span
          >
        </li>
      </ul>
      <ul class="muted" data-testid="drill-unknown">
        <li v-for="u in q.data.value.unknown" :key="u">Not known: {{ u }}.</li>
      </ul>
    </template>
    <template #footer>
      <button type="button" class="btn btn-primary" @click="emit('close')">Close</button>
    </template>
  </AppDialog>
</template>
