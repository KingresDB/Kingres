<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The check of the recovery sheet (contract 0.49.0, design 17): the administrator types the key as it is written on the sheet and the control plane opens the key canary of the
// repository and one object of its archive with it. The key is held for the length of the call only: it is not stored by the page, not logged and not sent anywhere else, and the
// field is emptied when the answer comes.
import { ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import FormField from '@/components/FormField.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'

const props = defineProps<{
  repositoryId: number
  /** What is typed: the key of a shared-key repository, or the private key of a public-key repository. */
  what: string
}>()
const emit = defineEmits<{ checked: [] }>()
const client = useQueryClient()
const typed = ref('')
const empty = ref(false)
const done = ref(false)

const check = useMutation({
  // The request holds a secret: nothing of it stays in the mutation cache.
  gcTime: 0,
  mutationFn: () => endpoints.checkBackupKey(props.repositoryId, typed.value.trim()),
  onSuccess: async () => {
    done.value = true
    await client.invalidateQueries({ queryKey: keys.backup })
    emit('checked')
  },
  onSettled: () => {
    typed.value = ''
  },
})

function submit(): void {
  empty.value = false
  check.reset()
  if (typed.value.trim() === '') {
    empty.value = true
    return
  }
  done.value = false
  check.mutate()
}
</script>

<template>
  <form class="stack" novalidate data-testid="key-check" @submit.prevent="submit">
    <FormField
      v-slot="slot"
      :label="`Type ${props.what} as it is written on the sheet`"
      :hint="'It is used for this check only. Nothing of it is stored.'"
      :error="empty ? 'Type the key from the sheet.' : undefined"
      required
    >
      <input
        v-bind="slot"
        v-model="typed"
        class="input mono"
        type="password"
        autocomplete="off"
        spellcheck="false"
        data-testid="key-check-input"
      />
    </FormField>
    <p v-if="done" class="tone-ok notice" role="status" data-testid="key-check-ok">
      The key opens the repository: the sheet is right.
    </p>
    <ProblemNotice v-if="check.error.value" :error="check.error.value" />
    <div class="row">
      <button type="submit" class="btn" :disabled="check.isPending.value">Check the key</button>
    </div>
  </form>
</template>
