<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// "Adopt database" (issue 59, ADR 0070): registers a database that SQL made with the control plane. Three steps in one dialog:
//   1. the preflight (the checks, the refusals first, each with what to do and the servers it concerns),
//   2. the choices (the ledger, the durability, the owner, and the acknowledgement of each warning),
//   3. the typed name of the database, then the task.
// Nothing is moved and no database is created on any server; the dialog says so. There is no way back in this release.
import { computed, reactive, watch } from 'vue'
import TaskActionDialog from './TaskActionDialog.vue'
import FormField from './FormField.vue'
import QueryBoundary from './QueryBoundary.vue'
import SafeName from './SafeName.vue'
import { endpoints } from '@/api/endpoints'
import { keys, useDatabaseAdoption, useRoles } from '@/api/queries'
import type { AdoptDatabaseRequest, AdoptionCheck, Durability } from '@/api/types'
import { DURABILITY_LABEL } from '@/lib/status'
import { safeText } from '@/lib/safe-text'

const props = defineProps<{ name: string }>()
const emit = defineEmits<{ close: []; done: [name: string] }>()

const pre = useDatabaseAdoption(() => props.name)
const roles = useRoles()
const data = computed(() => pre.data.value)
const form = reactive({
  ledger: 'off' as 'off' | 'optIn',
  digestInterval: 3600,
  durability: '' as '' | Durability,
  owner: '',
  ack: {} as Record<string, boolean>,
})

const SEVERITY_LABEL = {
  refuse: 'Refuses',
  warn: 'Needs your acknowledgement',
  info: 'For your information',
} as const
const groups = computed(() =>
  (['refuse', 'warn', 'info'] as const)
    .map((severity) => ({
      severity,
      label: SEVERITY_LABEL[severity],
      checks: (data.value?.checks ?? []).filter((c) => c.severity === severity),
    }))
    .filter((g) => g.checks.length > 0),
)
const hasLedger = computed(() => data.value?.detected.ledger.present === true)
const customDurability = computed(() => data.value?.detected.durability === null)
const warnings = computed(() => (data.value?.checks ?? []).filter((c) => c.severity === 'warn'))

// A database that already has the ledger must say optIn: the extension cannot be removed.
watch(
  hasLedger,
  (present) => {
    if (present) form.ledger = 'optIn'
  },
  { immediate: true },
)

const unacknowledged = computed(() =>
  warnings.value
    // the warning about a custom durability is answered by naming a durability; it is not acknowledged
    .filter((w) => !(w.code === 'durability_custom' && form.durability !== ''))
    .filter((w) => !form.ack[w.code]),
)
const blocked = computed(() => {
  if (!data.value) return 'The checks are not read yet.'
  if (!data.value.adoptable)
    return 'A check refuses the adoption; nothing can be adopted until it is resolved.'
  if (customDurability.value && form.durability === '')
    return 'Choose a durability: synchronous_commit of the database is none of the three levels.'
  if (unacknowledged.value.length > 0) return 'Acknowledge each warning to go on.'
  if (digestError.value) return digestError.value
  return ''
})
// An emptied field holds '' (`v-model.number`): it is not a digest interval, and the contract takes 60 to 86400.
const digestError = computed(() =>
  form.ledger === 'optIn' &&
  !(
    typeof form.digestInterval === 'number' &&
    Number.isInteger(form.digestInterval) &&
    form.digestInterval >= 60 &&
    form.digestInterval <= 86400
  )
    ? 'The digest interval is a whole number of seconds from 60 to 86400.'
    : '',
)

function payload(): AdoptDatabaseRequest {
  return {
    confirm: props.name,
    ...(form.owner ? { general: { owner: form.owner } } : {}),
    ledger: {
      mode: form.ledger,
      ...(form.ledger === 'optIn' ? { digestIntervalSeconds: form.digestInterval } : {}),
    },
    ...(form.durability ? { replication: { durability: form.durability } } : {}),
    acknowledge: warnings.value.filter((w) => form.ack[w.code]).map((w) => w.code),
  }
}
const start = () => endpoints.adoptDatabase(props.name, payload())
const where = (c: AdoptionCheck): string =>
  c.servers && c.servers.length > 0 ? ` (${c.servers.join(', ')})` : ''
</script>

<template>
  <TaskActionDialog
    title="Adopt database"
    confirm-label="Adopt database"
    wide
    :start="start"
    :type-to-confirm="name"
    :confirm-disabled="blocked !== ''"
    :invalidate="[keys.databases, keys.unmanagedDatabases]"
    @close="emit('close')"
    @done="emit('done', name)"
  >
    <QueryBoundary :loading="pre.isPending.value" :error="pre.error.value" @retry="pre.refetch()">
      <p data-testid="adopt-consequence">
        Adopting <SafeName :value="name" /> registers it with the control plane, so that its
        settings, the approximate aggregates and the table ledger work on it.
        <strong>No data is moved and no database is created on any server.</strong> There is no way
        back in this release: the registration is removed only by dropping the database through the
        control plane.
      </p>

      <fieldset>
        <legend>1. What was found</legend>
        <p v-if="data?.adoptable" class="notice tone-ok" data-testid="adopt-adoptable">
          No check refuses this adoption.
        </p>
        <p v-else class="notice tone-danger" role="alert" data-testid="adopt-refused">
          The database cannot be adopted yet. Resolve each refusal below and look again.
        </p>
        <div v-for="g in groups" :key="g.severity" :data-testid="`adopt-${g.severity}`">
          <h4>{{ g.label }}</h4>
          <ul>
            <li v-for="c in g.checks" :key="c.code + (c.object ?? '')">
              <code>{{ safeText(c.code) }}</code><span v-if="c.object">
                <SafeName :value="c.object" /></span
              >{{ where(c) }}: {{ safeText(c.message) }}
              <label
                v-if="g.severity === 'warn' && !(c.code === 'durability_custom')"
                class="check"
              >
                <input v-model="form.ack[c.code]" type="checkbox" :data-testid="`ack-${c.code}`" />
                I accept this
              </label>
            </li>
          </ul>
        </div>
        <p v-if="data" class="hint muted" data-testid="adopt-detected">
          Owner <SafeName :value="data.detected.owner" />, {{ data.detected.encoding }},
          {{ data.detected.localeProvider }} locale. On:
          {{ data.detected.existsOn.join(', ') || '-' }}.
          <template v-if="data.detected.missingOn.length > 0">
            Missing on: {{ data.detected.missingOn.join(', ') }} (it stays missing).</template
          >
        </p>
      </fieldset>

      <fieldset v-if="data?.adoptable">
        <legend>2. Choices</legend>
        <FormField
          v-slot="slot"
          label="Ledger"
          :hint="
            hasLedger
              ? 'The database has the ledger already: its chain is kept, and the mode must be Opt-in.'
              : 'Opt-in installs kingres_ledger and starts a chain now; no table is put under ledger control. The extension adds event triggers, cannot be removed, and the database can then no longer be cloned.'
          "
        >
          <select
            v-bind="slot"
            v-model="form.ledger"
            :disabled="hasLedger"
            data-testid="adopt-ledger"
          >
            <option value="off">Off</option>
            <option value="optIn">Opt-in</option>
          </select>
        </FormField>
        <FormField
          v-if="form.ledger === 'optIn'"
          v-slot="slot"
          label="Digest interval (seconds)"
          hint="60 to 86400."
          :error="digestError || undefined"
        >
          <input
            v-bind="slot"
            v-model.number="form.digestInterval"
            class="input num"
            type="number"
            min="60"
            max="86400"
          />
        </FormField>
        <FormField
          v-slot="slot"
          label="Durability"
          :hint="
            customDurability
              ? 'Required: synchronous_commit of the database is none of the three levels.'
              : 'Empty keeps what the database has.'
          "
        >
          <select v-bind="slot" v-model="form.durability" data-testid="adopt-durability">
            <option value="">{{ customDurability ? 'Choose' : 'Keep' }}</option>
            <option v-for="(label, value) in DURABILITY_LABEL" :key="value" :value="value">
              {{ label }}
            </option>
          </select>
        </FormField>
        <FormField
          v-slot="slot"
          label="Owner role"
          hint="Empty keeps the owner. The role must exist on every server."
        >
          <select
            v-if="roles.data.value"
            v-bind="slot"
            v-model="form.owner"
            data-testid="adopt-owner"
          >
            <option value="">Keep</option>
            <option
              v-for="r in roles.data.value.items.filter((x) => x.canLogin)"
              :key="r.name"
              :value="r.name"
            >
              {{ safeText(r.name) }}
            </option>
          </select>
          <input v-else v-bind="slot" v-model="form.owner" class="input mono" />
        </FormField>
      </fieldset>

      <p v-if="blocked" class="hint muted" data-testid="adopt-blocked">{{ blocked }}</p>
      <p class="hint muted">3. Type the name of the database below to confirm.</p>
    </QueryBoundary>
  </TaskActionDialog>
</template>
