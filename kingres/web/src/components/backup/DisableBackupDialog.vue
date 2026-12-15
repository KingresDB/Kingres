<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Switches backup off (contract 0.49.0, disableBackup): the archive stops, the chain of every lineage is broken and the next backup is a full one. Nothing in a repository is
// deleted. The archive parameters stay in the managed file of each instance until its next start, so "archiving residue" shows until a restart removes them.
import { ref } from 'vue'
import TaskActionDialog from '@/components/TaskActionDialog.vue'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'

const emit = defineEmits<{ close: [] }>()
const acknowledged = ref(false)
</script>

<template>
  <TaskActionDialog
    title="Switch backup off"
    confirm-label="Switch backup off"
    danger
    type-to-confirm="disable"
    :confirm-disabled="!acknowledged"
    :start="() => endpoints.disableBackup({ confirm: 'disable', acknowledgeChainBreak: true })"
    :invalidate="[keys.backup]"
    @close="emit('close')"
  >
    <div class="stack" data-testid="disable-backup-form">
      <p>
        Running backup tasks are cancelled, archiving stops on every instance and the replication
        rule of the service role is taken out. The repositories and everything in them stay;
        deleting a repository is a separate act.
      </p>
      <p class="tone-warning notice">
        <span aria-hidden="true">&#9650;</span> This breaks the chain of every lineage. Switching
        backup on again needs a new full backup, and the WAL archived so far cannot join the new
        chain.
      </p>
      <p class="muted">
        <code>archive_mode</code> stays on in each running instance until its next restart, with
        nothing to archive: until then one idle process starts for every WAL segment. The
        Configuration page shows <code>archive_mode</code> as waiting for a restart, and the restart
        removes the rest.
      </p>
      <label class="check">
        <input v-model="acknowledged" type="checkbox" />
        <span>I know that the chain of every lineage is broken.</span>
      </label>
    </div>
  </TaskActionDialog>
</template>
