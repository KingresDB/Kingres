<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
import { computed, ref } from 'vue'
import TableWrap from '@/components/TableWrap.vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import PageHeader from '@/components/PageHeader.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import GateButton from '@/components/GateButton.vue'
import NullableValue from '@/components/NullableValue.vue'
import NotAvailable from '@/components/NotAvailable.vue'
import RemedyLink from '@/components/RemedyLink.vue'
import { dataTransferRemedy } from '@/lib/remedies/data'
import SafeName from '@/components/SafeName.vue'
import { isAddressableSegment } from '@/lib/path-segment'
import CreateDatabaseDialog from '@/components/CreateDatabaseDialog.vue'
import TransfersPanel from '@/components/transfers/TransfersPanel.vue'
import OrphanSnapshots from '@/components/clone/OrphanSnapshots.vue'
import ImportDatabaseDialog from '@/components/transfers/ImportDatabaseDialog.vue'
import AdoptDatabaseDialog from '@/components/AdoptDatabaseDialog.vue'
import { useSessionStore } from '@/stores/session'
import { useResumeDialog } from '@/composables/useResumeDialog'
import {
  useClusterSettings,
  useDatabaseCreateOptions,
  useDatabases,
  useUnmanagedDatabases,
} from '@/api/queries'
import { DATABASE_STATUS, DURABILITY_LABEL, LEDGER_MODE_LABEL, LEDGER_STATE } from '@/lib/status'
import { formatBytes, formatNumber } from '@/lib/format'

const databases = useDatabases()
// Loaded ahead of the dialog, so that it opens with its choices and defaults in place.
useDatabaseCreateOptions()
const rows = computed(() => databases.data.value?.items ?? [])
// "Create database" on the dashboard comes here with ?new=1 and finds the dialog open.
const route = useRoute()
const creating = ref(route?.query.new === '1' && useSessionStore().can('createDatabase'))
// ?new=1 opens the dialog once: it leaves the address, so the way back to this page (or a reload) does not
// open an empty dialog again after it was closed.
const router = useRouter()
if (route?.query.new !== undefined) {
  const rest = { ...route.query }
  delete rest.new
  void router.replace({ query: rest })
}
// The way back from a step the dialog sent the person to opens it again, with what they had typed.
useResumeDialog(
  () => (useSessionStore().can('createDatabase') ? 'create-database' : null),
  () => (creating.value = true),
)
const importing = ref(false)
// Databases that SQL made and the control plane does not manage (issue 59): an administrator can adopt them.
const session = useSessionStore()
const unmanaged = useUnmanagedDatabases(() => session.can('listUnmanagedDatabases'))
const unmanagedRows = computed(() => unmanaged.data.value?.items ?? [])
const adopting = ref<string | null>(null)
const settings = useClusterSettings()
const importBlocked = computed(() =>
  settings.data.value?.dataTransfer?.enabled === false
    ? 'Data transfer is turned off for this cluster (Settings, Data transfer).'
    : '',
)
</script>

<template>
  <PageHeader
    title="Databases"
    subtitle="Databases with their sharding, replication and ledger settings."
  >
    <template #actions>
      <GateButton
        op="importDatabase"
        :blocked-reason="importBlocked"
        data-testid="import-database"
        @click="importing = true"
        >Import database</GateButton
      >
      <GateButton op="createDatabase" variant="primary" @click="creating = true"
        >Create database</GateButton
      >
    </template>
  </PageHeader>
  <RemedyLink
    v-if="importBlocked"
    :remedy="dataTransferRemedy"
    reason="Import database waits: data transfer is turned off for this cluster."
    data-testid="import-remedy"
  />

  <section
    v-if="unmanagedRows.length > 0"
    class="notice stack tone-info"
    aria-labelledby="unmanaged-title"
    data-testid="unmanaged-band"
  >
    <h2 id="unmanaged-title" class="h3">Databases not managed by the control plane</h2>
    <p class="muted">
      These databases were made with SQL. Their settings, the approximate aggregates and the table
      ledger cannot be used until they are adopted. Adopting moves no data and creates no database
      on any server.
    </p>
    <ul class="plain">
      <li v-for="u in unmanagedRows" :key="u.name" :data-testid="`unmanaged-${u.name}`">
        <SafeName :value="u.name" /> <span class="muted">owner </span><SafeName :value="u.owner" />,
        {{ formatBytes(u.sizeBytes) }}
        <span v-if="!u.adoptable" class="muted">
          ({{ u.refusalCount }} refusal(s): look at the checks)</span
        >
        <GateButton
          op="adoptDatabase"
          small
          :data-testid="`adopt-${u.name}`"
          @click="adopting = u.name"
          >Adopt</GateButton
        >
      </li>
    </ul>
  </section>

  <QueryBoundary
    :loading="databases.isPending.value"
    :error="databases.error.value"
    :empty="rows.length === 0"
    empty-title="No databases yet"
    empty-icon="databases"
    empty-hint="Create a database to choose its sharding, replication and ledger settings."
    @retry="databases.refetch()"
  >
    <template #empty-action>
      <GateButton
        op="createDatabase"
        variant="primary"
        data-testid="empty-create-database"
        @click="creating = true"
        >Create database</GateButton
      >
    </template>
    <TableWrap>
      <table class="table table-cards">
        <caption class="sr-only">
          Databases
        </caption>
        <thead>
          <tr>
            <th scope="col">Name</th>
            <th scope="col">Status</th>
            <th scope="col">Owner</th>
            <th scope="col">Sharding</th>
            <th scope="col">Replication</th>
            <th scope="col">Ledger</th>
            <th scope="col" class="num">Size</th>
            <th scope="col" class="num">Tables</th>
            <th scope="col" class="num">Txn/s</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="d in rows" :key="d.name">
            <th scope="row">
              <RouterLink
                v-if="isAddressableSegment(d.name)"
                :to="{ name: 'database', params: { name: d.name } }"
                ><SafeName :value="d.name"
              /></RouterLink>
              <template v-else>
                <SafeName :value="d.name" />
                <div class="muted">
                  This name cannot be opened by address; use SQL to manage it.
                </div>
              </template>
              <div v-if="!d.managed" class="muted" data-testid="not-managed">
                Not managed by the control plane
              </div>
            </th>
            <td data-label="Status"><StatusBadge :meta="DATABASE_STATUS[d.status]" /></td>
            <td data-label="Owner"><NullableValue :value="d.general.owner" safe /></td>
            <td data-label="Sharding">
              <template v-if="d.sharding.enabled"
                >On, <NullableValue :value="d.sharding.bucketCount" :format="(n) => `${n} buckets`"
              /></template>
              <template v-else>Off</template>
              <div v-if="d.rebalanceRequired" class="muted">Rebalance needed</div>
            </td>
            <td data-label="Replication">
              <NullableValue
                :value="d.replication.durability"
                :format="(v) => DURABILITY_LABEL[v]"
              />
              <div class="muted">{{ d.replication.replicaCount }} replica(s)</div>
              <div
                v-if="
                  d.health.underReplicatedBuckets === null || d.health.underReplicatedBuckets > 0
                "
                class="muted"
              >
                <NullableValue :value="d.health.underReplicatedBuckets" :format="formatNumber" />
                under-replicated
              </div>
            </td>
            <td data-label="Ledger">
              <NotAvailable v-if="d.ledger.mode === null" />
              <template v-else-if="d.ledger.mode === 'off'">Off</template>
              <template v-else>
                {{ LEDGER_MODE_LABEL[d.ledger.mode] }}
                <div>
                  <StatusBadge
                    v-if="d.ledgerSummary.verificationState"
                    :meta="LEDGER_STATE[d.ledgerSummary.verificationState]"
                  />
                  <NotAvailable v-else />
                  <span v-if="d.ledgerSummary.lastVerifiedBlockHeight !== null" class="muted">
                    block {{ formatNumber(d.ledgerSummary.lastVerifiedBlockHeight) }}
                  </span>
                </div>
              </template>
            </td>
            <td class="num" data-label="Size">
              <NullableValue :value="d.stats.sizeBytes" :format="formatBytes" />
            </td>
            <td class="num" data-label="Tables"><NullableValue :value="d.stats.tableCount" /></td>
            <td class="num" data-label="Txn/s">
              <NullableValue
                :value="d.stats.transactionsPerSecond"
                :format="(n) => formatNumber(n, 1)"
              />
            </td>
          </tr>
        </tbody>
      </table>
    </TableWrap>
  </QueryBoundary>

  <div style="margin-top: var(--s-5)"><TransfersPanel /></div>
  <div style="margin-top: var(--s-5)"><OrphanSnapshots /></div>

  <CreateDatabaseDialog v-if="creating" @close="creating = false" />
  <ImportDatabaseDialog v-if="importing" @close="importing = false" />
  <AdoptDatabaseDialog v-if="adopting !== null" :name="adopting" @close="adopting = null" />
</template>
