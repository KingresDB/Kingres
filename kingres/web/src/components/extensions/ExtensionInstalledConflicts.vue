<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The conflicts of an extension with an extension that is already installed in the same database (contract 0.45.0). They are
// shown in full, in the warning colour, before the switch: adding this extension next to the installed one is what they warn
// about. They do not disable the switch; the server stays the guard.
import { computed } from 'vue'
import SafeName from '../SafeName.vue'
import { splitConflicts } from '@/lib/extensions'
import type { OtherExtensionConflict } from '@/api/types'

const props = defineProps<{
  name: string
  conflicts: OtherExtensionConflict[]
  installed: ReadonlySet<string>
}>()
const lines = computed(() => splitConflicts(props.conflicts, props.installed).installed)
</script>

<template>
  <ul
    v-if="lines.length > 0"
    class="stack installed-conflicts"
    :data-testid="`installed-conflicts-${name}`"
  >
    <li v-for="c in lines" :key="c.name" class="notice tone-warn">
      <span aria-hidden="true">&#9650;</span>
      <span>
        <strong
          >Conflicts with <code><SafeName :value="c.name" :max="80" /></code>, which is installed in
          this database.</strong
        >
        <SafeName :value="c.text" kind="text" :max="400" multiline />
      </span>
    </li>
  </ul>
</template>

<style scoped>
.installed-conflicts {
  list-style: none;
  margin: 0 0 var(--s-2);
  padding: 0;
  max-width: 28rem;
  font-size: var(--fs-sm);
}
</style>
