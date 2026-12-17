<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The restore points and the schedules (contract 0.49.0). A restore point is a named moment at which every primary of the cluster has a point to recover to, with no
// distributed transaction half way through its commit; it holds back distributed commits for a short time (a few seconds at the most). The cluster has no schedule of
// restore points of its own: a point is taken around every backup run, and a schedule of kind restore point is added here when finer targets are wanted.
import { ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import SafeName from '@/components/SafeName.vue'
import TableWrap from '@/components/TableWrap.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import GateButton from '@/components/GateButton.vue'
import ConfirmDialog from '@/components/ConfirmDialog.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import TaskActionDialog from '@/components/TaskActionDialog.vue'
import ScheduleDialog from './ScheduleDialog.vue'
import { useResumeDialog } from '@/composables/useResumeDialog'
import { endpoints } from '@/api/endpoints'
import { keys, useBackupSchedules, useRestorePoints } from '@/api/queries'
import type { components } from '@/api/schema'
import { formatDateTime } from '@/lib/format'

type Schedule = components['schemas']['BackupSchedule']
const points = useRestorePoints()
const schedules = useBackupSchedules()
const client = useQueryClient()
const taking = ref(false)
const editing = ref<Schedule | 'new' | null>(null)
// The way back from a step the dialog sent the person to opens it again, with what they had typed.
useResumeDialog(
  () => ['schedule:new', ...schedules.items.value.map((s) => `schedule:${s.id}`)],
  (key) => {
    editing.value = schedules.items.value.find((s) => `schedule:${s.id}` === key) ?? 'new'
  },
)
const removing = ref<Schedule | null>(null)
const remove = useMutation({
  mutationFn: (s: Schedule) => endpoints.deleteBackupSchedule(s.id),
  onSuccess: async () => {
    removing.value = null
    await client.invalidateQueries({ queryKey: keys.backup })
  },
})
</script>

<template>
  <div class="stack-lg" data-testid="backup-schedules">
    <section class="stack" aria-labelledby="bk-sched">
      <div class="row">
        <h2 id="bk-sched">Schedules</h2>
        <GateButton
          op="createBackupSchedule"
          variant="primary"
          data-testid="add-schedule"
          @click="editing = 'new'"
          >Add a schedule</GateButton
        >
      </div>
      <QueryBoundary
        :loading="schedules.query.isPending.value"
        :error="schedules.query.error.value"
        :empty="schedules.items.value.length === 0"
        empty-title="No schedule"
        empty-hint="A backup, an expiry or a restore point can run by a schedule. There is none until one is added."
        @retry="schedules.query.refetch()"
      >
        <TableWrap>
          <table class="table">
            <caption class="sr-only">
              Schedules of backups
            </caption>
            <thead>
              <tr>
                <th scope="col">Name</th>
                <th scope="col">Starts</th>
                <th scope="col">When</th>
                <th scope="col">Next</th>
                <th scope="col">Last</th>
                <th scope="col">Actions</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="s in schedules.items.value" :key="s.id" :data-testid="`schedule-${s.id}`">
                <td>
                  <SafeName :value="s.name" :max="60" />
                  <span v-if="!s.enabled" class="badge tone-neutral">off</span>
                </td>
                <td>{{ s.kind }}</td>
                <td>
                  <code>{{ s.cron }}</code> <span class="muted">{{ s.timezone }}</span>
                </td>
                <td>
                  <template v-if="s.nextRunAt">{{ formatDateTime(s.nextRunAt) }}</template><template
                    v-else
                    >-</template
                  >
                </td>
                <td>
                  <template v-if="s.lastRunAt">{{ formatDateTime(s.lastRunAt) }}</template>
                  <template v-else>never</template>
                  <div v-if="s.lastSkip" class="muted" data-testid="schedule-skip">
                    <SafeName :value="s.lastSkip" kind="text" :max="200" />
                  </div>
                </td>
                <td class="row">
                  <GateButton op="updateBackupSchedule" small @click="editing = s"
                    >Change</GateButton
                  >
                  <GateButton op="deleteBackupSchedule" small variant="danger" @click="removing = s"
                    >Remove</GateButton
                  >
                </td>
              </tr>
            </tbody>
          </table>
        </TableWrap>
        <button
          v-if="schedules.query.hasNextPage.value"
          type="button"
          class="btn"
          @click="schedules.query.fetchNextPage()"
        >
          Load more
        </button>
      </QueryBoundary>
    </section>

    <section class="stack" aria-labelledby="bk-points">
      <div class="row">
        <h2 id="bk-points">Restore points</h2>
        <GateButton op="createRestorePoint" data-testid="take-point" @click="taking = true"
          >Take a restore point</GateButton
        >
      </div>
      <QueryBoundary
        :loading="points.query.isPending.value"
        :error="points.query.error.value"
        :empty="points.items.value.length === 0"
        empty-title="No restore point yet"
        empty-hint="A point is taken before and after every backup run. A cluster can be restored only to a restore point."
        @retry="points.query.refetch()"
      >
        <TableWrap>
          <table class="table">
            <caption class="sr-only">
              Restore points, newest first
            </caption>
            <thead>
              <tr>
                <th scope="col">Taken</th>
                <th scope="col">Name</th>
                <th scope="col">By</th>
                <th scope="col">Primaries</th>
                <th scope="col">State</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="p in points.items.value" :key="p.id" :data-testid="`point-${p.id}`">
                <td>{{ formatDateTime(p.takenAt) }}</td>
                <td><SafeName :value="p.name" :max="80" /></td>
                <td>{{ p.trigger }}</td>
                <td>
                  <span v-for="n in p.nodes ?? []" :key="n.nodeId" class="chip">
                    group {{ n.groupId }} {{ n.restoreLsn
                    }}<span v-if="!n.walArrived"> (WAL not archived)</span>
                  </span>
                  <span v-if="p.moves?.length" class="muted"
                    >{{ p.moves.length }} bucket move{{ p.moves.length === 1 ? '' : 's' }} under
                    way</span
                  >
                </td>
                <td>
                  <span
                    class="badge"
                    :class="
                      p.state === 'taken'
                        ? 'tone-ok'
                        : p.state === 'failed'
                          ? 'tone-danger'
                          : 'tone-neutral'
                    "
                    >{{ p.state }}</span
                  >
                </td>
              </tr>
            </tbody>
          </table>
        </TableWrap>
        <button
          v-if="points.query.hasNextPage.value"
          type="button"
          class="btn"
          @click="points.query.fetchNextPage()"
        >
          Load more
        </button>
      </QueryBoundary>
    </section>

    <ScheduleDialog
      v-if="editing"
      :schedule="editing === 'new' ? undefined : editing"
      @close="editing = null"
    />
    <ConfirmDialog
      v-if="removing"
      title="Remove the schedule"
      confirm-label="Remove"
      danger
      :busy="remove.isPending.value"
      @confirm="remove.mutate(removing)"
      @cancel="removing = null"
    >
      <p>
        The schedule <SafeName :value="removing.name" :max="60" /> is removed. A task that it
        started goes on; nothing that was taken is deleted.
      </p>
      <ProblemNotice v-if="remove.error.value" :error="remove.error.value" />
    </ConfirmDialog>
    <TaskActionDialog
      v-if="taking"
      title="Take a restore point"
      confirm-label="Take the point"
      :start="() => endpoints.createRestorePoint()"
      :invalidate="[keys.backup]"
      @close="taking = false"
    >
      <p>
        Distributed commits wait for a few seconds while the point is taken (at the most the barrier
        budget of the settings, and at most the allowance per minute that all callers share). Writes
        to a single server go on. The point is usable when the WAL that holds it has reached the
        repository.
      </p>
    </TaskActionDialog>
  </div>
</template>
