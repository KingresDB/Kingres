<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Shown at the top of a dialog that was opened again after the person left it for a step that must come first
// (composables/useDialogDraft.ts): what they typed is back, and "Start over" clears it. Secrets and acknowledgements (lib/dialog-drafts.ts) are
// never kept, so a dialog that has them says so with `secrets` and `acknowledgements`.
defineProps<{ show: boolean; secrets?: boolean; acknowledgements?: boolean }>()
const emit = defineEmits<{ discard: [] }>()
</script>

<template>
  <p v-if="show" class="notice tone-info" role="status" data-testid="draft-restored">
    <span aria-hidden="true">&#9432;</span>
    <span
      >What you typed before you left is back.<template v-if="secrets">
        Passwords and keys are never kept: type them again.</template
      ><template v-if="acknowledgements">
        Acknowledgements are never kept either: tick them again after you have read what the dialog
        says now.</template
      >
      <button
        type="button"
        class="btn btn-small"
        data-testid="draft-discard"
        @click="emit('discard')"
      >
        Start over
      </button></span
    >
  </p>
</template>
