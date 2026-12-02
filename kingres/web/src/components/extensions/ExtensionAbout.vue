<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// What an extension is, in words (contract 0.45.0): the description from the registry, collapsed under the summary and opened by a
// button, and the conflicts with other extensions of the registry as warning lines that name the other extension. A conflict whose
// other extension is installed in the same database is not drawn here: the Extensions tab shows it before the switch
// (ExtensionInstalledConflicts). The texts come from the registry; they go through SafeName.
import { computed, ref } from 'vue'
import SafeName from '../SafeName.vue'
import { splitConflicts } from '@/lib/extensions'
import type { OtherExtensionConflict } from '@/api/types'

const props = withDefaults(
  defineProps<{
    name: string
    description: string
    conflicts: OtherExtensionConflict[]
    /** The other extensions that are installed in the same database (empty on the cluster page). */
    installed?: ReadonlySet<string>
  }>(),
  { installed: () => new Set<string>() },
)

const open = ref(false)
const bodyId = computed(() => `ext-about-${props.name}`)
const lines = computed(() => splitConflicts(props.conflicts, props.installed).others)
</script>

<template>
  <div class="about">
    <button
      v-if="description"
      type="button"
      class="btn-link"
      :aria-expanded="open"
      :aria-controls="bodyId"
      :data-testid="`about-toggle-${name}`"
      @click="open = !open"
    >
      {{ open ? 'Hide the description' : 'What it is' }}
    </button>
    <p v-if="description" v-show="open" :id="bodyId" class="body" :data-testid="`about-${name}`">
      <SafeName :value="description" kind="text" :max="2000" multiline />
    </p>
    <ul v-if="lines.length > 0" class="plain-list" :data-testid="`conflicts-${name}`">
      <li v-for="c in lines" :key="c.name" class="notice tone-warn">
        <span aria-hidden="true">&#9650;</span>
        <span>
          <strong
            >Conflicts with <code><SafeName :value="c.name" :max="80" /></code>.</strong
          >
          <SafeName :value="c.text" kind="text" :max="400" multiline />
        </span>
      </li>
    </ul>
  </div>
</template>

<style scoped>
.about {
  margin: var(--s-1) 0;
  font-size: var(--fs-sm);
}
.body {
  margin: var(--s-1) 0;
  max-width: 44rem;
}
.plain-list {
  list-style: none;
  margin: var(--s-1) 0 0;
  padding: 0;
  display: grid;
  gap: var(--s-1);
}
</style>
