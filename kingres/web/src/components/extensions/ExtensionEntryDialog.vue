<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// One extension of the registry in full (GET /extensions/{name}, kingres_readonly): what it is, its status and the reason when it is refused, the versions it bundles,
// the library it needs in the preload list, the extensions it requires, the features it locks or needs free, its limits and notes. Read-only: the switches are in the
// Extensions tab of a database. Every text from the registry goes through SafeName.
import { useQuery } from '@tanstack/vue-query'
import AppDialog from '../AppDialog.vue'
import QueryBoundary from '../QueryBoundary.vue'
import SafeName from '../SafeName.vue'
import ExtensionChip from './ExtensionChip.vue'
import { endpoints } from '@/api/endpoints'

const props = defineProps<{ name: string }>()
const emit = defineEmits<{ close: [] }>()
const entry = useQuery({
  queryKey: ['extensions', 'entry', props.name] as const,
  queryFn: () => endpoints.getExtensionCatalogEntry(props.name),
})
const list = (xs: readonly string[] | undefined): string =>
  xs && xs.length ? xs.join(', ') : 'none'
</script>

<template>
  <AppDialog :title="`Extension ${name}`" wide @close="emit('close')">
    <QueryBoundary
      :loading="entry.isPending.value"
      :error="entry.error.value"
      @retry="entry.refetch()"
    >
      <div v-if="entry.data.value" class="stack" data-testid="extension-entry">
        <p><SafeName :value="entry.data.value.summary" kind="text" :max="300" multiline /></p>
        <p v-if="entry.data.value.description" class="muted">
          <SafeName :value="entry.data.value.description" kind="text" :max="2000" multiline />
        </p>
        <dl class="kv">
          <dt>Status</dt>
          <dd data-testid="extension-entry-status">{{ entry.data.value.status }}</dd>
          <template v-if="entry.data.value.reason">
            <dt>Why</dt>
            <dd data-testid="extension-entry-reason">
              <SafeName :value="entry.data.value.reason" kind="text" :max="400" multiline />
              <span v-if="entry.data.value.sqlState" class="muted mono">
                {{ entry.data.value.sqlState }}</span
              >
            </dd>
          </template>
          <dt>Placement</dt>
          <dd>{{ entry.data.value.placement }}</dd>
          <dt>Versions</dt>
          <dd>
            <template v-if="entry.data.value.versions.length === 0">none (not bundled)</template>
            <template v-else>
              <span v-for="v in entry.data.value.versions" :key="v.major" class="row">
                PostgreSQL {{ v.major }}: {{ v.defaultVersion }}
              </span>
            </template>
          </dd>
          <dt>Tested version</dt>
          <dd>{{ entry.data.value.testedVersion ?? '-' }}</dd>
          <dt>Bundled</dt>
          <dd>{{ entry.data.value.bundled ? 'Yes' : 'No' }}</dd>
          <dt>Schema</dt>
          <dd>{{ entry.data.value.schema ?? 'any' }}</dd>
          <dt>Preload library</dt>
          <dd>
            {{ list(entry.data.value.preloadLibraries) }}
            <span v-if="entry.data.value.needsPreload" class="muted"
              >(must be loaded on every server first)</span
            >
          </dd>
          <dt>Requires</dt>
          <dd>{{ list(entry.data.value.requires) }}</dd>
          <dt>Locks features</dt>
          <dd>{{ list(entry.data.value.locks) }}</dd>
          <dt>Needs free</dt>
          <dd>{{ list(entry.data.value.needsFree) }}</dd>
          <dt>Who may install it</dt>
          <dd>{{ entry.data.value.trustedOk ? 'A database owner' : 'A superuser' }}</dd>
          <dt>Network</dt>
          <dd>{{ entry.data.value.network ? 'Calls out to the network' : 'No' }}</dd>
          <dt>Compatibility</dt>
          <dd><ExtensionChip :compatibility="entry.data.value.compatibility" /></dd>
        </dl>
        <template v-if="entry.data.value.limits.length">
          <h3>Limits</h3>
          <ul class="stack" data-testid="extension-entry-limits">
            <li v-for="(l, i) in entry.data.value.limits" :key="i" class="notice tone-warn">
              <span aria-hidden="true">&#9650;</span>
              <span><SafeName :value="l" kind="text" :max="300" multiline /></span>
            </li>
          </ul>
        </template>
        <template v-if="entry.data.value.notes && entry.data.value.notes.length">
          <h3>Notes</h3>
          <ul class="plain">
            <li v-for="(n, i) in entry.data.value.notes" :key="i">
              <SafeName :value="n" kind="text" :max="400" multiline />
            </li>
          </ul>
        </template>
      </div>
    </QueryBoundary>
    <template #footer>
      <button type="button" class="btn btn-primary" @click="emit('close')">Close</button>
    </template>
  </AppDialog>
</template>
