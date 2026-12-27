<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// One row per table of a mirror: state, rows, the code and the events that were skipped, with retry, exclude and a copy again. A table that
// a truncate on the source blocked says so and offers the three choices of decision P25-6: apply the truncate now, copy the table again,
// stop mirroring the table. The note of decision P25-16 is shown when a reference table is among them.
import { computed, ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import ConfirmDialog from '@/components/ConfirmDialog.vue'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import SafeName from '@/components/SafeName.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import TableWrap from '@/components/TableWrap.vue'
import ReferenceNote from './ReferenceNote.vue'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'
import { formatNumber } from '@/lib/format'
import { CDC_TABLE_STATE } from '@/lib/status'
import { NEW_MIRROR_WAY } from '@/lib/cdc'
import type { CdcMirrorTable } from '@/api/types'

const props = defineProps<{ mirrorId: number; tables: CdcMirrorTable[]; copyable: boolean }>()
const emit = defineEmits<{ resnapshot: [table: CdcMirrorTable] }>()

const client = useQueryClient()
const error = ref<unknown>(null)
const refresh = async (): Promise<void> => {
  await client.invalidateQueries({ queryKey: keys.cdcMirror(props.mirrorId) })
  await client.invalidateQueries({ queryKey: keys.cdcMirrors })
}
type Act = { op: 'retry' | 'exclude' | 'apply'; t: CdcMirrorTable }
// Leaving a table out and applying a truncate change the copy for good: the person confirms them first. A retry is sent at once.
const confirming = ref<Act | null>(null)
const act = useMutation({
  mutationFn: (a: Act) => {
    const { op, t } = a
    if (op === 'retry')
      return endpoints.retryCdcTable(props.mirrorId, t.sourceSchema, t.sourceTable)
    if (op === 'exclude')
      return endpoints.excludeCdcTable(props.mirrorId, t.sourceSchema, t.sourceTable)
    return endpoints.applyCdcTruncate(props.mirrorId, t.sourceSchema, t.sourceTable)
  },
  onSuccess: () => {
    error.value = null
    confirming.value = null
  },
  onError: (e) => {
    error.value = e
    confirming.value = null
  },
  onSettled: refresh,
})
const hasReference = computed(() => props.tables.some((t) => t.kind === 'reference'))
const id = (t: CdcMirrorTable): string => `${t.sourceSchema}.${t.sourceTable}`
const truncated = (t: CdcMirrorTable): boolean =>
  t.state === 'blocked' && t.blockedCode === 'truncate_seen'
</script>

<template>
  <section class="card stack" aria-labelledby="mt-h" data-testid="mirror-tables">
    <h2 id="mt-h">Tables</h2>
    <ReferenceNote v-if="hasReference" />
    <ProblemNotice v-if="error" :error="error" />
    <TableWrap>
      <table class="table">
        <caption class="sr-only">
          Tables of the mirror
        </caption>
        <thead>
          <tr>
            <th scope="col">Table</th>
            <th scope="col">Becomes</th>
            <th scope="col">Kind</th>
            <th scope="col">State</th>
            <th scope="col" class="num">Rows copied</th>
            <th scope="col" class="num">Rows applied</th>
            <th scope="col">Code</th>
            <th scope="col" class="num">Skipped events</th>
            <th scope="col">Actions</th>
          </tr>
        </thead>
        <tbody>
          <template v-for="t in tables" :key="id(t)">
            <tr :data-testid="`mt-row-${id(t)}`">
              <th scope="row"><SafeName :value="id(t)" :max="80" /></th>
              <td><SafeName :value="`${t.targetSchema}.${t.targetTable}`" :max="80" /></td>
              <td>
                {{ t.kind }}
                <span v-if="t.kind === 'reference'" class="muted">(privileges only)</span>
              </td>
              <td><StatusBadge :meta="CDC_TABLE_STATE[t.state]" /></td>
              <td class="num">{{ formatNumber(t.rowsCopied) }}</td>
              <td class="num">{{ formatNumber(t.rowsApplied) }}</td>
              <td>{{ t.blockedCode ?? t.lastCode ?? '-' }}</td>
              <td class="num">{{ formatNumber(t.skippedEvents) }}</td>
              <td>
                <div class="row">
                  <GateButton
                    op="retryCdcTable"
                    small
                    :disabled="
                      !['blocked', 'failed'].includes(t.state) ||
                      truncated(t) ||
                      act.isPending.value
                    "
                    :data-testid="`mt-retry-${id(t)}`"
                    @click="act.mutate({ op: 'retry', t })"
                  >
                    Retry
                  </GateButton>
                  <GateButton
                    v-if="copyable"
                    op="resnapshotCdcMirror"
                    small
                    :disabled="['excluded', 'released'].includes(t.state)"
                    :data-testid="`mt-resnapshot-${id(t)}`"
                    @click="emit('resnapshot', t)"
                  >
                    Copy again
                  </GateButton>
                  <GateButton
                    op="excludeCdcTable"
                    small
                    :disabled="['excluded', 'released'].includes(t.state) || truncated(t)"
                    :data-testid="`mt-exclude-${id(t)}`"
                    @click="confirming = { op: 'exclude', t }"
                  >
                    Leave out
                  </GateButton>
                </div>
              </td>
            </tr>
            <tr v-if="truncated(t)" :data-testid="`mt-truncated-${id(t)}`">
              <td colspan="9">
                <div class="notice tone-warn stack" role="status">
                  <strong>The source truncated this table.</strong>
                  <span>
                    The mirror is blocked on it and nothing of that transaction was applied. Choose
                    what happens:
                  </span>
                  <div class="row">
                    <GateButton
                      op="applyCdcTruncate"
                      small
                      variant="primary"
                      :data-testid="`mt-apply-${id(t)}`"
                      @click="confirming = { op: 'apply', t }"
                    >
                      Apply the truncate now
                    </GateButton>
                    <GateButton
                      v-if="copyable"
                      op="resnapshotCdcMirror"
                      small
                      :data-testid="`mt-blocked-resnapshot-${id(t)}`"
                      @click="emit('resnapshot', t)"
                    >
                      Copy the table again
                    </GateButton>
                    <GateButton
                      op="excludeCdcTable"
                      small
                      variant="danger"
                      :data-testid="`mt-blocked-exclude-${id(t)}`"
                      @click="confirming = { op: 'exclude', t }"
                    >
                      Stop mirroring the table
                    </GateButton>
                  </div>
                  <span class="muted">
                    Applying empties the copy of the table as the source emptied its own.
                    <template v-if="copyable">
                      Copying again leaves the table empty and then partial for readers.
                    </template>
                    Stopping keeps the rows as they are and leaves the table out of the mirror.
                  </span>
                  <span v-if="!copyable" class="muted">{{ NEW_MIRROR_WAY }}</span>
                </div>
              </td>
            </tr>
          </template>
        </tbody>
      </table>
    </TableWrap>
  </section>

  <ConfirmDialog
    v-if="confirming"
    :title="confirming.op === 'apply' ? 'Apply the truncate' : 'Leave the table out'"
    :confirm-label="confirming.op === 'apply' ? 'Apply the truncate' : 'Leave it out'"
    danger
    :busy="act.isPending.value"
    @confirm="act.mutate(confirming)"
    @cancel="confirming = null"
  >
    <p v-if="confirming.op === 'apply'">
      The copy of {{ id(confirming.t) }} is emptied as the source emptied its own table, and the
      mirror goes on.
    </p>
    <p v-else>
      {{ id(confirming.t) }} leaves the mirror. Its rows stay as they are and stop following the
      source.
    </p>
  </ConfirmDialog>
</template>
