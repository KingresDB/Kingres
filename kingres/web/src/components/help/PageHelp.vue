<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The help beside a page (the Help button of the page head, or the key "h"). On a wide screen it is a side panel
// next to the page, which stays usable (not a modal: focus is not trapped); on a narrow screen it is a sheet over the
// page and a modal dialog (focus is trapped, the page behind is not reachable). The text is static per page and tab
// (src/lib/help); the tab that is open on the page is shown first.
import { computed, nextTick, onBeforeUnmount, onMounted, ref, shallowReactive, watch } from 'vue'
import { useSingleKeyShortcuts } from '@/composables/useSingleKeyShortcuts'
import { RouterLink, useRoute } from 'vue-router'
import { useHelpPanel } from '@/composables/useHelpPanel'
import { docUrl, hasHelp, loadHelp } from '@/lib/help'
import type { HelpTab, HelpTask, PageHelp as Help } from '@/lib/help/types'

const route = useRoute()
const panel = useHelpPanel()
const root = ref<HTMLElement | null>(null)
const heading = ref<HTMLElement | null>(null)
const body = ref<HTMLElement | null>(null)
const cache = shallowReactive(new Map<string, Help>())
const failed = ref(false)
const retried = ref(false)
const singleKeys = useSingleKeyShortcuts()

const name = computed(() => (typeof route.name === 'string' ? route.name : ''))
const visible = computed(() => panel.isOpen() && hasHelp(name.value))
// The text of the page that is shown now; the text of a page already read stays, so a round trip never waits again.
const content = computed<Help | undefined>(() => cache.get(name.value))
const title = computed(() => String(route.meta.title ?? 'This page'))
const headingId = 'page-help-title'

async function load(): Promise<void> {
  const wanted = name.value
  if (!hasHelp(wanted) || cache.has(wanted)) return
  if (failed.value) retried.value = true
  failed.value = false
  try {
    const found = await loadHelp(wanted)
    if (wanted !== name.value) return
    if (found) cache.set(wanted, found)
    failed.value = found === undefined
  } catch {
    // The chunk could not be fetched (offline, a new release behind a stale tab); the panel says so and offers a retry.
    if (wanted === name.value) failed.value = true
  }
}
watch(
  [visible, name],
  () => {
    if (visible.value) void load()
  },
  { immediate: true },
)
watch(name, () => {
  failed.value = false
  retried.value = false
  void nextTick(() => body.value?.scrollTo?.({ top: 0 }))
})

// The tab that is open on the page: `?tab=`, else the page's own default.
const tabId = computed(() => {
  const t = route.query.tab
  const id = typeof t === 'string' ? t : ''
  const known = content.value?.tabs
  if (known && Object.hasOwn(known, id)) return id
  return content.value?.defaultTab ?? ''
})
const currentTab = computed<HelpTab | undefined>(() =>
  content.value?.tabs && tabId.value ? content.value.tabs[tabId.value] : undefined,
)
const otherTabs = computed<HelpTab[]>(() =>
  Object.entries(content.value?.tabs ?? {})
    .filter(([id]) => id !== tabId.value)
    .map(([, tab]) => tab),
)

// Focus: opening it moves focus to the heading (so a screen reader says what opened). When it closes (by its own button, Escape, the
// key h or the sheet leaving on navigation) and focus was inside it or had fallen to the page body, focus goes to the Help button
// if the page has one, else to the main heading, as a dialog does. Restoring an open panel at page load does not take focus.
let mounted = false
watch(visible, (now, before) => {
  if (!mounted) return
  if (now && !before) {
    void nextTick(() => heading.value?.focus())
    return
  }
  if (!now && before) {
    const active = document.activeElement
    const lost =
      active === null || active === document.body || (root.value?.contains(active) ?? false)
    // the panel is gone after the next tick; judge by what held focus before it
    if (lost || !document.contains(active)) {
      void nextTick(() => {
        const button = document.getElementById('page-help-button')
        if (button) button.focus()
        else
          (
            document.querySelector<HTMLElement>('#main h1') ?? document.getElementById('main')
          )?.focus()
      })
    }
  }
})
void nextTick(() => (mounted = true))

function close(): void {
  panel.close()
}

// A link in the sheet leaves it: on a phone the sheet would otherwise hide the page the link opened.
watch(
  () => route.fullPath,
  () => {
    if (panel.narrow.value) panel.close()
  },
)

const FOCUSABLE = 'a[href], button:not([disabled]), summary, [tabindex]:not([tabindex="-1"])'
function onKeydown(event: KeyboardEvent): void {
  if (!visible.value || event.defaultPrevented) return
  if (event.key === 'Escape') {
    // A dialog of the page has its own Escape; the panel's own sheet is the one dialog that does not count.
    const other = Array.from(document.querySelectorAll('[role="dialog"]')).some(
      (d) => d !== root.value,
    )
    if (other) return
    event.preventDefault()
    close()
    return
  }
  if (
    event.key === 'h' &&
    panel.narrow.value &&
    singleKeys.value === 'on' &&
    !event.ctrlKey &&
    !event.metaKey &&
    !event.altKey
  ) {
    // The shell ignores keys while a dialog exists; the sheet is one, so it takes the key itself.
    event.preventDefault()
    close()
    return
  }
  if (event.key !== 'Tab' || !panel.narrow.value || !root.value) return
  // The sheet is modal: when focus is not inside it (it fell to the page after a click on text), Tab comes back to it
  // instead of walking into the page behind.
  if (!root.value.contains(document.activeElement)) {
    event.preventDefault()
    heading.value?.focus()
    return
  }
  const items = Array.from(root.value.querySelectorAll<HTMLElement>(FOCUSABLE))
  const first = items[0]
  const last = items[items.length - 1]
  if (!first || !last) return
  if (
    event.shiftKey &&
    (document.activeElement === first ||
      document.activeElement === root.value ||
      document.activeElement === heading.value)
  ) {
    event.preventDefault()
    last.focus()
  } else if (!event.shiftKey && document.activeElement === last) {
    event.preventDefault()
    first.focus()
  }
}
onMounted(() => window.addEventListener('keydown', onKeydown))
onBeforeUnmount(() => window.removeEventListener('keydown', onKeydown))

function reload(): void {
  window.location.reload()
}

function taskKey(t: HelpTask, i: number): string {
  return `${i}-${t.title}`
}
</script>

<template>
  <template v-if="visible">
    <!-- eslint-disable-next-line vuejs-accessibility/no-static-element-interactions, vuejs-accessibility/click-events-have-key-events -->
    <div v-if="panel.narrow.value" class="help-scrim" @click="close" />
    <aside
      id="page-help"
      ref="root"
      class="page-help"
      :class="{ sheet: panel.narrow.value }"
      :role="panel.narrow.value ? 'dialog' : undefined"
      :aria-modal="panel.narrow.value ? 'true' : undefined"
      :aria-labelledby="headingId"
      data-testid="page-help"
    >
      <header class="help-head">
        <h2 :id="headingId" ref="heading" tabindex="-1">Help: {{ title }}</h2>
        <button type="button" class="btn btn-small" data-testid="page-help-close" @click="close">
          Close
        </button>
      </header>
      <div ref="body" class="help-body">
        <p v-if="failed" class="muted" role="status">
          The help for this page could not be loaded.
          <button v-if="!retried" type="button" class="btn btn-small" @click="load">
            Try again
          </button>
          <button v-else type="button" class="btn btn-small" @click="reload">
            Reload the page
          </button>
        </p>
        <p v-else-if="!content" class="muted" role="status">Loading the help…</p>
        <template v-else>
          <section v-if="currentTab" class="block tab-block" data-testid="help-current-tab">
            <h3>This tab: {{ currentTab.title }}</h3>
            <p v-if="currentTab.purpose">{{ currentTab.purpose }}</p>
            <template v-if="currentTab.before?.length">
              <h4>Before you start</h4>
              <ul>
                <li v-for="b in currentTab.before" :key="b">{{ b }}</li>
              </ul>
            </template>
            <details
              v-for="(t, i) in currentTab.tasks"
              :key="taskKey(t, i)"
              class="task"
              :open="i === 0"
            >
              <summary>{{ t.title }}</summary>
              <ol>
                <li v-for="s in t.steps" :key="s">{{ s }}</li>
              </ol>
              <p v-if="t.links?.length" class="links">
                <RouterLink v-for="l in t.links" :key="l.label" :to="l.to">{{
                  l.label
                }}</RouterLink>
              </p>
            </details>
            <dl v-if="currentTab.terms?.length" class="terms">
              <template v-for="x in currentTab.terms" :key="x.term">
                <dt>{{ x.term }}</dt>
                <dd>{{ x.meaning }}</dd>
              </template>
            </dl>
          </section>

          <section class="block">
            <h3>What this page is for</h3>
            <p v-for="p in content.purpose" :key="p">{{ p }}</p>
          </section>

          <section v-if="content.before?.length" class="block">
            <h3>Before you start</h3>
            <ul>
              <li v-for="b in content.before" :key="b">{{ b }}</li>
            </ul>
          </section>

          <section v-if="content.tasks.length" class="block">
            <h3>Common tasks</h3>
            <details
              v-for="(t, i) in content.tasks"
              :key="taskKey(t, i)"
              class="task"
              :open="!currentTab && i === 0"
            >
              <summary>{{ t.title }}</summary>
              <ol>
                <li v-for="s in t.steps" :key="s">{{ s }}</li>
              </ol>
              <p v-if="t.links?.length" class="links">
                <RouterLink v-for="l in t.links" :key="l.label" :to="l.to">{{
                  l.label
                }}</RouterLink>
              </p>
            </details>
          </section>

          <section v-if="otherTabs.length" class="block">
            <h3>The other tabs</h3>
            <details v-for="t in otherTabs" :key="t.title" class="task">
              <summary>{{ t.title }}</summary>
              <p v-if="t.purpose">{{ t.purpose }}</p>
              <template v-if="t.before?.length">
                <h4>Before you start</h4>
                <ul>
                  <li v-for="b in t.before" :key="b">{{ b }}</li>
                </ul>
              </template>
              <template v-for="(x, i) in t.tasks" :key="taskKey(x, i)">
                <h4>{{ x.title }}</h4>
                <ol>
                  <li v-for="s in x.steps" :key="s">{{ s }}</li>
                </ol>
                <p v-if="x.links?.length" class="links">
                  <RouterLink v-for="l in x.links" :key="l.label" :to="l.to">{{
                    l.label
                  }}</RouterLink>
                </p>
              </template>
              <dl v-if="t.terms?.length" class="terms">
                <template v-for="x in t.terms" :key="x.term">
                  <dt>{{ x.term }}</dt>
                  <dd>{{ x.meaning }}</dd>
                </template>
              </dl>
            </details>
          </section>

          <section v-if="content.terms?.length" class="block">
            <h3>Key terms</h3>
            <dl class="terms">
              <template v-for="x in content.terms" :key="x.term">
                <dt>{{ x.term }}</dt>
                <dd>{{ x.meaning }}</dd>
              </template>
            </dl>
          </section>

          <section v-if="content.learnMore?.length" class="block">
            <h3>Learn more</h3>
            <ul>
              <li v-for="d in content.learnMore" :key="d.file + (d.anchor ?? '')">
                <a :href="docUrl(d)" target="_blank" rel="noopener noreferrer">{{ d.label }}</a>
              </li>
            </ul>
          </section>
        </template>
      </div>
      <footer class="help-foot muted">Press <kbd>h</kbd> to show or hide this help.</footer>
    </aside>
  </template>
</template>

<style scoped>
.page-help {
  position: sticky;
  top: var(--topbar-h);
  align-self: flex-start;
  flex: none;
  width: 24rem;
  height: calc(100vh - var(--topbar-h));
  display: flex;
  flex-direction: column;
  background: var(--c-surface);
  border-left: 1px solid var(--c-border);
  font-size: var(--fs-sm);
}
.help-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--s-3);
  padding: var(--s-3) var(--s-4);
  border-bottom: 1px solid var(--c-border);
}
.help-head h2 {
  margin: 0;
  font-size: var(--fs-md);
}
.help-head h2:focus {
  outline: none;
}
.help-head h2:focus-visible {
  outline: 2px solid var(--c-focus);
  outline-offset: 2px;
}
.help-body {
  flex: 1;
  overflow-y: auto;
  padding: var(--s-3) var(--s-4) var(--s-5);
}
.help-foot {
  padding: var(--s-2) var(--s-4);
  border-top: 1px solid var(--c-border);
  font-size: var(--fs-xs);
}
.block {
  margin-bottom: var(--s-4);
}
.block h3 {
  margin: 0 0 var(--s-2);
  font-size: var(--fs-sm);
  text-transform: uppercase;
  letter-spacing: 0.04em;
  color: var(--c-text-muted);
}
.block h4 {
  margin: var(--s-3) 0 var(--s-1);
  font-size: var(--fs-sm);
}
.block p {
  margin: 0 0 var(--s-2);
  line-height: 1.5;
}
.block ul,
.block ol {
  margin: 0 0 var(--s-2);
  padding-left: 1.25rem;
  line-height: 1.5;
}
.block li {
  margin-bottom: var(--s-1);
}
.tab-block {
  padding: var(--s-3);
  background: var(--c-info-bg);
  border-radius: var(--radius);
}
.tab-block h3 {
  color: var(--c-info-fg);
}
.task {
  border: 1px solid var(--c-border);
  border-radius: var(--radius-sm);
  background: var(--c-surface);
  margin-bottom: var(--s-2);
  padding: 0 var(--s-3);
}
.task summary {
  cursor: pointer;
  padding: var(--s-2) 0;
  font-weight: 600;
}
.task[open] summary {
  border-bottom: 1px solid var(--c-border);
  margin-bottom: var(--s-2);
}
.links {
  display: flex;
  flex-wrap: wrap;
  gap: var(--s-1) var(--s-3);
}
.terms {
  margin: 0;
}
.terms dt {
  font-weight: 600;
  margin-top: var(--s-2);
}
.terms dd {
  margin: 0;
  color: var(--c-text-muted);
  line-height: 1.5;
}
.help-scrim {
  position: fixed;
  inset: var(--topbar-h) 0 0 0;
  z-index: 70;
  background: var(--c-overlay);
}
/* Between a phone and a wide desktop there is no room to push the page: the panel lies over its right edge. */
@media (max-width: 1199px) {
  .page-help {
    position: fixed;
    right: 0;
    top: var(--topbar-h);
    z-index: 60;
    box-shadow: var(--shadow);
  }
}
@media (max-width: 860px) {
  .page-help.sheet {
    z-index: 71;
    left: 0;
    width: 100%;
    height: calc(100vh - var(--topbar-h));
    height: calc(100dvh - var(--topbar-h));
    border-left: 0;
  }
}
</style>
