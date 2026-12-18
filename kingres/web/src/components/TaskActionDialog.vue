<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// A dialog for an operation that answers 202 + Task: it first states the consequence (default
// slot) and asks for confirmation, then follows the task and shows its progress.
// Field errors returned by the server are passed to the slot so forms can show them inline.
import { computed, getCurrentInstance, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { RouterLink } from 'vue-router'
import type { QueryKey } from '@tanstack/vue-query'
import AppDialog from './AppDialog.vue'
import TypeToConfirm from './TypeToConfirm.vue'
import ProblemNotice from './ProblemNotice.vue'
import TaskProgress from './TaskProgress.vue'
import GateButton from './GateButton.vue'
import { endpoints } from '@/api/endpoints'
import { describeProblem } from '@/api/problem'
import type { Task } from '@/api/types'
import { useTaskAction } from '@/composables/useTask'
import { WAL_MOVE_WARNING_RESUME, isWalMoveWarningPause } from '@/lib/walmove'

const props = withDefaults(
  defineProps<{
    title: string
    confirmLabel: string
    /** Starts the operation and returns the accepted task. */
    start: () => Promise<Task>
    danger?: boolean
    /** The user must type this text before the button is enabled. */
    typeToConfirm?: string
    /** Return false to stop the submit (client-side validation). */
    validate?: () => boolean
    invalidate?: QueryKey[]
    wide?: boolean
    /** True while the confirm button must stay disabled for a reason the dialog itself explains. */
    confirmDisabled?: boolean
    /** Offers "Cancel the task" while a task that can be cancelled runs, and says what a cancelled task leaves. */
    cancelable?: boolean
    cancelledText?: string
  }>(),
  {
    danger: false,
    typeToConfirm: undefined,
    validate: undefined,
    invalidate: () => [],
    wide: false,
    confirmDisabled: false,
    cancelable: false,
    cancelledText: 'The task was cancelled.',
  },
)
const emit = defineEmits<{ close: []; done: [task: Task] }>()

// The link to the task needs the router; a dialog mounted without one (a unit test) simply has no link.
const hasRouter = Boolean(getCurrentInstance()?.appContext.config.globalProperties.$router)
const typed = ref('')
const action = useTaskAction<void>(() => props.start(), {
  invalidate: () => props.invalidate,
  onDone: (task) => emit('done', task),
  label: () => props.title,
})

const cancelling = ref(false)
const cancelError = ref<unknown>(null)
const canCancel = computed(
  () =>
    props.cancelable &&
    action.task.value !== null &&
    action.isActive.value &&
    action.task.value.cancellable,
)
const wasCancelled = computed(
  () =>
    props.cancelable &&
    action.task.value?.state === 'failed' &&
    action.task.value.error?.code === 'cancelled',
)
/**
 * A cancelled task is recorded as failed at once and the control plane undoes the change after that, so its detail changes later.
 * The dialog reads the task again for a while (every 2 s, up to 2 min) to show what the control plane reports about the undo.
 */
const afterCancel = shallowRef<Task | null>(null)
let afterCancelTimer: ReturnType<typeof setTimeout> | undefined
// false once the dialog is gone: a read that was on its way then arms no new timer.
let alive = true
watch(wasCancelled, (cancelled) => {
  if (afterCancelTimer !== undefined) clearTimeout(afterCancelTimer)
  afterCancelTimer = undefined
  if (!cancelled || action.task.value === null) return
  const id = action.task.value.id
  const stopAt = Date.now() + 120_000
  const read = async (): Promise<void> => {
    try {
      afterCancel.value = await endpoints.getTask(id)
    } catch {
      // The dialog keeps what it has; the page lists the task as well.
    }
    if (alive && Date.now() < stopAt) afterCancelTimer = setTimeout(read, 2000)
  }
  afterCancelTimer = setTimeout(read, 500)
})
onBeforeUnmount(() => {
  alive = false
  if (afterCancelTimer !== undefined) clearTimeout(afterCancelTimer)
})
const shownTask = computed(
  () => (wasCancelled.value ? afterCancel.value : null) ?? action.task.value,
)

async function resumeTask(): Promise<void> {
  const t = action.task.value
  if (!t) return
  cancelling.value = true
  cancelError.value = null
  try {
    await endpoints.resumeTask(t.id)
  } catch (e) {
    cancelError.value = e
  } finally {
    cancelling.value = false
  }
}

async function cancelTask(): Promise<void> {
  const t = action.task.value
  if (!t) return
  cancelling.value = true
  cancelError.value = null
  try {
    await endpoints.cancelTask(t.id)
  } catch (e) {
    cancelError.value = e
  } finally {
    cancelling.value = false
  }
}

const fieldErrors = computed(() =>
  action.error.value ? describeProblem(action.error.value).fieldErrors : {},
)
const started = computed(() => action.task.value !== null)
const typedOk = computed(
  () => props.typeToConfirm === undefined || typed.value === props.typeToConfirm,
)

async function confirm(): Promise<void> {
  // The button, Enter in a field and a repeated key all come here: a request that is on its way is not sent twice.
  if (action.isStarting.value || started.value) return
  if (props.validate && !props.validate()) return
  await action.run()
}

/** The fields that submit the form with Enter: one line of text or a number (not a text area, a list or a button). */
const ENTER_TYPES = new Set([
  'text',
  'number',
  'search',
  'email',
  'url',
  'tel',
  'password',
  'date',
  'time',
])
/**
 * Enter in a field does what the confirm button does, when that button would work. A dialog that is dangerous and has nothing to
 * type for it ("type the name to confirm") never starts with a stray Enter.
 */
function onEnter(event: KeyboardEvent): void {
  const el = event.target
  if (event.defaultPrevented || event.isComposing) return
  if (!(el instanceof HTMLInputElement) || !ENTER_TYPES.has(el.type)) return
  if (props.danger && props.typeToConfirm === undefined) return
  if (!typedOk.value || props.confirmDisabled || action.isStarting.value) return
  event.preventDefault()
  void confirm()
}
</script>

<template>
  <AppDialog
    :title="title"
    :wide="wide"
    :persistent="action.isStarting.value"
    @close="emit('close')"
  >
    <!-- Enter in a field of the form confirms (onEnter); the wrapper adds no box of its own. -->
    <!-- eslint-disable-next-line vuejs-accessibility/no-static-element-interactions -->
    <div v-if="!started" style="display: contents" @keydown.enter="onEnter">
      <slot :field-errors="fieldErrors" :error="action.error.value" />
      <TypeToConfirm v-if="typeToConfirm !== undefined" v-model="typed" :expected="typeToConfirm" />
      <template v-if="action.error.value">
        <!-- A dialog can say a refusal in words of its own (the failover dialog does); the general notice is the default. -->
        <slot name="error" :error="action.error.value">
          <ProblemNotice :error="action.error.value" />
        </slot>
      </template>
    </div>
    <template v-else>
      <TaskProgress :task="shownTask" :poll-error="action.pollError.value" />
      <p v-if="hasRouter && action.task.value" class="muted" data-testid="task-link">
        This is task {{ action.task.value.id }}.
        <RouterLink :to="{ name: 'tasks', query: { task: String(action.task.value.id) } }">
          Follow it on the Tasks page</RouterLink
        >.
      </p>
      <p v-if="action.state.value === 'done'" class="tone-ok notice" role="status">
        <span aria-hidden="true">&#10003;</span> Finished.
      </p>
      <p v-if="wasCancelled" class="tone-info notice" role="status" data-testid="task-cancelled">
        <span aria-hidden="true">&#9432;</span> {{ cancelledText }}
      </p>
      <p
        v-if="
          action.task.value?.state === 'failed' &&
          action.task.value.error?.code === 'verification_failed'
        "
        class="tone-danger notice"
        role="alert"
        data-testid="task-verification-failed"
      >
        <span aria-hidden="true">&#10006;</span>
        The new table differs from the old copy. The old copy was kept for inspection; contact an
        administrator.
      </p>
      <ProblemNotice v-if="cancelError" :error="cancelError" />
      <slot v-if="action.state.value === 'done'" name="result" :task="action.task.value" />
      <!-- A task that waits for a person (a failover that needs a decision) says what to do. -->
      <slot v-if="action.state.value === 'paused'" name="paused" :task="action.task.value" />
      <p
        v-if="isWalMoveWarningPause(action.task.value)"
        class="tone-warn notice"
        role="status"
        data-testid="walmove-resume-warning"
      >
        <span aria-hidden="true">&#9888;</span> {{ WAL_MOVE_WARNING_RESUME }}
      </p>
    </template>

    <template #footer>
      <template v-if="!started">
        <button
          type="button"
          class="btn"
          :disabled="action.isStarting.value"
          @click="emit('close')"
        >
          Cancel
        </button>
        <button
          type="button"
          class="btn"
          :class="danger ? 'btn-danger' : 'btn-primary'"
          :disabled="!typedOk || confirmDisabled || action.isStarting.value"
          @click="confirm"
        >
          {{ confirmLabel }}
        </button>
      </template>
      <GateButton
        v-if="
          started &&
          action.task.value?.state === 'paused' &&
          (action.task.value?.kind === 'preload.update' || action.task.value?.kind === 'wal.move')
        "
        op="resumeTask"
        data-testid="resume-task"
        :disabled="cancelling"
        @click="resumeTask"
      >
        Resume the task
      </GateButton>
      <GateButton
        v-if="started && canCancel"
        op="cancelTask"
        data-testid="cancel-task"
        :disabled="cancelling"
        @click="cancelTask"
      >
        Cancel the task
      </GateButton>
      <button v-if="started" type="button" class="btn btn-primary" @click="emit('close')">
        {{ action.isActive.value ? 'Hide (keeps running)' : 'Close' }}
      </button>
    </template>
  </AppDialog>
</template>
