<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Why a switch cannot be used: the reason and the remedy of each blocker, and the objects that the server names (at most 20 or
// 50; the rest is a count). An object of a feature in use is a table and links to it; the objects that depend on an extension
// are listed as they are. There is never an option to cascade.
import { RouterLink } from 'vue-router'
import SafeName from '../SafeName.vue'
import RemedyLink from '../RemedyLink.vue'
import { blockerRemedy } from '@/lib/remedies/platform'
import { blockerLines, blockerTarget, isNotChecked } from '@/lib/extensions'
import type { SwitchBlocker } from '@/api/types'

defineProps<{ blockers: SwitchBlocker[]; database: string }>()

/** The label of the closed list: the objects are one click away, the sentence above says what the matter is. */
function objectsSummary(b: SwitchBlocker): string {
  const n = Math.max(b.count, b.objects.length)
  return `Show the ${n} ${n === 1 ? 'object' : 'objects'}`
}

function tableLink(database: string, object: string) {
  const [schema, table] = object.split('.')
  return { name: 'table', params: { name: database, schema: schema ?? '', table: table ?? '' } }
}
</script>

<template>
  <ul class="blockers" data-testid="blockers">
    <li v-for="b in blockers" :key="b.code + b.reason" :data-code="b.code">
      <span v-if="isNotChecked(b)" class="badge tone-warn" data-testid="not-checked">
        <span aria-hidden="true">?</span> Could not be checked
      </span>
      <strong><SafeName :value="b.reason" kind="text" :max="400" multiline /></strong>
      {{ ' ' }}<span><SafeName :value="b.remedy" kind="text" :max="400" multiline /></span>
      <RemedyLink :remedy="blockerRemedy(b.code)" />
      <details v-if="b.objects.length > 0 || b.sqlState" class="more" data-testid="blocker-details">
        <summary>
          {{ b.objects.length > 0 ? objectsSummary(b) : 'Details' }}
        </summary>
        <span v-if="b.sqlState" class="muted mono">SQLSTATE {{ b.sqlState }}</span>
        <ul v-if="b.objects.length > 0" class="objects" data-testid="blocker-objects">
          <li v-for="o in b.objects" :key="o">
            <RouterLink
              v-if="blockerTarget(b) === 'tables' && o.includes('.')"
              :to="tableLink(database, o)"
            >
              <SafeName :value="o" :max="120" />
            </RouterLink>
            <code v-else><SafeName :value="o" :max="120" /></code>
          </li>
          <li v-if="blockerLines(b).more > 0" class="muted">and {{ blockerLines(b).more }} more</li>
        </ul>
      </details>
    </li>
  </ul>
</template>

<style scoped>
.blockers {
  list-style: none;
  margin: 0;
  padding: 0;
  display: grid;
  gap: var(--s-2);
}
.more summary {
  cursor: pointer;
  color: var(--c-accent);
}
.objects li {
  min-height: 1.75rem;
  display: flex;
  align-items: center;
}
.objects {
  margin: var(--s-1) 0 0;
  padding-left: 1.2em;
  max-height: 12rem;
  overflow: auto;
}
</style>
