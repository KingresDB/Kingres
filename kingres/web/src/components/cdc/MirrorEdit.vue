<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The scalar settings of a mirror that is not running (`updateCdcMirror`, contract 0.56.0): the case of the names on the target, what a blocked
// table does, and how the first copy is made. Allowed in `draft`, `ready` and `paused`; the server answers 409 `mirror_active` in any other state.
// The tables and the options are not edited here: `options` would replace the whole object, and the tables are chosen when the mirror is made.
import { computed, onBeforeUnmount, ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import AppDialog from '@/components/AppDialog.vue'
import FormField from '@/components/FormField.vue'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'
import type { components } from '@/api/schema'

type S = components['schemas']
const props = defineProps<{ mirror: S['CdcMirror'] }>()

/** The states in which `updateCdcMirror` is accepted. */
const EDIT_STATES = ['draft', 'ready', 'paused']
const client = useQueryClient()
const editing = ref(false)
const saved = ref(false)
// The "saved" badge goes away after a while, so that it is not read as the state of a later edit.
let savedTimer: ReturnType<typeof setTimeout> | undefined
onBeforeUnmount(() => clearTimeout(savedTimer))
const nameCase = ref<S['CdcMirror']['nameCase']>('lower')
const onBlockedTable = ref<S['CdcMirror']['onBlockedTable']>('pause')
const snapshotMode = ref<S['CdcMirror']['snapshotMode']>('auto')

const blocked = computed(() =>
  EDIT_STATES.includes(props.mirror.state)
    ? ''
    : 'Only a mirror that is a draft, ready or paused can be changed.',
)
const changed = computed(
  () =>
    nameCase.value !== props.mirror.nameCase ||
    onBlockedTable.value !== props.mirror.onBlockedTable ||
    snapshotMode.value !== props.mirror.snapshotMode,
)

const save = useMutation({
  mutationFn: () => {
    // Only what changed is sent (a partial update, at least one member).
    const body: S['CdcMirrorUpdate'] = {}
    if (nameCase.value !== props.mirror.nameCase) body.nameCase = nameCase.value
    if (onBlockedTable.value !== props.mirror.onBlockedTable)
      body.onBlockedTable = onBlockedTable.value
    if (snapshotMode.value !== props.mirror.snapshotMode) body.snapshotMode = snapshotMode.value
    return endpoints.updateCdcMirror(props.mirror.mirrorId, body)
  },
  onSuccess: async () => {
    editing.value = false
    saved.value = true
    clearTimeout(savedTimer)
    savedTimer = setTimeout(() => (saved.value = false), 8000)
    await client.invalidateQueries({ queryKey: keys.cdcMirror(props.mirror.mirrorId) })
    await client.invalidateQueries({ queryKey: keys.cdcMirrors })
  },
})
function open(): void {
  save.reset()
  saved.value = false
  nameCase.value = props.mirror.nameCase
  onBlockedTable.value = props.mirror.onBlockedTable
  snapshotMode.value = props.mirror.snapshotMode
  editing.value = true
}
function close(): void {
  editing.value = false
  save.reset()
}
</script>

<template>
  <section class="card row" aria-label="Settings of the mirror" data-testid="mirror-edit">
    <GateButton
      op="updateCdcMirror"
      small
      :blocked-reason="blocked"
      data-testid="mirror-edit-open"
      @click="open"
    >
      Edit settings
    </GateButton>
    <span v-if="saved" class="badge tone-ok" role="status" data-testid="mirror-edit-saved">
      saved
    </span>
  </section>

  <AppDialog
    v-if="editing"
    title="Change the settings of the mirror"
    :persistent="save.isPending.value"
    @close="close"
  >
    <form id="mirror-edit-form" class="stack" novalidate @submit.prevent="save.mutate()">
      <ProblemNotice v-if="save.error.value" :error="save.error.value" />
      <FormField
        v-slot="slot"
        label="Case of the names on the target"
        hint="Lower folds the names of the source to lower case; exact keeps them and quotes them."
      >
        <select v-bind="slot" v-model="nameCase" class="input">
          <option value="lower">lower</option>
          <option value="exact">exact</option>
        </select>
      </FormField>
      <FormField
        v-slot="slot"
        label="When a table is blocked"
        hint="Pause stops the whole mirror until you decide the table; skip leaves the table out and goes on."
      >
        <select v-bind="slot" v-model="onBlockedTable" class="input">
          <option value="pause">pause</option>
          <option value="skip">skip</option>
        </select>
      </FormField>
      <FormField
        v-slot="slot"
        label="The first copy"
        hint="Auto lets the connector choose; initial copies every table first; incremental copies in chunks while the stream runs."
      >
        <select v-bind="slot" v-model="snapshotMode" class="input">
          <option value="auto">auto</option>
          <option value="initial">initial</option>
          <option value="incremental">incremental</option>
        </select>
      </FormField>
      <p v-if="!changed" class="muted" data-testid="mirror-edit-unchanged">
        Nothing is changed yet.
      </p>
    </form>
    <template #footer>
      <button type="button" class="btn" :disabled="save.isPending.value" @click="close">
        Cancel
      </button>
      <button
        type="submit"
        form="mirror-edit-form"
        class="btn btn-primary"
        :disabled="save.isPending.value || !changed"
        data-testid="mirror-edit-save"
      >
        Save
      </button>
    </template>
  </AppDialog>
</template>
