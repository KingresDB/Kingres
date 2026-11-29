<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Changes the preload list of the cluster (`setPreloadLibraries`, kingres_admin; the task `preload.update`) and restarts the
// instances in the order of the plan: standbys first when a library is added, primaries first when one is removed. The plan
// comes from `planDatabaseExtensionSwitch` and is shown before anything is written; a restart of an instance whose group has
// no standby is an outage and needs an explicit acknowledgement (`acknowledgeDowntime`). The change takes the whole list.
import { computed, ref } from 'vue'
import TaskActionDialog from '../TaskActionDialog.vue'
import RestartPlanView from './RestartPlanView.vue'
import SafeName from '../SafeName.vue'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'
import { outageSteps } from '@/lib/extensions'
import BlockerList from './BlockerList.vue'
import type { PreloadPlan } from '@/api/types'

const props = defineProps<{
  /** The complete list of extra libraries after the change. */
  libraries: string[]
  /** The library that is added or removed. */
  library: string
  direction: 'add' | 'remove'
  plan: PreloadPlan
}>()
const emit = defineEmits<{ close: []; done: [] }>()

const ack = ref(false)
const outage = computed(() => outageSteps(props.plan.restartPlan).length > 0)
const restart = computed(() => (props.plan.restartPlan?.steps.length ?? 0) > 0)
const start = () =>
  endpoints.setPreloadLibraries({
    libraries: props.libraries,
    restart: restart.value,
    acknowledgeDowntime: restart.value && (!outage.value || ack.value),
  })
</script>

<template>
  <TaskActionDialog
    :title="direction === 'add' ? `Add library ${library}` : `Remove library ${library}`"
    :confirm-label="
      direction === 'add' ? 'Add the library and restart' : 'Remove the library and restart'
    "
    wide
    :start="start"
    :confirm-disabled="!plan.allowed || (outage && !ack)"
    :invalidate="[keys.preload, ['extensions']]"
    @close="emit('close')"
    @done="emit('done')"
  >
    <p>
      The list of preload libraries is one list for the whole cluster. The new list is
      <code v-for="(l, i) in libraries" :key="l"
        ><SafeName :value="l" :max="60" /><template v-if="i < libraries.length - 1"
          >,
        </template></code
      ><template v-if="libraries.length === 0">empty (only the libraries of KingresDB)</template>.
      Every server checks the library first, in a scratch instance, and nothing is written until all
      servers answer.
    </p>
    <BlockerList v-if="plan.blockers.length > 0" :blockers="plan.blockers" database="" />
    <RestartPlanView :plan="plan.restartPlan" />
    <div v-if="outage" class="field">
      <label class="check" for="preload-ack">
        <input id="preload-ack" v-model="ack" type="checkbox" data-testid="preload-ack" />
        I understand that a group with no standby is unavailable while its primary restarts.
      </label>
    </div>
  </TaskActionDialog>
</template>
