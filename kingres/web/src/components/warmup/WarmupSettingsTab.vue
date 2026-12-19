<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The numeric and yes-or-no settings of Warm-up (design section 18, the Settings tab). The switches are in Overview. A change of a limit takes
// effect at the next slice; the server checks every range, and a value outside its tested range comes back as a warning.
import WarmupPartOff from './WarmupPartOff.vue'
import { computed, ref, watch } from 'vue'
import { useMutation } from '@tanstack/vue-query'
import GateButton from '../GateButton.vue'
import ProblemNotice from '../ProblemNotice.vue'
import QueryBoundary from '../QueryBoundary.vue'
import WarmupServerOverrides from './WarmupServerOverrides.vue'
import { endpoints } from '@/api/endpoints'
import {
  useRefreshWarmup,
  useWarmupParts,
  useWarmupQuery,
  warmupKeys,
} from '@/composables/useWarmup'

const { on } = useWarmupParts()
const settings = useWarmupQuery(warmupKeys.settings, endpoints.getWarmupSettings, on)
const refresh = useRefreshWarmup()

const SKIP = new Set(['generation', 'pausedUntil', 'servers', 'warnings', 'enabled'])
type Leaf = { path: string[]; value: number | boolean }

function leaves(obj: unknown, path: string[] = []): Leaf[] {
  const out: Leaf[] = []
  if (obj === null || typeof obj !== 'object' || Array.isArray(obj)) return out
  for (const [k, v] of Object.entries(obj as Record<string, unknown>)) {
    if (path.length === 0 && SKIP.has(k)) continue
    if (k === 'enabled') continue
    if (typeof v === 'number' || typeof v === 'boolean') out.push({ path: [...path, k], value: v })
    else out.push(...leaves(v, [...path, k]))
  }
  return out
}

/**
 * What the contract says each setting is (the description of `WarmupSettings`): a human label and the unit of its number. The key stays on the screen as
 * secondary text, and a key that is not here (a member that a newer contract adds) is shown by its key alone.
 */
const INFO: Record<string, { label: string; unit?: string }> = {
  'autoPrewarm.stopWaitSeconds': {
    label: 'Wait for a stopped instance to be gone',
    unit: 'seconds',
  },
  'keeper.intervalSeconds': {
    label: 'Time between two keeper passes over one instance',
    unit: 'seconds',
  },
  'keeper.probeSeconds': { label: 'Time between two light probes for events', unit: 'seconds' },
  'keeper.maxPassMinutes': { label: 'Longest warming pass of one instance', unit: 'minutes' },
  'keeper.afterStartDelaySeconds': { label: 'Delay after an instance starts', unit: 'seconds' },
  'keeper.bufferReadIntervalSeconds': {
    label: 'Shortest time between two exact buffer readings',
    unit: 'seconds',
  },
  'keeper.bufferReadSecondsPerGiB': {
    label: 'Added to that time for each GiB of shared buffers',
    unit: 'seconds per GiB',
  },
  'keeper.bufferReadTimeoutSeconds': {
    label: 'Statement timeout of the buffer reading',
    unit: 'seconds',
  },
  'keeper.lossCheckSeconds': {
    label: 'How often block-read counters are read (0 is off)',
    unit: 'seconds',
  },
  'keeper.lossTriggerPercent': {
    label: 'Blocks read from disk that bring the next reading forward',
    unit: '% of expected blocks',
  },
  'keeper.maxRewarmMegabytesPerHour': {
    label: 'Most the keeper re-warms in an hour (0 is none)',
    unit: 'MB per hour per instance',
  },
  'keeper.warmSyncApplyStandbys': { label: 'Warm standbys of groups with synchronous apply' },
  'keeper.events.start': { label: 'Warm after an instance starts' },
  'keeper.events.promotion': { label: 'Warm after a promotion' },
  'keeper.events.moveEnd': { label: 'Warm after a bucket move ends' },
  'keeper.events.newPartition': { label: 'Warm when a new partition appears' },
  'keeper.warmStandbys': { label: 'Warm the standbys too' },
  'keeper.hysteresisPercent': {
    label: 'Warm again when below the target by more than',
    unit: 'percentage points',
  },
  'keeper.maxFailureBackoffMinutes': {
    label: 'Longest back-off after repeated failures',
    unit: 'minutes',
  },
  'walMove.stopWaitMinutes': { label: 'Wait for a requested shutdown to end', unit: 'minutes' },
  'walMove.orphanMinutes': {
    label: 'Wait for the leader before a move ends by itself',
    unit: 'minutes',
  },
  'limits.readLimitMegabytesPerSecond': {
    label: 'Read rate of one instance',
    unit: 'MB per second',
  },
  'limits.chunkBlocks': { label: 'Largest adaptive chunk', unit: 'blocks' },
  'limits.chunkTargetMillis': { label: 'Time one chunk aims for', unit: 'milliseconds' },
  'limits.chunkStatementTimeoutMs': {
    label: 'Ceiling of one chunk (at least the target)',
    unit: 'milliseconds',
  },
  'limits.lockTimeoutMs': { label: 'Lock timeout of a chunk', unit: 'milliseconds' },
  'limits.sliceMillis': { label: 'Length of a slice', unit: 'milliseconds' },
  'limits.maxReplayDelayMillis': {
    label: 'Give way when a standby replays this far behind',
    unit: 'milliseconds',
  },
  'limits.maxRelationsPerPolicy': {
    label: 'Most relations of a policy on one instance',
    unit: 'relations',
  },
  'limits.maxWaitMinutes': { label: 'Wait for a reason to give way to end', unit: 'minutes' },
  'limits.maxPauseMinutes': { label: 'A paused run ends canceled after', unit: 'minutes' },
  'budget.budgetPercent': { label: 'Share of shared buffers the warm tables may take', unit: '%' },
  'budget.serverMemoryCeilingPercent': {
    label: 'Largest share of server memory for all shared buffers',
    unit: '%',
  },
  'budget.osReservePercent': { label: 'Memory kept for the operating system', unit: '%' },
  'budget.backendWorkMemFactor': {
    label: 'work_mem counted for each connection (worst case)',
    unit: 'times work_mem',
  },
  'budget.backendBaseMegabytes': {
    label: 'Private memory of a connection besides work_mem',
    unit: 'MB',
  },
  'alerts.belowTargetMinutes': {
    label: 'Time below target before the alert is raised',
    unit: 'minutes',
  },
  runRetentionDays: { label: 'Keep finished runs for', unit: 'days' },
}

const draft = ref<Record<string, number | boolean>>({})
const original = ref<Record<string, number | boolean>>({})
/** The keys whose value the server changed (another administrator saved) while this draft held an edit of them: key -> the new value of the server. */
const moved = ref<Record<string, number | boolean>>({})
// A re-read (another administrator saved, or this page saved) must not drop what is typed: only a field the user has not touched takes the new value.
watch(
  () => settings.data.value,
  (s) => {
    const m: Record<string, number | boolean> = {}
    for (const l of leaves(s)) m[l.path.join('.')] = l.value
    const before = original.value
    const next: Record<string, number | boolean> = {}
    const nextMoved: Record<string, number | boolean> = {}
    for (const k of Object.keys(m)) {
      const touched = k in draft.value && k in before && draft.value[k] !== before[k]
      if (touched && draft.value[k] !== m[k]) {
        next[k] = draft.value[k]!
        if (m[k] !== before[k]) nextMoved[k] = m[k]!
        else if (k in moved.value) nextMoved[k] = moved.value[k]!
      } else next[k] = m[k]!
    }
    original.value = m
    draft.value = next
    moved.value = nextMoved
  },
  { immediate: true },
)
function useServerValue(k: string): void {
  draft.value[k] = original.value[k]!
  const { [k]: _gone, ...rest } = moved.value
  moved.value = rest
}
const movedKeys = computed(() =>
  Object.keys(moved.value).filter((k) => draft.value[k] !== original.value[k]),
)
/** The members outside their tested range, by the key of the form (the pointer of the warning with dots instead of slashes). */
const outside = computed(() => {
  const m = new Map<string, string>()
  for (const w of settings.data.value?.warnings ?? [])
    m.set(w.field.replace(/^\//, '').split('/').join('.'), w.message)
  return m
})
const keys = computed(() => Object.keys(draft.value).sort())
// An emptied number field holds '' (`v-model.number`): it is no value, so it is not sent as a change.
const changed = computed(() =>
  keys.value.filter(
    (k) =>
      draft.value[k] !== original.value[k] &&
      (typeof draft.value[k] === 'boolean' || typeof draft.value[k] === 'number'),
  ),
)

/** A number field that was emptied (or holds no number): there is nothing to send for it, and the save says why instead of leaving it out. */
const empty = computed(() =>
  keys.value.filter(
    (k) => typeof original.value[k] === 'number' && typeof draft.value[k] !== 'number',
  ),
)

function patch(): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  for (const k of changed.value) {
    const parts = k.split('.')
    let at = out
    parts.slice(0, -1).forEach((p) => {
      at = (at[p] ??= {}) as Record<string, unknown>
    })
    at[parts[parts.length - 1] ?? k] = draft.value[k]
  }
  return out
}

const error = ref<unknown>(null)
const save = useMutation({
  mutationFn: () =>
    endpoints.updateWarmupSettings({
      ...patch(),
      generation: settings.data.value?.generation ?? 0,
    } as Parameters<typeof endpoints.updateWarmupSettings>[0]),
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
  <div class="stack-lg" data-testid="warmup-settings">
    <WarmupPartOff
      v-if="!on"
      data-testid="settings-off"
      text="Warm-up is off. Switch it on to change its settings."
    />
    <QueryBoundary
      v-else
      :loading="settings.isPending.value"
      :error="settings.error.value"
      @retry="settings.refetch()"
    >
      <h2>Settings</h2>
      <p class="muted">
        A change of a limit takes effect at the next slice. The values marked as starting values are
        provisional until they are measured.
      </p>
      <ul v-if="settings.data.value?.warnings.length" data-testid="settings-warnings">
        <li v-for="w in settings.data.value.warnings" :key="w.field" class="notice tone-warn">
          Outside the tested range, so the limits of a chunk and of the rate may not hold as stated:
          {{ w.field }}. {{ w.message }}
        </li>
      </ul>
      <ProblemNotice v-if="error" :error="error" />
      <div class="grid-2">
        <div v-for="k in keys" :key="k" class="field">
          <label :for="`ws-${k}`">{{ INFO[k]?.label ?? k }}</label>
          <span class="muted mono" :data-testid="`key-${k}`">{{ k }}</span>
          <span
            v-if="typeof draft[k] === 'number'"
            class="badge tone-info"
            :data-testid="`start-${k}`"
            >starting value</span
          >
          <span v-if="outside.has(k)" class="badge tone-warn" :data-testid="`range-${k}`"
            >outside the tested range</span
          >
          <input
            v-if="typeof draft[k] === 'boolean'"
            :id="`ws-${k}`"
            v-model="draft[k]"
            type="checkbox"
          />
          <span v-else class="row">
            <input
              :id="`ws-${k}`"
              v-model.number="draft[k]"
              type="number"
              :aria-describedby="`ws-${k}-note`"
            />
            <span v-if="INFO[k]?.unit" class="muted" :data-testid="`unit-${k}`">{{
              INFO[k]?.unit
            }}</span>
          </span>
          <p :id="`ws-${k}-note`" class="hint">
            <span v-if="empty.includes(k)" class="error" :data-testid="`empty-${k}`"
              >Enter a number, or put the value back: an empty field cannot be saved.</span
            >
            <span v-if="k in moved && movedKeys.includes(k)" :data-testid="`moved-${k}`">
              Another administrator saved {{ String(moved[k]) }} meanwhile; your edit ({{
                String(draft[k])
              }}) is kept.
              <button type="button" class="btn btn-small" @click="useServerValue(k)">
                Use {{ String(moved[k]) }}
              </button>
            </span>
          </p>
        </div>
      </div>
      <WarmupServerOverrides :overrides="settings.data.value?.servers ?? []" />
      <GateButton
        op="updateWarmupSettings"
        variant="primary"
        :disabled="changed.length === 0 || empty.length > 0 || save.isPending.value"
        data-testid="settings-save"
        @click="save.mutate()"
      >
        Save {{ changed.length }} change(s)
      </GateButton>
    </QueryBoundary>
  </div>
</template>
