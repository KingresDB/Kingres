<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
import PrereqLink from '@/components/PrereqLink.vue'
import { computed, ref, watch } from 'vue'
import TableWrap from '@/components/TableWrap.vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import TabBar from '@/components/TabBar.vue'
import { keepReturn } from '@/lib/return-to'
import DatabaseExtensionsTab from '@/components/extensions/DatabaseExtensionsTab.vue'
import CloneTab from '@/components/clone/CloneTab.vue'
import SnapshotsTab from '@/components/clone/SnapshotsTab.vue'
import { useFeatureLocks } from '@/composables/useFeatureLocks'
import PageHeader from '@/components/PageHeader.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import GateButton from '@/components/GateButton.vue'
import NullableValue from '@/components/NullableValue.vue'
import NotAvailable from '@/components/NotAvailable.vue'
import SafeName from '@/components/SafeName.vue'
import RemedyLink from '@/components/RemedyLink.vue'
import { adoptRemedy, extensionsRemedy, workbenchRemedy } from '@/lib/remedies/data'
import type { Remedy } from '@/lib/remedies'
import { safeText } from '@/lib/safe-text'
import TaskActionDialog from '@/components/TaskActionDialog.vue'
import EditDatabaseDialog from '@/components/EditDatabaseDialog.vue'
import DistributeTableDialog from '@/components/DistributeTableDialog.vue'
import AssessMigrationDialog from '@/components/AssessMigrationDialog.vue'
import SchemasSection from '@/components/SchemasSection.vue'
import EnableLedgerDialog from '@/components/EnableLedgerDialog.vue'
import ApproximateAggregatesCard from '@/components/ApproximateAggregatesCard.vue'
import StorageBadge from '@/components/tables/StorageBadge.vue'
import TableSetupGuide from '@/components/TableSetupGuide.vue'
import SetStorageDialog from '@/components/tables/SetStorageDialog.vue'
import PartitionPolicyDialog from '@/components/tables/PartitionPolicyDialog.vue'
import { matchesStorage, storageKind, type StorageFilter } from '@/lib/analytics'
import TransfersPanel from '@/components/transfers/TransfersPanel.vue'
import DatabaseTransferActions from '@/components/transfers/DatabaseTransferActions.vue'
import TableTransferActions from '@/components/transfers/TableTransferActions.vue'
import { useResumeDialog } from '@/composables/useResumeDialog'
import { endpoints } from '@/api/endpoints'
import { keys, useDatabase, useTables } from '@/api/queries'
import { DATABASE_STATUS, DURABILITY_LABEL, LEDGER_MODE_LABEL, LEDGER_STATE } from '@/lib/status'
import { formatBytes, formatDateTime, formatNumber } from '@/lib/format'
import TableOperationBadge from '@/components/tables/TableOperationBadge.vue'
import { operationReason } from '@/lib/tables'
import type { Table, TableClass } from '@/api/types'

const props = defineProps<{ name: string }>()
const router = useRouter()
const route = useRoute()
const featureLocks = useFeatureLocks(() => props.name)
const TABS = [
  { id: 'overview', label: 'Overview' },
  { id: 'extensions', label: 'Extensions' },
  { id: 'clone', label: 'Clone' },
  { id: 'snapshots', label: 'Snapshots' },
]
const tab = computed({
  get: () =>
    route.query.tab === 'extensions' ||
    route.query.tab === 'clone' ||
    route.query.tab === 'snapshots'
      ? route.query.tab
      : 'overview',
  set: (id: string) => {
    void router.replace({ query: keepReturn(route.query, id === 'overview' ? {} : { tab: id }) })
  },
})
const database = useDatabase(() => props.name)
const tables = useTables(() => props.name)
const db = computed(() => database.data.value)
const tableRows = computed(() => tables.data.value?.items ?? [])
/** The Storage filter of the list (contract 0.18.0): a partitioned table matches columnar when any partition is. */
const storageFilter = ref<StorageFilter>('all')
const shownRows = computed(() =>
  tableRows.value.filter((t) => matchesStorage(t, storageFilter.value)),
)

const dialog = ref<'edit' | 'drop' | null>(null)
// The way back from a step the edit dialog sent the person to opens it again, with what they had changed.
useResumeDialog(
  () => (db.value ? `edit-database:${db.value.name}` : null),
  () => (dialog.value = 'edit'),
)
const distributing = ref<Table | null>(null)
const assessing = ref(false)
const ledgerFor = ref<Table | null>(null)
const converting = ref<Table | null>(null)
const policyFor = ref<Table | null>(null)
// The page is reused when the address changes to another database. A dialog opened for the
// previous one must not stay open and act on the new one.
watch(
  () => props.name,
  () => {
    dialog.value = null
    distributing.value = null
    ledgerFor.value = null
    converting.value = null
    policyFor.value = null
    storageFilter.value = 'all'
  },
)

const CLASS_LABEL: Record<TableClass, string> = {
  plain: 'Plain',
  distributed: 'Distributed',
  reference: 'Reference',
  ledger: 'Ledger',
}
const distributedTables = computed(() =>
  tableRows.value.filter((t) => t.classes.includes('distributed')),
)
/** Databases made outside the control plane have no creation record (null). */
const createdText = computed(() => {
  const d = db.value
  if (!d) return undefined
  if (d.createdBy === null && d.createdAt === null) return 'Creation record not available.'
  const by = d.createdBy === null ? 'an unknown user' : safeText(d.createdBy, 60)
  return d.createdAt === null
    ? `Created by ${by}.`
    : `Created by ${by} on ${formatDateTime(d.createdAt)}`
})
const shardingOn = computed(() => db.value?.sharding.enabled === true)
/** The ledger of the database is off: a table cannot get a ledger until the database has one (the server answers 409 conflict). */
const ledgerOff = computed(() => db.value?.ledger.mode === 'off')
const NOT_MANAGED = 'This database is not managed by the control plane: adopt it first.'
/** Why the settings dialog (where sharding and the ledger are turned on) cannot be opened for this database; empty when it can. */
const editBlocked = computed(() => (db.value?.managed === false ? NOT_MANAGED : ''))
/** The extensions that lock an action of this page (contract 0.35.0), each named once. */
const lockedBy = computed(() => [...new Set(featureLocks.locks.value.map((l) => l.extension))])
/** After a closure, the way to reopen the database is the Clone tab. */
const reopenRemedy = computed<Remedy>(() => ({
  label: 'Reopen it on the Clone tab',
  to: { name: 'database', params: { name: props.name }, query: { tab: 'clone' } },
  op: 'reopenDatabase',
}))
/** Why a table cannot be converted from this list (the dialog says the rest); empty when it can. */
function storageBlocked(t: Table): string {
  if (t.operation) return operationReason(t.operation)
  if (t.classes.includes('distributed') || t.classes.includes('reference'))
    return 'Converting a distributed table is not available in this version.'
  if (t.partitioning) return 'Convert one partition at a time, on the page of the table.'
  return ''
}
</script>

<template>
  <PageHeader :title="`Database ${name}`" :subtitle="createdText" :copy-value="name">
    <template #actions>
      <DatabaseTransferActions v-if="db" :database-name="name" />
      <RouterLink
        v-if="db"
        class="btn"
        data-testid="atomic-visibility-link"
        :to="{ name: 'atomicVisibility', params: { name } }"
        >Atomic visibility</RouterLink
      >
      <GateButton
        op="updateDatabase"
        :disabled="!db"
        :blocked-reason="editBlocked"
        @click="dialog = 'edit'"
        >Edit settings</GateButton
      >
      <GateButton op="dropDatabase" variant="danger" :disabled="!db" @click="dialog = 'drop'"
        >Drop database</GateButton
      >
    </template>
  </PageHeader>
  <p><RouterLink :to="{ name: 'databases' }">&larr; All databases</RouterLink></p>
  <div v-if="db && !db.managed" class="notice tone-info stack" data-testid="db-not-managed">
    <span>
      This database is not managed by the control plane, so its settings, the approximate aggregates
      and the table ledger cannot be changed here.
    </span>
    <RemedyLink :remedy="adoptRemedy" />
  </div>

  <QueryBoundary
    :loading="database.isPending.value"
    :error="database.error.value"
    @retry="database.refetch()"
  >
    <div v-if="db" class="stack-lg">
      <TabBar v-model="tab" :tabs="TABS" label="Database" class="db-tabs" />
      <div v-if="tab === 'clone'" id="panel-clone" role="tabpanel" aria-labelledby="tab-clone">
        <CloneTab :name="name" />
      </div>
      <div
        v-else-if="tab === 'snapshots'"
        id="panel-snapshots"
        role="tabpanel"
        aria-labelledby="tab-snapshots"
      >
        <SnapshotsTab :name="name" />
      </div>
      <div
        v-else-if="tab === 'extensions'"
        id="panel-extensions"
        role="tabpanel"
        aria-labelledby="tab-extensions"
      >
        <DatabaseExtensionsTab
          :name="name"
          :sharding-on="shardingOn"
          @edit-database="dialog = 'edit'"
        />
      </div>
      <div
        v-else
        id="panel-overview"
        role="tabpanel"
        aria-labelledby="tab-overview"
        class="stack-lg"
      >
        <p v-if="db.closure" class="notice tone-warn" role="status" data-testid="closure-banner">
          Closed for a {{ db.closure.reason }} (task {{ db.closure.taskId }}) since
          {{ formatDateTime(db.closure.closedAt) }}, until
          {{ formatDateTime(db.closure.deadlineAt) }} at most. Every ordinary role is refused until
          the task ends. <RouterLink :to="{ name: 'tasks' }">See the task</RouterLink>.
        </p>
        <RemedyLink
          v-if="db.closure"
          :remedy="reopenRemedy"
          reason="If the task has ended and the database stayed closed:"
        />
        <TableSetupGuide
          v-if="shardingOn && tables.data.value"
          :database-name="name"
          :tables="tableRows"
          @distribute="(t) => (distributing = t)"
        />

        <section class="grid-2" aria-label="Settings">
          <div class="card stack">
            <h2>General</h2>
            <dl class="kv">
              <dt>Status</dt>
              <dd><StatusBadge :meta="DATABASE_STATUS[db.status]" /></dd>
              <dt>Owner</dt>
              <dd><NullableValue :value="db.general.owner" safe /></dd>
              <dt>Encoding</dt>
              <dd>
                <NullableValue :value="db.general.encoding" /> <span class="muted">(fixed)</span>
              </dd>
              <dt>Collation</dt>
              <dd class="mono">
                <NullableValue :value="db.general.lcCollate" /> <span class="muted">(fixed)</span>
              </dd>
              <dt>Connection limit</dt>
              <dd>
                <NullableValue
                  :value="db.general.connectionLimit"
                  :format="(n) => (n < 0 ? 'Unlimited' : String(n))"
                />
              </dd>
              <dt>Size</dt>
              <dd><NullableValue :value="db.stats.sizeBytes" :format="formatBytes" /></dd>
            </dl>
          </div>
          <div class="card stack">
            <h2>Sharding and replication</h2>
            <dl class="kv">
              <dt>Sharding</dt>
              <dd>
                <template v-if="shardingOn"
                  >On <span class="muted">(cannot be turned off)</span></template
                >
                <template v-else>Off <span class="muted">(can be turned on)</span></template>
              </dd>
              <dt>Bucket count</dt>
              <dd>
                <NullableValue :value="db.sharding.bucketCount" />
                <span v-if="typeof db.sharding.bucketCount === 'number'" class="muted"
                  >(fixed)</span
                >
              </dd>
              <dt>Durability</dt>
              <dd>
                <NullableValue
                  :value="db.replication.durability"
                  :format="(v) => DURABILITY_LABEL[v]"
                />
              </dd>
              <dt>Replica count</dt>
              <dd>
                {{ db.replication.replicaCount }}
                <PrereqLink
                  :to="{ name: 'settings', hash: '#settings-replication' }"
                  op="updateClusterSettings"
                  >cluster setting</PrereqLink
                >
              </dd>
              <dt>Health</dt>
              <dd>
                <NullableValue :value="db.health.underReplicatedBuckets" :format="formatNumber" />
                under-replicated,
                <NullableValue :value="db.health.unavailableBuckets" :format="formatNumber" />
                unavailable buckets
              </dd>
            </dl>
            <RouterLink v-if="shardingOn" :to="{ name: 'shards', query: { db: db.name } }"
              >Show bucket map</RouterLink
            >
            <div v-else class="stack" data-testid="sharding-off">
              <span class="muted">Sharding is off, so tables cannot be distributed.</span>
              <div>
                <GateButton
                  op="updateDatabase"
                  small
                  data-testid="turn-on-sharding"
                  :blocked-reason="editBlocked"
                  @click="dialog = 'edit'"
                  >Turn on sharding</GateButton
                >
              </div>
            </div>
          </div>
          <div class="card stack">
            <h2>Ledger</h2>
            <dl class="kv">
              <dt>Mode</dt>
              <dd>
                <NullableValue :value="db.ledger.mode" :format="(v) => LEDGER_MODE_LABEL[v]" />
              </dd>
              <dt>Digest interval</dt>
              <dd>
                <NullableValue :value="db.ledger.digestIntervalSeconds" :format="(n) => `${n} s`" />
              </dd>
              <dt>Verification</dt>
              <dd>
                <StatusBadge
                  v-if="db.ledgerSummary.verificationState"
                  :meta="LEDGER_STATE[db.ledgerSummary.verificationState]"
                />
                <NotAvailable v-else />
              </dd>
            </dl>
            <RouterLink
              v-if="db.ledger.mode !== 'off'"
              :to="{ name: 'ledger', query: { db: db.name } }"
              >Open ledger</RouterLink
            >
            <div v-else-if="ledgerOff" class="stack" data-testid="ledger-off">
              <span class="muted"
                >The ledger is off. Turn it on to keep a tamper-evident history of the tables.</span
              >
              <div>
                <GateButton
                  op="updateDatabase"
                  small
                  data-testid="turn-on-ledger"
                  :blocked-reason="editBlocked"
                  @click="dialog = 'edit'"
                  >Turn on the ledger</GateButton
                >
              </div>
            </div>
          </div>
          <!-- The setting exists only for a database the control plane manages (the server answers 404 for another one). -->
          <ApproximateAggregatesCard v-if="db.managed" :database-name="name" />
        </section>

        <SchemasSection :database-name="name" :mode="db.sharding.mode" />

        <section aria-labelledby="tables-h" class="stack">
          <div class="row-between">
            <h2 id="tables-h">Tables</h2>
            <GateButton
              v-if="db.sharding.enabled"
              op="assessDistribution"
              small
              data-testid="assess-open"
              @click="assessing = true"
              >Assess a migration</GateButton
            >
            <div v-if="tableRows.length > 0" class="field">
              <label for="storage-filter">Storage</label>
              <select id="storage-filter" v-model="storageFilter" data-testid="storage-filter">
                <option value="all">All formats</option>
                <option value="heap">Row</option>
                <option value="columnar">Columnar</option>
              </select>
            </div>
          </div>
          <QueryBoundary
            :loading="tables.isPending.value"
            :error="tables.error.value"
            :empty="shownRows.length === 0"
            :empty-title="tableRows.length === 0 ? 'No tables' : 'No table in this format'"
            :empty-hint="
              tableRows.length === 0
                ? 'Create tables with SQL in the query workbench.'
                : 'Choose another format.'
            "
            @retry="tables.refetch()"
          >
            <template #empty-action>
              <RemedyLink v-if="tableRows.length === 0" :remedy="workbenchRemedy(name)" />
            </template>
            <RemedyLink
              v-if="lockedBy.length > 0"
              :remedy="extensionsRemedy(name)"
              :reason="`Some actions below are locked by ${lockedBy.join(', ')}.`"
            />
            <TableWrap>
              <table class="table">
                <caption class="sr-only">
                  Tables of the database
                </caption>
                <thead>
                  <tr>
                    <th scope="col">Table</th>
                    <th scope="col">Class</th>
                    <th scope="col">Storage</th>
                    <th scope="col">Distribution column</th>
                    <th scope="col" class="num">Rows (estimate)</th>
                    <th scope="col" class="num">Size</th>
                    <th scope="col">Actions</th>
                  </tr>
                </thead>
                <tbody>
                  <tr v-for="t in shownRows" :key="JSON.stringify([t.schema, t.name])">
                    <th scope="row" class="mono">
                      <RouterLink
                        :to="{ name: 'table', params: { name, schema: t.schema, table: t.name } }"
                      >
                        <SafeName :value="`${t.schema}.${t.name}`" :max="120" />
                      </RouterLink>
                      <TableOperationBadge v-if="t.operation" :operation="t.operation" />
                    </th>
                    <td>
                      <span class="row" style="gap: var(--s-1)">
                        <span v-for="c in t.classes" :key="c" class="badge tone-neutral">{{
                          CLASS_LABEL[c]
                        }}</span>
                      </span>
                    </td>
                    <td><StorageBadge :table="t" /></td>
                    <td>
                      <template v-if="t.distribution?.column">
                        <code><SafeName :value="t.distribution.column" :max="60" /></code>
                        <span class="muted"> (colocation {{ t.distribution.colocationId }})</span>
                      </template>
                      <template v-else-if="t.distribution">Replicated to every group</template>
                      <template v-else>-</template>
                    </td>
                    <td class="num">
                      <NullableValue :value="t.estimatedRows" :format="formatNumber" />
                    </td>
                    <td class="num">
                      <NullableValue :value="t.sizeBytes" :format="formatBytes" />
                    </td>
                    <td>
                      <div class="row">
                        <GateButton
                          v-if="t.classes.includes('plain')"
                          op="distributeTable"
                          small
                          :blocked-reason="
                            operationReason(t.operation) ||
                            (shardingOn
                              ? featureLocks.reason('distributeTable')
                              : 'Turn on sharding for this database first.')
                          "
                          :data-testid="`distribute-${t.name}`"
                          @click="distributing = t"
                        >
                          Distribute table
                        </GateButton>
                        <GateButton
                          v-if="!t.classes.includes('ledger')"
                          op="enableTableLedger"
                          small
                          :blocked-reason="
                            operationReason(t.operation) ||
                            (ledgerOff
                              ? 'Turn on the ledger for this database first.'
                              : featureLocks.reason('enableTableLedger'))
                          "
                          :data-testid="`ledger-${t.name}`"
                          @click="ledgerFor = t"
                        >
                          Enable ledger
                        </GateButton>
                        <GateButton
                          op="setTableStorage"
                          small
                          :data-testid="`convert-${t.name}`"
                          :blocked-reason="
                            storageBlocked(t) ||
                            (storageKind(t) === 'columnar'
                              ? featureLocks.unknownReason('setTableStorage')
                              : featureLocks.reason('setTableStorage'))
                          "
                          @click="converting = t"
                        >
                          Convert storage...
                        </GateButton>
                        <GateButton
                          op="putPartitionPolicy"
                          small
                          :data-testid="`policy-${t.name}`"
                          :blocked-reason="
                            operationReason(t.operation) ||
                            featureLocks.reason('putPartitionPolicy')
                          "
                          @click="policyFor = t"
                        >
                          Time partitioning...
                        </GateButton>
                        <TableTransferActions :database-name="name" :table="t" />
                      </div>
                    </td>
                  </tr>
                </tbody>
              </table>
            </TableWrap>
            <p v-if="tables.data.value?.moreNotShown" class="notice tone-warn" role="status">
              <span aria-hidden="true">&#9650;</span>
              <span>More tables exist than are shown here.</span>
            </p>
            <p v-if="!shardingOn || ledgerOff" class="muted" data-testid="tables-prereq">
              <template v-if="!shardingOn"
                >Sharding is off, so tables cannot be distributed.
              </template>
              <template v-if="ledgerOff"
                >The ledger is off, so a table cannot get a ledger.
              </template>
              <GateButton
                op="updateDatabase"
                small
                data-testid="tables-open-settings"
                :blocked-reason="editBlocked"
                @click="dialog = 'edit'"
                >Open the settings of the database</GateButton
              >
            </p>
          </QueryBoundary>
        </section>
        <TransfersPanel :database="db.name" />
      </div>
    </div>
  </QueryBoundary>

  <EditDatabaseDialog v-if="dialog === 'edit' && db" :database="db" @close="dialog = null" />
  <TaskActionDialog
    v-if="dialog === 'drop' && db"
    :title="`Drop database ${db.name}`"
    confirm-label="Drop database"
    danger
    :type-to-confirm="db.name"
    :start="() => endpoints.dropDatabase(db!.name)"
    :invalidate="[keys.databases]"
    @close="dialog = null"
    @done="router.push({ name: 'databases' })"
  >
    <p class="notice tone-danger" role="alert">
      <span aria-hidden="true">&#10006;</span>
      <span>
        All tables and data of <strong><SafeName :value="db.name" :max="80" /></strong>
        <template v-if="db.stats.sizeBytes !== null"
          >{{ ' ' }}({{ formatBytes(db.stats.sizeBytes) }})</template
        >
        are deleted on every server, including the replicas. This cannot be undone.
      </span>
    </p>
    <p v-if="db.ledger.mode !== 'off'" class="notice tone-danger" data-testid="drop-ledger-note">
      <span aria-hidden="true">&#10006;</span>
      <span>
        This database has a ledger. Its hash chains, blocks and digests are deleted with it, so
        nobody can verify its history afterwards, not even with a digest or a proof that you saved.
        A ledger does not protect a database from being dropped; only the audit log keeps a record
        that it happened. Download the digests you need first (Ledger page).
      </span>
    </p>
  </TaskActionDialog>
  <EnableLedgerDialog
    v-if="ledgerFor"
    :database-name="name"
    :table="ledgerFor"
    @close="ledgerFor = null"
  />
  <SetStorageDialog
    v-if="converting"
    :database-name="name"
    :table="converting"
    @close="converting = null"
  />
  <PartitionPolicyDialog
    v-if="policyFor"
    :database-name="name"
    :table="policyFor"
    @close="policyFor = null"
  />
  <AssessMigrationDialog
    v-if="assessing"
    :database-name="name"
    :tables="tableRows"
    @close="assessing = false"
  />
  <DistributeTableDialog
    v-if="distributing"
    :database-name="name"
    :table="distributing"
    :candidates="distributedTables"
    @close="distributing = null"
  />
</template>

<style scoped>
/* Room between the link above and the tabs: two targets close together fail the target-size rule. */
.db-tabs {
  margin-top: var(--s-4);
}
.kv {
  display: grid;
  grid-template-columns: fit-content(45%) minmax(0, 1fr);
  gap: var(--s-1) var(--s-4);
  margin: 0;
}
.kv dt {
  color: var(--c-text-muted);
}
.kv dd {
  margin: 0;
}
</style>
