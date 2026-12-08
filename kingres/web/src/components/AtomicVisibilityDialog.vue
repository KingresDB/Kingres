<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Change the stage of atomic visibility of one database (contract 0.51.0, `setAtomicVisibility`, kingres_admin; phase 8, not released).
// Going up is one stage at a time; going down may skip stages. The dialog says what the task does before it starts, and when the request is
// refused it lists every reason (the problem's `reasons`), because the cause is usually on one node.
import { computed, ref } from 'vue'
import TaskActionDialog from './TaskActionDialog.vue'
import ProblemNotice from './ProblemNotice.vue'
import FormField from './FormField.vue'
import SafeName from './SafeName.vue'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'
import type { AtomicVisibility, SetAtomicVisibilityRequest } from '@/api/types'
import {
  MODE_LABEL,
  MODE_SUMMARY,
  SCOPE_LABEL,
  consequence,
  offeredStages,
  reasonsOfError,
  type AvMode,
  type AvScope,
} from '@/lib/atomic-visibility'

const props = defineProps<{ databaseName: string; current: AtomicVisibility }>()
const emit = defineEmits<{ close: [] }>()

const stages = computed(() => offeredStages(props.current.mode))
const target = ref<AvMode>(stages.value[0] ?? props.current.mode)
const scope = ref<AvScope>(props.current.scope)
const what = computed(() => consequence(props.current.mode, target.value))
const request = computed<SetAtomicVisibilityRequest>(() =>
  target.value === 'enforce' ? { mode: target.value, scope: scope.value } : { mode: target.value },
)
const label = (m: AvMode): string =>
  m === props.current.mode ? `${MODE_LABEL[m]} (change the scope)` : MODE_LABEL[m]
const start = () => endpoints.setAtomicVisibility(props.databaseName, request.value)
</script>

<template>
  <TaskActionDialog
    :title="`Atomic visibility of ${databaseName}`"
    confirm-label="Start the change"
    :danger="target === 'off'"
    :start="start"
    :invalidate="[keys.atomicVisibility(databaseName), keys.database(databaseName), keys.tasks]"
    cancelable
    cancelled-text="The change was cancelled. A gap that the task had entered stays: the manager restores the readiness by itself."
    @close="emit('close')"
  >
    <template #default>
      <p>
        Database <strong><SafeName :value="databaseName" :max="80" /></strong> is in the stage
        <strong data-testid="av-current">{{ MODE_LABEL[current.mode] }}</strong>.
        {{ MODE_SUMMARY[current.mode] }}
      </p>
      <fieldset class="stack" style="border: 0; padding: 0; margin: 0">
        <legend>New stage</legend>
        <label v-for="m in stages" :key="m" class="check">
          <input
            v-model="target"
            type="radio"
            name="av-stage"
            :value="m"
            :data-testid="`av-stage-${m}`"
          />
          {{ label(m) }}
        </label>
      </fieldset>
      <FormField
        v-if="target === 'enforce'"
        label="Scope"
        hint="Statements need enforce. Start with autocommit statements."
      >
        <template #default="{ id, ...aria }">
          <select :id="id" v-model="scope" data-testid="av-scope" v-bind="aria">
            <option value="autocommit">{{ SCOPE_LABEL.autocommit }}</option>
            <option value="statements">{{ SCOPE_LABEL.statements }}</option>
          </select>
        </template>
      </FormField>
      <p>{{ MODE_SUMMARY[target] }}</p>
      <ul data-testid="av-consequence">
        <li v-for="p in what.points" :key="p">{{ p }}</li>
      </ul>
      <p v-if="what.warning" class="notice tone-warn" data-testid="av-warning">
        <span aria-hidden="true">&#9650;</span>
        <span>{{ what.warning }}</span>
      </p>
      <p
        v-if="!current.switch.allowed && current.switch.nextMode === target"
        class="notice tone-warn"
        data-testid="av-not-allowed"
      >
        <span aria-hidden="true">&#9650;</span>
        <span>
          The request would be refused now. See the reasons on the page; the dialog asks the manager
          again when you start the change.
        </span>
      </p>
    </template>
    <template #error="{ error }">
      <ProblemNotice :error="error" />
      <div v-if="reasonsOfError(error).length" data-testid="av-reasons">
        <p><strong>Reasons</strong></p>
        <ul>
          <li v-for="(r, i) in reasonsOfError(error)" :key="i">
            <code><SafeName :value="r.object" kind="text" :max="40" /></code>:
            <SafeName :value="r.message" kind="text" :max="400" />
          </li>
        </ul>
      </div>
    </template>
  </TaskActionDialog>
</template>
