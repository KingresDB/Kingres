<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The plan of one switch (`planDatabaseExtensionSwitch`) and, when the plan allows it and needs a confirmation, the confirmation
// that starts the task (`installDatabaseExtension` or `removeDatabaseExtension`; there is no cascade). A plan with blockers
// starts nothing: the dialog gives the reason and the remedy of each blocker. The one blocker that the console can help with is
// a library that is not preloaded yet: "Add the library (restart needed)" opens the preload change with its restart plan, and
// the extension is turned on afterwards.
import { computed, ref } from 'vue'
import AppDialog from '../AppDialog.vue'
import TaskActionDialog from '../TaskActionDialog.vue'
import BlockerList from './BlockerList.vue'
import RestartPlanView from './RestartPlanView.vue'
import SafeName from '../SafeName.vue'
import { endpoints } from '@/api/endpoints'
import { keys, useExtensionCatalog } from '@/api/queries'
import { FEATURE_LABEL } from '@/lib/extensions'
import { languageText } from '@/lib/packages'
import type { ExtensionSwitchPlan } from '@/api/types'

const props = defineProps<{ database: string; plan: ExtensionSwitchPlan }>()
const emit = defineEmits<{ close: []; addLibrary: []; done: [] }>()

const turningOn = computed(() => props.plan.state === 'on')
const title = computed(
  () =>
    `${turningOn.value ? 'Turn on' : 'Turn off'} ${props.plan.extensionName} in ${props.database}`,
)
/** The one blocker that "Add the library" solves: the library is not loaded on every server yet. */
const libraryOnly = computed(
  () =>
    props.plan.blockers.length > 0 &&
    props.plan.blockers.every((b) => b.code === 'libraryNotPreloaded') &&
    props.plan.restartPlan !== null &&
    props.plan.restartPlan.steps.length > 0,
)
// A language (phase 16, contract 0.40.0) is confirmed with its text and a reason, which the request carries and the audit keeps.
const catalog = useExtensionCatalog()
const entry = computed(() =>
  catalog.data.value?.items.find((e) => e.name === props.plan.extensionName),
)
const confirmId = computed(() =>
  turningOn.value ? (entry.value?.untrustedLanguageText ?? null) : null,
)
const confirmText = computed(() => languageText(confirmId.value))
const confirmed = ref(false)
const reason = ref('')
const reasonTrimmed = computed(() => reason.value.trim())
const languageMissing = computed(
  () =>
    confirmId.value !== null &&
    (!confirmed.value || reasonTrimmed.value === '' || reasonTrimmed.value.length > 500),
)
const start = () =>
  turningOn.value
    ? endpoints.installDatabaseExtension(props.database, {
        name: props.plan.extensionName,
        ...(props.plan.version ? { version: props.plan.version } : {}),
        ...(confirmId.value
          ? { acknowledgeUntrustedLanguage: confirmId.value, reason: reasonTrimmed.value }
          : {}),
      })
    : endpoints.removeDatabaseExtension(props.database, props.plan.extensionName)
const invalidate = computed(() => [
  keys.extensionCatalogue(props.database),
  keys.featureSet(props.database),
  ['extensions'],
])
</script>

<template>
  <AppDialog v-if="!plan.allowed" :title="title" wide @close="emit('close')">
    <p class="notice tone-warn" role="status" data-testid="plan-blocked">
      <span aria-hidden="true">&#9650;</span>
      <span>This switch cannot be used now. Nothing is changed.</span>
    </p>
    <BlockerList :blockers="plan.blockers" :database="database" />
    <template v-if="libraryOnly">
      <h3>Preload the library first</h3>
      <RestartPlanView :plan="plan.restartPlan" />
    </template>
    <template #footer>
      <button type="button" class="btn" @click="emit('close')">Close</button>
      <button
        v-if="libraryOnly"
        type="button"
        class="btn btn-primary"
        data-testid="add-library"
        @click="emit('addLibrary')"
      >
        Add the library (restart needed)
      </button>
    </template>
  </AppDialog>
  <TaskActionDialog
    v-else
    :title="title"
    :confirm-label="turningOn ? 'Turn on' : 'Turn off and remove'"
    :danger="!turningOn"
    wide
    :start="start"
    :confirm-disabled="languageMissing"
    :invalidate="invalidate"
    @close="emit('close')"
    @done="emit('done')"
  >
    <p v-if="turningOn">
      <strong><SafeName :value="plan.extensionName" :max="80" /></strong>
      <template v-if="plan.version"> version {{ plan.version }}</template> is installed on every
      server of the database in one distributed transaction. Nothing is written until every check
      has passed.
    </p>
    <p v-else class="notice tone-warn" role="alert" data-testid="off-warning">
      <span aria-hidden="true">&#9650;</span>
      <span>
        <strong><SafeName :value="plan.extensionName" :max="80" /></strong> is dropped from every
        server of the database. Nothing depends on it. The locks it holds are lifted.
      </span>
    </p>
    <template v-if="confirmId">
      <p v-if="entry?.package" class="muted" data-testid="language-package">
        Its files are in the optional package <code>{{ entry.package }}</code>, which every server
        must have.
      </p>
      <p class="notice tone-warn" role="alert" data-testid="language-text">
        <span aria-hidden="true">&#9650;</span>
        <span>{{ confirmText }}</span>
      </p>
      <label class="check"
        ><input v-model="confirmed" type="checkbox" data-testid="language-confirm" /> I understand
        this</label
      >
      <label class="field">
        <span>Why is this language switched on? (kept in the audit log)</span>
        <input
          v-model="reason"
          class="input"
          maxlength="500"
          autocomplete="off"
          data-testid="language-reason"
        />
      </label>
    </template>
    <h3>Checks</h3>
    <ul class="checks" data-testid="plan-checks">
      <li v-for="c in plan.checks" :key="c.name">
        <span v-if="c.state === 'ok'" aria-hidden="true">&#10003;</span>
        <span v-else-if="c.state === 'failed'" aria-hidden="true">&#10006;</span>
        <span v-else aria-hidden="true">?</span>
        <span v-if="c.state === 'notChecked'" class="badge tone-warn">Could not be checked</span>
        <strong>{{ c.name }}:</strong>
        <SafeName :value="c.detail" kind="text" :max="300" multiline />
      </li>
    </ul>
    <template v-if="plan.locksApplied.length > 0">
      <h3>Locks that apply while it is on</h3>
      <p class="notice tone-warn" role="status" data-testid="plan-locks">
        <span aria-hidden="true">&#9650;</span>
        <span>
          In this database these actions are disabled while
          <strong><SafeName :value="plan.extensionName" :max="80" /></strong> is on:
          {{ plan.locksApplied.map((f) => FEATURE_LABEL[f]).join(', ') }}.
        </span>
      </p>
    </template>
    <template v-if="plan.restartPlan && plan.restartPlan.steps.length > 0">
      <h3>Restart plan</h3>
      <RestartPlanView :plan="plan.restartPlan" />
    </template>
  </TaskActionDialog>
</template>

<style scoped>
.checks {
  list-style: none;
  margin: 0;
  padding: 0;
  display: grid;
  gap: var(--s-1);
}
</style>
