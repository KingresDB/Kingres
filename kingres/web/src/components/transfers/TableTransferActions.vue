<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The two actions of a table for the data transfer: Export CSV and Import CSV. Both are for administrators; a person with a
// lower role, a cluster that has the transfer turned off and a table with an unfinished task see them disabled with the
// reason. Mount it where a table has actions (the tables list of a database; the header of the table page).
import { computed, ref } from 'vue'
import GateButton from '@/components/GateButton.vue'
import ExportTableDialog from './ExportTableDialog.vue'
import ImportTableDialog from './ImportTableDialog.vue'
import TransferOffNote from './TransferOffNote.vue'
import { useClusterSettings } from '@/api/queries'
import { useTransferGate } from '@/composables/useTransferGate'
import { useResumeDialog } from '@/composables/useResumeDialog'
import type { Table } from '@/api/types'

const props = withDefaults(
  defineProps<{
    databaseName: string
    table: Table
    /** Small buttons for a row of a list; the header of the table page uses full-size ones. */
    small?: boolean
  }>(),
  { small: true },
)
const gate = useTransferGate(
  () => props.databaseName,
  () => props.table.schema,
  () => props.table.name,
)
const settings = useClusterSettings()
const off = computed(() => settings.data.value?.dataTransfer?.enabled === false)
const open = ref<'export' | 'import' | null>(null)
// The way back from a step the export dialog sent the person to opens it again, with what they had typed.
useResumeDialog(
  () => `export-table:${props.databaseName}.${props.table.schema}.${props.table.name}`,
  () => (open.value = 'export'),
)
</script>

<template>
  <GateButton
    op="exportTable"
    :small="small"
    :blocked-reason="gate.reason.value"
    data-testid="export-csv"
    @click="open = 'export'"
  >
    Export CSV
  </GateButton>
  <GateButton
    op="importTable"
    :small="small"
    :blocked-reason="gate.reason.value"
    data-testid="import-csv"
    @click="open = 'import'"
  >
    Import CSV
  </GateButton>
  <TransferOffNote v-if="off && !small" />
  <ExportTableDialog
    v-if="open === 'export'"
    :database-name="databaseName"
    :table="table"
    @close="open = null"
  />
  <ImportTableDialog
    v-if="open === 'import'"
    :database-name="databaseName"
    :table="table"
    @close="open = null"
  />
</template>
