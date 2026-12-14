<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// A new source of a mirror: the kind, the address, the account and the TLS pin. The secrets are typed once and are never shown again: the
// fields are write-only, and what comes back from the server says only whether a password is held.
import { computed, reactive, ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import FormField from '@/components/FormField.vue'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import { endpoints } from '@/api/endpoints'
import { describeProblem } from '@/api/problem'
import { keys } from '@/api/queries'
import { SOURCE_KINDS } from '@/lib/cdc'
import type { CdcSource, CdcSourceKind } from '@/api/types'

const emit = defineEmits<{ saved: [source: CdcSource]; cancel: [] }>()
const client = useQueryClient()

const form = reactive({
  name: '',
  kind: 'postgres' as CdcSourceKind,
  host: '',
  port: 5432,
  databaseName: '',
  container: '',
  instance: '',
  userName: '',
  sslmode: 'verify-full' as 'verify-full' | 'verify-ca',
  password: '',
  rootCertificate: '',
  clientCertificate: '',
  clientKey: '',
})
const submitted = ref(false)
const errors = computed(() => {
  const e: Record<string, string> = {}
  if (!form.name.trim()) e.name = 'The name is required.'
  if (!form.host.trim()) e.host = 'The address is required.'
  if (!Number.isInteger(form.port) || form.port < 1 || form.port > 65535)
    e.port = 'The port is 1 to 65535.'
  if (!form.databaseName.trim()) e.databaseName = 'The database is required.'
  if (!form.userName.trim()) e.userName = 'The account is required.'
  if (Boolean(form.clientCertificate) !== Boolean(form.clientKey))
    e.clientKey = 'Give the client certificate and its key together.'
  return e
})
function pickKind(): void {
  form.port = SOURCE_KINDS.find((k) => k.kind === form.kind)?.port ?? form.port
}

const save = useMutation({
  // The request holds a secret: nothing of it stays in the mutation cache.
  gcTime: 0,
  mutationFn: () =>
    endpoints.createCdcSource({
      name: form.name.trim(),
      kind: form.kind,
      host: form.host.trim(),
      port: form.port,
      databaseName: form.databaseName.trim(),
      ...(form.kind === 'oracle' && form.container.trim()
        ? { container: form.container.trim() }
        : {}),
      ...(form.kind === 'sqlserver' && form.instance.trim()
        ? { instance: form.instance.trim() }
        : {}),
      userName: form.userName.trim(),
      sslmode: form.sslmode,
      ...(form.password ? { password: form.password } : {}),
      ...(form.rootCertificate.trim() ? { rootCertificate: form.rootCertificate.trim() } : {}),
      ...(form.clientCertificate.trim() && form.clientKey.trim()
        ? { clientCertificate: form.clientCertificate.trim(), clientKey: form.clientKey.trim() }
        : {}),
    }),
  onSuccess: async (source) => {
    // The secrets leave the form as soon as the server has them.
    form.password = ''
    form.clientKey = ''
    form.clientCertificate = ''
    form.rootCertificate = ''
    await client.invalidateQueries({ queryKey: keys.cdcSources })
    emit('saved', source)
  },
})
const serverErrors = computed(() =>
  save.error.value ? describeProblem(save.error.value).fieldErrors : {},
)
const err = (f: keyof typeof errors.value): string | undefined =>
  (submitted.value ? errors.value[f] : undefined) ?? serverErrors.value[f]

function submit(): void {
  submitted.value = true
  if (Object.keys(errors.value).length === 0) save.mutate()
}
</script>

<template>
  <form
    class="stack"
    novalidate
    autocomplete="off"
    data-testid="source-form"
    @submit.prevent="submit"
  >
    <ProblemNotice v-if="save.error.value" :error="save.error.value" />
    <FormField v-slot="slot" label="Name" :error="err('name')" required>
      <input v-bind="slot" v-model="form.name" class="input" data-testid="src-name" />
    </FormField>
    <FormField v-slot="slot" label="Kind of source" required>
      <select
        v-bind="slot"
        v-model="form.kind"
        class="input"
        data-testid="src-kind"
        @change="pickKind"
      >
        <option v-for="k in SOURCE_KINDS" :key="k.kind" :value="k.kind">
          {{ k.label }} ({{ k.versions }})
        </option>
      </select>
    </FormField>
    <FormField v-slot="slot" label="Address" :error="err('host')" required>
      <input v-bind="slot" v-model="form.host" class="input" data-testid="src-host" />
    </FormField>
    <FormField v-slot="slot" label="Port" :error="err('port')" required>
      <input
        v-bind="slot"
        v-model.number="form.port"
        class="input num"
        type="number"
        min="1"
        max="65535"
      />
    </FormField>
    <FormField v-slot="slot" label="Database" :error="err('databaseName')" required>
      <input v-bind="slot" v-model="form.databaseName" class="input" data-testid="src-db" />
    </FormField>
    <FormField
      v-if="form.kind === 'oracle'"
      v-slot="slot"
      label="Pluggable database"
      hint="Leave empty for a database that is not a container."
    >
      <input v-bind="slot" v-model="form.container" class="input" />
    </FormField>
    <FormField
      v-if="form.kind === 'sqlserver'"
      v-slot="slot"
      label="Instance"
      hint="Leave empty for the default instance."
    >
      <input v-bind="slot" v-model="form.instance" class="input" />
    </FormField>
    <p v-if="form.kind === 'db2'" class="muted" data-testid="src-db2-note">
      A Db2 mirror needs a heartbeat table that the administrator of this source makes (capture on,
      one row, the account may update it). You name it when you set up the mirror; the product makes
      nothing at the source.
    </p>
    <FormField v-slot="slot" label="Account" :error="err('userName')" required>
      <input v-bind="slot" v-model="form.userName" class="input" data-testid="src-user" />
    </FormField>
    <FormField
      v-slot="slot"
      label="Password"
      hint="Typed once and never shown again. It is kept sealed in the credential store."
    >
      <input
        v-bind="slot"
        v-model="form.password"
        class="input"
        type="password"
        autocomplete="new-password"
        data-testid="src-password"
      />
    </FormField>
    <FormField v-slot="slot" label="TLS check">
      <select v-bind="slot" v-model="form.sslmode" class="input">
        <option value="verify-full">verify-full (certificate and name)</option>
        <option value="verify-ca">verify-ca (certificate only)</option>
      </select>
    </FormField>
    <FormField
      v-slot="slot"
      label="Root certificate (PEM)"
      hint="The certificates that the certificate of the source must chain to. It is pinned by its digest."
    >
      <textarea v-bind="slot" v-model="form.rootCertificate" class="input mono" rows="3" />
    </FormField>
    <FormField v-slot="slot" label="Client certificate (PEM)">
      <textarea v-bind="slot" v-model="form.clientCertificate" class="input mono" rows="2" />
    </FormField>
    <FormField
      v-slot="slot"
      label="Client key (PEM)"
      :error="err('clientKey')"
      hint="Without a passphrase. Never shown again."
    >
      <textarea v-bind="slot" v-model="form.clientKey" class="input mono" rows="2" />
    </FormField>
    <div class="row">
      <GateButton
        op="createCdcSource"
        type="submit"
        variant="primary"
        :disabled="save.isPending.value"
        data-testid="src-save"
      >
        Save the source
      </GateButton>
      <button type="button" class="btn" @click="emit('cancel')">Cancel</button>
    </div>
  </form>
</template>
