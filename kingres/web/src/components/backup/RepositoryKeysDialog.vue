<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Sets the access keys of a bucket (contract 0.49.0, setBackupRepositoryCredentials). The keys are write-only: they go to the control plane over the session, which seals them on
// a server and sends them to every other one, and they are never shown again; this dialog empties its fields as soon as the call is made and keeps nothing of them.
import { reactive, ref } from 'vue'
import TaskActionDialog from '@/components/TaskActionDialog.vue'
import FormField from '@/components/FormField.vue'
import SafeName from '@/components/SafeName.vue'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'
import type { components } from '@/api/schema'

type Repo = components['schemas']['BackupRepository']
const props = defineProps<{ repository: Repo }>()
const emit = defineEmits<{ close: [] }>()
const form = reactive({ accessKeyId: '', secretAccessKey: '', sessionToken: '' })
const errors = ref<Record<string, string>>({})

function validate(): boolean {
  errors.value = {}
  if (form.accessKeyId.trim() === '') errors.value.accessKeyId = 'Give the access key id.'
  if (form.secretAccessKey === '') errors.value.secretAccessKey = 'Give the secret access key.'
  if (/\s/.test(form.accessKeyId.trim()) || /\s/.test(form.secretAccessKey))
    errors.value.secretAccessKey = 'A key has no spaces. Check what was pasted.'
  return Object.keys(errors.value).length === 0
}

function start() {
  const body: components['schemas']['BackupCredentialsRequest'] = {
    accessKeyId: form.accessKeyId.trim(),
    secretAccessKey: form.secretAccessKey,
    ...(form.sessionToken.trim() ? { sessionToken: form.sessionToken.trim() } : {}),
  }
  // the fields are emptied before the call returns: the page holds the keys for the length of the request only
  form.accessKeyId = form.secretAccessKey = form.sessionToken = ''
  return endpoints.setBackupRepositoryCredentials(props.repository.id, body)
}
</script>

<template>
  <TaskActionDialog
    title="Set the keys of the bucket"
    confirm-label="Set the keys"
    :start="start"
    :validate="validate"
    :invalidate="[keys.backup]"
    wide
    @close="emit('close')"
  >
    <div class="stack" data-testid="repository-keys">
      <p>
        The access keys of <SafeName :value="repository.name" :max="60" /> are sealed on this server
        and sent to every server of the cluster, each of which seals them again under its own key.
        They are shown nowhere afterwards: to change them, set them again. The bucket takes its
        identity file with the first keys, so a key that the store refuses is told here.
      </p>
      <FormField v-slot="slot" label="Access key id" :error="errors.accessKeyId" required>
        <input
          v-bind="slot"
          v-model="form.accessKeyId"
          class="input mono"
          autocomplete="off"
          spellcheck="false"
        />
      </FormField>
      <FormField
        v-slot="slot"
        label="Secret access key"
        hint="Never shown again."
        :error="errors.secretAccessKey"
        required
      >
        <input
          v-bind="slot"
          v-model="form.secretAccessKey"
          class="input mono"
          type="password"
          autocomplete="new-password"
          spellcheck="false"
        />
      </FormField>
      <FormField
        v-slot="slot"
        label="Session token"
        hint="Only for temporary keys, which stop working when the token does."
      >
        <input
          v-bind="slot"
          v-model="form.sessionToken"
          class="input mono"
          type="password"
          autocomplete="new-password"
          spellcheck="false"
        />
      </FormField>
      <p class="muted">
        The seal protects the keys from a copy of the file. It does not protect them from a person
        or a process that can read both the file and the key of the server as the service user.
      </p>
    </div>
  </TaskActionDialog>
</template>
