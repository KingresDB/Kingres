<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The backup settings that one server has of its own (contract 0.49.0, getServerBackupSettings and setServerBackupSettings): the push parallelism, the read rate of a backup
// taken on that server, and the memory and the reserve of a scratch restore on it. A field that is left empty means "the cluster value"; saving sends a number for a field that
// has one and null for a field that had an override and was emptied, which removes it. A server that is down takes the change when it is back.
import { computed, reactive, ref, watch } from 'vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import FormField from '@/components/FormField.vue'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import SafeName from '@/components/SafeName.vue'
import { endpoints } from '@/api/endpoints'
import { describeProblem } from '@/api/problem'
import { keys, useServers } from '@/api/queries'

const FIELDS = [
  {
    id: 'pushParallelism',
    label: 'Parts of an upload in flight',
    hint: 'Parts of an upload to a bucket that are sent at once, 1 to 8.',
    min: 1,
    max: 8,
  },
  {
    id: 'rateLimitMegabytesPerSecond',
    label: 'Read rate of a backup (MB/s)',
    hint: 'The rate at which a backup taken on this server reads, 0 to 10000. 0 means no limit.',
    min: 0,
    max: 10000,
  },
  {
    id: 'scratchMemoryMegabytes',
    label: 'Memory of a scratch restore (MB)',
    hint: 'What a test restore or a restore of a table gets on this server, 128 to 65536.',
    min: 128,
    max: 65536,
  },
  {
    id: 'scratchReservePercent',
    label: 'Free space a restore leaves (%)',
    hint: 'The share of the file system that a restore must leave free on this server, 5 to 50.',
    min: 5,
    max: 50,
  },
] as const
type FieldId = (typeof FIELDS)[number]['id']

const client = useQueryClient()
const servers = useServers()
const server = ref('')
watch(
  () => servers.data.value?.items,
  (items) => {
    if (items && !items.some((s) => s.id === server.value)) server.value = items[0]?.id ?? ''
  },
  { immediate: true },
)
const current = useQuery({
  queryKey: computed(() => [...keys.backup, 'server-settings', server.value]),
  queryFn: () => endpoints.getServerBackupSettings(server.value),
  enabled: computed(() => server.value !== ''),
})
const form = reactive<Record<FieldId, string>>({
  pushParallelism: '',
  rateLimitMegabytesPerSecond: '',
  scratchMemoryMegabytes: '',
  scratchReservePercent: '',
})
const errors = ref<Record<string, string>>({})
watch(
  () => current.data.value,
  (d) => {
    if (!d) return
    for (const f of FIELDS)
      form[f.id] = d.overrides[f.id] === undefined ? '' : String(d.overrides[f.id])
    errors.value = {}
  },
  { immediate: true },
)

const save = useMutation({
  mutationFn: () => {
    const had = current.data.value?.overrides ?? {}
    const body: Record<string, number | null> = {}
    for (const f of FIELDS) {
      const raw = form[f.id].trim()
      if (raw !== '') body[f.id] = Number(raw)
      else if (had[f.id] !== undefined) body[f.id] = null
    }
    return endpoints.setServerBackupSettings(server.value, body)
  },
  onSuccess: async (saved) => {
    // the answer is what the server has now: the next save reads what to remove from it
    client.setQueryData([...keys.backup, 'server-settings', saved.serverId], saved)
    await client.invalidateQueries({ queryKey: keys.backup })
  },
})
const serverErrors = computed(() =>
  save.error.value ? describeProblem(save.error.value).fieldErrors : {},
)
const errorFor = (f: FieldId): string | undefined =>
  errors.value[f] ?? serverErrors.value[`/${f}`] ?? serverErrors.value[f]

function submit(): void {
  save.reset()
  errors.value = {}
  for (const f of FIELDS) {
    const raw = form[f.id].trim()
    if (raw === '') continue
    const n = Number(raw)
    if (!Number.isInteger(n) || n < f.min || n > f.max)
      errors.value[f.id] = `Give a whole number from ${f.min} to ${f.max}, or leave it empty.`
  }
  if (Object.keys(errors.value).length === 0) save.mutate()
}
</script>

<template>
  <section class="stack" data-testid="server-settings" aria-labelledby="server-settings-title">
    <h3 id="server-settings-title">Settings of one server</h3>
    <p class="muted">
      A server can have its own value of four settings. A field that is left empty uses the value of
      the cluster. A change reaches the server at once; a server that is down takes it when it is
      back.
    </p>
    <p v-if="servers.isPending.value" role="status">Reading the servers.</p>
    <ProblemNotice v-else-if="servers.error.value" :error="servers.error.value" />
    <form
      v-else
      class="stack"
      novalidate
      data-testid="server-settings-form"
      @submit.prevent="submit"
    >
      <FormField v-slot="slot" label="Server">
        <select v-bind="slot" v-model="server" class="input" data-testid="server-settings-server">
          <option v-for="s in servers.data.value?.items ?? []" :key="s.id" :value="s.id">
            {{ s.id }}
          </option>
        </select>
      </FormField>
      <ProblemNotice v-if="current.error.value" :error="current.error.value" />
      <template v-else>
        <FormField
          v-for="f in FIELDS"
          :key="f.id"
          v-slot="slot"
          :label="f.label"
          :hint="`${f.hint} The server runs with ${current.data.value?.effective[f.id] ?? '…'}.`"
          :error="errorFor(f.id)"
        >
          <input
            v-bind="slot"
            v-model="form[f.id]"
            class="input"
            inputmode="numeric"
            autocomplete="off"
            placeholder="the cluster value"
          />
        </FormField>
        <ProblemNotice v-if="save.error.value" :error="save.error.value" />
        <p v-if="save.isSuccess.value" class="tone-ok notice" role="status">
          <span aria-hidden="true">&#10003;</span> Saved for <SafeName :value="server" :max="60" />.
        </p>
        <div class="row">
          <GateButton
            op="setServerBackupSettings"
            type="submit"
            variant="primary"
            :disabled="save.isPending.value || !current.data.value"
            >Save for this server</GateButton
          >
        </div>
      </template>
    </form>
  </section>
</template>
