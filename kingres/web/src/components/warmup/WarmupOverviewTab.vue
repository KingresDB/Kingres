<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The master switch, the switch of each part, the pause of all warming, and what was started and is not finished (design section 18,
// the Overview tab). Switching on stores the switch and nothing else; every part has its own switch; nothing restarts.
import { computed, ref } from 'vue'
import { useMutation } from '@tanstack/vue-query'
import ConfirmDialog from '../ConfirmDialog.vue'
import GateButton from '../GateButton.vue'
import ProblemNotice from '../ProblemNotice.vue'
import FormField from '../FormField.vue'
import { endpoints } from '@/api/endpoints'
import { formatDateTime } from '@/lib/format'
import { useRefreshWarmup, useWarmupOverview, type WarmupPart } from '@/composables/useWarmup'

const overview = useWarmupOverview()
const refresh = useRefreshWarmup()
const o = computed(() => overview.data.value)

const PARTS: { id: WarmupPart; label: string; text: string }[] = [
  {
    id: 'manual',
    label: 'Manual warm-up',
    text: 'Reads the chosen tables into memory when you ask.',
  },
  {
    id: 'autoPrewarm',
    label: 'Automatic prewarm',
    text: 'Shows the library pg_prewarm and its load, and lets you end a load that runs. It never starts one.',
  },
  {
    id: 'keeper',
    label: 'Warm tables',
    text: 'Keeps the chosen tables in memory after a start, a promotion or a move, within a budget.',
  },
  {
    id: 'advice',
    label: 'Memory advice',
    text: 'Proposes the memory of each server for the warm tables; nothing is applied without you.',
  },
  {
    id: 'profiles',
    label: 'Memory profiles',
    text: 'Lets you choose how a server divides its memory (provisional until measured).',
  },
  {
    id: 'walMove',
    label: 'Moving the WAL',
    text: 'Moves the write-ahead log of a server to its own volume. It stops instances.',
  },
]

const error = ref<unknown>(null)
const confirmMaster = ref<boolean | null>(null)

const update = useMutation({
  mutationFn: (body: Parameters<typeof endpoints.updateWarmupSettings>[0]) =>
    endpoints.updateWarmupSettings(body),
  onSuccess: () => {
    error.value = null
    confirmMaster.value = null
    void refresh()
  },
  onError: (e) => {
    error.value = e
    confirmMaster.value = null
  },
})

function setPart(part: WarmupPart, enabled: boolean): void {
  update.mutate({ [part]: { enabled } })
}

const minutes = ref<number | string>(30)
/** The field is `v-model.number`: an emptied field holds '' and a typed 2.5 is not a whole number of minutes. */
const minutesOk = computed(
  () =>
    typeof minutes.value === 'number' &&
    Number.isInteger(minutes.value) &&
    minutes.value >= 1 &&
    minutes.value <= 1440,
)
const pause = useMutation({
  mutationFn: (m: number) => endpoints.pauseAllWarming({ minutes: m }),
  onSuccess: () => {
    error.value = null
    void refresh()
  },
  onError: (e) => {
    error.value = e
  },
})
</script>

<template>
  <div class="stack-lg" data-testid="warmup-overview">
    <ProblemNotice v-if="error" :error="error" />
    <section v-if="o" aria-labelledby="wu-master-h" class="stack">
      <h2 id="wu-master-h">Switches</h2>
      <div class="row-between">
        <div>
          <strong>Warm-up</strong>
          <p class="muted">
            The master switch. While it is off KingresDB does nothing for Warm-up: no job, no task,
            no session, no change of a setting.
          </p>
        </div>
        <GateButton
          op="updateWarmupSettings"
          :variant="o.enabled ? 'default' : 'primary'"
          data-testid="warmup-master"
          @click="confirmMaster = !o.enabled"
        >
          {{ o.enabled ? 'Switch off' : 'Switch on' }}
        </GateButton>
      </div>
      <p v-if="!o.enabled" class="muted" data-testid="warmup-parts-wait">
        The parts wait for the master switch above: switch Warm-up on first.
      </p>
      <ul class="plain" data-testid="warmup-parts">
        <li v-for="p in PARTS" :key="p.id" class="row-between">
          <div>
            <strong>{{ p.label }}</strong>
            <span class="badge" :class="o.parts[p.id] ? 'tone-ok' : 'tone-neutral'">
              {{ o.parts[p.id] ? 'on' : 'off' }}
            </span>
            <p class="muted">{{ p.text }}</p>
          </div>
          <GateButton
            op="updateWarmupSettings"
            small
            :disabled="!o.enabled || update.isPending.value"
            :blocked-reason="o.enabled ? '' : 'Switch Warm-up on first.'"
            :data-testid="`warmup-part-${p.id}`"
            @click="setPart(p.id, !o.parts[p.id])"
          >
            {{ o.parts[p.id] ? 'Switch off' : 'Switch on' }}
          </GateButton>
        </li>
      </ul>
    </section>

    <section v-if="o?.enabled" aria-labelledby="wu-pause-h" class="stack">
      <h2 id="wu-pause-h">Pause all warming</h2>
      <p class="muted">
        Stops every read at once and hides nothing. It is not the master switch: the settings, the
        tables and the figures stay as they are, and a pause ends by itself.
      </p>
      <p v-if="o.pausedUntil" role="status" data-testid="warmup-paused">
        All warming is paused until {{ formatDateTime(o.pausedUntil) }}.
      </p>
      <div class="row">
        <FormField v-slot="f" label="Minutes" hint="1 to 1440; 0 ends the pause">
          <input
            :id="f.id"
            v-model.number="minutes"
            type="number"
            min="0"
            max="1440"
            :aria-describedby="f.ariaDescribedby"
          />
        </FormField>
        <GateButton
          op="pauseAllWarming"
          :disabled="pause.isPending.value || !minutesOk"
          :blocked-reason="minutesOk ? '' : 'Type a whole number of minutes from 1 to 1440.'"
          data-testid="warmup-pause"
          @click="pause.mutate(Number(minutes))"
        >
          Pause
        </GateButton>
        <GateButton
          op="pauseAllWarming"
          :disabled="pause.isPending.value"
          data-testid="warmup-resume-all"
          @click="pause.mutate(0)"
        >
          Resume now
        </GateButton>
      </div>
    </section>

    <section
      v-if="
        o &&
        (o.unfinished.walMoves.length ||
          o.unfinished.memoryApplies.length ||
          o.unfinished.stagedMemory.length ||
          o.pausedRuns.length)
      "
      aria-labelledby="wu-open-h"
      class="stack"
    >
      <h2 id="wu-open-h">Not finished</h2>
      <ul data-testid="warmup-unfinished">
        <li v-for="m in o.unfinished.walMoves" :key="`w${m.taskId}`">
          A move of the WAL on {{ m.serverId }} is {{ m.state }} (task {{ m.taskId }}).
        </li>
        <li v-for="m in o.unfinished.memoryApplies" :key="`a${m.taskId}`">
          A memory apply is {{ m.state }} (task {{ m.taskId }}).
        </li>
        <li v-for="m in o.unfinished.stagedMemory" :key="`s${m.serverId}${m.instanceId}`">
          Staged memory waits for a restart on {{ m.serverId }}, instance {{ m.instanceId }}.
        </li>
        <li v-for="r in o.pausedRuns" :key="`r${r.runId}`">
          Run {{ r.runId }} is paused since {{ formatDateTime(r.pausedAt) }}.
        </li>
      </ul>
    </section>

    <ConfirmDialog
      v-if="confirmMaster !== null"
      :title="confirmMaster ? 'Switch Warm-up on' : 'Switch Warm-up off'"
      :confirm-label="confirmMaster ? 'Switch on' : 'Switch off'"
      :busy="update.isPending.value"
      @confirm="update.mutate({ enabled: confirmMaster })"
      @cancel="confirmMaster = null"
    >
      <p v-if="confirmMaster">
        This stores the switch and nothing else. Every part still has its own switch, nothing
        restarts, and nothing is read until a part is switched on and you ask for it.
      </p>
      <p v-else>
        Warm-up stops. The slices that run end at their next chunk. Nothing is removed: the
        policies, the settings, the extensions installed in your databases and the staged memory
        stay as they are.
      </p>
    </ConfirmDialog>
  </div>
</template>
