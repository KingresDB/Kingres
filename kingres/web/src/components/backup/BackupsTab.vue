<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The backups (contract 0.49.0): each one with its chain (an incremental backup names its parent), its state and its size, a run dialog, and "verify now", which is the
// only way a verification starts (decision B-i: the product never starts a test restore itself). A backup counts as good only after one.
import { computed, ref } from 'vue'
import SafeName from '@/components/SafeName.vue'
import TableWrap from '@/components/TableWrap.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import GateButton from '@/components/GateButton.vue'
import FormField from '@/components/FormField.vue'
import RemedyLink from '@/components/RemedyLink.vue'
import RoleNote from '@/components/RoleNote.vue'
import type { Remedy } from '@/lib/remedies'
import TaskActionDialog from '@/components/TaskActionDialog.vue'
import BackupLineages from '@/components/backup/BackupLineages.vue'
import { endpoints } from '@/api/endpoints'
import {
  keys,
  useBackupList,
  useBackupOverview,
  useBackupRepositories,
  useBackupRuns,
} from '@/api/queries'
import type { components } from '@/api/schema'
import { formatBytes } from '@/lib/format'

type B = components['schemas']['Backup']
type Level = components['schemas']['BackupVerifyRequest']['level']
const backups = useBackupList()
const runs = useBackupRuns()
const repos = useBackupRepositories()
const overview = useBackupOverview()
/** What a backup needs first: a repository that is ready. Said next to the button, with the step that gets it. */
const needs = computed<{ reason: string; remedy: Remedy } | null>(() => {
  // Issue 114: while an instance waits for the archive restart a run is refused (409 backup_archive_waiting), so the button says so and leads to the restart card.
  const readiness = overview.data.value?.runReadiness
  if (readiness && !readiness.ready)
    return {
      reason:
        'WAL archiving is waiting for a restart of ' +
        readiness.instances.length +
        ' instance' +
        (readiness.instances.length === 1 ? '' : 's') +
        ' (' +
        readiness.instances
          .map((i) => 'instance ' + i.instanceId + ' on ' + i.serverId)
          .join(', ') +
        '). A backup needs the archive: restart them first.',
      remedy: {
        label: 'Restart the instances (Overview, Archiving)',
        to: { name: 'backup' },
        op: 'restartPendingInstances',
      },
    }
  if (!repos.query.isSuccess.value) return null
  const items = repos.items.value
  if (items.length === 0)
    return {
      reason: 'There is no repository to keep a backup in.',
      remedy: {
        label: 'Add a repository',
        to: { name: 'backup', query: { tab: 'repositories' } },
        op: 'createBackupRepository',
      },
    }
  if (!items.some((r) => r.state === 'ready'))
    return {
      reason: 'No repository is ready: a repository is ready only after a probe from every server.',
      remedy: {
        label: 'Probe the repository',
        to: { name: 'backup', query: { tab: 'repositories' } },
        op: 'probeBackupRepository',
      },
    }
  return null
})
const rebuilding = ref(false)
/** The state of the run that took a backup: a backup of one group can be complete in a run that was partial. */
const runStateOf = (b: B): string | null =>
  b.runId == null ? null : (runs.items.value.find((r) => r.id === b.runId)?.state ?? null)
const running = ref(false)
const verifying = ref<B | null>(null)
const run = ref({ kind: 'incremental' as 'full' | 'incremental', fallbackToFull: true })
const level = ref<Level>('restore')
/** The first backup of a group is always a full one, so the dialog offers a full backup until one exists. */
const openRun = () => {
  run.value.kind = backups.items.value.some((b) => b.kind === 'full') ? 'incremental' : 'full'
  running.value = true
}

const LEVELS: { id: Level; text: string }[] = [
  {
    id: 'repository',
    text: 'Repository only: every stored file against its digest, the chain and the WAL it needs',
  },
  {
    id: 'restore',
    text: 'And a restore into a scratch place, recovery to the end of the backup and a query in every database',
  },
  { id: 'full', text: 'And pg_verifybackup of the combined directory' },
]
const tone = (s: string): string =>
  s === 'verified' || s === 'complete'
    ? 'tone-ok'
    : s === 'running' || s === 'verifying'
      ? 'tone-info'
      : 'tone-danger'
</script>

<template>
  <div class="stack" data-testid="backup-backups">
    <div class="row">
      <GateButton
        op="startBackupRun"
        variant="primary"
        data-testid="run-backup"
        :blocked-reason="needs?.reason ?? ''"
        @click="openRun"
        >Take a backup</GateButton
      >
      <GateButton op="rebuildBackupCatalog" data-testid="rebuild-catalog" @click="rebuilding = true"
        >Read the catalogue again</GateButton
      >
    </div>
    <RemedyLink
      v-if="needs"
      :remedy="needs.remedy"
      :reason="needs.reason"
      data-testid="backup-needs"
    />
    <RoleNote op="startBackupRun" what="Taking a backup" />
    <RoleNote op="rebuildBackupCatalog" what="Reading the catalogue again" />
    <QueryBoundary
      :loading="backups.query.isPending.value"
      :error="backups.query.error.value"
      :empty="backups.items.value.length === 0"
      empty-title="No backup yet"
      empty-icon="backup"
      empty-hint="Take the first one with the button above. The first backup of a group is always a full one."
      @retry="backups.query.refetch()"
    >
      <TableWrap>
        <table class="table">
          <caption class="sr-only">
            Backups, newest first
          </caption>
          <thead>
            <tr>
              <th scope="col">Label</th>
              <th scope="col">Kind</th>
              <th scope="col">Parent</th>
              <th scope="col">State</th>
              <th scope="col">Size</th>
              <th scope="col">Stored</th>
              <th scope="col">Actions</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="b in backups.items.value" :key="b.id" :data-testid="`backup-${b.id}`">
              <td><SafeName :value="b.label" :max="60" /></td>
              <td>{{ b.kind }}</td>
              <td>
                <SafeName v-if="b.parentLabel" :value="b.parentLabel" :max="60" /><template v-else
                  >-</template
                >
              </td>
              <td>
                <span class="badge" :class="tone(b.state)">{{ b.state }}</span>
                <span
                  v-if="runStateOf(b) && runStateOf(b) !== 'complete'"
                  class="muted"
                  :data-testid="`backup-run-${b.id}`"
                >
                  in a {{ runStateOf(b) }} run
                </span>
              </td>
              <td>{{ formatBytes(b.sizeBytes) }}</td>
              <td>{{ formatBytes(b.storedBytes) }}</td>
              <td>
                <GateButton
                  op="verifyBackup"
                  small
                  :blocked-reason="
                    ['running', 'failed', 'expired'].includes(b.state)
                      ? `A backup that is ${b.state} cannot be verified.`
                      : ''
                  "
                  @click="verifying = b"
                  >Verify now</GateButton
                >
              </td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
      <button
        v-if="backups.query.hasNextPage.value"
        type="button"
        class="btn"
        @click="backups.query.fetchNextPage()"
      >
        Load more
      </button>
    </QueryBoundary>
    <BackupLineages />

    <TaskActionDialog
      v-if="running"
      title="Take a backup"
      confirm-label="Start the backup"
      wide
      :start="
        () => endpoints.startBackupRun({ kind: run.kind, fallbackToFull: run.fallbackToFull })
      "
      :invalidate="[keys.backup]"
      @close="running = false"
    >
      <div class="stack">
        <p>
          One backup of every group, one after the other. An incremental backup is taken from the
          primary of its group and needs the full backup before it.
        </p>
        <FormField v-slot="slot" label="Kind">
          <select v-bind="slot" v-model="run.kind" class="input">
            <option value="incremental">Incremental</option>
            <option value="full">Full</option>
          </select>
        </FormField>
        <label v-if="run.kind === 'incremental'" class="check">
          <input v-model="run.fallbackToFull" type="checkbox" />
          <span>When an incremental backup fails, take a full one instead.</span>
        </label>
      </div>
    </TaskActionDialog>
    <TaskActionDialog
      v-if="rebuilding"
      title="Read the catalogue again"
      confirm-label="Read it again"
      :start="() => endpoints.rebuildBackupCatalog()"
      :invalidate="[keys.backup]"
      @close="rebuilding = false"
    >
      <p>
        The lineages, the backups and the restore points are read again from the repository, which
        is the truth; the rows of the console are only a copy of it. A backup or a restore point
        that the rows have and the repository no longer has is marked expired. No instance is
        stopped or changed. Use it when the list above does not show what the repository holds.
      </p>
    </TaskActionDialog>
    <TaskActionDialog
      v-if="verifying"
      title="Verify a backup"
      confirm-label="Verify"
      wide
      :start="() => endpoints.verifyBackup(verifying!.id, level)"
      :invalidate="[keys.backup]"
      @close="verifying = null"
    >
      <div class="stack">
        <p>
          A backup counts as good only after a test restore. This verifies
          <SafeName :value="verifying.label" :max="60" />; the scratch place is removed afterwards.
          Nothing of the live cluster is touched.
        </p>
        <FormField v-slot="slot" label="How far">
          <select v-bind="slot" v-model="level" class="input" data-testid="verify-level">
            <option v-for="l in LEVELS" :key="l.id" :value="l.id">{{ l.text }}</option>
          </select>
        </FormField>
      </div>
    </TaskActionDialog>
  </div>
</template>
