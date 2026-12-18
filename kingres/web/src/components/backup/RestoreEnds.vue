<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The actions of one restore in the list (contract 0.49.0): resume, roll back and take over are for a restore of an instance or of a
// cluster whose task is paused; take over is also for the one whose server is lost for good; the old data directories are removed
// from a finished one. The state of the restore does not say "paused" (the task does), so the task is read here. What does not apply
// is not offered, and the line under the row says why (lib/restore-actions.ts).
import { computed } from 'vue'
import { useQuery } from '@tanstack/vue-query'
import GateButton from '@/components/GateButton.vue'
import { endpoints } from '@/api/endpoints'
import { keys, POLL } from '@/api/queries'
import type { components } from '@/api/schema'
import {
  hasJournal,
  restoreEndOffers,
  type RestoreEnd,
  type RestoreTaskState,
} from '@/lib/restore-actions'

const props = defineProps<{ restore: components['schemas']['Restore'] }>()
const emit = defineEmits<{ act: [what: RestoreEnd] }>()

const needsTask = computed(
  () =>
    hasJournal(props.restore) && props.restore.state === 'running' && props.restore.taskId != null,
)
const task = useQuery({
  queryKey: computed(() => keys.task(props.restore.taskId ?? -1)),
  queryFn: () => endpoints.getTask(props.restore.taskId as number),
  enabled: needsTask,
  refetchInterval: POLL.normal,
})
const taskState = computed<RestoreTaskState>(() => {
  if (props.restore.taskId == null) return 'none'
  return task.data.value?.state ?? 'unknown'
})
const reading = computed(() => needsTask.value && task.isPending.value)
const offers = computed(() => restoreEndOffers(props.restore, taskState.value))
const id = computed(() => props.restore.id)
/** The sentence under the buttons: why the actions of a running restore are not offered. */
const why = computed(() =>
  hasJournal(props.restore) && props.restore.state === 'running' && !offers.value.resume.offered
    ? `Resume, roll back and take over need a paused restore. ${offers.value.resume.reason}`
    : '',
)
</script>

<template>
  <div v-if="hasJournal(restore)" class="stack" style="gap: var(--s-1)">
    <p v-if="reading" class="muted" role="status" :data-testid="`restore-reading-${id}`">
      Reading the task of the restore.
    </p>
    <p
      v-if="task.isError.value"
      class="muted"
      role="status"
      :data-testid="`restore-task-error-${id}`"
    >
      The task of this restore could not be read.
      <button
        type="button"
        class="btn btn-small"
        :data-testid="`restore-task-retry-${id}`"
        @click="task.refetch()"
      >
        Read the task again
      </button>
    </p>
    <div class="row" style="gap: var(--s-2); flex-wrap: wrap">
      <GateButton
        v-if="offers.resume.offered"
        op="resumeRestore"
        :data-testid="`restore-resume-${id}`"
        @click="emit('act', 'resume')"
        >Resume</GateButton
      >
      <GateButton
        v-if="offers.rollback.offered"
        op="rollbackRestore"
        :data-testid="`restore-rollback-${id}`"
        @click="emit('act', 'rollback')"
        >Roll back</GateButton
      >
      <GateButton
        v-if="offers.takeover.offered"
        op="takeOverRestore"
        :data-testid="`restore-takeover-${id}`"
        @click="emit('act', 'takeover')"
        >Take over</GateButton
      >
      <GateButton
        v-if="offers.cleanup.offered"
        op="cleanupRestore"
        :data-testid="`restore-cleanup-${id}`"
        @click="emit('act', 'cleanup')"
        >Remove the old data directories</GateButton
      >
    </div>
    <p v-if="offers.takeover.offered" class="muted" :data-testid="`restore-takeover-note-${id}`">
      Take over is only for a restore whose server is lost for good.
    </p>
    <p v-if="why && !reading" class="muted" :data-testid="`restore-why-${id}`">{{ why }}</p>
  </div>
</template>
