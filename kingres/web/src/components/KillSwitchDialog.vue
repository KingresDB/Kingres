<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The kill switch of atomic visibility (contract 0.51.0, `killAtomicVisibility` and `unkillAtomicVisibility`, kingres_admin; phase 8, not
// released). It is cluster-wide, not per database, and it is not a task: it answers at once with the servers that have not applied it yet.
// The dialog says what the switch does and what it does not: recording goes on, so switching back is safe.
import { ref } from 'vue'
import { useQueryClient } from '@tanstack/vue-query'
import ConfirmDialog from './ConfirmDialog.vue'
import ProblemNotice from './ProblemNotice.vue'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'
import type { AtomicVisibilityKill } from '@/api/types'

const props = defineProps<{ databaseName: string; on: boolean }>()
const emit = defineEmits<{ close: []; done: [state: AtomicVisibilityKill] }>()

const client = useQueryClient()
const busy = ref(false)
const error = ref<unknown>(null)

async function confirm(): Promise<void> {
  busy.value = true
  error.value = null
  try {
    const state = props.on
      ? await endpoints.killAtomicVisibility()
      : await endpoints.unkillAtomicVisibility()
    await client.invalidateQueries({ queryKey: keys.atomicVisibility(props.databaseName) })
    emit('done', state)
    emit('close')
  } catch (e) {
    error.value = e
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <ConfirmDialog
    :title="on ? 'Switch atomic visibility off everywhere' : 'Take the kill switch off'"
    :confirm-label="on ? 'Kill switch on' : 'Kill switch off'"
    :danger="on"
    :busy="busy"
    @confirm="confirm"
    @cancel="emit('close')"
  >
    <template v-if="on">
      <p data-testid="kill-text">
        Every statement that starts after the reload runs as it did without atomic visibility, on
        every database of the cluster. Statements that are running finish as they are. Recording
        goes on, so the evidence stays continuous and switching back is safe.
      </p>
      <p>
        Use it when covered statements fail or wait more than you can accept. It does not change the
        stage of any database.
      </p>
    </template>
    <template v-else>
      <p data-testid="kill-text">
        Statements that start after the reload use the stage of their database again. Nothing else
        changes.
      </p>
    </template>
    <ProblemNotice v-if="error" :error="error" />
  </ConfirmDialog>
</template>
