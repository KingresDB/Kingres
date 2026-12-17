<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The WAL directory of one server (design sections 17 and 18): where the WAL of each instance is, the device behind /var/lib/kingres/wal, the size the
// device needs, an unfinished move, and the wizard that starts the move. It reads file metadata only and works while Warm-up is off; starting a move
// needs the parts "Warm-up" and "WAL move". There is no way back into the data directory in this release, and the wizard says so.
import { computed, ref } from 'vue'
import { useQuery } from '@tanstack/vue-query'
import GateButton from '../GateButton.vue'
import ProblemNotice from '../ProblemNotice.vue'
import QueryBoundary from '../QueryBoundary.vue'
import SafeName from '../SafeName.vue'
import TableWrap from '../TableWrap.vue'
import TaskActionDialog from '../TaskActionDialog.vue'
import WarmupPartOff from './WarmupPartOff.vue'
import { endpoints } from '@/api/endpoints'
import { POLL, every } from '@/api/queries'
import { formatBytes } from '@/lib/format'
import { useWarmupParts, warmupKeys } from '@/composables/useWarmup'

const props = defineProps<{ serverId: string }>()
const { part, overview } = useWarmupParts()
const walMove = part('walMove')
const wal = useQuery({
  queryKey: computed(() => [...warmupKeys.all, 'wal', props.serverId]),
  queryFn: () => endpoints.getWalDirectory(props.serverId),
  refetchInterval: every(POLL.normal),
})

const MARKER: Record<string, string> = {
  ok: 'the marker is this instance’s',
  missing: 'the marker is missing',
  mismatch: 'the marker names another cluster, instance or token',
}
const moving = ref(false)
const downtime = ref(false)
const outage = ref(false)
const error = ref<unknown>(null)
const inRoot = computed(() => (wal.data.value?.instances ?? []).every((i) => i.linkTarget !== null))
const unfinished = computed(() => wal.data.value?.move ?? null)
const blocked = computed(() => {
  if (!walMove.value) return 'The parts Warm-up and "WAL move" must be on (Overview).'
  if (!wal.data.value?.mounted)
    return 'No device is mounted at /var/lib/kingres/wal. Mount it, then start the service again.'
  if (unfinished.value) return 'A move of this server has not finished.'
  if (inRoot.value && (wal.data.value?.instances.length ?? 0) > 0)
    return 'The WAL of every instance is already below the root.'
  return ''
})
function close(): void {
  moving.value = false
  downtime.value = false
  outage.value = false
}
</script>

<template>
  <section class="card stack" :data-testid="`wal-${serverId}`">
    <h3>WAL directory of <SafeName :value="serverId" kind="text" /></h3>
    <QueryBoundary :loading="wal.isPending.value" :error="wal.error.value" @retry="wal.refetch()">
      <template v-if="wal.data.value">
        <p v-if="wal.data.value.mounted" data-testid="wal-device">
          {{ wal.data.value.walRoot }} is on {{ wal.data.value.mountSource ?? 'a device' }} ({{
            wal.data.value.filesystemType ?? 'unknown type'
          }}), {{ formatBytes(wal.data.value.freeBytes ?? 0) }} free<span
            v-if="wal.data.value.neededBytes"
          >
            of the {{ formatBytes(wal.data.value.neededBytes) }} the instances of this server
            need</span
          >.
        </p>
        <p v-else class="muted" data-testid="wal-unmounted">
          Nothing is mounted at {{ wal.data.value.walRoot }}. The WAL of every instance of this
          server is in its data directory.
        </p>
        <p v-if="wal.data.value.deviceChanged" class="notice tone-warn" role="status">
          The device number differs from the one recorded. This can happen at a reboot; nothing is
          refused for it.
        </p>
        <TableWrap v-if="wal.data.value.instances.length">
          <table class="table">
            <caption class="sr-only">
              The WAL of the instances of
              <SafeName :value="serverId" kind="text" />
            </caption>
            <thead>
              <tr>
                <th scope="col">Instance</th>
                <th scope="col">Where</th>
                <th scope="col">Size</th>
                <th scope="col">Marker</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="i in wal.data.value.instances" :key="i.instanceId">
                <td>{{ i.instanceId }}</td>
                <td>{{ i.linkTarget ?? i.walPath }}</td>
                <td>{{ i.walBytes === null ? '-' : formatBytes(i.walBytes) }}</td>
                <td>{{ i.marker ? (MARKER[i.marker] ?? i.marker) : '-' }}</td>
              </tr>
            </tbody>
          </table>
        </TableWrap>
        <p v-if="unfinished" class="notice tone-warn" role="status" data-testid="wal-unfinished">
          A move of the WAL of this server is {{ unfinished.state }} (task {{ unfinished.taskId }},
          {{ unfinished.phase
          }}<span v-if="unfinished.pointOfNoReturnPassed">, past the point of no return</span>).
          Resume or cancel it from the task.
        </p>
        <ProblemNotice v-if="error" :error="error" />
        <WarmupPartOff
          v-if="overview.data.value && !walMove"
          part="walMove"
          data-testid="wal-part-off"
          text='A move of the WAL needs Warm-up and its part "Moving the WAL" on. Switching them on moves nothing.'
        />
        <p v-if="walMove && blocked" class="muted" data-testid="wal-blocked">{{ blocked }}</p>
        <GateButton
          op="moveWalDirectory"
          :disabled="blocked !== ''"
          :blocked-reason="blocked"
          data-testid="wal-move"
          @click="moving = true"
        >
          Move the WAL to {{ wal.data.value.walRoot }}...
        </GateButton>
      </template>
    </QueryBoundary>

    <TaskActionDialog
      v-if="moving"
      title="Move the WAL of this server"
      confirm-label="Move the WAL"
      danger
      wide
      cancelable
      cancelled-text="The move was cancelled. An instance that was stopped is brought to a safe state by its server."
      :confirm-disabled="!downtime"
      :start="
        () =>
          endpoints.moveWalDirectory(serverId, {
            directory: '/var/lib/kingres/wal',
            acknowledgeDowntime: downtime,
            acknowledgePrimaryOutage: outage,
          })
      "
      :invalidate="[warmupKeys.all as unknown as string[]]"
      @close="close"
    >
      <p>
        The instances of <SafeName :value="serverId" kind="text" /> are stopped
        <strong>one at a time</strong>, their WAL is copied to /var/lib/kingres/wal and they are
        started again. The standbys go first, then the server's own instance. For the time of each
        stop the group of that instance has no synchronous copy, and a failover of a group that has
        an instance on this server waits for the end of the move.
      </p>
      <ul>
        <li>
          The WAL of the instance that holds the system database is never moved in place: hand the
          role over first by a switchover of its group.
        </li>
        <li>
          The primary of a group that has a ready standby is moved after a switchover of its group.
        </li>
        <li>
          While a standby is stopped, its slot holds back the WAL of its primary. The move is
          refused (<code>wal_move_slot_risk</code>) when the primary writes so much that the slot
          could pass half of its limit, and it is rolled back before its point of no return when the
          slot passes three quarters. Move the WAL when the primary is quiet.
        </li>
        <li>
          <strong>There is no way back into the data directory in this release.</strong> The old
          directory is kept until the instance has started on the new one.
        </li>
        <li>
          Once an instance has been stopped the move ends, it is not abandoned: switching Warm-up
          off does not stop it, and an interrupted move is brought to a safe state by the server
          itself.
        </li>
      </ul>
      <label class="check">
        <input v-model="downtime" type="checkbox" data-testid="wal-ack-downtime" />
        I accept the downtime of each instance while its WAL is copied.
      </label>
      <label class="check">
        <input v-model="outage" type="checkbox" data-testid="wal-ack-outage" />
        If an instance is the primary of a group without a ready standby, I accept an outage of that
        group for the stop, the copy and the start.
      </label>
    </TaskActionDialog>
  </section>
</template>
