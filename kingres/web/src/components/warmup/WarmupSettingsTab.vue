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

const draft = ref<Record<string, number | boolean>>({})
const original = ref<Record<string, number | boolean>>({})
watch(
  () => settings.data.value,
  (s) => {
    const m: Record<string, number | boolean> = {}
    for (const l of leaves(s)) m[l.path.join('.')] = l.value
    original.value = m
    draft.value = { ...m }
  },
  { immediate: true },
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
          <label :for="`ws-${k}`">{{ k }}</label>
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
          <input v-else :id="`ws-${k}`" v-model.number="draft[k]" type="number" />
        </div>
      </div>
      <WarmupServerOverrides :overrides="settings.data.value?.servers ?? []" />
      <GateButton
        op="updateWarmupSettings"
        variant="primary"
        :disabled="changed.length === 0 || save.isPending.value"
        data-testid="settings-save"
        @click="save.mutate()"
      >
        Save {{ changed.length }} change(s)
      </GateButton>
    </QueryBoundary>
  </div>
</template>
