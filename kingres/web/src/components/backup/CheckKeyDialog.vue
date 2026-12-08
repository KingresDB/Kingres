<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Checks the key on the recovery sheet against an encrypted repository (contract 0.49.0, checkBackupKey): the servers hold the key, the printed sheet is the only copy after the
// loss of the cluster, and only this check shows that the sheet is right. The check is repeated every 90 days by the alert keySheetUnchecked.
import AppDialog from '@/components/AppDialog.vue'
import SafeName from '@/components/SafeName.vue'
import KeyCheck from './KeyCheck.vue'
import type { components } from '@/api/schema'
import { formatDateTime } from '@/lib/format'

type Repo = components['schemas']['BackupRepository']
defineProps<{ repository: Repo }>()
const emit = defineEmits<{ close: [] }>()
</script>

<template>
  <AppDialog title="Check the recovery sheet" wide @close="emit('close')">
    <div class="stack" data-testid="check-key-dialog">
      <p>
        The key you type opens the key canary of <SafeName :value="repository.name" :max="60" />
        and one object of its archive, or it does not. Nothing of the key is stored.
        <template v-if="repository.keySheetCheckedAt">
          The sheet was last checked on {{ formatDateTime(repository.keySheetCheckedAt) }}.
        </template>
        <template v-else>The sheet has not been checked yet.</template>
      </p>
      <KeyCheck
        :repository-id="repository.id"
        :what="repository.encryption === 'public-key' ? 'the private key' : 'the key'"
      />
    </div>
    <template #footer>
      <button type="button" class="btn" @click="emit('close')">Close</button>
    </template>
  </AppDialog>
</template>
