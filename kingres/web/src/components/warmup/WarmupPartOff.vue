<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Warm-up, or one of its parts, is off, and what the tab shows or does needs it. Says so, and puts the switch right here
// for a role that may flip it (it is the same call as the Overview tab makes); a lower role is told which role flips it.
// Flipping a part switches Warm-up on first when that is off too: nothing is read or started by either switch.
import { computed } from 'vue'
import { useMutation } from '@tanstack/vue-query'
import GateButton from '../GateButton.vue'
import ProblemNotice from '../ProblemNotice.vue'
import RemedyLink from '../RemedyLink.vue'
import { endpoints } from '@/api/endpoints'
import { useSessionStore } from '@/stores/session'
import { useRefreshWarmup, useWarmupOverview, type WarmupPart } from '@/composables/useWarmup'
import type { Remedy } from '@/lib/remedies'

const props = defineProps<{
  /** The part the tab needs; omitted when the tab needs only the master switch. */
  part?: WarmupPart
  /** What is off and what that means here, as a sentence. */
  text: string
}>()
const overview = useWarmupOverview()
const refresh = useRefreshWarmup()
const session = useSessionStore()
const masterOff = computed(() => overview.data.value?.enabled === false)
const label = computed(() =>
  props.part && !masterOff.value ? 'Switch the part on' : 'Switch Warm-up on',
)
const remedy = computed<Remedy>(() => ({
  label: label.value,
  to: { name: 'warmup' },
  op: 'updateWarmupSettings',
}))
const turnOn = useMutation({
  mutationFn: async () => {
    // one request for the switch and the part: it is applied whole or not at all, never the switch on and the
    // part still off
    await endpoints.updateWarmupSettings({
      // before the overview is read the switch is not known: send it with the part, it is applied whole or not at all
      ...(masterOff.value || overview.data.value === undefined ? { enabled: true } : {}),
      ...(props.part ? { [props.part]: { enabled: true } } : {}),
    })
  },
  onSettled: () => {
    void refresh()
  },
})
</script>

<template>
  <div class="notice tone-info stack" role="status" data-testid="warmup-part-off">
    <span>{{ text }}</span>
    <ProblemNotice v-if="turnOn.error.value" :error="turnOn.error.value" />
    <div v-if="session.can('updateWarmupSettings')" class="row">
      <GateButton
        op="updateWarmupSettings"
        variant="primary"
        small
        :disabled="turnOn.isPending.value"
        data-testid="warmup-part-off-on"
        @click="turnOn.mutate()"
      >
        {{ label }}
      </GateButton>
    </div>
    <RemedyLink v-else :remedy="remedy" />
  </div>
</template>
