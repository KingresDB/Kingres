<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The registry of the cluster (contract 0.35.0): every extension KingresDB knows, with its status (supported, local only, or
// refused with the reason), classes, placement, the versions it bundles and the state of its files on every server (the digest
// check: verified, files changed, missing). The switches are per database (the Extensions tab of a database); this page only
// reads, so the role `kingres_readonly` can open it.
import { computed, ref } from 'vue'
import TableWrap from '../TableWrap.vue'
import QueryBoundary from '../QueryBoundary.vue'
import PartialNotice from '../PartialNotice.vue'
import SafeName from '../SafeName.vue'
import ExtensionChip from './ExtensionChip.vue'
import ExtensionAbout from './ExtensionAbout.vue'
import ExtensionEntryDialog from './ExtensionEntryDialog.vue'
import { useExtensionCatalog, useExtensionPackages } from '@/api/queries'
import {
  OVERLAP_LABEL,
  DIGEST_LABEL,
  DIGEST_TONE,
  worstDigest,
  type DigestState,
} from '@/lib/extensions'
import { completenessOf } from '@/lib/partial'
import { useCompletenessAnnouncement } from '@/composables/useCompletenessAnnouncement'
import type { ExtensionCatalogEntry } from '@/api/types'

const catalog = useExtensionCatalog()
const packages = useExtensionPackages()
const completeness = computed(() => completenessOf(packages.data.value))
useCompletenessAnnouncement(completeness, 'extension files')

/** The extension whose entry is open (read-only). */
const detail = ref<string | null>(null)
const search = ref('')
const status = ref<'' | ExtensionCatalogEntry['status']>('')
const shown = computed(() =>
  (catalog.data.value?.items ?? []).filter(
    (e) =>
      (status.value === '' || e.status === status.value) &&
      (search.value.trim() === '' ||
        `${e.name} ${e.summary} ${e.description}`
          .toLowerCase()
          .includes(search.value.trim().toLowerCase())),
  ),
)

const STATUS = {
  supported: { tone: 'ok', icon: '✓', label: 'Supported' },
  localOnly: { tone: 'info', icon: '●', label: 'Local tables only' },
  refused: { tone: 'danger', icon: '✖', label: 'Refused' },
} as const
const CLASS_LABEL: Record<string, string> = {
  pureTypes: 'Types and functions',
  indexMethods: 'Index methods',
  preload: 'Needs preload',
  hooks: 'Hooks',
  logicalDecoding: 'Logical decoding',
  conflicting: 'Conflicting',
  workers: 'Background workers',
}
const PLACEMENT_LABEL = {
  everywhere: 'Every node',
  mapGroup: 'Map group only',
  perNode: 'Per node',
} as const

/** The state of an extension's files over the servers that answered. */
function filesOf(name: string): DigestState {
  const rows = (packages.data.value?.items ?? []).map((s) =>
    s.extensions.find((x) => x.name === name),
  )
  const found = rows.filter((x) => x !== undefined)
  return worstDigest(found.map((x) => x.digestState))
}
</script>

<template>
  <div class="stack" data-testid="cluster-catalogue">
    <p class="muted">
      Every extension here is a bundled, tested build. Turn one on or off in the Extensions tab of a
      database.
    </p>
    <PartialNotice
      :completeness="completeness"
      consequence="The state of the files on these servers is not shown."
    />
    <div class="form-row">
      <div class="field">
        <label for="ext-search">Search</label>
        <input id="ext-search" v-model="search" class="input" type="search" />
      </div>
      <div class="field">
        <label for="ext-status">Status</label>
        <select id="ext-status" v-model="status">
          <option value="">Any</option>
          <option value="supported">Supported</option>
          <option value="localOnly">Local tables only</option>
          <option value="refused">Refused</option>
        </select>
      </div>
    </div>
    <QueryBoundary
      :loading="catalog.isPending.value"
      :error="catalog.error.value"
      :empty="shown.length === 0"
      empty-title="No extension matches"
      @retry="catalog.refetch()"
    >
      <TableWrap>
        <table class="table" data-testid="registry-table">
          <caption class="sr-only">
            Extension registry
          </caption>
          <thead>
            <tr>
              <th scope="col">Extension</th>
              <th scope="col">Status</th>
              <th scope="col">Classes and placement</th>
              <th scope="col">Versions</th>
              <th scope="col">Files on the servers</th>
              <th scope="col">Compatibility</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="e in shown" :key="e.name" :data-testid="`reg-${e.name}`">
              <th scope="row" class="name-cell">
                <code><SafeName :value="e.name" :max="80" /></code>
                <p class="muted summary">
                  <SafeName :value="e.summary" kind="text" :max="200" multiline />
                </p>
                <ExtensionAbout
                  :name="e.name"
                  :description="e.description"
                  :conflicts="e.extensionConflicts"
                />
                <button
                  type="button"
                  class="btn-link"
                  :aria-label="`Details of ${e.name}`"
                  :data-testid="`reg-detail-${e.name}`"
                  @click="detail = e.name"
                >
                  Details
                </button>
              </th>
              <td>
                <span class="badge" :class="`tone-${STATUS[e.status].tone}`">
                  <span aria-hidden="true">{{ STATUS[e.status].icon }}</span>
                  {{ STATUS[e.status].label }}
                </span>
                <p v-if="e.overlaps" class="muted summary" data-testid="overlaps">
                  Overlaps {{ OVERLAP_LABEL[e.overlaps] ?? e.overlaps }}
                </p>
                <p v-if="e.reason" class="reason" data-testid="refusal-reason">
                  <SafeName :value="e.reason" kind="text" :max="300" multiline />
                  <span v-if="e.sqlState" class="muted mono"> {{ e.sqlState }}</span>
                </p>
              </td>
              <td>
                <span v-for="c in e.classes" :key="c" class="badge tone-neutral">{{
                  CLASS_LABEL[c] ?? c
                }}</span>
                <p class="muted summary">{{ PLACEMENT_LABEL[e.placement] }}</p>
              </td>
              <td>
                <template v-if="e.status === 'refused'">-</template>
                <ul v-else class="versions">
                  <li v-for="v in e.versions" :key="v.major">
                    PostgreSQL {{ v.major }}: {{ v.defaultVersion }}
                  </li>
                </ul>
              </td>
              <td>
                <span v-if="e.status === 'refused'" class="muted">Not bundled</span>
                <span
                  v-else
                  class="badge"
                  :class="`tone-${DIGEST_TONE[filesOf(e.name)]}`"
                  :data-testid="`files-${e.name}`"
                >
                  {{ DIGEST_LABEL[filesOf(e.name)] }}
                </span>
              </td>
              <td><ExtensionChip :compatibility="e.compatibility" /></td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
    </QueryBoundary>
    <ExtensionEntryDialog v-if="detail !== null" :name="detail" @close="detail = null" />
  </div>
</template>

<style scoped>
.name-cell {
  font-weight: 400;
  text-align: left;
}
.summary {
  margin: var(--s-1) 0;
}
.reason {
  margin: var(--s-1) 0 0;
  font-size: var(--fs-sm);
}
.versions {
  margin: 0;
  padding-left: 1.1em;
}
</style>
