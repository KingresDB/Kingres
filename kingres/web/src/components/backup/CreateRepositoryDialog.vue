<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Adds a repository of backups (contract 0.42.0): a directory that the administrator mounted below the data directory of kingresd. The repository is
// "new" until it has been probed; nothing is written to it before that. A plain directory on the disk of the instances is no protection against the loss of
// the disk, and the dialog says so before it asks for the acknowledgement.
import { computed, reactive, ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import AppDialog from '@/components/AppDialog.vue'
import FormField from '@/components/FormField.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import { endpoints } from '@/api/endpoints'
import { describeProblem } from '@/api/problem'
import { keys } from '@/api/queries'

const emit = defineEmits<{ close: [] }>()
const client = useQueryClient()
const form = reactive({ name: '', directory: '', acknowledgePlainDirectory: false })
const errors = ref<Record<string, string>>({})

const save = useMutation({
  mutationFn: () =>
    endpoints.createBackupRepository({
      name: form.name.trim(),
      kind: 'directory',
      directory: form.directory.trim(),
      ...(form.acknowledgePlainDirectory ? { acknowledgePlainDirectory: true } : {}),
    }),
  onSuccess: async () => {
    await client.invalidateQueries({ queryKey: keys.backup })
    emit('close')
  },
})
const serverErrors = computed(() =>
  save.error.value ? describeProblem(save.error.value).fieldErrors : {},
)
const errorFor = (f: string): string | undefined => errors.value[f] ?? serverErrors.value[f]
const onDataDisk = computed(() => {
  const code = save.error.value ? describeProblem(save.error.value).code : ''
  return code === 'repository_on_data_disk'
})

function submit(): void {
  save.reset()
  errors.value = {}
  if (!/^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$/.test(form.name.trim()))
    errors.value.name =
      'Use 1 to 63 letters, digits, dots, dashes or underscores, starting with a letter or a digit.'
  if (!form.directory.trim().startsWith('/') || form.directory.includes('..'))
    errors.value.directory = 'Give the absolute path of the directory, without "..".'
  if (Object.keys(errors.value).length === 0) save.mutate()
}
</script>

<template>
  <AppDialog
    title="Add a repository"
    wide
    :persistent="save.isPending.value"
    @close="emit('close')"
  >
    <form
      id="repository-form"
      class="stack"
      novalidate
      data-testid="repository-form"
      @submit.prevent="submit"
    >
      <p>
        A repository is a directory that holds the backups and the archived WAL of the cluster. It
        must be a disk or a share that every server mounts at the same path, below the data
        directory of kingresd. It is probed from every server before the first backup is taken into
        it.
      </p>
      <FormField v-slot="slot" label="Name" :error="errorFor('name')" required>
        <input v-bind="slot" v-model="form.name" class="input" autocomplete="off" maxlength="63" />
      </FormField>
      <FormField
        v-slot="slot"
        label="Directory"
        hint="The absolute path, for example the mount point of a disk."
        :error="errorFor('directory')"
        required
      >
        <input
          v-bind="slot"
          v-model="form.directory"
          class="input mono"
          autocomplete="off"
          spellcheck="false"
        />
      </FormField>
      <label class="check">
        <input v-model="form.acknowledgePlainDirectory" type="checkbox" />
        <span>
          This directory is a plain directory on a disk that the instances may share. A copy beside
          the original is no protection against the loss of the disk or of the server.
        </span>
      </label>
      <p v-if="onDataDisk" class="tone-warning notice" role="alert">
        <span aria-hidden="true">&#9650;</span> The directory is on the disk of the instances. Tick
        the box above to use it anyway, or choose a mounted disk or share.
      </p>
      <ProblemNotice v-if="save.error.value && !onDataDisk" :error="save.error.value" />
    </form>
    <template #footer>
      <button type="button" class="btn" :disabled="save.isPending.value" @click="emit('close')">
        Cancel
      </button>
      <button
        type="submit"
        form="repository-form"
        class="btn btn-primary"
        :disabled="save.isPending.value"
      >
        Add the repository
      </button>
    </template>
  </AppDialog>
</template>
