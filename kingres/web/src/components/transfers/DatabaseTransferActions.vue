<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The two actions of a database for the data transfer (contract 0.29.0): Export database and Validate an archive. Both are for
// administrators; a person with a lower role, a cluster that has the transfer turned off and a database that has an unfinished
// export or table task (export only) see them disabled with the reason. Mount it in the header of the database page.
import { computed, ref } from 'vue'
import GateButton from '@/components/GateButton.vue'
import ExportDatabaseDialog from './ExportDatabaseDialog.vue'
import ValidateArchiveDialog from './ValidateArchiveDialog.vue'
import TransferOffNote from './TransferOffNote.vue'
import { useClusterSettings, useTasks } from '@/api/queries'
import { useResumeDialog } from '@/composables/useResumeDialog'
import { consoleIsSecure, INSECURE_TRANSFER_REASON } from '@/lib/transport'

const props = defineProps<{ databaseName: string }>()
const settings = useClusterSettings()
const tasks = useTasks(100)
const off = computed(() => settings.data.value?.dataTransfer?.enabled === false)
const running = computed(() =>
  (tasks.data.value?.items ?? []).filter(
    (t) => t.state === 'running' || t.state === 'pending' || t.state === 'paused',
  ),
)
const exportReason = computed(() => {
  if (off.value) return 'Data transfer is turned off for this cluster (Settings, Data transfer).'
  if (!consoleIsSecure()) return INSECURE_TRANSFER_REASON
  const mine = running.value.some(
    (t) =>
      (t.kind === 'database.export' && t.subject?.id === props.databaseName) ||
      (t.subject?.type === 'table' && t.subject.id.startsWith(`${props.databaseName}/`)),
  )
  return mine ? 'Waiting for the operation on this database to end.' : ''
})
const validateReason = computed(() =>
  off.value
    ? 'Data transfer is turned off for this cluster (Settings, Data transfer).'
    : consoleIsSecure()
      ? ''
      : INSECURE_TRANSFER_REASON,
)
const open = ref<'export' | 'validate' | null>(null)
// The way back from a step the export dialog sent the person to opens it again, with what they had typed.
useResumeDialog(
  () => `export-database:${props.databaseName}`,
  () => (open.value = 'export'),
)
</script>

<template>
  <GateButton
    op="exportDatabase"
    :blocked-reason="exportReason"
    data-testid="export-database"
    @click="open = 'export'"
  >
    Export database
  </GateButton>
  <GateButton
    op="validateDatabaseArchive"
    :blocked-reason="validateReason"
    data-testid="validate-archive"
    @click="open = 'validate'"
  >
    Validate an archive
  </GateButton>
  <TransferOffNote v-if="off" />
  <ExportDatabaseDialog
    v-if="open === 'export'"
    :database-name="databaseName"
    @close="open = null"
  />
  <ValidateArchiveDialog v-if="open === 'validate'" @close="open = null" />
</template>
