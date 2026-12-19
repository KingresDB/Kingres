<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The step that must come first, taken right here: a button ("Turn on data transfer now") that opens a small confirmation saying exactly
// what will change and what else happens, calls the same operation that the Settings page calls, shows an error in the dialog, and when it
// worked reads the affected queries again and tells the page (`fixed`) so that it can go on with what the person was doing. Nothing is
// changed without the click on the confirmation. A role that may not take the step gets no button (RemedyLink says who can).
// A step that needs several answers opens the dialog that its own page has, over this page.
import { computed, ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import ConfirmDialog from './ConfirmDialog.vue'
import GateButton from './GateButton.vue'
import ProblemNotice from './ProblemNotice.vue'
import EnableBackupFlow from './backup/EnableBackupFlow.vue'
import {
  CLONE_PARTS,
  cloneSnapshotPlan,
  settingPlan,
  type CloneSnapshotPart,
} from '@/lib/remedies/fixes'
import type { RemedyFix } from '@/lib/remedies/types'
import { keys } from '@/api/queries'
import type { OperationId } from '@/api/roles'
import { useSessionStore } from '@/stores/session'
import { useToastStore } from '@/stores/toasts'

const props = withDefaults(defineProps<{ fix: RemedyFix; small?: boolean }>(), { small: true })
const emit = defineEmits<{ fixed: [] }>()
const client = useQueryClient()
const session = useSessionStore()
const toasts = useToastStore()

const open = ref(false)
const chosen = ref<CloneSnapshotPart | null>(null)
const needsChoice = computed(
  () => props.fix.kind === 'setting' && props.fix.id === 'cloneSnapshot' && !props.fix.part,
)
const plan = computed(() => {
  if (props.fix.kind !== 'setting') return null
  if (needsChoice.value)
    return chosen.value ? cloneSnapshotPlan(chosen.value) : settingPlan(props.fix)
  return settingPlan(props.fix)
})
const op = computed<OperationId>(() =>
  props.fix.kind === 'dialog' ? 'enableBackup' : plan.value!.op,
)
const label = computed(() =>
  props.fix.kind === 'dialog' ? 'Switch backup on now' : plan.value!.button,
)

const run = useMutation({
  mutationFn: () => plan.value!.run(),
  onSuccess: async () => {
    await done(plan.value!.invalidate)
    toasts.push({ kind: 'ok', message: `${plan.value!.title}: done.` })
  },
})

/** Reads the affected queries again, and every query that is showing a refusal (it is retried: the step it waited for is taken). */
async function done(invalidate: readonly (readonly unknown[])[], close = true): Promise<void> {
  if (close) open.value = false
  // said first: the refetch below can unmount whatever showed this button
  emit('fixed')
  await Promise.all([
    ...invalidate.map((queryKey) => client.invalidateQueries({ queryKey: [...queryKey] })),
    client.invalidateQueries({ predicate: (q) => q.state.status === 'error' }),
  ])
}
function start(): void {
  run.reset()
  chosen.value = null
  open.value = true
}
async function backupDone(): Promise<void> {
  // the dialog stays open: it shows the result of the task and is closed by the person
  await done([[...keys.backup]], false)
}
const canConfirm = computed(() => !needsChoice.value || chosen.value !== null)
</script>

<template>
  <template v-if="session.can(op)">
    <GateButton :op="op" variant="primary" :small="small" data-testid="remedy-fix" @click="start">{{
      label
    }}</GateButton>
    <EnableBackupFlow
      v-if="open && fix.kind === 'dialog'"
      @close="open = false"
      @done="backupDone"
    />
    <ConfirmDialog
      v-else-if="open && plan"
      :title="plan.title"
      :confirm-label="plan.button.replace(/ now$/, '')"
      :busy="run.isPending.value"
      :confirm-disabled="!canConfirm"
      @cancel="open = false"
      @confirm="run.mutate()"
    >
      <div class="stack" data-testid="remedy-fix-dialog">
        <fieldset v-if="needsChoice" class="stack" data-testid="remedy-fix-choice">
          <legend>Which part do you need?</legend>
          <label v-for="p in CLONE_PARTS" :key="p.id" class="check"
            ><input v-model="chosen" type="radio" name="remedy-part" :value="p.id" />
            {{ p.title }}</label
          >
        </fieldset>
        <p v-if="needsChoice && !chosen" class="muted" data-testid="remedy-fix-choose">
          Choose one to continue.
        </p>
        <p data-testid="remedy-fix-changes">{{ plan.changes }}</p>
        <ul class="plain">
          <li v-for="e in plan.effects" :key="e" class="muted">{{ e }}</li>
        </ul>
        <ProblemNotice v-if="run.error.value" :error="run.error.value" />
      </div>
    </ConfirmDialog>
  </template>
</template>
