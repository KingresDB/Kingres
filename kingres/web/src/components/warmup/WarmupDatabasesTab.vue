<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The databases (design section 18, the Databases tab): the switch of Warm-up per database and what it installed. Switching on installs
// pg_prewarm in the schema kingres_warmup of the database on every group and pg_buffercache in the reading database of each instance when
// it is missing (M12); switching off removes nothing.
import { computed, ref } from 'vue'
import { useMutation } from '@tanstack/vue-query'
import GateButton from '../GateButton.vue'
import ProblemNotice from '../ProblemNotice.vue'
import WarmupPartOff from './WarmupPartOff.vue'
import QueryBoundary from '../QueryBoundary.vue'
import TableWrap from '../TableWrap.vue'
import ConfirmDialog from '../ConfirmDialog.vue'
import { endpoints } from '@/api/endpoints'
import { fetchAllPages, useDatabases } from '@/api/queries'
import {
  useRefreshWarmup,
  useWarmupParts,
  useWarmupQuery,
  warmupKeys,
} from '@/composables/useWarmup'

const { on } = useWarmupParts()
// Every page: a list of 50 is the default of the contract, and a cluster can have more databases than that.
const list = useWarmupQuery(
  warmupKeys.databases,
  () => fetchAllPages((cursor) => endpoints.listWarmupDatabases({ limit: 200, cursor })),
  on,
)
const refresh = useRefreshWarmup()
// The server lists only the databases that have a record (a switch that was made, or made and undone), so a database that was never switched is not in its list and could
// not be switched on from here. Every database of the cluster is listed: the ones with a record as the server says, the others as off.
const clusterDatabases = useDatabases()
type Row = NonNullable<typeof list.data.value>['items'][number]
function retry(): void {
  void list.refetch()
  void clusterDatabases.refetch()
}
const rows = computed<Row[]>(() => {
  const withRecord = list.data.value?.items ?? []
  const known = new Set(withRecord.map((d) => d.database))
  const never = (clusterDatabases.data.value?.items ?? [])
    .filter((d) => !known.has(d.name))
    .map<Row>((d) => ({
      database: d.name,
      enabled: false,
      state: 'off',
      reason: null,
      installed: [],
      changedAt: '',
      changedBy: '',
      taskId: null,
    }))
  return [...withRecord, ...never].sort((a, b) =>
    a.database < b.database ? -1 : a.database > b.database ? 1 : 0,
  )
})
const error = ref<unknown>(null)
const asking = ref<{ database: string; enabled: boolean } | null>(null)
const set = useMutation({
  mutationFn: (a: { database: string; enabled: boolean }) =>
    endpoints.setWarmupDatabase(a.database, { enabled: a.enabled }),
  onSuccess: () => {
    error.value = null
    asking.value = null
    void refresh()
  },
  onError: (e) => {
    error.value = e
    asking.value = null
  },
})
</script>

<template>
  <div class="stack-lg" data-testid="warmup-databases">
    <WarmupPartOff
      v-if="!on"
      data-testid="databases-off"
      text="Warm-up is off. Switch it on to choose the databases."
    />
    <template v-else>
      <ProblemNotice v-if="error" :error="error" />
      <h2>Databases</h2>
      <p
        v-if="list.data.value?.moreNotShown"
        class="notice tone-warn"
        role="status"
        data-testid="databases-more"
      >
        <span aria-hidden="true">&#9650;</span>
        <span
          >The list is longer than this page reads; the databases after the first ones are not
          shown.</span
        >
      </p>
      <QueryBoundary
        :loading="list.isPending.value || clusterDatabases.isPending.value"
        :error="list.error.value ?? clusterDatabases.error.value"
        :empty="rows.length === 0"
        empty-title="No database is listed."
        @retry="retry"
      >
        <TableWrap>
          <table class="table" data-testid="databases-table">
            <caption class="sr-only">
              Warm-up per database
            </caption>
            <thead>
              <tr>
                <th scope="col">Database</th>
                <th scope="col">State</th>
                <th scope="col">Installed</th>
                <th scope="col"><span class="sr-only">Actions</span></th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="d in rows" :key="d.database">
                <th scope="row">{{ d.database }}</th>
                <td>
                  {{ d.state }}<template v-if="d.reason"> ({{ d.reason }})</template>
                </td>
                <td>
                  <span
                    v-for="i in d.installed"
                    :key="`${i.serverId}${i.instanceId}${i.extension}`"
                    class="chip"
                  >
                    {{ i.extension }} {{ i.version }} in {{ i.schema }} on {{ i.serverId }}/{{
                      i.instanceId
                    }}<template v-if="i.publicExecute"> (PUBLIC may call it)</template>
                  </span>
                </td>
                <td>
                  <GateButton
                    op="setWarmupDatabase"
                    small
                    :disabled="d.state === 'installing'"
                    :data-testid="`db-${d.database}`"
                    @click="asking = { database: d.database, enabled: !d.enabled }"
                  >
                    {{ d.enabled ? 'Switch off' : 'Switch on' }}
                  </GateButton>
                </td>
              </tr>
            </tbody>
          </table>
        </TableWrap>
      </QueryBoundary>
    </template>
    <ConfirmDialog
      v-if="asking"
      :title="
        asking.enabled
          ? `Switch Warm-up on for ${asking.database}`
          : `Switch Warm-up off for ${asking.database}`
      "
      :confirm-label="asking.enabled ? 'Switch on' : 'Switch off'"
      :busy="set.isPending.value"
      @confirm="set.mutate(asking)"
      @cancel="asking = null"
    >
      <p v-if="asking.enabled">
        This installs pg_prewarm in the schema kingres_warmup of {{ asking.database }} on every
        group, and pg_buffercache in the reading database of each instance when it is missing. It
        never half-installs: when a server cannot, nothing is left.
      </p>
      <p v-else>
        This stops Warm-up for {{ asking.database }}. It removes nothing: the extensions stay where
        they are, and the guide gives the steps to remove them.
      </p>
    </ConfirmDialog>
  </div>
</template>
