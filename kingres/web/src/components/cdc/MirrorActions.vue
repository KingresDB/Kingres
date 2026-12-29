<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The buttons of a mirror: pause, resume, stop (keep or drop the tables), copy the tables again, repair the guard, release the tables, and
// the way to the cutover. Every consequence is said before the button that does it, and what the server requires to be typed is typed.
import { computed, ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import { RouterLink, useRouter } from 'vue-router'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import TaskActionDialog from '@/components/TaskActionDialog.vue'
import FormField from '@/components/FormField.vue'
import RoleNote from '@/components/RoleNote.vue'
import MirrorSetup from './MirrorSetup.vue'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'
import { CDC_CONFIRM, NEW_MIRROR_WAY } from '@/lib/cdc'
import type { CdcMirror, CdcMirrorTable } from '@/api/types'

const props = defineProps<{
  mirror: CdcMirror
  tables: CdcMirrorTable[]
  /** The tables to copy again (`schema.table`), or an empty list for all; null while no dialog is open for it. */
  resnapshot: string[] | null
  /** Whether the source's kind can copy a table again. */
  copyable: boolean
}>()
const emit = defineEmits<{ 'update:resnapshot': [v: string[] | null] }>()

const client = useQueryClient()
const id = computed(() => props.mirror.mirrorId)
const state = computed(() => props.mirror.state)
const blocked = computed(() => props.tables.some((t) => t.state === 'blocked'))
const invalidate = computed(() => [keys.cdcMirror(id.value), keys.cdcMirrors])

const error = ref<unknown>(null)
const direct = useMutation({
  mutationFn: (op: 'pause' | 'resume') =>
    op === 'pause' ? endpoints.pauseCdcMirror(id.value) : endpoints.resumeCdcMirror(id.value),
  onSuccess: () => {
    error.value = null
  },
  onError: (e) => {
    error.value = e
  },
  onSettled: async () => {
    await client.invalidateQueries({ queryKey: keys.cdcMirror(id.value) })
    await client.invalidateQueries({ queryKey: keys.cdcMirrors })
  },
})

type Dialog = 'stop' | 'repair' | 'release' | 'delete' | 'start' | null
const dialog = ref<Dialog>(null)
const router = useRouter()
/** The mirror is gone: its page would only say "Not found", so the console goes back to the list. */
function leaveDeleted(): void {
  dialog.value = null
  void router.push({ name: 'mirrors' })
}
const keep = ref<'keep' | 'drop'>('keep')
const releaseDb = ref('')
const releaseTables = ref('')
const releaseList = computed(() =>
  releaseTables.value
    .split(/[\s,]+/)
    .map((x) => x.trim())
    .filter(Boolean),
)
function open(d: Dialog): void {
  keep.value = 'keep'
  releaseDb.value = props.mirror.databaseName
  releaseTables.value = ''
  dialog.value = d
}

const names = computed(() =>
  props.resnapshot && props.resnapshot.length > 0
    ? props.resnapshot
    : props.tables.map((t) => `${t.sourceSchema}.${t.sourceTable}`),
)
const canPause = computed(() => ['streaming', 'degraded', 'snapshotting'].includes(state.value))
const canStop = computed(() =>
  ['snapshotting', 'streaming', 'degraded', 'paused', 'cutover'].includes(state.value),
)
const canDelete = computed(() => ['draft', 'ready', 'failed', 'stopped'].includes(state.value))
/** A mirror that was saved and never started: its check and its start are offered here, as the set-up guide had them. */
const notStarted = computed(() => ['draft', 'ready'].includes(state.value))
/** Why Delete waits, said in words: a mirror that runs is stopped first. */
const deleteWaits = computed(() => !canDelete.value && canStop.value)
</script>

<template>
  <section class="card stack" aria-labelledby="ma-h" data-testid="mirror-actions">
    <h2 id="ma-h">Actions</h2>
    <ProblemNotice v-if="error" :error="error" />
    <RoleNote op="pauseCdcMirror" what="Changing a mirror" />
    <p v-if="notStarted" class="notice tone-info" role="status" data-testid="ma-not-started">
      <span>
        This mirror was saved and has not started. Check it against the source, then start it.
      </span>
      <GateButton
        op="startCdcMirror"
        variant="primary"
        small
        data-testid="ma-start"
        @click="open('start')"
      >
        Check and start
      </GateButton>
    </p>
    <div class="row">
      <GateButton
        op="pauseCdcMirror"
        :disabled="!canPause || direct.isPending.value"
        data-testid="ma-pause"
        @click="direct.mutate('pause')"
      >
        Pause
      </GateButton>
      <GateButton
        op="resumeCdcMirror"
        :disabled="state !== 'paused' || direct.isPending.value"
        :blocked-reason="
          state === 'paused' && blocked
            ? 'The mirror is paused because a table is blocked. Decide the table first.'
            : ''
        "
        data-testid="ma-resume"
        @click="direct.mutate('resume')"
      >
        Resume
      </GateButton>
      <GateButton
        op="stopCdcMirror"
        variant="danger"
        :disabled="!canStop"
        data-testid="ma-stop"
        @click="open('stop')"
      >
        Stop
      </GateButton>
      <GateButton
        v-if="copyable"
        op="resnapshotCdcMirror"
        :disabled="!['streaming', 'degraded', 'paused'].includes(state)"
        data-testid="ma-resnapshot"
        @click="emit('update:resnapshot', [])"
      >
        Copy the tables again
      </GateButton>
      <GateButton
        op="repairCdcMirrorGuard"
        :disabled="!['streaming', 'degraded', 'paused', 'snapshotting'].includes(state)"
        data-testid="ma-repair"
        @click="open('repair')"
      >
        Repair the guard
      </GateButton>
      <GateButton op="releaseCdcMirrorTables" data-testid="ma-release" @click="open('release')">
        Release tables
      </GateButton>
      <GateButton
        op="deleteCdcMirror"
        variant="danger"
        :disabled="!canDelete"
        data-testid="ma-delete"
        @click="open('delete')"
      >
        Delete the mirror
      </GateButton>
      <RouterLink
        v-if="['streaming', 'cutover', 'finishing', 'finished'].includes(state)"
        class="btn btn-primary"
        :to="{ name: 'mirror-cutover', params: { id } }"
        data-testid="ma-cutover"
      >
        {{ state === 'streaming' ? 'Cut over' : 'Open the cutover' }}
      </RouterLink>
    </div>
    <p v-if="deleteWaits" class="muted" data-testid="ma-delete-waits">
      Delete waits: stop the mirror first. Only a mirror that was never started, that failed or that
      was stopped can be deleted.
    </p>
    <p v-if="!copyable" class="muted" data-testid="ma-no-copy">{{ NEW_MIRROR_WAY }}</p>
    <p class="muted">
      A paused mirror keeps its place and the source keeps the log it needs. Stopping asks what
      happens to the tables<template v-if="copyable"
        >; copying again empties each table and then fills it, so readers see it empty and then
        partial</template
      >. The guard keeps the tables read-only for every role but the mirror's own applier; "release
      tables" removes the guard of tables whose mirror no longer exists.
    </p>
  </section>

  <MirrorSetup v-if="dialog === 'start'" :resume="mirror" @close="dialog = null" />

  <TaskActionDialog
    v-if="dialog === 'stop'"
    title="Stop the mirror"
    confirm-label="Stop the mirror"
    danger
    :type-to-confirm="CDC_CONFIRM.stop"
    :start="() => endpoints.stopCdcMirror(id, { tables: keep, confirm: CDC_CONFIRM.stop })"
    :invalidate="invalidate"
    @close="dialog = null"
  >
    <p>
      The applier stops and the source loses what the mirror made on it (a PostgreSQL source loses
      its slot and its publication). Choose what happens to the tables:
    </p>
    <fieldset class="stack">
      <legend>The tables</legend>
      <label class="check">
        <input v-model="keep" type="radio" value="keep" data-testid="stop-keep" /> Keep them: the
        guard is removed and the tables go to the role that asks, as they are now.
      </label>
      <label class="check">
        <input v-model="keep" type="radio" value="drop" data-testid="stop-drop" /> Drop them. This
        removes the copy for good.
      </label>
    </fieldset>
  </TaskActionDialog>

  <TaskActionDialog
    v-if="resnapshot !== null"
    title="Copy the tables again"
    confirm-label="Copy again"
    :type-to-confirm="CDC_CONFIRM.resnapshot"
    :start="
      () =>
        endpoints.resnapshotCdcMirror(id, {
          tables: resnapshot ?? [],
          confirm: CDC_CONFIRM.resnapshot,
          acknowledge: names.map((n) => `table_unavailable:${n}`),
        })
    "
    :invalidate="invalidate"
    @close="emit('update:resnapshot', null)"
  >
    <p data-testid="resnapshot-warning">
      This table will be empty and then partial for readers. Each table below is emptied and filled
      again from the source; a reader of the mirror sees it empty and then growing until the copy is
      done.
    </p>
    <ul>
      <li v-for="n in names" :key="n">{{ n }}</li>
    </ul>
  </TaskActionDialog>

  <TaskActionDialog
    v-if="dialog === 'repair'"
    title="Repair the guard"
    confirm-label="Repair the guard"
    :type-to-confirm="CDC_CONFIRM.repair"
    :start="() => endpoints.repairCdcMirrorGuard(id, { confirm: CDC_CONFIRM.repair })"
    :invalidate="invalidate"
    @close="dialog = null"
  >
    <p>
      Remakes the guard function, the trigger or the privilege of a table of the mirror that is
      missing. A reference table has no trigger and is protected by its privileges only.
    </p>
  </TaskActionDialog>

  <TaskActionDialog
    v-if="dialog === 'release'"
    title="Release the tables"
    confirm-label="Release the tables"
    danger
    :type-to-confirm="CDC_CONFIRM.release"
    :confirm-disabled="!releaseDb.trim() || releaseList.length === 0"
    :start="
      () =>
        endpoints.releaseCdcMirrorTables({
          databaseName: releaseDb.trim(),
          tables: releaseList,
          confirm: CDC_CONFIRM.release,
        })
    "
    :invalidate="invalidate"
    @close="dialog = null"
  >
    <p>
      Removes the guard of tables whose mirror no longer exists (an orphan guard left by a restore
      or a deleted record). The tables become ordinary tables that anybody with privileges can
      write.
    </p>
    <FormField v-slot="slot" label="Database">
      <input v-bind="slot" v-model="releaseDb" class="input" />
    </FormField>
    <FormField v-slot="slot" label="Tables" hint="schema.table, separated by spaces or commas">
      <input v-bind="slot" v-model="releaseTables" class="input" data-testid="release-tables" />
    </FormField>
  </TaskActionDialog>

  <TaskActionDialog
    v-if="dialog === 'delete'"
    title="Delete the mirror"
    confirm-label="Delete the mirror"
    danger
    :start="() => endpoints.deleteCdcMirror(id)"
    :invalidate="invalidate"
    @done="leaveDeleted"
    @close="dialog = null"
  >
    <p>
      Removes the record of the mirror and what it made. Only a mirror that was never started, that
      failed or that was stopped can be deleted.
    </p>
  </TaskActionDialog>
</template>
