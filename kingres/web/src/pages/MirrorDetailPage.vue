<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// One mirror (contract 0.56.0, phase 25): the state and its reason, the lag, one row per table, the management panel for what happens on
// a truncate, the guard, the runners, the journal and the buttons. A blocked table pauses the whole mirror and the header says so.
import { computed, ref } from 'vue'
import { useQuery } from '@tanstack/vue-query'
import { RouterLink } from 'vue-router'
import PageHeader from '@/components/PageHeader.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import SafeName from '@/components/SafeName.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import MirrorActions from '@/components/cdc/MirrorActions.vue'
import MirrorEdit from '@/components/cdc/MirrorEdit.vue'
import MirrorJournal from '@/components/cdc/MirrorJournal.vue'
import MirrorRecovery from '@/components/cdc/MirrorRecovery.vue'
import MirrorTables from '@/components/cdc/MirrorTables.vue'
import MirrorTruncatePanel from '@/components/cdc/MirrorTruncatePanel.vue'
import ReferenceNote from '@/components/cdc/ReferenceNote.vue'
import { endpoints } from '@/api/endpoints'
import { keys, POLL, useCdcAsk } from '@/api/queries'
import { formatAgo, formatDateTime, formatLag } from '@/lib/format'
import { MOVING_STATES, guardState, kindLabel } from '@/lib/cdc'
import { CDC_MIRROR_STATE } from '@/lib/status'
import type { CdcMirrorTable } from '@/api/types'

const props = defineProps<{ id: string }>()
const mirrorId = computed(() => Number(props.id))

const mirror = useQuery({
  queryKey: computed(() => keys.cdcMirror(mirrorId.value)),
  queryFn: () => endpoints.getCdcMirror(mirrorId.value),
  refetchInterval: (q) =>
    q.state.data && MOVING_STATES.includes(q.state.data.state) ? POLL.fast : POLL.normal,
})
const tables = useQuery({
  queryKey: computed(() => keys.cdcTables(mirrorId.value)),
  queryFn: () => endpoints.listCdcMirrorTables(mirrorId.value),
  refetchInterval: POLL.normal,
})
const events = useQuery({
  queryKey: computed(() => keys.cdcEvents(mirrorId.value)),
  queryFn: () => endpoints.listCdcMirrorEvents(mirrorId.value, { limit: 100 }),
  refetchInterval: POLL.normal,
})
const ask = useCdcAsk()
const sources = useQuery({
  queryKey: keys.cdcSources,
  queryFn: endpoints.listCdcSources,
  enabled: ask,
})
const servers = useQuery({
  queryKey: keys.cdcServers,
  queryFn: endpoints.listCdcServers,
  enabled: ask,
  retry: false,
})

const m = computed(() => mirror.data.value)
const rows = computed(() => tables.data.value?.items ?? [])
const journal = computed(() => events.data.value?.items ?? [])
const source = computed(() =>
  sources.data.value?.items.find((s) => s.sourceId === m.value?.sourceId),
)
// only a PostgreSQL source copies a table again; an unread source leaves it to the server, which refuses
const copyable = computed(() => !source.value || source.value.kind === 'postgres')
const blockedTable = computed(() => rows.value.find((t) => t.state === 'blocked'))
const guard = computed(() => guardState(journal.value))
const hasReference = computed(() => rows.value.some((t) => t.kind === 'reference'))
const runnerOn = computed(() =>
  (servers.data.value?.items ?? []).filter((s) => s.runners.includes(mirrorId.value)),
)
const resnapshot = ref<string[] | null>(null)
function copyOne(t: CdcMirrorTable): void {
  resnapshot.value = [`${t.sourceSchema}.${t.sourceTable}`]
}
</script>

<template>
  <PageHeader
    :title="m ? `Mirror ${m.name}` : 'Mirror'"
    subtitle="A permanent read-only copy of a database that another server keeps writing, until the cutover."
  >
    <template #actions>
      <RouterLink class="btn" :to="{ name: 'mirrors' }">All mirrors</RouterLink>
    </template>
  </PageHeader>
  <QueryBoundary
    :loading="mirror.isPending.value"
    :error="mirror.error.value"
    @retry="mirror.refetch()"
  >
    <div v-if="m" class="stack-lg" data-testid="mirror-detail">
      <section class="card stack" aria-labelledby="mh-h">
        <h2 id="mh-h">State</h2>
        <p>
          <StatusBadge :meta="CDC_MIRROR_STATE[m.state]" data-testid="mirror-state" />
          <span v-if="m.stateDetail" class="muted" data-testid="mirror-reason">
            Reason: {{ m.stateDetail }}
          </span>
        </p>
        <p
          v-if="m.state === 'paused' && blockedTable"
          class="notice tone-warn"
          role="status"
          data-testid="mirror-paused-blocked"
        >
          <span aria-hidden="true">&#9650;</span> Paused because a table is blocked:
          <strong>{{ blockedTable.sourceSchema }}.{{ blockedTable.sourceTable }}</strong>
          ({{ blockedTable.blockedCode ?? 'blocked' }}). A blocked table pauses the whole mirror.
          Decide the table in the list below.
        </p>
        <dl class="kv">
          <dt>Source</dt>
          <dd>
            <SafeName :value="source?.name ?? `#${m.sourceId}`" :max="60" />
            <span v-if="source" class="muted"> ({{ kindLabel(source.kind) }})</span>
          </dd>
          <dt>Target database</dt>
          <dd><SafeName :value="m.databaseName" :max="60" /></dd>
          <dt>Lag</dt>
          <dd data-testid="mirror-lag">{{ formatLag(m.lagSeconds) }}</dd>
          <dt>Position</dt>
          <dd class="mono">{{ m.position ?? '-' }}</dd>
          <template v-if="m.options.heartbeatTable">
            <dt>Heartbeat table</dt>
            <dd data-testid="mirror-heartbeat">
              <SafeName :value="String(m.options.heartbeatTable)" :max="80" />
              <span class="muted">
                every {{ m.options.heartbeatTableSeconds ?? 5 }} s (the connector writes one row)
              </span>
            </dd>
          </template>
          <dt>Started</dt>
          <dd>{{ m.startedAt ? formatDateTime(m.startedAt) : 'not started' }}</dd>
          <dt>Last change</dt>
          <dd>{{ formatAgo(m.updatedAt) }} by {{ m.createdBy }} (created)</dd>
        </dl>
      </section>

      <MirrorActions
        v-model:resnapshot="resnapshot"
        :mirror="m"
        :tables="rows"
        :copyable="copyable"
      />

      <MirrorEdit :mirror="m" />

      <MirrorRecovery
        :mirror="m"
        :source="source"
        :servers="servers.data.value?.items ?? []"
        :servers-error="servers.error.value"
      />

      <MirrorTables
        :mirror-id="m.mirrorId"
        :tables="rows"
        :copyable="copyable"
        @resnapshot="copyOne"
      />

      <MirrorTruncatePanel :mirror="m" :source="source" :tables="rows" :events="journal" />

      <section class="card stack" aria-labelledby="mg-h" data-testid="mirror-guard">
        <h2 id="mg-h">The guard</h2>
        <p v-if="guard.broken" class="notice tone-danger" role="alert" data-testid="guard-broken">
          <span aria-hidden="true">&#10006;</span> The guard is broken since
          {{ formatDateTime(guard.at) }}: a table of the mirror may be written by someone else. Use
          "Repair the guard".
        </p>
        <p v-else data-testid="guard-ok">
          In place. The tables of the mirror are read-only for every role but the applier of the
          mirror; the cluster checks it every minute and says so here when it breaks.
        </p>
        <ReferenceNote v-if="hasReference" />
      </section>

      <section class="card stack" aria-labelledby="mr-h" data-testid="mirror-runners">
        <h2 id="mr-h">Runners</h2>
        <p v-if="runnerOn.length === 0" class="muted">
          No server runs the runner of this mirror now.
        </p>
        <ul v-else>
          <li v-for="s in runnerOn" :key="s.serverId">Runs on {{ s.serverId }}</li>
        </ul>
      </section>

      <MirrorJournal
        :events="journal"
        :loading="events.isPending.value"
        :error="events.error.value"
        :more="Boolean(events.data.value?.nextCursor)"
        @retry="events.refetch()"
      />
    </div>
  </QueryBoundary>
</template>
