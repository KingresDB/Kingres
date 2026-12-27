<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The Extensions tab of a database (contract 0.35.0, phase 15): the registry as a list of switches. Every change is planned first
// with the read-only `planDatabaseExtensionSwitch`; a plan with blockers, destructive effects (turning off), locks or restarts opens
// a dialog that asks for confirmation, a plain one is applied at once and its task is followed below the table. A switch is
// disabled, with the reason and the remedy, when the server names a blocker (a feature in use, dependents, a missing package,
// an unloaded library); nothing here offers a cascade or a way around a refusal. The server is the guard.
import { computed, ref } from 'vue'
import { useMutation } from '@tanstack/vue-query'
import TableWrap from '../TableWrap.vue'
import QueryBoundary from '../QueryBoundary.vue'
import PartialNotice from '../PartialNotice.vue'
import ProblemNotice from '../ProblemNotice.vue'
import TaskProgress from '../TaskProgress.vue'
import TaskActionDialog from '../TaskActionDialog.vue'
import SafeName from '../SafeName.vue'
import GateButton from '../GateButton.vue'
import ExtensionChip from './ExtensionChip.vue'
import ExtensionAbout from './ExtensionAbout.vue'
import ExtensionInstalledConflicts from './ExtensionInstalledConflicts.vue'
import ExtensionSwitch from './ExtensionSwitch.vue'
import InstalledExtensions from './InstalledExtensions.vue'
import BlockerList from './BlockerList.vue'
import ExtensionSwitchDialog from './ExtensionSwitchDialog.vue'
import PreloadChangeDialog from './PreloadChangeDialog.vue'
import { endpoints } from '@/api/endpoints'
import { denialReason } from '@/api/roles'
import { useSessionStore } from '@/stores/session'
import {
  keys,
  useDatabase,
  useExtensionCatalogue,
  useFeatureSet,
  usePreloadLibraries,
} from '@/api/queries'
import { useTaskAction } from '@/composables/useTask'
import {
  DIGEST_LABEL,
  FEATURE_LABEL,
  DIGEST_ICON,
  DIGEST_TONE,
  entryDigest,
  featureLocks,
  unknownFeatures,
  unknownText,
  hasNewerTested,
  installedNames,
  lackingServers,
  needsConfirmation,
  onEveryServer,
  switchView,
} from '@/lib/extensions'
import { completenessOf } from '@/lib/partial'
import { useCompletenessAnnouncement } from '@/composables/useCompletenessAnnouncement'
import type {
  DatabaseExtensionCatalogueEntry,
  ExtensionSwitchPlan,
  PreloadPlan,
  SwitchBlocker,
} from '@/api/types'

const props = withDefaults(
  defineProps<{
    name: string
    /** Sharding is on in the database; extensions are made through the sharding extension, so with it off nothing can be switched on. */
    shardingOn?: boolean
  }>(),
  { shardingOn: true },
)
const emit = defineEmits<{ editDatabase: [] }>()

const catalogue = useExtensionCatalogue(() => props.name)
const features = useFeatureSet(() => props.name)
const preload = usePreloadLibraries()
const database = useDatabase(() => props.name)
/** pg_trgm builds no trigrams from text that is not ASCII in a database whose character type is C (issue 129). */
const asciiOnlyCtype = computed(() =>
  ['C', 'POSIX'].includes(database.data.value?.general.lcCtype ?? ''),
)
const session = useSessionStore()
/** Installing and removing need kingres_admin; the plan is read-only, but a switch that cannot be applied stays off. */
const mayChange = (e: DatabaseExtensionCatalogueEntry): boolean =>
  session.can(e.installed ? 'removeDatabaseExtension' : 'installDatabaseExtension')
const roleId = (e: DatabaseExtensionCatalogueEntry): string => `ext-role-${e.name}`
const items = computed(() => catalogue.data.value?.items ?? [])
/** The extensions that are installed in this database: a conflict with one of them is shown before the switch. */
const installed = computed(() => installedNames(items.value))
const completeness = computed(() => completenessOf(catalogue.data.value))
useCompletenessAnnouncement(completeness, 'list of extensions')
const locks = computed(() => featureLocks(features.data.value))
const unknown = computed(() => unknownFeatures(features.data.value))

// --- planning ----------------------------------------------------------------------------------------
const plan = ref<ExtensionSwitchPlan | null>(null)
const planning = ref<string | null>(null)
const planError = ref<unknown>(null)
const updating = ref<DatabaseExtensionCatalogueEntry | null>(null)
const preloadStep = ref<{ library: string; plan: PreloadPlan } | null>(null)

const direct = useTaskAction<ExtensionSwitchPlan>(
  (p) =>
    endpoints.installDatabaseExtension(props.name, {
      name: p.extensionName,
      ...(p.version ? { version: p.version } : {}),
    }),
  {
    invalidate: () => [keys.extensionCatalogue(props.name), keys.featureSet(props.name)],
    label: () => 'Turn on an extension',
  },
)

const planMutation = useMutation({
  mutationFn: (arg: { e: DatabaseExtensionCatalogueEntry; completing: boolean }) =>
    endpoints.planDatabaseExtensionSwitch(props.name, arg.e.name, {
      state: arg.e.installed && !arg.completing ? 'off' : 'on',
    }),
})

/** An extension that exists on some servers only (made with SQL, for example by pg_restore): the install makes it on the others and keeps the one that exists. */
const isPartial = (e: DatabaseExtensionCatalogueEntry): boolean =>
  e.installed && e.servers.some((s) => s.installedVersion === null && s.available)
const canComplete = (e: DatabaseExtensionCatalogueEntry): boolean =>
  isPartial(e) && e.switch.canTurnOn

async function toggle(e: DatabaseExtensionCatalogueEntry, completing = false): Promise<void> {
  planError.value = null
  planning.value = e.name
  direct.reset()
  try {
    const p = await planMutation.mutateAsync({ e, completing })
    if (!p.allowed || needsConfirmation(p)) plan.value = p
    else await direct.run(p)
  } catch (error) {
    planError.value = error
  } finally {
    planning.value = null
  }
}

/** Step one of a preloaded extension: add the library, with its restart plan; the extension is turned on afterwards. */
async function addLibrary(): Promise<void> {
  const p = plan.value
  if (!p) return
  const entry = items.value.find((x) => x.name === p.extensionName)
  const library = entry?.preloadLibraries[0] ?? p.extensionName
  const libraries = [...(preload.data.value?.extra ?? []), library]
  try {
    preloadStep.value = { library, plan: await endpoints.planPreloadLibraries({ libraries }) }
    plan.value = null
  } catch (error) {
    planError.value = error
    plan.value = null
  }
}
const newList = computed(() => {
  const step = preloadStep.value
  return step ? [...(preload.data.value?.extra ?? []), step.library] : []
})
const updateBody = (e: DatabaseExtensionCatalogueEntry) => ({ version: e.targetVersion ?? '' })

/**
 * The blockers that several rows have, word for word and with no object list (a database without sharding cannot switch any extension): said once above the
 * table, not under every switch. A row that has other reasons as well keeps those under its switch.
 */
const commonBlockers = computed(() => {
  const rows = items.value
  if (rows.length < 3) return []
  const seen = new Map<string, { b: SwitchBlocker; n: number }>()
  for (const e of rows)
    for (const b of switchView(e).blockers) {
      // a check that could not be made is said under the switch that it concerns
      if (b.objects.length > 0 || b.code === 'notChecked') continue
      const k = b.code + '\u0000' + b.reason
      const cur = seen.get(k)
      if (cur) cur.n++
      else seen.set(k, { b, n: 1 })
    }
  return [...seen.values()].filter((x) => x.n >= 3 && x.n > rows.length / 3).map((x) => x.b)
})
const ownBlockers = (e: DatabaseExtensionCatalogueEntry) =>
  switchView(e).blockers.filter(
    (x) => !commonBlockers.value.some((c) => c.code === x.code && c.reason === x.reason),
  )
const COMMON_REASON_ID = 'ext-common-reason'
function reasonId(e: DatabaseExtensionCatalogueEntry): string {
  return `ext-reason-${e.name}`
}
</script>

<template>
  <div class="stack-lg" data-testid="extensions-tab">
    <section aria-labelledby="ext-features-h" class="stack">
      <h2 id="ext-features-h">Features of this database</h2>
      <p v-if="locks.length === 0 && unknown.length === 0" class="muted" data-testid="no-locks">
        No extension locks a feature in this database.
      </p>
      <ul v-if="unknown.length > 0" class="stack" data-testid="unknown-list">
        <li v-for="f in unknown" :key="f" class="notice tone-warn">
          <span aria-hidden="true">&#9650;</span>
          <span
            ><strong>{{ FEATURE_LABEL[f] }}:</strong> {{ unknownText(f) }}</span
          >
        </li>
      </ul>
      <ul v-if="locks.length > 0" class="stack" data-testid="lock-list">
        <li v-for="l in locks" :key="l.feature" class="notice tone-warn">
          <span aria-hidden="true">&#9650;</span>
          <span>
            <strong>{{ FEATURE_LABEL[l.feature] }}</strong> is locked by
            <strong><SafeName :value="l.extension" :max="80" /></strong>.
            <SafeName :value="l.reason" kind="text" :max="300" multiline />
          </span>
        </li>
      </ul>
    </section>

    <section aria-labelledby="ext-list-h" class="stack">
      <h2 id="ext-list-h">Extensions</h2>
      <div v-if="!shardingOn" class="notice tone-warn" role="status" data-testid="sharding-off">
        <span aria-hidden="true">&#9650;</span>
        <span>
          Extensions need sharding on in this database: they are switched on, updated and off
          through the sharding extension of the database, on every node, and a sharding extension
          too old to do that blocks them in the same way (update it). Turn sharding on to add one.
        </span>
        <GateButton
          op="updateDatabase"
          small
          data-testid="sharding-off-edit"
          @click="emit('editDatabase')"
        >
          Edit the database
        </GateButton>
      </div>
      <PartialNotice
        :completeness="completeness"
        consequence="No switch can be turned on while a server cannot be read."
      />
      <ProblemNotice v-if="planError" :error="planError" />
      <QueryBoundary
        :loading="catalogue.isPending.value"
        :error="catalogue.error.value"
        :empty="items.length === 0"
        empty-title="The registry is empty"
        @retry="catalogue.refetch()"
      >
        <div
          v-if="commonBlockers.length > 0"
          :id="COMMON_REASON_ID"
          class="reason"
          data-testid="common-reason"
        >
          <BlockerList :blockers="commonBlockers" :database="name" />
        </div>
        <TableWrap>
          <table class="table" data-testid="extension-table">
            <caption class="sr-only">
              Extensions of the database
            </caption>
            <thead>
              <tr>
                <th scope="col">Switch</th>
                <th scope="col">Extension</th>
                <th scope="col">Servers</th>
                <th scope="col">Compatibility</th>
                <th scope="col">Scope</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="e in items" :key="e.name" :data-testid="`ext-${e.name}`">
                <td class="switch-cell">
                  <ExtensionInstalledConflicts
                    :name="e.name"
                    :conflicts="e.extensionConflicts"
                    :installed="installed"
                  />
                  <ExtensionSwitch
                    :on="switchView(e).on"
                    :disabled="switchView(e).disabled || planning !== null || !mayChange(e)"
                    :label="`${e.installed ? 'Turn off' : 'Turn on'} ${e.name}`"
                    :describedby="
                      switchView(e).disabled || switchView(e).libraryStep
                        ? ownBlockers(e).length > 0
                          ? reasonId(e)
                          : COMMON_REASON_ID
                        : mayChange(e)
                          ? undefined
                          : roleId(e)
                    "
                    @toggle="toggle(e)"
                  />
                  <button
                    v-if="canComplete(e)"
                    type="button"
                    class="btn"
                    :disabled="planning !== null || !session.can('installDatabaseExtension')"
                    :data-testid="`complete-${e.name}`"
                    @click="toggle(e, true)"
                  >
                    Make it on the other servers
                  </button>
                  <p v-if="!mayChange(e)" :id="roleId(e)" class="reason" data-testid="role-reason">
                    {{
                      denialReason(
                        e.installed ? 'removeDatabaseExtension' : 'installDatabaseExtension',
                      )
                    }}
                  </p>
                  <div
                    v-if="
                      (switchView(e).disabled || switchView(e).libraryStep) &&
                      ownBlockers(e).length > 0
                    "
                    :id="reasonId(e)"
                    class="reason"
                    data-testid="switch-reason"
                  >
                    <BlockerList :blockers="ownBlockers(e)" :database="name" />
                  </div>
                </td>
                <th scope="row" class="name-cell">
                  <code><SafeName :value="e.name" :max="80" /></code>
                  <span v-if="e.version" class="muted"> {{ e.version }}</span>
                  <span v-else class="muted"> {{ e.targetVersion }} (bundled)</span>
                  <p class="muted summary">
                    <SafeName :value="e.summary" kind="text" :max="200" multiline />
                  </p>
                  <p
                    v-if="e.name === 'pg_trgm' && asciiOnlyCtype"
                    class="reason"
                    data-testid="trgm-locale"
                  >
                    The character type of this database is C: pg_trgm finds no trigrams in text that
                    is not ASCII (Persian, Arabic, Cyrillic and so on). It works in a database made
                    with a UTF-8 character type, for example C.utf8.
                  </p>
                  <ExtensionAbout
                    :name="e.name"
                    :description="e.description"
                    :conflicts="e.extensionConflicts"
                    :installed="installed"
                  />
                  <span
                    v-if="e.status !== 'refused'"
                    class="badge"
                    :class="`tone-${DIGEST_TONE[entryDigest(e)]}`"
                    :data-testid="`digest-${e.name}`"
                  >
                    <span aria-hidden="true">{{ DIGEST_ICON[entryDigest(e)] }}</span>
                    {{ DIGEST_LABEL[entryDigest(e)] }}
                  </span>
                  <span v-if="hasNewerTested(e)" class="badge tone-info" data-testid="newer">
                    Newer version tested: {{ e.targetVersion }}
                  </span>
                  <GateButton
                    v-if="hasNewerTested(e)"
                    op="updateDatabaseExtension"
                    small
                    :data-testid="`update-${e.name}`"
                    @click="updating = e"
                  >
                    Update
                  </GateButton>
                </th>
                <td>
                  <template v-if="e.status === 'refused'"
                    ><span class="muted">Not offered</span></template
                  >
                  <span v-else-if="onEveryServer(e)" data-testid="on-every-server"
                    >On every server</span
                  >
                  <span v-else
                    >Not on every server: lacks it on
                    <SafeName :value="lackingServers(e).join(', ')" kind="text" :max="200"
                  /></span>
                </td>
                <td><ExtensionChip :compatibility="e.compatibility" /></td>
                <td>{{ e.scope === 'cluster' ? 'Cluster (preload library)' : 'Database' }}</td>
              </tr>
            </tbody>
          </table>
        </TableWrap>
      </QueryBoundary>

      <div v-if="direct.task.value || direct.error.value" class="stack" data-testid="direct-task">
        <TaskProgress
          v-if="direct.task.value"
          :task="direct.task.value"
          :poll-error="direct.pollError.value"
        />
        <ProblemNotice v-if="direct.error.value" :error="direct.error.value" />
      </div>
    </section>

    <InstalledExtensions :name="name" />
  </div>

  <ExtensionSwitchDialog
    v-if="plan"
    :database="name"
    :plan="plan"
    @close="plan = null"
    @add-library="addLibrary"
  />
  <PreloadChangeDialog
    v-if="preloadStep"
    :libraries="newList"
    :library="preloadStep.library"
    direction="add"
    :plan="preloadStep.plan"
    @close="preloadStep = null"
  />
  <TaskActionDialog
    v-if="updating"
    :title="`Update ${updating.name} in ${name}`"
    confirm-label="Update"
    :start="() => endpoints.updateDatabaseExtension(name, updating!.name, updateBody(updating!))"
    :invalidate="[keys.extensionCatalogue(name)]"
    @close="updating = null"
  >
    <p>
      <strong><SafeName :value="updating.name" :max="80" /></strong> goes from
      {{ updating.version }} to {{ updating.targetVersion }}. A coordinated restore point of every
      group is taken first: it is the only way back for an extension without a downgrade script.
    </p>
  </TaskActionDialog>
</template>

<style scoped>
.switch-cell {
  min-width: 12rem;
}
.reason {
  margin-top: var(--s-2);
  font-size: var(--fs-sm);
  max-width: 28rem;
}
.name-cell {
  font-weight: 400;
  text-align: left;
}
.summary {
  margin: var(--s-1) 0;
}
</style>
