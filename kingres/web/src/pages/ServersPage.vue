<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import SafeName from '@/components/SafeName.vue'
import TableWrap from '@/components/TableWrap.vue'
import { RouterLink, useRoute } from 'vue-router'
import PageHeader from '@/components/PageHeader.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import GateButton from '@/components/GateButton.vue'
import MiniMeter from '@/components/MiniMeter.vue'
import RowMenu, { type RowMenuItem } from '@/components/RowMenu.vue'
import ServerActions from '@/components/ServerActions.vue'
import { draftKeys } from '@/lib/dialog-drafts'
import { useResumeDialog } from '@/composables/useResumeDialog'
import { useSessionStore } from '@/stores/session'
import DrainServerDialog from '@/components/DrainServerDialog.vue'
import ServerWeightDialog from '@/components/ServerWeightDialog.vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import { endpoints } from '@/api/endpoints'
import FailoverDialog from '@/components/FailoverDialog.vue'
import FailoverProgress from '@/components/FailoverProgress.vue'
import ServerGroupsPanel from '@/components/ServerGroupsPanel.vue'
import ServerPackagesCard from '@/components/ServerPackagesCard.vue'
import NullableValue from '@/components/NullableValue.vue'
import CertificateExpiry from '@/components/CertificateExpiry.vue'
import { useServers, useTopology, keys } from '@/api/queries'
import { SERVER_STATUS } from '@/lib/status'
import { instanceLabel } from '@/lib/cluster'
import { safeText } from '@/lib/safe-text'
import {
  formatAgo,
  formatBytes,
  formatDateTime,
  formatDuration,
  formatLag,
  percent,
} from '@/lib/format'
import type { Server } from '@/api/types'

const servers = useServers()
const route = useRoute()
// The restore button waits for a group that is away from its preferred primary (the same rule as the dialog and the Replication page).
const topology = useTopology()
const nothingToRestore = computed(
  () =>
    !!topology.data.value &&
    !topology.data.value.groups.some((g) => g.primary && !g.primary.isOnPreferredServer),
)
const rows = computed(() => servers.data.value?.items ?? [])

/** The dialog being shown: which action on which server. */
const dialog = ref<{
  kind: 'add' | 'restore' | 'failover' | 'remove' | 'drain' | 'weight'
  server?: Server
} | null>(null)

// The way back from a step the drain dialog sent the person to (lower the replica count, return a server to service)
// opens it again for the same server, with the choices that are kept (never the acknowledgements: lib/dialog-drafts.ts).
const sessionForResume = useSessionStore()
useResumeDialog(
  () =>
    sessionForResume.can('drainServer')
      ? rows.value
          .filter((s) => s.shouldHaveShards && draftKeys.value.includes(`drain-server:${s.id}`))
          .map((s) => `drain-server:${s.id}`)
      : null,
  (key) => {
    const server = rows.value.find((s) => `drain-server:${s.id}` === key)
    if (server) dialog.value = { kind: 'drain', server }
  },
)

// Return to service: a drained server takes buckets again at the next rebalance.
const client = useQueryClient()
const giveBack = useMutation({
  mutationFn: (id: string) => endpoints.updateServer(id, { shouldHaveShards: true }),
  onSettled: () => {
    void client.invalidateQueries({ queryKey: keys.servers })
    void client.invalidateQueries({ queryKey: ['server'] })
    void client.invalidateQueries({ queryKey: keys.cluster })
    void client.invalidateQueries({ queryKey: keys.topology })
    void client.invalidateQueries({ queryKey: keys.rebalance })
  },
})

// A link from a refusal (`/servers#server-groups`) lands on the server groups once they are drawn.
// It scrolls once for each arrival with that hash (when the list is first drawn), never again on a poll of the
// servers, which would pull the person back while they read the table.
let scrolledFor = ''
watch(
  [() => route.fullPath, () => servers.data.value !== undefined],
  async ([path, drawn]) => {
    if (route.hash !== '#server-groups' || !drawn || scrolledFor === path) return
    scrolledFor = path
    await nextTick()
    const el = document.getElementById('server-groups')
    el?.scrollIntoView?.({ block: 'start' })
    // the keyboard and the screen reader land there too, not only the eyes
    el?.focus({ preventScroll: true })
  },
  { immediate: true },
)

/** The dialog of the same server that the person was in, swapped for the step that has to come first. */
function swapTo(kind: 'drain' | 'failover'): void {
  if (dialog.value?.server) dialog.value = { kind, server: dialog.value.server }
}

/** Used of total as a percentage, or null when either number is not known. */
function ratio(used: number | null, total: number | null): number | null {
  return used === null || total === null || total <= 0 ? null : (used / total) * 100
}
function ofTotal(used: number | null, total: number | null): string | undefined {
  return used === null
    ? undefined
    : total === null
      ? formatBytes(used)
      : `${formatBytes(used)} of ${formatBytes(total)}`
}

/** The actions of one server. A dead server shows "Fail over" as a button of its own, so it is not repeated here. */
function menuItems(s: Server): RowMenuItem[] {
  const items: RowMenuItem[] = []
  if (s.status !== 'dead') items.push({ id: 'failover', label: 'Fail over', op: 'failoverServer' })
  if (s.shouldHaveShards) {
    items.push({ id: 'drain', label: 'Drain', op: 'drainServer', testid: 'drain-server' })
  } else {
    items.push({
      id: 'return',
      label: 'Return to service',
      op: 'updateServer',
      testid: 'return-to-service',
      blockedReason: giveBack.isPending.value ? 'Returning to service is under way.' : '',
    })
  }
  items.push({ id: 'weight', label: 'Weight', op: 'updateServer', testid: 'server-weight-edit' })
  items.push({ id: 'remove', label: 'Remove', op: 'removeServer', danger: true })
  return items
}
function choose(id: string, s: Server): void {
  if (id === 'return') giveBack.mutate(s.id)
  else if (id === 'failover' || id === 'drain' || id === 'weight' || id === 'remove')
    dialog.value = { kind: id, server: s }
}
</script>

<template>
  <PageHeader title="Servers" subtitle="Every server in the cluster, its instances and its load.">
    <template #actions>
      <GateButton
        op="restorePreferredPrimaries"
        :blocked-reason="nothingToRestore ? 'Every group is already on its preferred server.' : ''"
        @click="dialog = { kind: 'restore' }"
      >
        Restore preferred primaries
      </GateButton>
      <GateButton op="addServer" variant="primary" @click="dialog = { kind: 'add' }"
        >Add server</GateButton
      >
    </template>
  </PageHeader>

  <FailoverProgress />

  <ProblemNotice v-if="giveBack.error.value" :error="giveBack.error.value" />

  <QueryBoundary
    :loading="servers.isPending.value"
    :error="servers.error.value"
    :empty="rows.length === 0"
    empty-title="No servers"
    empty-icon="servers"
    @retry="servers.refetch()"
  >
    <TableWrap>
      <table class="table table-cards servers-table">
        <caption class="sr-only">
          Servers
        </caption>
        <thead>
          <tr>
            <th scope="col">Server</th>
            <th scope="col">Status</th>
            <th scope="col">Instances</th>
            <th scope="col" class="num">Buckets <span class="th-sub">primary / replica</span></th>
            <th scope="col" class="num">Size and lag</th>
            <th scope="col">Resources</th>
            <th scope="col">Version</th>
            <th scope="col">Certificate until</th>
            <th scope="col" class="actions-col"><span class="sr-only">Actions</span></th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="s in rows" :key="s.id" :data-testid="`server-row-${s.id}`">
            <th scope="row" data-label="Server">
              <RouterLink :to="{ name: 'server', params: { id: s.id } }"
                ><SafeName :value="s.address" kind="text" :max="80"
              /></RouterLink>
              <div class="muted host"><SafeName :value="s.hostname" kind="text" :max="80" /></div>
              <div class="chips">
                <span v-if="s.isManagerLeader" class="badge tone-info">Manager leader</span>
                <span v-if="s.serverGroup" class="badge tone-neutral" title="Server group"
                  ><SafeName :value="s.serverGroup" :max="60"
                /></span>
              </div>
            </th>
            <td data-label="Status">
              <StatusBadge :meta="SERVER_STATUS[s.status]" />
              <div v-if="s.status !== 'live'" class="muted" data-testid="last-heartbeat">
                <template v-if="s.lastHeartbeatAt"
                  >Last heartbeat
                  <time :datetime="s.lastHeartbeatAt" :title="formatDateTime(s.lastHeartbeatAt)">{{
                    formatAgo(s.lastHeartbeatAt)
                  }}</time></template
                >
                <template v-else>No heartbeat on record</template>
              </div>
              <div v-if="s.certificateRevokedAt" data-testid="revoked-badge">
                <span class="badge tone-danger"
                  ><span aria-hidden="true">&#10006;</span> Certificates revoked</span
                >
              </div>
            </td>
            <td data-label="Instances">
              <ul class="plain">
                <li v-for="i in s.instances" :key="i.id" class="nowrap">
                  {{ instanceLabel(i)
                  }}<span v-if="i.state !== 'running'" class="muted"> ({{ i.state }})</span>
                </li>
                <li v-if="s.instances.length === 0" class="muted">None</li>
              </ul>
            </td>
            <td class="num nowrap" data-label="Buckets">
              {{ s.buckets.primary }} / {{ s.buckets.replica }}
              <div class="muted">
                weight <span data-testid="server-weight">{{ s.weight ?? 1 }}</span>
              </div>
            </td>
            <td class="num nowrap" data-label="Size and lag">
              <NullableValue :value="s.sizeBytes" :format="formatBytes" />
              <div class="muted">
                lag
                <NullableValue :value="s.replicationLagMaxSeconds" :format="(v) => formatLag(v)" />
              </div>
            </td>
            <td class="resources" data-label="Resources">
              <MiniMeter
                label="CPU"
                :value="s.resources.cpuUsagePercent"
                :detail="
                  s.resources.cpuUsagePercent === null
                    ? undefined
                    : percent(s.resources.cpuUsagePercent)
                "
              />
              <MiniMeter
                label="Mem"
                :value="ratio(s.resources.memoryUsedBytes, s.resources.memoryTotalBytes)"
                :detail="ofTotal(s.resources.memoryUsedBytes, s.resources.memoryTotalBytes)"
              />
              <MiniMeter
                label="Disk"
                :value="ratio(s.resources.diskUsedBytes, s.resources.diskTotalBytes)"
                :detail="ofTotal(s.resources.diskUsedBytes, s.resources.diskTotalBytes)"
              />
            </td>
            <td class="nowrap" data-label="Version">
              <NullableValue :value="s.version" />
              <div class="muted">
                up <NullableValue :value="s.uptimeSeconds" :format="formatDuration" />
              </div>
            </td>
            <td data-label="Certificate until">
              <CertificateExpiry
                :expires-at="s.certificateExpiresAt"
                :server-id="s.certificateRevokedAt ? undefined : s.id"
                compact
              />
              <div v-if="s.certificateRevokedAt" class="muted">
                Revoked {{ formatDateTime(s.certificateRevokedAt) }}
              </div>
              <div v-if="!s.seenFingerprint" class="muted">No fingerprint on record</div>
              <div v-else-if="!s.fingerprintPinned" class="muted">Fingerprint not pinned</div>
            </td>
            <td class="actions-col" data-label="Actions">
              <div class="row actions">
                <GateButton
                  v-if="s.status === 'dead'"
                  op="failoverServer"
                  small
                  variant="primary"
                  @click="dialog = { kind: 'failover', server: s }"
                  >Fail over</GateButton
                >
                <RowMenu
                  :label="`Actions for server ${safeText(s.address, 60)}`"
                  :items="menuItems(s)"
                  @select="(id) => choose(id, s)"
                />
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </TableWrap>
    <p class="hint muted" data-testid="liveness-note">
      Servers send each other a heartbeat every second. A server that was silent for 5 seconds is
      suspect, for 10 seconds dead (the defaults), and it is live again as soon as it is heard.
      These two statuses are the view of the server that answered: another server can differ for a
      moment.
    </p>
  </QueryBoundary>

  <div id="server-groups" class="section-gap" tabindex="-1"><ServerGroupsPanel /></div>
  <div class="section-gap"><ServerPackagesCard /></div>

  <FailoverDialog
    v-if="dialog?.kind === 'failover' && dialog.server"
    :server="dialog.server"
    :invalidate="[keys.servers, keys.topology, keys.cluster, keys.tasks, ['server']]"
    @close="dialog = null"
  />
  <DrainServerDialog
    v-else-if="dialog?.kind === 'drain' && dialog.server"
    :server="dialog.server"
    @close="dialog = null"
  />
  <ServerWeightDialog
    v-else-if="dialog?.kind === 'weight' && dialog.server"
    :server="dialog.server"
    @close="dialog = null"
  />
  <ServerActions
    v-else-if="
      dialog && dialog.kind !== 'failover' && dialog.kind !== 'drain' && dialog.kind !== 'weight'
    "
    :kind="dialog.kind"
    :server="dialog.server"
    :invalidate="[
      keys.servers,
      keys.topology,
      keys.cluster,
      keys.rebalance,
      keys.tasks,
      ['server'],
    ]"
    @close="dialog = null"
    @drain="swapTo('drain')"
    @failover="swapTo('failover')"
  />
</template>

<style scoped>
.plain {
  list-style: none;
  margin: 0;
  padding: 0;
}
.section-gap {
  margin-top: var(--s-5);
}
.th-sub {
  display: block;
  font-weight: 400;
  font-size: var(--fs-xs);
}
.host {
  overflow-wrap: anywhere;
}
.chips {
  display: flex;
  flex-wrap: wrap;
  gap: var(--s-1);
  margin-top: var(--s-1);
}
/* A table cell stays a table cell (display: flex would make an anonymous cell around it and break the row rule); the stack is made with margins. */
.resources {
  min-width: 9.5rem;
}
.resources > * + * {
  margin-top: 3px;
}
.actions-col {
  width: 1%;
  white-space: nowrap;
}
.actions {
  flex-wrap: nowrap;
  justify-content: flex-end;
}
@media (max-width: 640px) {
  .resources {
    display: flex;
    flex-direction: column;
    gap: 3px;
    min-width: 0;
  }
}
</style>
