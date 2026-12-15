<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The notes of a release (text from GitHub): read by lib/safe-markdown, shown as text nodes only (no HTML is ever made from them), in a box that scrolls, so a long line or a long
// text cannot widen the page (issue 91).
import { computed } from 'vue'
import { parseNotes } from '@/lib/safe-markdown'

const props = defineProps<{ notes: string }>()
const blocks = computed(() => parseNotes(props.notes))
</script>

<template>
  <div class="release-notes" tabindex="0" role="region" aria-label="Release notes">
    <template v-for="(b, i) in blocks" :key="i">
      <component :is="`h${Math.min(b.level + 2, 6)}`" v-if="b.kind === 'heading'">
        <template v-for="(p, j) in b.inline" :key="j"
          ><code v-if="p.kind === 'code'">{{ p.text }}</code
          ><strong v-else-if="p.kind === 'bold'">{{ p.text }}</strong
          ><template v-else>{{ p.text }}</template></template
        >
      </component>
      <p v-else-if="b.kind === 'paragraph'">
        <template v-for="(p, j) in b.inline" :key="j"
          ><code v-if="p.kind === 'code'">{{ p.text }}</code
          ><strong v-else-if="p.kind === 'bold'">{{ p.text }}</strong
          ><template v-else>{{ p.text }}</template></template
        >
      </p>
      <component :is="b.ordered ? 'ol' : 'ul'" v-else-if="b.kind === 'list'">
        <li v-for="(item, k) in b.items" :key="k">
          <template v-for="(p, j) in item" :key="j"
            ><code v-if="p.kind === 'code'">{{ p.text }}</code
            ><strong v-else-if="p.kind === 'bold'">{{ p.text }}</strong
            ><template v-else>{{ p.text }}</template></template
          >
        </li>
      </component>
      <pre v-else class="notes-code">{{ b.text }}</pre>
    </template>
  </div>
</template>

<style scoped>
.release-notes {
  max-height: 24rem;
  max-width: 100%;
  overflow: auto;
  overflow-wrap: anywhere;
  padding: var(--s-2) var(--s-3);
  border: 1px solid var(--c-border);
  border-radius: 6px;
}
.release-notes :deep(pre) {
  overflow-x: auto;
  white-space: pre;
}
</style>
