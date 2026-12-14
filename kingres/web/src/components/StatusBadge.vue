<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// A status is always shown as icon + text, never as colour alone. The icon is drawn (AppIcon) for the
// glyphs that lib/status.ts uses; any other glyph is shown as text.
import AppIcon from './AppIcon.vue'
import { GLYPH_ICON } from '@/lib/icons'
import type { StatusMeta } from '@/lib/status'

defineProps<{ meta: StatusMeta; label?: string }>()
</script>

<template>
  <span class="badge" :class="`tone-${meta.tone}`" :data-tone="meta.tone" :title="meta.hint">
    <AppIcon v-if="GLYPH_ICON[meta.icon]" :name="GLYPH_ICON[meta.icon]!" :size="12" />
    <span v-else aria-hidden="true">{{ meta.icon }}</span>
    <span>{{ label ?? meta.label }}</span>
  </span>
</template>
