<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import CopyButton from './CopyButton.vue'
import SafeName from './SafeName.vue'
import { PARENT_ROUTE } from '@/lib/route-parents'
import { hasHelp } from '@/lib/help'
import { useHelpPanel } from '@/composables/useHelpPanel'

// One head for every page: the path above the title (where the page sits, with a link to each level up),
// the title, one line of purpose, and the primary actions at the right (slot `actions`; the main one last).
// `copyValue`: a name or address worth copying (database name, server address); a button beside the title copies it.
// `crumbs`: the path, when the page wants another one than the one made from the route table.
export interface Crumb {
  label: string
  to?: { name: string; params?: Record<string, string> }
}
const props = defineProps<{
  title: string
  subtitle?: string
  copyValue?: string
  crumbs?: Crumb[]
}>()

const PARENT = PARENT_ROUTE
const help = useHelpPanel()
const route = useRoute() as ReturnType<typeof useRoute> | undefined
const router = useRouter() as ReturnType<typeof useRouter> | undefined

function paramText(name: string): string {
  const v = route?.params[name]
  return Array.isArray(v) ? (v[0] ?? '') : (v ?? '')
}
function labelOf(name: string): string {
  switch (name) {
    case 'server':
      return paramText('id')
    case 'database':
      return paramText('name')
    case 'table':
      return `${paramText('schema')}.${paramText('table')}`
    case 'mirror':
      return paramText('id')
    default:
      return String(router?.getRoutes().find((r) => r.name === name)?.meta.title ?? name)
  }
}
function paramsFor(name: string): Record<string, string> | undefined {
  if (name === 'server' || name === 'mirror') return { id: paramText('id') }
  if (name === 'database') return { name: paramText('name') }
  return undefined
}

const trail = computed<Crumb[]>(() => {
  if (props.crumbs) return props.crumbs
  const current = route?.name ? String(route.name) : ''
  if (!current) return []
  const chain: string[] = [current]
  while (PARENT[chain[0]!]) chain.unshift(PARENT[chain[0]!]!)
  const root = chain[0]!
  const scope = router?.getRoutes().find((r) => r.name === root)?.meta.nav
  const out: Crumb[] = []
  if (scope === 'server') out.push({ label: 'This server', to: { name: 'this-server' } })
  else out.push({ label: 'Cluster' })
  for (const name of chain) {
    out.push({
      label: labelOf(name),
      to: name === current ? undefined : { name, params: paramsFor(name) },
    })
  }
  // The section and its first page can carry the same words (the section This server and its page This server): the
  // section is then left out, at every depth, so the path never reads "This server / This server / Local logs".
  return out.length > 1 && out[0]!.label === out[1]!.label ? out.slice(1) : out
})
</script>

<template>
  <header class="page-head">
    <nav v-if="trail.length > 1" class="crumbs" aria-label="Breadcrumb">
      <ol>
        <li v-for="(c, i) in trail" :key="i">
          <RouterLink v-if="c.to" :to="c.to"
            ><SafeName :value="c.label" kind="text" :max="60"
          /></RouterLink>
          <span v-else :aria-current="i === trail.length - 1 ? 'page' : undefined"
            ><SafeName :value="c.label" kind="text" :max="60"
          /></span>
        </li>
      </ol>
    </nav>
    <div class="row-between head-main">
      <div class="stack head-text">
        <div class="row title-row">
          <!-- eslint-disable-next-line vuejs-accessibility/heading-has-content -->
          <h1><SafeName :value="title" kind="text" :max="120" /></h1>
          <CopyButton v-if="copyValue" :value="copyValue" label="Copy to the clipboard" />
        </div>
        <p v-if="subtitle" class="muted"><SafeName :value="subtitle" kind="text" :max="300" /></p>
      </div>
      <div class="row head-actions">
        <button
          v-if="hasHelp(route?.name)"
          id="page-help-button"
          type="button"
          class="btn help-toggle"
          aria-controls="page-help"
          aria-keyshortcuts="h"
          :aria-expanded="help.isOpen()"
          title="Show or hide the help for this page (h)"
          data-testid="page-help-button"
          @click="help.toggle()"
        >
          <span class="help-mark" aria-hidden="true">?</span> Help
        </button>
        <slot name="actions" />
      </div>
    </div>
  </header>
</template>

<style scoped>
.page-head {
  margin-bottom: var(--s-5);
  padding-bottom: var(--s-4);
  border-bottom: 1px solid var(--c-border);
}
.head-main {
  align-items: flex-end;
  gap: var(--s-3) var(--s-5);
}
.head-text {
  gap: var(--s-1);
  min-width: 0;
}
.title-row {
  gap: var(--s-2);
  flex-wrap: nowrap;
}
.head-actions {
  justify-content: flex-end;
}
.crumbs {
  margin-bottom: var(--s-2);
  font-size: var(--fs-sm);
}
.crumbs ol {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0 var(--s-1);
  margin: 0;
  padding: 0;
  list-style: none;
  color: var(--c-text-muted);
}
.crumbs li + li::before {
  content: '/';
  margin-right: var(--s-1);
  color: var(--c-border-strong);
}
.crumbs a {
  color: var(--c-text-muted);
  text-decoration: none;
}
.crumbs a:hover {
  color: var(--c-accent);
  text-decoration: underline;
}
.crumbs [aria-current='page'] {
  color: var(--c-text);
  font-weight: 500;
}
.help-mark {
  display: inline-grid;
  place-items: center;
  width: 1.25em;
  height: 1.25em;
  margin-right: 0.25em;
  border: 1px solid currentColor;
  border-radius: 50%;
  font-size: 0.85em;
  font-weight: 600;
  line-height: 1;
}
.help-toggle[aria-expanded='true'] {
  background: var(--c-info-bg);
  color: var(--c-info-fg);
}
@media (max-width: 640px) {
  .help-toggle {
    padding-inline: var(--s-2);
    min-width: 0;
  }
  .head-actions {
    justify-content: flex-start;
  }
}
</style>
