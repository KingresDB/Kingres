<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
import PrereqLink from '@/components/PrereqLink.vue'
import { computed, ref } from 'vue'
import SafeName from '@/components/SafeName.vue'
import TableWrap from '@/components/TableWrap.vue'
import { useRoute } from 'vue-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import PageHeader from '@/components/PageHeader.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import AppDialog from '@/components/AppDialog.vue'
import ConfirmDialog from '@/components/ConfirmDialog.vue'
import RemedyLink from '@/components/RemedyLink.vue'
import TaskProgress from '@/components/TaskProgress.vue'
import { endpoints } from '@/api/endpoints'
import { keys, usePagedQuery } from '@/api/queries'
import { useStoredRef } from '@/composables/useStoredRef'
import FailoverReportDialog from '@/components/FailoverReportDialog.vue'
import { isFailoverTaskKind } from '@/lib/failover'
import { taskKindLabel, taskSubjectText, TASK_STATE } from '@/lib/status'
import { formatAgo } from '@/lib/format'
import { taskFix } from '@/lib/alert-links'
import { remedyFor } from '@/lib/remedies'
import { WAL_MOVE_WARNING_RESUME, isWalMoveWarningPause } from '@/lib/walmove'
import type { Task, TaskState } from '@/api/types'

const client = useQueryClient()
// The filter is remembered in this browser.
const state = useStoredRef<'' | TaskState>('tasks.state', '', (v): v is '' | TaskState =>
  ['', 'pending', 'running', 'paused', 'failed', 'done'].includes(v),
)
const { query, items } = usePagedQuery(
  () => [...keys.tasks, 'page', state.value],
  (cursor) => endpoints.listTasks({ cursor, limit: 50, state: state.value || undefined }),
  3000,
)
const resume = useMutation({
  mutationFn: (id: number) => endpoints.resumeTask(id),
  onSettled: () => client.invalidateQueries({ queryKey: keys.tasks }),
})
const cancel = useMutation({
  mutationFn: (id: number) => endpoints.cancelTask(id),
  onSettled: () => client.invalidateQueries({ queryKey: keys.tasks }),
})
// Cancelling a task ends an operation that may be half done: the person confirms it first.
const cancelling = ref<Task | null>(null)
function confirmCancel(): void {
  const t = cancelling.value
  cancelling.value = null
  if (t) cancel.mutate(t.id)
}
// A link from another page (`/tasks?task=12`) opens that task, also when it is not on the first page.
const route = useRoute()
const linked = Number(route.query.task)
const openId = ref<number | null>(Number.isSafeInteger(linked) && linked > 0 ? linked : null)
const listed = computed(() => items.value.find((t) => t.id === openId.value) ?? null)
const fetched = useQuery({
  queryKey: computed(() => [...keys.tasks, 'one', openId.value]),
  queryFn: () => endpoints.getTask(openId.value as number),
  enabled: computed(() => openId.value !== null && listed.value === null),
  retry: false,
})
const open = computed(() => listed.value ?? fetched.data.value ?? null)
// A failover or a restore of the preferred primaries has a report once it is paused or over (contract 0.10.0).
const reportId = ref<number | null>(null)
const hasReport = (t: { kind: string; state: string }): boolean =>
  isFailoverTaskKind(t.kind) && ['done', 'failed', 'paused'].includes(t.state)
</script>

<template>
  <PageHeader
    title="Tasks"
    subtitle="Long-running operations. They continue even if you close the page."
  />
  <div class="field" style="max-width: 14em; margin-bottom: var(--s-3)">
    <label for="t-state">State</label>
    <select id="t-state" v-model="state">
      <option value="">All</option>
      <option v-for="(m, s) in TASK_STATE" :key="s" :value="s">{{ m.label }}</option>
    </select>
  </div>
  <ProblemNotice v-if="cancel.error.value" :error="cancel.error.value" />
  <ProblemNotice v-if="resume.error.value" :error="resume.error.value" />
  <QueryBoundary
    :loading="query.isPending.value"
    :error="query.error.value"
    :empty="items.length === 0"
    empty-title="No tasks"
    empty-icon="tasks"
    empty-hint="Operations such as creating a database or adding a server appear here."
    @retry="query.refetch()"
  >
    <TableWrap>
      <table class="table">
        <caption class="sr-only">
          Tasks
        </caption>
        <thead>
          <tr>
            <th scope="col" class="num">Id</th>
            <th scope="col">Kind</th>
            <th scope="col">Subject</th>
            <th scope="col">State</th>
            <th scope="col" class="num">Progress</th>
            <th scope="col">Updated</th>
            <th scope="col">By</th>
            <th scope="col">Actions</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="t in items" :key="t.id">
            <th scope="row" class="num task-id">{{ t.id }}</th>
            <td>
              <span class="mono"><SafeName :value="t.kind" kind="text" :max="40" /></span>
              <div class="muted task-kind-label">
                <SafeName :value="taskKindLabel(t.kind)" kind="text" :max="80" />
              </div>
            </td>
            <td>
              <SafeName
                v-if="t.subject"
                :value="taskSubjectText(t.subject)"
                kind="text"
                :max="120"
              />
              <template v-else>-</template>
            </td>
            <td>
              <StatusBadge :meta="TASK_STATE[t.state]" />
              <div v-if="t.error" class="muted">
                <SafeName :value="t.error.message" kind="text" :max="300" />
              </div>
              <RemedyLink
                v-if="t.error && remedyFor(t.error.code)"
                :remedy="remedyFor(t.error.code)"
                data-testid="task-remedy"
              />
              <div v-if="t.detail" class="muted">
                <SafeName :value="t.detail" kind="text" :max="200" />
              </div>
              <div
                v-if="isWalMoveWarningPause(t)"
                class="muted"
                data-testid="walmove-resume-warning"
              >
                {{ WAL_MOVE_WARNING_RESUME }}
              </div>
            </td>
            <td class="num nowrap">{{ Math.round(t.progress.percent) }}%</td>
            <td class="nowrap">{{ formatAgo(t.updatedAt) }}</td>
            <td class="nowrap"><SafeName :value="t.createdBy" :max="60" /></td>
            <td>
              <div class="row">
                <button type="button" class="btn btn-small" @click="openId = t.id">Details</button>
                <button
                  v-if="hasReport(t)"
                  type="button"
                  class="btn btn-small"
                  data-testid="task-report"
                  @click="reportId = t.id"
                >
                  Report
                </button>
                <GateButton
                  v-if="
                    t.state === 'paused' && (t.kind === 'preload.update' || t.kind === 'wal.move')
                  "
                  op="resumeTask"
                  small
                  :disabled="resume.isPending.value"
                  data-testid="resume-task"
                  @click="resume.mutate(t.id)"
                  >Resume</GateButton
                >
                <GateButton v-if="t.cancellable" op="cancelTask" small @click="cancelling = t"
                  >Cancel</GateButton
                >
                <PrereqLink
                  v-if="taskFix(t.kind)"
                  class="btn btn-small"
                  :to="taskFix(t.kind)!.to"
                  data-testid="task-fix"
                  >{{ taskFix(t.kind)!.label }}</PrereqLink
                >
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </TableWrap>
    <button
      v-if="query.hasNextPage.value"
      type="button"
      class="btn"
      :disabled="query.isFetchingNextPage.value"
      @click="query.fetchNextPage()"
    >
      Load more
    </button>
  </QueryBoundary>
  <AppDialog v-if="openId !== null" :title="`Task ${openId}`" @close="openId = null">
    <TaskProgress v-if="open" :task="open" />
    <ProblemNotice v-else-if="fetched.error.value" :error="fetched.error.value" />
    <p v-else role="status">Loading the task ...</p>
    <RemedyLink
      v-if="open?.error && remedyFor(open.error.code)"
      :remedy="remedyFor(open.error.code)"
      data-testid="detail-remedy"
    />
    <p v-if="open && taskFix(open.kind)">
      <PrereqLink
        class="btn btn-small"
        :to="taskFix(open.kind)!.to"
        data-testid="detail-task-fix"
        >{{ taskFix(open.kind)!.label }}</PrereqLink
      >
    </p>
    <p v-if="open && hasReport(open)">
      <button
        type="button"
        class="btn btn-small"
        data-testid="detail-report"
        @click="reportId = open.id"
      >
        Open the report
      </button>
    </p>
  </AppDialog>
  <ConfirmDialog
    v-if="cancelling"
    :title="`Cancel task ${cancelling.id}?`"
    confirm-label="Cancel the task"
    danger
    @confirm="confirmCancel"
    @cancel="cancelling = null"
  >
    <p>
      {{ taskKindLabel(cancelling.kind) }} stops at the end of the step that runs. Steps that are
      done stay done and are not undone. A paused task can be started again with the same request.
    </p>
  </ConfirmDialog>
  <FailoverReportDialog v-if="reportId !== null" :report-id="reportId" @close="reportId = null" />
</template>

<style scoped>
/* The id is a row header, which base.css gives room for a host name; a number needs none of it. */
.table tbody th.task-id {
  min-width: 0;
}
</style>
