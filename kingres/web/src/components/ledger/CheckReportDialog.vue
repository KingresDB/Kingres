<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// One report of a ledger check (contract 0.37.0): the check `anchors` of a verification task, with its evidence per anchor (which
// checkpoint, which anchor, what was compared, what was not, and the problems with their codes), or the audit of the publication, with
// the finding of each log. `incomplete` is shown as such and never as a pass. The sentences are the server's and are drawn as text.
import { computed } from 'vue'
import { useQuery } from '@tanstack/vue-query'
import AppDialog from '@/components/AppDialog.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import SafeName from '@/components/SafeName.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'
import {
  ANCHORS_NOT_PROVED,
  CHECK_KIND_LABEL,
  CHECK_SOURCE_LABEL,
  FINDING_TEXT,
  checkResultMeta,
} from '@/lib/ledger-checks'
import { formatDateTime, formatNumber } from '@/lib/format'

const props = defineProps<{ databaseName: string; reportId: number }>()
defineEmits<{ close: [] }>()

const query = useQuery({
  queryKey: computed(() => [...keys.ledger(props.databaseName), 'check-report', props.reportId]),
  queryFn: () => endpoints.getLedgerCheckReport(props.databaseName, props.reportId),
})
const r = computed(() => query.data.value)
</script>

<template>
  <AppDialog :title="`Check report ${reportId}`" wide @close="$emit('close')">
    <p v-if="query.isPending.value" role="status">Loading the report ...</p>
    <ProblemNotice v-else-if="query.error.value" :error="query.error.value" />
    <template v-else-if="r">
      <dl class="kv">
        <dt>Check</dt>
        <dd>{{ CHECK_KIND_LABEL[r.kind] ?? r.kind }}</dd>
        <dt>Result</dt>
        <dd data-testid="report-result"><StatusBadge :meta="checkResultMeta(r.result)" /></dd>
        <dt>Made by</dt>
        <dd>{{ CHECK_SOURCE_LABEL[r.source] ?? r.source }}</dd>
        <dt>Finished</dt>
        <dd>{{ formatDateTime(r.finishedAt) }}</dd>
        <dt>Task</dt>
        <dd>
          <RouterLink
            v-if="r.taskId !== null"
            :to="{ name: 'tasks', query: { task: String(r.taskId) } }"
            >Task {{ r.taskId }}</RouterLink
          >
          <span v-else class="muted">None</span>
        </dd>
      </dl>
      <p data-testid="report-summary"><SafeName :value="r.summary" :max="400" /></p>
      <ul
        v-if="r.publication?.acknowledgements?.length"
        class="plain stack"
        data-testid="report-acks"
      >
        <li v-for="(a, i) in r.publication.acknowledgements" :key="i" class="card stack">
          <strong>{{
            a.shardGroupId === null ? 'Aggregate log' : `Chain log of shard group ${a.shardGroupId}`
          }}</strong>
          <span>
            Accepted by <SafeName :value="a.by" :max="60" /> on {{ formatDateTime(a.at) }}:
            <SafeName :value="a.reason" :max="200" />
          </span>
          <span class="muted"
            >The finding: <SafeName :value="a.finding" :max="400" />. The high-water mark that was
            reset: {{ formatNumber(a.oldHighSize) }}.</span
          >
        </li>
      </ul>

      <template v-if="r.anchors">
        <p v-if="r.anchors.truncated" class="notice tone-warn" role="status">
          <span aria-hidden="true">&#9650;</span>
          <span>More anchor records exist than one run reads: the newest were checked.</span>
        </p>
        <ul class="plain stack" data-testid="anchor-items">
          <li
            v-for="(it, i) in r.anchors.items"
            :key="i"
            class="card stack"
            :data-testid="`anchor-item-${i}`"
          >
            <div class="row-between">
              <strong>
                <SafeName :value="it.targetName || 'No target'" :max="60" /> ({{ it.kind }}),
                checkpoint of size {{ formatNumber(it.aggregateSize) }}
              </strong>
              <StatusBadge :meta="checkResultMeta(it.result)" />
            </div>
            <p v-if="it.digest" class="muted mono" :title="it.digest">
              digest {{ it.digest.slice(0, 16) }}
            </p>
            <p v-if="it.evidenceTime" class="muted">
              The outside party vouches for {{ formatDateTime(it.evidenceTime) }} (its word).
            </p>
            <ul v-if="it.problems.length" class="plain" :data-testid="`anchor-problems-${i}`">
              <li v-for="(p, j) in it.problems" :key="j">
                <StatusBadge :meta="checkResultMeta(p.result)" /> <code>{{ p.code }}</code>
                <SafeName :value="p.detail" :max="500" />
              </li>
            </ul>
            <details>
              <summary>
                What was compared ({{ it.checked.length }}) and what was not ({{
                  it.notChecked.length
                }})
              </summary>
              <ul>
                <li v-for="(c, j) in it.checked" :key="'c' + j">
                  <SafeName :value="c" :max="600" />
                </li>
              </ul>
              <p v-if="it.notChecked.length" class="muted">Not checked:</p>
              <ul>
                <li v-for="(c, j) in it.notChecked" :key="'n' + j" class="muted">
                  <SafeName :value="c" :max="600" />
                </li>
              </ul>
            </details>
          </li>
        </ul>
        <details data-testid="not-proved">
          <summary>What this check does not prove</summary>
          <p>{{ ANCHORS_NOT_PROVED }}</p>
          <ul>
            <li v-for="(n, i) in r.anchors.notProved" :key="i">
              <SafeName :value="n" :max="600" />
            </li>
          </ul>
        </details>
      </template>

      <template v-else-if="r.publication">
        <ul class="plain stack" data-testid="log-items">
          <li
            v-for="(l, i) in r.publication.logs"
            :key="i"
            class="card stack"
            :data-testid="`log-item-${i}`"
          >
            <div class="row-between">
              <strong>
                {{ l.kind === 'chain' ? 'Chain log' : 'Aggregate log'
                }}<template v-if="l.shardGroupId !== null">
                  of shard group {{ l.shardGroupId }}</template
                >, size {{ formatNumber(l.checkedSize) }}
              </strong>
              <StatusBadge :meta="checkResultMeta(l.result)" />
            </div>
            <p v-if="l.finding" :data-testid="`log-finding-${i}`">
              {{ FINDING_TEXT[l.finding] ?? l.finding }}
            </p>
            <p class="muted">
              {{ formatNumber(l.blocksCompared) }} block(s) of the database compared.
            </p>
            <ul v-if="l.problems.length" class="plain">
              <li v-for="(p, j) in l.problems" :key="j">
                <StatusBadge :meta="checkResultMeta(p.result)" /> <code>{{ p.code }}</code>
                <SafeName :value="p.detail" :max="500" />
              </li>
            </ul>
            <details>
              <summary>What was compared and what was not</summary>
              <ul>
                <li v-for="(c, j) in l.checked" :key="'c' + j">
                  <SafeName :value="c" :max="600" />
                </li>
                <li v-for="(c, j) in l.notChecked" :key="'n' + j" class="muted">
                  <SafeName :value="c" :max="600" />
                </li>
              </ul>
            </details>
          </li>
        </ul>
        <details data-testid="not-proved">
          <summary>What this audit does not prove</summary>
          <ul>
            <li v-for="(n, i) in r.publication.notProved" :key="i">
              <SafeName :value="n" :max="600" />
            </li>
          </ul>
        </details>
      </template>
    </template>
  </AppDialog>
</template>
