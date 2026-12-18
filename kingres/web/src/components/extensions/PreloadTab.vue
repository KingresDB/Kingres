<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The preload list of the cluster (contract 0.35.0): the fixed libraries of KingresDB (locked), then the extra libraries in the
// registry's order, and what every server runs. Adding or removing a library shows the restart plan first (from the plan
// operation: standbys first when adding, primaries first when removing) and asks for a confirmation; a library whose files are
// missing on a server is listed, disabled, with the server. The plan operation is about a database, so the plan of a library is
// asked for through the first database that exists.
import { computed, ref } from 'vue'
import TableWrap from '../TableWrap.vue'
import QueryBoundary from '../QueryBoundary.vue'
import PartialNotice from '../PartialNotice.vue'
import ProblemNotice from '../ProblemNotice.vue'
import GateButton from '../GateButton.vue'
import SafeName from '../SafeName.vue'
import TaskActionDialog from '../TaskActionDialog.vue'
import PreloadChangeDialog from './PreloadChangeDialog.vue'
import { endpoints } from '@/api/endpoints'
import { keys, useExtensionCatalog, useExtensionPackages, usePreloadLibraries } from '@/api/queries'
import { completenessOf } from '@/lib/partial'
import { useCompletenessAnnouncement } from '@/composables/useCompletenessAnnouncement'
import type { ExtensionCatalogEntry, PreloadInstanceState, PreloadPlan } from '@/api/types'

const preload = usePreloadLibraries()
const catalog = useExtensionCatalog()
const packages = useExtensionPackages()
const completeness = computed(() => completenessOf(preload.data.value))
useCompletenessAnnouncement(completeness, 'preload list')

const extra = computed(() => preload.data.value?.extra ?? [])

/** The instances of a server that are not as the list is (a standby that runs the old list, a copy that is still being made), the ones to show under it. */
const behind = (instances: PreloadInstanceState[]): PreloadInstanceState[] =>
  instances.filter((i) => i.state !== 'running' || i.pendingRestart)
const instanceText = (i: PreloadInstanceState): string => {
  if (i.state === 'copying') return 'being copied'
  if (i.state === 'unknown') return 'cannot be read'
  if (i.state === 'stopped') return 'stopped'
  return 'runs another list than its file: restart pending'
}

/** The libraries of the registry that can be added: not in the list yet, with why one cannot be. */
const candidates = computed(() => {
  const out: { library: string; entry: ExtensionCatalogEntry; missingOn: string[] }[] = []
  for (const e of catalog.data.value?.items ?? []) {
    if (e.status === 'refused') continue
    for (const library of e.preloadLibraries) {
      if (extra.value.includes(library)) continue
      const missingOn = (packages.data.value?.items ?? [])
        .filter((s) => s.extensions.find((x) => x.name === e.name)?.libraryPresent === false)
        .map((s) => s.serverId)
      out.push({ library, entry: e, missingOn })
    }
  }
  return out
})
const entryOf = (library: string): ExtensionCatalogEntry | undefined =>
  catalog.data.value?.items.find((e) => e.preloadLibraries.includes(library))

const change = ref<{
  library: string
  direction: 'add' | 'remove'
  libraries: string[]
  plan: PreloadPlan
} | null>(null)
const planError = ref<unknown>(null)
const planning = ref<string | null>(null)
const checking = ref(false)

/** The whole list after the change: the registry's rank orders the extra libraries. */
function listAfter(library: string, direction: 'add' | 'remove'): string[] {
  return direction === 'add'
    ? [...extra.value, library].sort(rank)
    : extra.value.filter((l) => l !== library)
}

/** Asks what the change would do (read-only, no database needed), then opens the dialog with the plan. */
async function open(library: string, direction: 'add' | 'remove'): Promise<void> {
  planError.value = null
  planning.value = library
  try {
    const libraries = listAfter(library, direction)
    const plan = await endpoints.planPreloadLibraries({ libraries })
    change.value = { library, direction, libraries, plan }
  } catch (error) {
    planError.value = error
  } finally {
    planning.value = null
  }
}
function rank(a: string, b: string): number {
  const r = (l: string) => entryOf(l)?.preloadRank ?? 1000
  return r(a) - r(b)
}
</script>

<template>
  <div class="stack-lg" data-testid="preload-tab">
    <PartialNotice
      :completeness="completeness"
      consequence="What these servers run is not shown."
    />
    <QueryBoundary
      :loading="preload.isPending.value"
      :error="preload.error.value"
      @retry="preload.refetch()"
    >
      <section v-if="preload.data.value" aria-labelledby="pl-list-h" class="stack">
        <div class="row-between">
          <h2 id="pl-list-h">Preload libraries</h2>
          <GateButton
            op="checkPreloadLibraries"
            small
            data-testid="preload-check"
            @click="checking = true"
          >
            Check on every server
          </GateButton>
        </div>
        <ol class="libs" data-testid="preload-list">
          <li v-for="l in preload.data.value.fixed" :key="l" data-testid="preload-fixed">
            <code><SafeName :value="l" :max="60" /></code>
            <span class="badge tone-neutral">Fixed: part of KingresDB</span>
          </li>
          <li v-for="l in preload.data.value.extra" :key="l" data-testid="preload-extra">
            <code><SafeName :value="l" :max="60" /></code>
            <span class="badge tone-info">Order {{ entryOf(l)?.preloadRank ?? '-' }}</span>
            <GateButton
              op="setPreloadLibraries"
              small
              variant="danger"
              :disabled="planning !== null"
              :data-testid="`remove-${l}`"
              @click="open(l, 'remove')"
            >
              Remove
            </GateButton>
          </li>
        </ol>
        <p class="muted">
          The order of the extra libraries is the registry's rank; it cannot be changed by hand.
        </p>
        <ProblemNotice v-if="planError" :error="planError" />

        <h3>Servers</h3>
        <TableWrap>
          <table class="table" data-testid="preload-servers">
            <caption class="sr-only">
              Preload list per server
            </caption>
            <thead>
              <tr>
                <th scope="col">Server</th>
                <th scope="col">Running</th>
                <th scope="col">State</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="s in preload.data.value.servers" :key="s.serverId">
                <th scope="row"><SafeName :value="s.serverId" :max="60" /></th>
                <td class="mono">
                  <SafeName :value="s.running.join(', ')" kind="text" :max="300" multiline />
                </td>
                <td>
                  <span v-if="s.pendingRestart" class="badge tone-warn">Pending restart</span>
                  <span v-else-if="s.differs" class="badge tone-warn">Differs from the list</span>
                  <span v-else class="badge tone-ok"
                    ><span aria-hidden="true">&#10003;</span> Same list</span
                  >
                  <ul
                    v-if="behind(s.instances).length > 0"
                    class="muted"
                    :data-testid="`preload-instances-${s.serverId}`"
                  >
                    <li v-for="i in behind(s.instances)" :key="i.instanceId">
                      Instance {{ i.instanceId }} ({{ i.role }}, group {{ i.shardGroupId }}):
                      {{ instanceText(i) }}
                    </li>
                  </ul>
                </td>
              </tr>
            </tbody>
          </table>
        </TableWrap>

        <h3>Add a library</h3>
        <p v-if="candidates.length === 0" class="muted">Every registry library is in the list.</p>
        <TableWrap v-else>
          <table class="table" data-testid="preload-candidates">
            <caption class="sr-only">
              Libraries that can be added
            </caption>
            <thead>
              <tr>
                <th scope="col">Library</th>
                <th scope="col">Extension</th>
                <th scope="col"><span class="sr-only">Action</span></th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="c in candidates" :key="c.library">
                <th scope="row">
                  <code><SafeName :value="c.library" :max="60" /></code>
                </th>
                <td><SafeName :value="c.entry.name" :max="80" /></td>
                <td>
                  <GateButton
                    op="setPreloadLibraries"
                    small
                    :disabled="planning !== null"
                    :blocked-reason="
                      c.missingOn.length > 0 ? `Missing on server ${c.missingOn.join(', ')}.` : ''
                    "
                    :data-testid="`add-${c.library}`"
                    @click="open(c.library, 'add')"
                  >
                    Add (restart needed)
                  </GateButton>
                  <p
                    v-if="c.missingOn.length > 0"
                    class="muted"
                    :data-testid="`missing-${c.library}`"
                  >
                    Missing on server <SafeName :value="c.missingOn.join(', ')" :max="200" />:
                    install the extension's package there first.
                  </p>
                </td>
              </tr>
            </tbody>
          </table>
        </TableWrap>
      </section>
    </QueryBoundary>
  </div>

  <PreloadChangeDialog
    v-if="change"
    :libraries="change.libraries"
    :library="change.library"
    :direction="change.direction"
    :plan="change.plan"
    @close="change = null"
  />
  <TaskActionDialog
    v-if="checking"
    title="Check the preload libraries"
    confirm-label="Check"
    :start="() => endpoints.checkPreloadLibraries({ libraries: extra })"
    :invalidate="[keys.preload]"
    @close="checking = false"
  >
    <p>
      Every server checks that the files of the libraries in the list are there, that they are the
      tested build, and that a scratch instance starts with the list. Nothing is written and nothing
      restarts.
    </p>
  </TaskActionDialog>
</template>

<style scoped>
.libs {
  list-style: none;
  margin: 0;
  padding: 0;
  display: grid;
  gap: var(--s-2);
}
.libs li {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--s-2);
}
</style>
