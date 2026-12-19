<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Switching backup on needs a repository, and a new cluster has none: the dialog offers "Add a repository" and this flow
// shows that dialog in its place, then brings the person back to the switch-on dialog with the new repository in the list.
import { ref } from 'vue'
import CreateRepositoryDialog from './CreateRepositoryDialog.vue'
import EnableBackupDialog from './EnableBackupDialog.vue'
import { newEnableBackupDraft } from './enable-backup-draft'

const emit = defineEmits<{ close: []; done: [] }>()
const adding = ref(false)
// The choices live here, not in the dialog that is unmounted while "Add a repository" is shown: coming back
// (after adding one, or after cancelling) finds them as they were, and a repository just added is chosen.
const draft = newEnableBackupDraft()
function created(repository: { repositoryId?: number; id?: number }): void {
  const id = repository.repositoryId ?? repository.id
  if (typeof id === 'number') draft.form.repositoryId = id
}
</script>

<template>
  <CreateRepositoryDialog v-if="adding" @created="created" @close="adding = false" />
  <EnableBackupDialog
    v-else
    :draft="draft"
    @close="emit('close')"
    @done="emit('done')"
    @add-repository="adding = true"
  />
</template>
