<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Mirrors (contract 0.56.0, phase 25): a permanent read-only copy of a database of another server, kept current from its log, until the
// cutover turns it into a migration. The page has three states of its own: Off (the switch is off: nothing runs, nothing is connected),
// Empty (no mirror yet) and Error (the setting cannot be read, the leader is lost, a server lacks the package, or the cluster is formed by
// the chart or the operator). `kingres_ops` reads, `kingres_admin` acts.
import { computed, ref } from 'vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { RouterLink } from 'vue-router'
import GateButton from '@/components/GateButton.vue'
import PageHeader from '@/components/PageHeader.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import RoleNote from '@/components/RoleNote.vue'
import SafeName from '@/components/SafeName.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import TableWrap from '@/components/TableWrap.vue'
import CdcServers from '@/components/cdc/CdcServers.vue'
import CdcSources from '@/components/cdc/CdcSources.vue'
import MirrorSetup from '@/components/cdc/MirrorSetup.vue'
import PrereqChecklist, { type ChecklistItem } from '@/components/PrereqChecklist.vue'
import { endpoints } from '@/api/endpoints'
import { ApiError, isInsecureTransport } from '@/api/problem'
import { every, keys, POLL, useClusterSettings } from '@/api/queries'
import { formatLag } from '@/lib/format'
import { consoleIsSecure } from '@/lib/transport'
import { SOURCE_KINDS } from '@/lib/cdc'
import { CDC_MIRROR_STATE } from '@/lib/status'

const client = useQueryClient()
const settings = useClusterSettings()
const off = computed(() => settings.data.value?.cdc?.enabled === false)
const mirrors = useQuery({
  queryKey: keys.cdcMirrors,
  queryFn: endpoints.listCdcMirrors,
  enabled: computed(() => settings.isSuccess.value && !off.value),
  // every() stops the polling after a refusal that no later call can change (no TLS, an unsupported server)
  refetchInterval: every(POLL.normal),
})
const sources = useQuery({
  queryKey: keys.cdcSources,
  queryFn: endpoints.listCdcSources,
  // After the list of mirrors: a refusal of the first call (no TLS) is then the only one, not three.
  enabled: computed(() => settings.isSuccess.value && !off.value && mirrors.isSuccess.value),
})
const needsTls = computed(() => isInsecureTransport(mirrors.error.value))
const disabledAnswer = computed(
  () => mirrors.error.value instanceof ApiError && mirrors.error.value.code === 'cdc_disabled',
)
const inContainer = computed(
  () =>
    mirrors.error.value instanceof ApiError &&
    mirrors.error.value.code === 'not_available_in_container',
)
const isOff = computed(() => off.value || disabledAnswer.value)
const failed = computed(() => !isOff.value && mirrors.isError.value)
const rows = computed(() => mirrors.data.value?.items ?? [])
const sourceName = (id: number): string =>
  sources.data.value?.items.find((s) => s.sourceId === id)?.name ?? `#${id}`

const setup = ref(false)

/** What a mirror needs, in order: the first step to do is the one to take now. The servers and the source are checked after the switch is on. */
const checklist = computed<ChecklistItem[]>(() => [
  {
    id: 'https',
    title: 'Open the console over HTTPS',
    detail:
      'A mirror moves data and the credentials of a source, and the server refuses that over plain HTTP.',
    done: consoleIsSecure(),
  },
  {
    id: 'turn-on',
    title: 'Turn on mirroring',
    detail:
      'A mirror needs the optional package kingres-cdc on every server that can lead, and an open key of the credential store there (the password of a source is kept sealed). The switch is refused, with the reason, when a server lacks one.',
    done: false,
  },
  {
    id: 'source',
    title: 'Set up a source',
    detail:
      'Prepare the source as the guide says, then add it here. The servers are listed once mirroring is on.',
    done: false,
  },
])

const turnOn = useMutation({
  mutationFn: () => endpoints.updateClusterSettings({ cdc: { enabled: true } }),
  onSettled: async () => {
    await client.invalidateQueries({ queryKey: keys.clusterSettings })
    await client.invalidateQueries({ queryKey: keys.cdcMirrors })
  },
})
</script>

<template>
  <PageHeader
    title="Mirrors"
    subtitle="Keep a read-only copy of another database up to date from its log, then cut over to it."
  >
    <template #actions>
      <GateButton
        v-if="!isOff && !failed && settings.isSuccess.value"
        op="createCdcMirror"
        variant="primary"
        data-testid="mirrors-setup"
        @click="setup = true"
      >
        Set up a mirror
      </GateButton>
    </template>
  </PageHeader>

  <!-- the setting cannot be read -->
  <section
    v-if="settings.isError.value"
    class="card stack"
    role="alert"
    data-testid="mirrors-error"
  >
    <h2>Mirrors cannot be shown</h2>
    <p>The setting cannot be read; nothing was started.</p>
    <ProblemNotice :error="settings.error.value" @retry="settings.refetch()" />
  </section>

  <!-- off -->
  <section v-else-if="isOff" class="card stack" aria-labelledby="mo-h" data-testid="mirrors-off">
    <h2 id="mo-h">Mirroring is off</h2>
    <p>
      A mirror keeps a read-only copy of a database of another server (PostgreSQL, MySQL, MariaDB,
      SQL Server, Oracle or DB2) in a database of this cluster, current from the log of the source.
      When you are ready, a cutover turns the copy into an ordinary database, and the mirror ends.
    </p>
    <p>
      Turning it on installs and starts nothing: it is only the switch. No job runs, nothing
      connects to any source.
    </p>
    <PrereqChecklist :items="checklist" label="What a mirror needs">
      <template #turn-on>
        <ProblemNotice v-if="turnOn.error.value" :error="turnOn.error.value" />
        <RoleNote op="updateClusterSettings" what="Turning on mirroring" />
        <div class="row">
          <GateButton
            op="updateClusterSettings"
            variant="primary"
            :disabled="turnOn.isPending.value"
            data-testid="mirrors-turn-on"
            @click="turnOn.mutate()"
          >
            Turn on mirroring
          </GateButton>
        </div>
      </template>
    </PrereqChecklist>
  </section>

  <!-- error -->
  <section v-else-if="failed" class="card stack" role="alert" data-testid="mirrors-error">
    <h2>Mirrors cannot be shown</h2>
    <p v-if="inContainer" data-testid="mirrors-in-container">
      Not available on a cluster formed by the chart or the operator. A mirror needs a runner that
      the container image of this cluster does not offer, so there is no button for it here.
    </p>
    <div v-else-if="needsTls" class="stack" data-testid="mirrors-needs-tls">
      <p>
        Mirrors need a connection over TLS: a mirror moves data and the credentials of a source, and
        the server refuses that over plain HTTP. Open the console through an address that ends TLS
        at the server (https://...), then reload this page. Nothing was started.
      </p>
      <p class="muted">The same holds for live transfer and for exporting and importing data.</p>
    </div>
    <ProblemNotice v-else :error="mirrors.error.value" @retry="mirrors.refetch()" />
    <CdcServers v-if="!inContainer && !needsTls" />
  </section>

  <div v-else class="stack-lg">
    <MirrorSetup v-if="setup" @close="setup = false" />
    <RoleNote
      v-if="settings.isSuccess.value"
      op="createCdcMirror"
      what="Setting up or changing a mirror, a source or a setting"
    />

    <section class="card stack" aria-labelledby="ml-h" data-testid="mirrors-list">
      <h2 id="ml-h">Mirrors</h2>
      <QueryBoundary
        :loading="mirrors.isPending.value"
        :error="null"
        :empty="rows.length === 0"
        empty-title="No mirror yet"
        empty-hint="A mirror keeps a read-only copy of a database that another server keeps writing. Set one up with the button above."
      >
        <template #empty-action>
          <div class="stack" data-testid="mirrors-empty">
            <div class="row">
              <GateButton
                op="createCdcMirror"
                variant="primary"
                data-testid="mirrors-setup-empty"
                @click="setup = true"
              >
                Set up the first mirror
              </GateButton>
            </div>
            <p class="muted">The kinds of source, and the versions that are supported:</p>
            <ul data-testid="mirrors-kinds">
              <li v-for="k in SOURCE_KINDS" :key="k.kind">{{ k.label }}: {{ k.versions }}</li>
            </ul>
          </div>
        </template>
        <TableWrap>
          <table class="table">
            <caption class="sr-only">
              Mirrors
            </caption>
            <thead>
              <tr>
                <th scope="col">Name</th>
                <th scope="col">Source</th>
                <th scope="col">Target database</th>
                <th scope="col">State</th>
                <th scope="col">Lag</th>
                <th scope="col" class="num">Tables</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="m in rows" :key="m.mirrorId" :data-testid="`mirror-row-${m.mirrorId}`">
                <th scope="row">
                  <RouterLink :to="{ name: 'mirror', params: { id: m.mirrorId } }">
                    <SafeName :value="m.name" :max="60" />
                  </RouterLink>
                </th>
                <td><SafeName :value="sourceName(m.sourceId)" :max="60" /></td>
                <td><SafeName :value="m.databaseName" :max="60" /></td>
                <td>
                  <StatusBadge :meta="CDC_MIRROR_STATE[m.state]" />
                  <span v-if="m.stateDetail === 'table_blocked'" class="muted">
                    paused because a table is blocked
                  </span>
                </td>
                <td>{{ formatLag(m.lagSeconds) }}</td>
                <td class="num">{{ m.tables.total }}</td>
              </tr>
            </tbody>
          </table>
        </TableWrap>
      </QueryBoundary>
    </section>

    <!-- Only after the list of mirrors has answered: a refusal of it (no TLS) is then the only failing call. -->
    <CdcSources v-if="mirrors.data.value !== undefined" />
    <CdcServers v-if="mirrors.data.value !== undefined" />
  </div>
</template>
