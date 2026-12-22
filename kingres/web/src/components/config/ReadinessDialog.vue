<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Whether one configuration change is effective on every server it concerns (`getConfigReadiness`, issue 117, ADR 0088). It is a read: the
// panel asks again every few seconds until the answer cannot change by waiting (ready, blocked, superseded). It says what the result
// covers (fresh connections, open sessions) and what it does not read, as the server answers it.
import { computed } from 'vue'
import AppDialog from '@/components/AppDialog.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import SafeName from '@/components/SafeName.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import TableWrap from '@/components/TableWrap.vue'
import { useConfigReadiness } from '@/api/queries'
import { READINESS_RESULT, READINESS_STATE, SESSION_EFFECT } from '@/lib/config'
import { formatDateTime } from '@/lib/format'

const props = defineProps<{ changeId: number }>()
const emit = defineEmits<{ close: [] }>()

const q = useConfigReadiness(() => props.changeId)
const r = computed(() => q.data.value)
const meta = computed(() => (r.value ? READINESS_RESULT[r.value.result] : null))
</script>

<template>
  <AppDialog :title="`Readiness of change ${changeId}`" wide @close="emit('close')">
    <p v-if="q.isPending.value" class="muted" role="status">Reading every server.</p>
    <ProblemNotice v-else-if="q.error.value" :error="q.error.value" @retry="q.refetch()" />
    <template v-else-if="r">
      <p data-testid="readiness-result" role="status">
        <StatusBadge v-if="meta" :meta="meta" />
        <span class="muted">
          Read {{ formatDateTime(r.observedAt) }} against configuration revision
          {{ r.basedOnRevision }}.</span
        >
      </p>
      <p v-if="r.detail" class="muted">{{ r.detail }}</p>
      <ul
        v-if="r.changes.some((c) => c.supersededBy !== null)"
        class="plain"
        data-testid="superseded"
      >
        <template v-for="c in r.changes" :key="c.changeId">
          <li v-if="c.supersededBy !== null">
            Change {{ c.changeId }} was superseded by change {{ c.supersededBy }}: ask for that one.
          </li>
        </template>
      </ul>
      <TableWrap>
        <table class="table">
          <caption class="sr-only">
            The change on every server
          </caption>
          <thead>
            <tr>
              <th scope="col">Server</th>
              <th scope="col">Result</th>
              <th scope="col">Parameter</th>
              <th scope="col">Wanted</th>
              <th scope="col">Running</th>
              <th scope="col" class="num">Revision</th>
              <th scope="col">Observed</th>
              <th scope="col">What is outstanding</th>
            </tr>
          </thead>
          <tbody>
            <template v-for="s in r.servers" :key="s.serverId">
              <tr
                v-for="(it, i) in s.items"
                :key="`${s.serverId}-${it.changeId}`"
                :data-testid="`readiness-${s.serverId}`"
              >
                <td>
                  <SafeName v-if="i === 0" :value="s.serverId" kind="text" :max="60" />
                </td>
                <td>
                  <StatusBadge :meta="READINESS_STATE[it.state]" />
                </td>
                <td>
                  <code
                    ><SafeName
                      :value="r.changes.find((c) => c.changeId === it.changeId)?.name ?? ''"
                      kind="text"
                      :max="60"
                  /></code>
                </td>
                <td>
                  <code v-if="it.requestedValue !== null"
                    ><SafeName :value="it.requestedValue" kind="text" :max="60"
                  /></code>
                  <span v-else class="muted">none</span>
                </td>
                <td>
                  <code v-if="it.effectiveValue !== null"
                    ><SafeName :value="it.effectiveValue" kind="text" :max="60"
                  /></code>
                  <span v-else class="muted">not observed</span>
                </td>
                <td class="num">{{ s.appliedRevision ?? '' }}</td>
                <td class="nowrap">
                  {{ s.observedAt ? formatDateTime(s.observedAt) : 'did not answer' }}
                </td>
                <td>
                  <SafeName v-if="it.detail" :value="it.detail" kind="text" :max="200" />
                  <template v-if="it.overriddenBy">
                    (<SafeName :value="it.overriddenBy" kind="text" :max="60" /> wins)
                  </template>
                </td>
              </tr>
              <tr
                v-for="inst in s.instances.filter((x) => x.state !== 'effective')"
                :key="`${s.serverId}-i${inst.instanceId}`"
              >
                <td></td>
                <td><StatusBadge :meta="READINESS_STATE[inst.state]" /></td>
                <td colspan="6">
                  Instance {{ inst.instanceId }} ({{ inst.role }}):
                  <SafeName v-if="inst.detail" :value="inst.detail" kind="text" :max="200" />
                </td>
              </tr>
            </template>
          </tbody>
        </table>
      </TableWrap>
      <div class="stack" data-testid="readiness-coverage">
        <p>
          <strong>What this covers.</strong> Connections made now. Sessions that are open already:
          {{ SESSION_EFFECT[r.coverage.existingSessions] }}
          <template v-if="r.coverage.sessionRenewalRequired">
            Clients with long-lived or pooled sessions must make new connections.
          </template>
        </p>
        <ul class="plain muted">
          <li v-for="n in r.coverage.notAssessed" :key="n">Not read: {{ n }}.</li>
        </ul>
      </div>
    </template>
    <template #footer>
      <button type="button" class="btn" :disabled="q.isFetching.value" @click="q.refetch()">
        Read again
      </button>
      <button type="button" class="btn btn-primary" @click="emit('close')">Close</button>
    </template>
  </AppDialog>
</template>

<style scoped>
.plain {
  list-style: none;
  margin: 0;
  padding: 0;
}
</style>
