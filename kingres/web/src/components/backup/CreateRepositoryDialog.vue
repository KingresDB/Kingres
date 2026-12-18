<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Adds a repository of backups (contract 0.49.0): a directory that the administrator mounted below the data directory of kingresd, or an S3-compatible bucket whose keys are
// set afterwards. The repository is "new" until it has been probed; nothing is written to a directory before that and nothing to a bucket before it has its keys. How the
// objects are sealed is chosen here and cannot be changed afterwards: the default is a key that the cluster keeps and whose recovery sheet is shown once and must be checked
// before the dialog can be closed; the administrator may hold the key instead (public-key), or choose no encryption behind a plain warning.
import { computed, reactive, ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import AppDialog from '@/components/AppDialog.vue'
import FormField from '@/components/FormField.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import DraftNotice from '@/components/DraftNotice.vue'
import { useDialogDraft } from '@/composables/useDialogDraft'
import KeyCheck from './KeyCheck.vue'
import { endpoints } from '@/api/endpoints'
import { describeProblem } from '@/api/problem'
import { plainDirectoryError } from '@/lib/repository-errors'
import { keys } from '@/api/queries'
import type { components } from '@/api/schema'

type Created = components['schemas']['BackupRepositoryCreated']
const emit = defineEmits<{ close: []; created: [repository: Created] }>()
const client = useQueryClient()
const form = reactive({
  kind: 'directory' as 'directory' | 's3',
  name: '',
  directory: '',
  acknowledgePlainDirectory: false,
  endpoint: '',
  region: '',
  bucket: '',
  prefix: '',
  pathStyle: false,
  encryption: 'shared-key' as 'shared-key' | 'public-key' | 'none',
  publicKey: '',
  ackPrivateKey: false,
  ackNoEncryption: false,
})
// A link in a refusal leaves the page: what was typed is kept for the way back. Never kept (lib/dialog-drafts.ts): passwords,
// keys, and every acknowledgement (ackPrivateKey, ackNoEncryption, acknowledgePlainDirectory): they are asked again.
const draft = useDialogDraft('create-repository', 'Add a repository', form)
const errors = ref<Record<string, string>>({})
/** The repository that was made, while its recovery sheet is shown. */
const made = ref<Created | null>(null)
const sheetChecked = ref(false)

const save = useMutation({
  // The request holds a secret: nothing of it stays in the mutation cache.
  gcTime: 0,
  mutationFn: () => {
    const body: components['schemas']['BackupRepositoryCreateRequest'] = {
      name: form.name.trim(),
      kind: form.kind,
      encryption: form.encryption,
    }
    if (form.kind === 'directory') {
      body.directory = form.directory.trim()
      if (form.acknowledgePlainDirectory) body.acknowledgePlainDirectory = true
    } else {
      body.s3 = {
        endpoint: form.endpoint.trim(),
        region: form.region.trim(),
        bucket: form.bucket.trim(),
        ...(form.prefix.trim() ? { prefix: form.prefix.trim() } : {}),
        ...(form.pathStyle ? { pathStyle: true } : {}),
      }
    }
    if (form.encryption === 'public-key') body.publicKey = form.publicKey.trim()
    // once it was sent, leaving the dialog keeps nothing
    return draft.guard(() => endpoints.createBackupRepository(body))()
  },
  onSuccess: async (repository) => {
    await client.invalidateQueries({ queryKey: keys.backup })
    if (repository.recoverySheet) {
      made.value = repository
      return
    }
    emit('created', repository)
    emit('close')
  },
})
const serverErrors = computed(() => {
  const fe = save.error.value ? describeProblem(save.error.value).fieldErrors : {}
  return Object.fromEntries(Object.entries(fe).map(([k, v]) => [k, plainDirectoryError(v)]))
})
const errorFor = (f: string): string | undefined =>
  errors.value[f] ?? serverErrors.value[`/${f}`] ?? serverErrors.value[f]
const onDataDisk = computed(() => {
  const code = save.error.value ? describeProblem(save.error.value).code : ''
  return code === 'repository_on_data_disk'
})

function submit(): void {
  // Enter in a field comes here as well as the button: a save that is on its way is not sent twice.
  if (save.isPending.value) return
  save.reset()
  errors.value = {}
  if (!/^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$/.test(form.name.trim()))
    errors.value.name =
      'Use 1 to 63 letters, digits, dots, dashes or underscores, starting with a letter or a digit.'
  if (form.kind === 'directory') {
    if (!form.directory.trim().startsWith('/') || form.directory.includes('..'))
      errors.value.directory = 'Give the absolute path of the directory, without "..".'
  } else {
    if (!/^https:\/\/[^/\s]+\/?$/i.test(form.endpoint.trim()))
      errors.value['s3/endpoint'] =
        'Give the https URL of the S3 API, for example https://s3.example.org. The keys of a bucket are kept only for an https endpoint.'
    if (form.region.trim() === '') errors.value['s3/region'] = 'Give the region of the bucket.'
    if (!/^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$/.test(form.bucket.trim()))
      errors.value['s3/bucket'] = 'Use 3 to 63 lower case letters, digits, dots or dashes.'
  }
  if (form.encryption === 'public-key') {
    if (!form.publicKey.trim().startsWith('kingres-public-key-v1:'))
      errors.value.publicKey =
        'Paste the public key that "kingres-cli backup key generate" printed.'
    else if (!form.ackPrivateKey)
      errors.value.ackPrivateKey =
        'Confirm that the private key is kept where no server can reach it.'
  }
  if (form.encryption === 'none' && !form.ackNoEncryption)
    errors.value.ackNoEncryption = 'Confirm that the repository is not sealed.'
  if (Object.keys(errors.value).length === 0) save.mutate()
}

function finish(): void {
  if (made.value) emit('created', made.value)
  emit('close')
}
</script>

<template>
  <AppDialog
    :title="made ? 'Keep the recovery sheet' : 'Add a repository'"
    wide
    :persistent="save.isPending.value || (made !== null && !sheetChecked)"
    @close="emit('close')"
  >
    <div v-if="made && made.recoverySheet" class="stack" data-testid="recovery-sheet-step">
      <p role="alert" class="tone-warning notice">
        <span aria-hidden="true">&#9650;</span> This sheet is shown once. After the loss of the
        cluster it is the only copy of the key, and without the key the backups cannot be read.
        Print it and keep it in a safe place, away from the cluster.
      </p>
      <dl class="sheet" data-testid="recovery-sheet">
        <dt>Repository</dt>
        <dd>{{ made.recoverySheet.repository }} (number {{ made.recoverySheet.repositoryId }})</dd>
        <dt>Cluster</dt>
        <dd class="mono">{{ made.recoverySheet.clusterId }}</dd>
        <dt>Key</dt>
        <dd class="mono key-text" data-testid="recovery-sheet-key">
          {{ made.recoverySheet.key }}
        </dd>
      </dl>
      <p>
        Check the sheet before you close this window: type the key as it is written on the paper. A
        typing mistake, or the sheet of another repository, is found now and not after the disaster.
      </p>
      <KeyCheck
        :repository-id="made.recoverySheet.repositoryId"
        what="the key"
        @checked="sheetChecked = true"
      />
    </div>
    <form
      v-else
      id="repository-form"
      class="stack"
      novalidate
      data-testid="repository-form"
      @submit.prevent="submit"
    >
      <DraftNotice
        :show="draft.restored.value"
        secrets
        acknowledgements
        @discard="draft.discard()"
      />
      <p>
        A repository holds the backups and the archived WAL of the cluster, in a directory that
        every server mounts at the same path or in an S3-compatible bucket. It is probed from every
        server before the first backup is taken into it.
      </p>
      <fieldset class="stack" data-testid="repository-kind">
        <legend>Where it is</legend>
        <label class="check">
          <input v-model="form.kind" type="radio" name="repo-kind" value="directory" />
          <span>A directory below the data directory of kingresd (a disk or a share)</span>
        </label>
        <label class="check">
          <input v-model="form.kind" type="radio" name="repo-kind" value="s3" />
          <span>An S3-compatible bucket</span>
        </label>
      </fieldset>
      <FormField v-slot="slot" label="Name" :error="errorFor('name')" required>
        <input v-bind="slot" v-model="form.name" class="input" autocomplete="off" maxlength="63" />
      </FormField>
      <template v-if="form.kind === 'directory'">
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
            This directory is a plain directory on a disk that the instances may share. A copy
            beside the original is no protection against the loss of the disk or of the server.
          </span>
        </label>
        <p v-if="onDataDisk" class="tone-warning notice" role="alert">
          <span aria-hidden="true">&#9650;</span> The directory is on the disk of the instances.
          Tick the box above to use it anyway, or choose a mounted disk or share.
        </p>
      </template>
      <template v-else>
        <FormField
          v-slot="slot"
          label="Endpoint"
          hint="The URL of the S3 API. It must be https: the keys of a bucket are kept only for an https endpoint."
          :error="errorFor('s3/endpoint')"
          required
        >
          <input
            v-bind="slot"
            v-model="form.endpoint"
            class="input mono"
            autocomplete="off"
            spellcheck="false"
            placeholder="https://s3.example.org"
          />
        </FormField>
        <FormField v-slot="slot" label="Region" :error="errorFor('s3/region')" required>
          <input v-bind="slot" v-model="form.region" class="input" autocomplete="off" />
        </FormField>
        <FormField v-slot="slot" label="Bucket" :error="errorFor('s3/bucket')" required>
          <input
            v-bind="slot"
            v-model="form.bucket"
            class="input mono"
            autocomplete="off"
            spellcheck="false"
          />
        </FormField>
        <FormField
          v-slot="slot"
          label="Prefix"
          hint="Optional: a path inside the bucket, so that one bucket serves several clusters."
          :error="errorFor('s3/prefix')"
        >
          <input
            v-bind="slot"
            v-model="form.prefix"
            class="input mono"
            autocomplete="off"
            spellcheck="false"
          />
        </FormField>
        <label class="check">
          <input v-model="form.pathStyle" type="checkbox" />
          <span>Address the bucket in the path (many stores that are not AWS need it)</span>
        </label>
        <p class="muted">
          The access keys are set after the repository is made. Until then nothing is written to the
          bucket.
        </p>
      </template>
      <fieldset class="stack" data-testid="repository-encryption">
        <legend>How the objects are sealed (it cannot be changed afterwards)</legend>
        <label class="check">
          <input v-model="form.encryption" type="radio" name="repo-enc" value="shared-key" />
          <span>
            <strong>A key that the cluster keeps</strong> (recommended). Every server holds it
            sealed; a recovery sheet with the key is shown once and must be kept.
          </span>
        </label>
        <label class="check">
          <input v-model="form.encryption" type="radio" name="repo-enc" value="public-key" />
          <span>
            <strong>A key that you keep.</strong> The servers hold only your public key, so no
            server can read its own repository, which protects the backups from a stolen server. A
            lost private key is a lost backup. In this release the private key cannot be given to a
            server, so the expiry of backups, their verification and every restore of such a
            repository are refused until a way to give it is added.
          </span>
        </label>
        <label class="check">
          <input v-model="form.encryption" type="radio" name="repo-enc" value="none" />
          <span
            ><strong>Not sealed.</strong> Anyone who can write to the repository can read it.</span
          >
        </label>
      </fieldset>
      <template v-if="form.encryption === 'public-key'">
        <FormField
          v-slot="slot"
          label="Public key"
          hint="Made on your own machine with: kingres-cli backup key generate"
          :error="errorFor('publicKey')"
          required
        >
          <input
            v-bind="slot"
            v-model="form.publicKey"
            class="input mono"
            autocomplete="off"
            spellcheck="false"
          />
        </FormField>
        <label class="check">
          <input v-model="form.ackPrivateKey" type="checkbox" />
          <span>The private key is kept where no server of the cluster can reach it.</span>
        </label>
        <span v-if="errors.ackPrivateKey" class="error" role="alert">{{
          errors.ackPrivateKey
        }}</span>
      </template>
      <template v-if="form.encryption === 'none'">
        <p class="tone-warning notice" role="alert">
          <span aria-hidden="true">&#9650;</span> A repository that is not sealed has no
          authenticity at all: whoever can write to the bucket or the share can put WAL and backup
          files of their own in it, and a restore would run them. The checksums beside the data
          guard against accidents only.
        </p>
        <label class="check">
          <input v-model="form.ackNoEncryption" type="checkbox" />
          <span>I understand, and the repository is not sealed.</span>
        </label>
        <span v-if="errors.ackNoEncryption" class="error" role="alert">{{
          errors.ackNoEncryption
        }}</span>
      </template>
      <ProblemNotice v-if="save.error.value && !onDataDisk" :error="save.error.value" />
    </form>
    <template #footer>
      <template v-if="made">
        <button
          type="button"
          class="btn btn-primary"
          :disabled="!sheetChecked"
          data-testid="sheet-done"
          @click="finish"
        >
          I have kept the sheet
        </button>
      </template>
      <template v-else>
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
    </template>
  </AppDialog>
</template>

<style scoped>
.sheet {
  display: grid;
  grid-template-columns: max-content 1fr;
  gap: 0.25rem 1rem;
  padding: 1rem;
  border: 1px dashed currentColor;
}
.key-text {
  word-break: break-all;
  user-select: all;
}
</style>
