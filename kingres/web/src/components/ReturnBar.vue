<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// "Back to <page>": shown on the page of a step that another page sent the person to (lib/return-to.ts).
// It stays while they move between the tabs and sections of that page and goes when they go back, go
// elsewhere, or close it, so the trip to a prerequisite and back never loses the action they started with.
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import SafeName from '@/components/SafeName.vue'
import { draftKeys, draftOnPath } from '@/lib/dialog-drafts'
import { focusMainHeading } from '@/lib/focus-fallback'
import { RESUME_KEY, RETURN_KEY, returnLabel, safeReturnPath, withoutReturn } from '@/lib/return-to'

const route = useRoute()
const router = useRouter()
const back = ref<{
  path: string
  page: string | symbol | null | undefined
  params: string
} | null>(null)
const paramsOf = (): string => JSON.stringify(route.params)

watch(
  () => route.fullPath,
  () => {
    const from = safeReturnPath(route.query[RETURN_KEY])
    if (from && from !== withoutReturn(route.fullPath)) {
      back.value = { path: from, page: route.name, params: paramsOf() }
      return
    }
    // a move inside the page of the step (its tabs, sections) keeps the way back; another page, or the same
    // kind of page about another object, ends it
    if (
      back.value &&
      (route.name !== back.value.page ||
        paramsOf() !== back.value.params ||
        withoutReturn(route.fullPath) === back.value.path)
    )
      back.value = null
  },
  { immediate: true },
)
// The button that closes the bar is gone with it: the focus goes to the main heading of the page, not to the body.
async function close(): Promise<void> {
  back.value = null
  await nextTick()
  focusMainHeading()
}
const label = computed(() => (back.value ? returnLabel(router, back.value.path) : ''))
// A dialog that was left for this step (lib/dialog-drafts.ts): the way back reopens it with what was typed.
// the clock moves on: a draft that has expired is not promised (looked at again every minute)
const minute = ref(0)
const timer = setInterval(() => (minute.value += 1), 60_000)
onBeforeUnmount(() => clearInterval(timer))
const draft = computed(() => {
  void draftKeys.value
  void minute.value
  return back.value ? draftOnPath(back.value.path) : null
})
const target = computed(() => {
  if (!back.value) return '/'
  if (!draft.value) return back.value.path
  const at = back.value.path.indexOf('#')
  const path = at >= 0 ? back.value.path.slice(0, at) : back.value.path
  const hash = at >= 0 ? back.value.path.slice(at) : ''
  return `${path}${path.includes('?') ? '&' : '?'}${RESUME_KEY}=${encodeURIComponent(draft.value.key)}${hash}`
})
</script>

<template>
  <nav v-if="back" class="return-bar" aria-label="Way back" data-testid="return-bar">
    <RouterLink :to="target" data-testid="return-link"
      >&larr; Back to <SafeName :value="label" :max="80"
    /></RouterLink>
    <span v-if="draft" class="muted" data-testid="return-draft"
      >Go back there when this step is done: <SafeName :value="draft.title" :max="80" /> opens again
      with what you typed (acknowledgements and secrets are asked again).</span
    >
    <span v-else class="muted">Go back there when this step is done, to carry on.</span>
    <button
      type="button"
      class="btn btn-small return-close"
      aria-label="Close the way back"
      @click="close"
    >
      &times;
    </button>
  </nav>
</template>

<style scoped>
.return-bar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--s-2);
  margin-bottom: var(--s-3);
  padding: var(--s-2) var(--s-3);
  border: 1px solid var(--border, currentColor);
  border-radius: var(--radius, 6px);
}
.return-close {
  margin-left: auto;
}
</style>
