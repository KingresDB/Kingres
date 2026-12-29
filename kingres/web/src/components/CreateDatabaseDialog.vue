<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// "Create database" with the four groups of settings from the architecture document:
// General, Sharding, Replication and Ledger. Every group says which of its settings can still be
// changed later and which are fixed at creation. Choices, defaults and ranges come from
// GET /database-create-options, so the server (not the panel) decides what is offered.
import PrereqLink from '@/components/PrereqLink.vue'
import { computed, nextTick, reactive, ref, watch } from 'vue'
import DraftNotice from './DraftNotice.vue'
import { noDialogDraft, useDialogDraft } from '@/composables/useDialogDraft'
import { safeText } from '@/lib/safe-text'
import TaskActionDialog from './TaskActionDialog.vue'
import FormField from './FormField.vue'
import QueryBoundary from './QueryBoundary.vue'
import { endpoints } from '@/api/endpoints'
import { keys, useClusterSettings, useDatabaseCreateOptions, useRoles } from '@/api/queries'
import type { DatabaseCreateRequest, Durability, LedgerMode } from '@/api/types'
import { DURABILITY_LABEL, LEDGER_MODE_LABEL } from '@/lib/status'
import { compact, firstError, identifier, integerBetween } from '@/lib/validators'

/** A name to start with: the guide of a mirror opens this dialog for the target it was given. */
const props = withDefaults(defineProps<{ initialName?: string }>(), { initialName: '' })
const emit = defineEmits<{ close: []; done: [name: string] }>()

const options = useDatabaseCreateOptions()
const settings = useClusterSettings()
const roles = useRoles()
const o = computed(() => options.data.value)
const shardingAvailable = computed(() => settings.data.value?.features.sharding ?? true)
const ledgerAvailable = computed(() => settings.data.value?.features.ledger ?? true)

const form = reactive({
  name: props.initialName,
  owner: '',
  encoding: '',
  collation: '',
  connectionLimit: -1,
  sharding: false,
  bucketCount: 128,
  shardingMode: 'row' as 'row' | 'schema' | 'both',
  distributeNewSchemas: false,
  durability: 'sync' as Durability,
  ledgerMode: 'off' as LedgerMode,
  digestInterval: 3600,
})
const submitted = ref(false)
// A link in this dialog (cluster settings) leaves the page: what was typed is kept for the way back (composables/useDialogDraft.ts),
// and the Databases page reopens it. Opened from the guide of a mirror (with a name to start with) nothing is kept: the guide
// itself starts again on the way back, so no page could reopen this dialog.
const draft = props.initialName
  ? noDialogDraft()
  : useDialogDraft('create-database', 'Create database', form)

// Choosing a mode sets the default of "Distribute new schemas automatically": checked for Schemas, unchecked for Rows and Both
// (design shard-phase11.md, 10 and 14.1: a database that mixes kinds must not distribute a schema that was meant to be local).
watch(
  () => form.shardingMode,
  (mode) => {
    form.distributeNewSchemas = mode === 'schema'
  },
)

// Take the defaults from the server once they are known.
function applyDefaults(): void {
  const opts = o.value
  if (!opts) return
  form.encoding = opts.encodings.find((e) => e.isDefault)?.name ?? opts.encodings[0]?.name ?? ''
  form.bucketCount = opts.bucketCount.default
  form.durability = opts.defaultDurability
  form.digestInterval = opts.ledgerDigestIntervalSeconds.default
  // what the server's defaults filled in is the start, not something the person typed
  void nextTick(() => draft.rebase())
}
// A restored form keeps what the person chose; only a form that was left before the choices were known takes them.
watch(
  o,
  () => {
    if (!draft.restored.value || form.encoding === '') applyDefaults()
  },
  { immediate: true },
)
function startOver(): void {
  draft.discard()
  applyDefaults()
}
if (!draft.restored.value) void nextTick(() => draft.rebase())

/** Collations that go with the chosen encoding (`encodings: null` means every encoding). */
const collations = computed(() =>
  (o.value?.collations ?? []).filter(
    (c) => c.encodings === null || c.encodings.includes(form.encoding),
  ),
)
watch(
  [collations, () => form.encoding],
  () => {
    if (!collations.value.some((c) => c.name === form.collation)) {
      form.collation =
        collations.value.find((c) => c.isDefault)?.name ?? collations.value[0]?.name ?? ''
    }
  },
  { immediate: true },
)

const errors = computed(() =>
  compact({
    name:
      form.name === '' && !submitted.value
        ? undefined
        : firstError(form.name, identifier('The name')),
    'general.connectionLimit': firstError<number | null>(
      form.connectionLimit,
      integerBetween('The connection limit', -1, 1_000_000),
    ),
    'sharding.bucketCount':
      form.sharding && form.shardingMode !== 'schema'
        ? firstError<number | null>(
            form.bucketCount,
            integerBetween(
              'The bucket count',
              o.value?.bucketCount.minimum ?? 1,
              o.value?.bucketCount.maximum ?? 4096,
            ),
          )
        : undefined,
    'ledger.digestIntervalSeconds':
      form.ledgerMode !== 'off'
        ? firstError<number | null>(
            form.digestInterval,
            integerBetween(
              'The digest interval',
              o.value?.ledgerDigestIntervalSeconds.minimum ?? 60,
              o.value?.ledgerDigestIntervalSeconds.maximum ?? 86400,
            ),
          )
        : undefined,
  }),
)

function validate(): boolean {
  submitted.value = true
  return Object.keys(errors.value).length === 0
}

function payload(): DatabaseCreateRequest {
  return {
    name: form.name,
    general: {
      ...(form.owner ? { owner: form.owner } : {}),
      encoding: form.encoding,
      ...(form.collation ? { lcCollate: form.collation, lcCtype: form.collation } : {}),
      connectionLimit: form.connectionLimit,
    },
    sharding: {
      enabled: form.sharding,
      ...(form.shardingMode !== 'schema' ? { bucketCount: form.bucketCount } : {}),
      ...(form.sharding && form.shardingMode !== 'row'
        ? { mode: form.shardingMode, distributeNewSchemas: form.distributeNewSchemas }
        : {}),
    },
    replication: { durability: form.durability },
    ledger: { mode: form.ledgerMode, digestIntervalSeconds: form.digestInterval },
  }
}

const start = draft.guard(() => endpoints.createDatabase(payload()))
const errorFor = (field: string, server: Record<string, string>): string | undefined =>
  errors.value[field] ?? server[field]
</script>

<template>
  <TaskActionDialog
    title="Create database"
    confirm-label="Create database"
    wide
    :start="start"
    :validate="validate"
    :invalidate="[keys.databases, keys.ledgerStatus, keys.tasks]"
    @close="emit('close')"
    @done="emit('done', form.name)"
  >
    <template #default="{ fieldErrors }">
      <DraftNotice :show="draft.restored.value" @discard="startOver" />
      <QueryBoundary
        :loading="options.isPending.value"
        :error="options.error.value"
        @retry="options.refetch()"
      >
        <fieldset>
          <legend>General</legend>
          <FormField
            v-slot="slot"
            label="Name"
            :error="errorFor('name', fieldErrors)"
            hint="Lower-case letters, digits and underscore. Cannot be changed later."
            required
          >
            <input
              v-bind="slot"
              v-model="form.name"
              class="input mono"
              autocomplete="off"
              spellcheck="false"
              data-autofocus
            />
          </FormField>
          <FormField v-slot="slot" label="Owner role" hint="Can be changed later. Empty means you.">
            <select v-if="roles.data.value" v-bind="slot" v-model="form.owner">
              <option value="">Me</option>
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
          <div class="form-row">
            <FormField v-slot="slot" label="Encoding" hint="Fixed after creation.">
              <select v-bind="slot" v-model="form.encoding">
                <option v-for="e in o?.encodings" :key="e.name" :value="e.name">
                  {{ safeText(e.name) }}{{ e.isDefault ? ' (default)' : '' }}
                </option>
              </select>
            </FormField>
            <FormField
              v-slot="slot"
              label="Collation"
              hint="Locale for sorting and letter case. Fixed after creation."
            >
              <select v-bind="slot" v-model="form.collation">
                <option v-for="c in collations" :key="c.name" :value="c.name">
                  {{ safeText(c.name) }}{{ c.isDefault ? ' (default)' : '' }}
                </option>
              </select>
            </FormField>
          </div>
          <p class="hint muted" data-testid="locale-note">
            The locale decides how text sorts and which letters upper() and lower() change. C (the
            default) sorts by byte value (A, B, a, b) and changes only ASCII letters; en_US.UTF-8
            sorts by language (a, A, b, B) and also changes accented and non-Latin letters. Every
            server of the cluster needs the locale you choose: a server that does not have it cannot
            make the database (the image has en_US.UTF-8, listed as en_US.utf8; a host may not).
            Text search, pg_trgm and upper() and lower() on non-ASCII text (Persian, for example)
            need a UTF-8 character type: C.utf8 gives it and keeps the byte order of C for sorting.
          </p>
          <FormField
            v-slot="slot"
            label="Connection limit"
            hint="-1 means unlimited. Can be changed later."
            :error="errorFor('general.connectionLimit', fieldErrors)"
          >
            <input
              v-bind="slot"
              v-model.number="form.connectionLimit"
              class="input num"
              type="number"
              min="-1"
            />
          </FormField>
        </fieldset>

        <fieldset>
          <legend>Sharding</legend>
          <label class="check">
            <input v-model="form.sharding" type="checkbox" :disabled="!shardingAvailable" />
            Spread this database over the shard groups
          </label>
          <p v-if="!shardingAvailable" class="hint muted">
            Sharding is not enabled for this cluster. Enable it in
            <PrereqLink :to="{ name: 'settings', hash: '#settings-features' }"
              >cluster settings</PrereqLink
            >
            first.
          </p>
          <p v-else class="hint muted">Sharding can be turned on later, but never off again.</p>
          <fieldset v-if="form.sharding" data-testid="sharding-mode">
            <legend>Shard by</legend>
            <label class="check"
              ><input v-model="form.shardingMode" type="radio" value="row" /> Rows: a table is split
              into buckets by a column.</label
            >
            <label class="check"
              ><input v-model="form.shardingMode" type="radio" value="schema" /> Schemas: each
              schema (a tenant or a service) lives on one server group, and every table in it with
              it.</label
            >
            <label class="check"
              ><input v-model="form.shardingMode" type="radio" value="both" /> Both: choose per
              table or per schema.</label
            >
            <label v-if="form.shardingMode !== 'row'" class="check" data-testid="distribute-new">
              <input v-model="form.distributeNewSchemas" type="checkbox" />
              Distribute new schemas automatically
            </label>
            <p v-if="form.shardingMode !== 'row'" class="hint muted">
              Every schema created in this database is placed on a server group and kept there.
              Tables in it can use any constraint or query. Schemas created by an extension, public
              and system schemas are not distributed.
            </p>
          </fieldset>
          <FormField
            v-if="form.shardingMode !== 'schema'"
            v-slot="slot"
            label="Bucket count"
            :hint="`Default ${o?.bucketCount.default}, from ${o?.bucketCount.minimum} to ${o?.bucketCount.maximum}. Fixed after creation, like the number of vBuckets in Couchbase.`"
            :error="errorFor('sharding.bucketCount', fieldErrors)"
          >
            <input
              v-bind="slot"
              v-model.number="form.bucketCount"
              class="input num"
              type="number"
              :min="o?.bucketCount.minimum"
              :max="o?.bucketCount.maximum"
              :disabled="!form.sharding"
            />
          </FormField>
        </fieldset>

        <fieldset>
          <legend>Replication</legend>
          <FormField
            v-slot="slot"
            label="Durability"
            hint="How a commit waits for standbys. Can be changed later."
          >
            <select v-bind="slot" v-model="form.durability">
              <option v-for="(label, value) in DURABILITY_LABEL" :key="value" :value="value">
                {{ label }}
              </option>
            </select>
          </FormField>
          <p>
            Replica count:
            <strong data-testid="replica-count">{{ o?.replicaCount ?? '-' }}</strong>
            <span class="muted"> (read-only here)</span>
          </p>
          <p class="hint muted">
            The replica count is a cluster setting. Change it in
            <PrereqLink :to="{ name: 'settings', hash: '#settings-replication' }"
              >cluster settings</PrereqLink
            >; a rebalance follows.
          </p>
        </fieldset>

        <fieldset>
          <legend>Ledger</legend>
          <FormField
            v-slot="slot"
            label="Ledger mode"
            hint="Can be turned on later. It cannot be turned off for a table that already has it."
          >
            <select v-bind="slot" v-model="form.ledgerMode" :disabled="!ledgerAvailable">
              <option v-for="(label, value) in LEDGER_MODE_LABEL" :key="value" :value="value">
                {{ label }}
              </option>
            </select>
          </FormField>
          <p v-if="!ledgerAvailable" class="hint muted">
            The ledger is not enabled for this cluster. Enable it in
            <PrereqLink :to="{ name: 'settings', hash: '#settings-features' }"
              >cluster settings</PrereqLink
            >
            first.
          </p>
          <FormField
            v-slot="slot"
            label="Digest interval (seconds)"
            :hint="`${o?.ledgerDigestIntervalSeconds.minimum} to ${o?.ledgerDigestIntervalSeconds.maximum}. Can be changed later.`"
            :error="errorFor('ledger.digestIntervalSeconds', fieldErrors)"
          >
            <input
              v-bind="slot"
              v-model.number="form.digestInterval"
              class="input num"
              type="number"
              :min="o?.ledgerDigestIntervalSeconds.minimum"
              :max="o?.ledgerDigestIntervalSeconds.maximum"
              :disabled="form.ledgerMode === 'off'"
            />
          </FormField>
        </fieldset>
      </QueryBoundary>
    </template>
  </TaskActionDialog>
</template>
