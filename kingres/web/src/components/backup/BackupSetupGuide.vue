<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// "Set up backup", one step after the other: switch backup on, add a repository, add a schedule, take the
// first backup, check that it restores. It adds no operation: every step opens the dialog the tabs already
// have (the tabs and their dialogs stay), and the step that is current is read from what the cluster holds,
// so the guide resumes where it stopped and disappears when the last step is done.
import { computed, ref } from 'vue'
import AppIcon from '@/components/AppIcon.vue'
import GateButton from '@/components/GateButton.vue'
import PrereqLink from '@/components/PrereqLink.vue'
import Stepper, { type StepItem } from '@/components/Stepper.vue'
import TaskActionDialog from '@/components/TaskActionDialog.vue'
import EnableBackupFlow from './EnableBackupFlow.vue'
import CreateRepositoryDialog from './CreateRepositoryDialog.vue'
import ScheduleDialog from './ScheduleDialog.vue'
import { endpoints } from '@/api/endpoints'
import {
  keys,
  useBackupList,
  useBackupRepositories,
  useBackupRuns,
  useBackupSchedules,
} from '@/api/queries'
import type { OperationId } from '@/api/roles'

const props = defineProps<{ enabled: boolean }>()
const repositories = useBackupRepositories(() => props.enabled)
const schedules = useBackupSchedules(() => props.enabled)
const backups = useBackupList(() => props.enabled)
const runs = useBackupRuns(() => props.enabled)

const hasRepository = computed(() => repositories.items.value.length > 0)
const hasSchedule = computed(() => schedules.items.value.length > 0)
const taken = computed(() =>
  backups.items.value.filter((b) => b.state === 'complete' || b.state === 'verified'),
)
// A full backup is one backup of every group, one after the other: the first group's backup is `complete` while the run still
// goes on, and stays so when a later group fails. The step is done when a run has ended complete; a catalogue that lists
// backups but no run at all (rebuilt from the repository) counts by the backups alone.
const firstRunComplete = computed(
  () =>
    runs.items.value.some((r) => r.state === 'complete') ||
    (runs.query.isSuccess.value && runs.items.value.length === 0),
)
// A list that has not answered yet is unknown, not empty: the guide shows nothing until the four lists have answered (an answer that is an error counts as an
// answer: the step then reads "to do" and the tabs say what went wrong). While backup is off nothing is read and the first step is certain.
const known = computed(
  () =>
    !props.enabled ||
    [repositories.query, schedules.query, backups.query, runs.query].every(
      (q) => !q.isPending.value,
    ),
)
const verified = computed(() => taken.value.some((b) => b.state === 'verified'))
// A step needs the ones before it, so a later step is "to do" until the earlier ones are done.
const done = computed<Record<string, boolean>>(() => ({
  enable: props.enabled,
  repository: props.enabled && hasRepository.value,
  schedule: props.enabled && hasRepository.value && hasSchedule.value,
  backup: props.enabled && taken.value.length > 0 && firstRunComplete.value,
  check: props.enabled && verified.value,
}))
const TITLES: [string, string][] = [
  ['enable', 'Switch backup on'],
  ['repository', 'Repository'],
  ['schedule', 'Schedule'],
  ['backup', 'First backup'],
  ['check', 'Restore check'],
]
const currentId = computed(() => TITLES.find(([id]) => !done.value[id])?.[0] ?? null)
const steps = computed<StepItem[]>(() =>
  TITLES.map(([id, title]) => ({
    id,
    title,
    state: done.value[id] ? 'done' : id === currentId.value ? 'current' : 'todo',
  })),
)

const TEXT: Record<string, { title: string; text: string; button: string; op: OperationId }> = {
  enable: {
    title: 'Switch backup on',
    text: 'This writes the archive parameters of every instance. The restart that archiving needs is offered, never taken by itself.',
    button: 'Start setup',
    op: 'enableBackup',
  },
  repository: {
    title: 'Add a repository',
    text: 'A repository is the place the backups and the WAL archive are kept: a directory, an object store or a remote host.',
    button: 'Add repository',
    op: 'createBackupRepository',
  },
  schedule: {
    title: 'Add a schedule',
    text: 'A schedule takes the backups for you, for example a full one every week and incremental ones every day.',
    button: 'Add schedule',
    op: 'createBackupSchedule',
  },
  backup: {
    title: 'Take the first backup',
    text: 'Do not wait for the schedule: take a full backup now, so that there is something to restore from.',
    button: 'Take first backup',
    op: 'startBackupRun',
  },
  check: {
    title: 'Check that it restores',
    text: 'A backup counts as good only after a test restore. This restores the newest backup into a scratch place, runs a query in every database and removes the scratch place. Nothing of the live cluster is touched.',
    button: 'Check a restore',
    op: 'verifyBackup',
  },
}
const current = computed(() => (known.value && currentId.value ? TEXT[currentId.value]! : null))
const open = ref<string | null>(null)
const newest = computed(() => taken.value[0] ?? null)
</script>

<template>
  <section
    v-if="current"
    class="card guide stack"
    aria-labelledby="guide-h"
    data-testid="backup-guide"
  >
    <div class="row-between">
      <h2 id="guide-h">Set up backup</h2>
      <span class="muted">Step {{ TITLES.findIndex(([id]) => id === currentId) + 1 }} of 5</span>
    </div>
    <Stepper :steps="steps" label="Steps to set up backup" />
    <div class="guide-body">
      <div class="stack guide-text">
        <h3>{{ current.title }}</h3>
        <p class="muted">{{ current.text }}</p>
        <p v-if="currentId === 'backup' || currentId === 'check'" class="muted">
          The same dialogs are in the tabs
          {{ currentId === 'backup' ? 'Backups' : 'Backups (Verify now)' }}; this guide only puts
          them in order.
        </p>
      </div>
      <GateButton
        :op="current.op"
        variant="primary"
        data-testid="guide-action"
        :blocked-reason="
          currentId === 'check' && !newest ? 'There is no complete backup to check yet.' : ''
        "
        @click="open = currentId"
      >
        {{ current.button }} <AppIcon name="arrowRight" :size="14" />
      </GateButton>
    </div>
    <EnableBackupFlow v-if="open === 'enable'" @close="open = null" />
    <CreateRepositoryDialog v-else-if="open === 'repository'" @close="open = null" />
    <ScheduleDialog v-else-if="open === 'schedule'" @close="open = null" />
    <TaskActionDialog
      v-else-if="open === 'backup'"
      title="Take the first backup"
      confirm-label="Start the backup"
      wide
      :start="() => endpoints.startBackupRun({ kind: 'full', fallbackToFull: false })"
      :invalidate="[keys.backup]"
      @close="open = null"
    >
      <p>
        One full backup of every group, one after the other. It runs as a task; you can close this
        window and follow it on the <PrereqLink :to="{ name: 'tasks' }">Tasks page</PrereqLink>.
      </p>
    </TaskActionDialog>
    <TaskActionDialog
      v-else-if="open === 'check' && newest"
      title="Check that the backup restores"
      confirm-label="Check the restore"
      wide
      :start="() => endpoints.verifyBackup(newest!.id, 'restore')"
      :invalidate="[keys.backup]"
      @close="open = null"
    >
      <p>
        The newest backup is restored into a scratch place, recovered to its end and queried in
        every database. The scratch place is removed afterwards.
      </p>
    </TaskActionDialog>
  </section>
</template>

<style scoped>
.guide {
  border-color: var(--c-accent);
}
.guide-body {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: var(--s-4);
  padding: var(--s-4);
  background: var(--c-surface-2);
  border-radius: var(--radius);
}
.guide-text {
  flex: 1 1 24rem;
  gap: var(--s-1);
}
</style>
