<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Shows an API error. The wording comes from describeProblem (keyed on Problem.code).
// "Not available on this server version yet" is shown as calm information, not as a failure.
import { computed, onBeforeUnmount, watch } from 'vue'
import SafeName from './SafeName.vue'
import RemedyLink from './RemedyLink.vue'
import { remedyFor } from '@/lib/remedies'
import { safeText } from '@/lib/safe-text'
import { ApiError, describeProblem } from '@/api/problem'
import { claimOnce, releaseOnce, isFirstOfOnce } from '@/lib/notice-once'

const props = defineProps<{ error: unknown }>()
// `fixed` is only a notice that the step the refusal needed was taken (the failed queries were already read again); it never means retry: a page
// whose retry handler repeats a mutation must not repeat it because of a fix. A page that wants to go on binds `fixed` itself.
const emit = defineEmits<{ retry: []; fixed: [] }>()

const view = computed(() => describeProblem(props.error))
/** The step the refusal needs first, when its code names one (lib/remedies). */
const remedy = computed(() => remedyFor(view.value.code))
/** `Problem.reasons` (contract 0.35.0): one entry for each object that the refusal names, at most 50. */
const reasons = computed(() =>
  props.error instanceof ApiError ? (props.error.problem.reasons ?? []).slice(0, 50) : [],
)
// A problem that is about the whole server (no manager leader) is said once on a page, not in every card that failed because of it.
const once = computed(() => view.value.code === 'leader_unavailable')
const ticket = Symbol('notice')
watch(
  once,
  (on) => {
    if (on) claimOnce('leader_unavailable', ticket)
    else releaseOnce('leader_unavailable', ticket)
  },
  { immediate: true },
)
onBeforeUnmount(() => releaseOnce('leader_unavailable', ticket))
const repeated = computed(() => once.value && !isFirstOfOnce('leader_unavailable', ticket))
const icon = computed(() =>
  view.value.tone === 'info' ? 'ⓘ' : view.value.tone === 'warning' ? '▲' : '✖',
)
const toneClass = computed(() => `tone-${view.value.tone === 'warning' ? 'warn' : view.value.tone}`)
</script>

<template>
  <p v-if="repeated" class="muted" data-testid="problem-repeated" :data-code="view.code">
    Not available: there is no manager leader (see the notice on this page).
  </p>
  <div
    v-else
    class="notice"
    :class="toneClass"
    :role="view.tone === 'info' ? 'status' : 'alert'"
    :data-code="view.code"
  >
    <span aria-hidden="true">{{ icon }}</span>
    <div class="stack" style="gap: var(--s-1)">
      <strong>{{ view.heading }}</strong>
      <span><SafeName :value="view.message" kind="text" :max="600" multiline /></span>
      <span v-if="view.retryAfterSeconds !== null" data-retry-after>
        The server asks you to wait {{ view.retryAfterSeconds }}
        {{ view.retryAfterSeconds === 1 ? 'second' : 'seconds' }} before you try again.
      </span>
      <ul
        v-if="reasons.length > 0"
        data-testid="problem-reasons"
        style="margin: 0; padding-left: 1.2em"
      >
        <li v-for="(r, i) in reasons" :key="i">
          <code><SafeName :value="r.object" kind="text" :max="120" /></code>
        </li>
      </ul>
      <span v-if="view.sqlState" class="mono">SQLSTATE {{ safeText(view.sqlState, 10) }}</span>
      <ul v-if="Object.keys(view.fieldErrors).length" style="margin: 0; padding-left: 1.2em">
        <li v-for="(msg, field) in view.fieldErrors" :key="field">
          <code><SafeName :value="String(field).replace(/^\//, '')" kind="text" :max="80" /></code>:
          <SafeName :value="msg" kind="text" :max="300" />
        </li>
      </ul>
      <RemedyLink v-if="remedy" :remedy="remedy" @fixed="emit('fixed')" />
      <span v-if="view.requestId" class="muted"
        >Request id: <code><SafeName :value="view.requestId" kind="text" :max="80" /></code
      ></span>
      <div v-if="view.retryable">
        <button type="button" class="btn btn-small" @click="emit('retry')">Try again</button>
      </div>
    </div>
  </div>
</template>
