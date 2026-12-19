<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The sources of mirrors: another database that a mirror reads. No secret is ever shown; the list says only whether a password is held.
// A source can be tested (the checks of the connection, never the text the other server answered) and, when no mirror uses it, deleted.
import { ref } from 'vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import AppDialog from '@/components/AppDialog.vue'
import ConfirmDialog from '@/components/ConfirmDialog.vue'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import SafeName from '@/components/SafeName.vue'
import TableWrap from '@/components/TableWrap.vue'
import SourceForm from './SourceForm.vue'
import SourceSecretsDialog from './SourceSecretsDialog.vue'
import { endpoints } from '@/api/endpoints'
import { keys, useCdcAsk } from '@/api/queries'
import { formatDateTime } from '@/lib/format'
import { kindLabel } from '@/lib/cdc'
import type { CdcSource } from '@/api/types'
import type { components } from '@/api/schema'

const client = useQueryClient()
const ask = useCdcAsk()
const list = useQuery({
  queryKey: keys.cdcSources,
  queryFn: endpoints.listCdcSources,
  enabled: ask,
})
const refresh = () => client.invalidateQueries({ queryKey: keys.cdcSources })

const adding = ref(false)
const results = ref<Record<number, components['schemas']['CdcSourceTest']>>({})
const test = useMutation({
  mutationFn: (s: CdcSource) => endpoints.testCdcSource(s.sourceId),
  onSuccess: (r, s) => {
    results.value = { ...results.value, [s.sourceId]: r }
  },
  onSettled: refresh,
})
/** The source whose test is on its way: its button says so, the others wait. */
const testing = (s: CdcSource): boolean =>
  test.isPending.value && test.variables.value?.sourceId === s.sourceId
const changing = ref<CdcSource | null>(null)
const removing = ref<CdcSource | null>(null)
// A refusal of an earlier try for another source is not shown under this one.
function askRemove(s: CdcSource): void {
  remove.reset()
  removing.value = s
}
const remove = useMutation({
  mutationFn: (s: CdcSource) => endpoints.deleteCdcSource(s.sourceId),
  onSuccess: () => {
    removing.value = null
  },
  onSettled: refresh,
})
</script>

<template>
  <section class="card stack" aria-labelledby="cs-h" data-testid="cdc-sources">
    <div class="row-between">
      <h2 id="cs-h">Sources</h2>
      <GateButton op="createCdcSource" data-testid="cs-add" @click="adding = true">
        Add a source
      </GateButton>
    </div>
    <p class="muted">
      A source is a database of another kind of server that a mirror reads. Its password is kept
      sealed and is never shown again; the product runs nothing on the source except the reads and
      the log reader that its own preflight lists.
    </p>
    <p v-if="test.error.value && test.variables.value" class="muted" data-testid="cs-test-failed">
      The test of <SafeName :value="test.variables.value.name" :max="60" /> could not be made.
    </p>
    <ProblemNotice v-if="test.error.value" :error="test.error.value" />
    <QueryBoundary
      :loading="list.isPending.value"
      :error="list.error.value"
      :empty="(list.data.value?.items.length ?? 0) === 0"
      empty-title="No sources"
      empty-hint="Add the database that a mirror will read."
      @retry="list.refetch()"
    >
      <TableWrap>
        <table class="table">
          <caption class="sr-only">
            Sources of mirrors
          </caption>
          <thead>
            <tr>
              <th scope="col">Name</th>
              <th scope="col">Kind</th>
              <th scope="col">Address</th>
              <th scope="col">Account</th>
              <th scope="col">Password</th>
              <th scope="col">Last test</th>
              <th scope="col">Actions</th>
            </tr>
          </thead>
          <tbody>
            <template v-for="s in list.data.value?.items ?? []" :key="s.sourceId">
              <tr :data-testid="`cs-row-${s.sourceId}`">
                <th scope="row"><SafeName :value="s.name" :max="60" /></th>
                <td>{{ kindLabel(s.kind) }}</td>
                <td><SafeName :value="`${s.host}:${s.port}/${s.databaseName}`" :max="80" /></td>
                <td><SafeName :value="s.userName" :max="60" /></td>
                <td>{{ s.hasPassword ? 'Kept (not shown)' : 'None' }}</td>
                <td>
                  <template v-if="s.lastTest">
                    {{ s.lastTest.code }}, {{ formatDateTime(s.lastTest.at) }}
                  </template>
                  <span v-else class="muted">Not tested</span>
                </td>
                <td>
                  <div class="row">
                    <GateButton
                      op="testCdcSource"
                      small
                      :disabled="test.isPending.value"
                      :data-testid="`cs-test-${s.sourceId}`"
                      @click="test.mutate(s)"
                    >
                      {{ testing(s) ? 'Testing…' : 'Test' }}
                    </GateButton>
                    <GateButton
                      op="updateCdcSource"
                      small
                      :data-testid="`cs-secrets-${s.sourceId}`"
                      @click="changing = s"
                    >
                      Change the secrets
                    </GateButton>
                    <GateButton
                      op="deleteCdcSource"
                      small
                      variant="danger"
                      :data-testid="`cs-delete-${s.sourceId}`"
                      @click="askRemove(s)"
                    >
                      Delete
                    </GateButton>
                  </div>
                </td>
              </tr>
              <tr v-if="results[s.sourceId]">
                <td colspan="7">
                  <p role="status" :data-testid="`cs-result-${s.sourceId}`">
                    <template v-if="results[s.sourceId]!.code === 'ok'"
                      >Test result: <strong>every check passed</strong></template
                    ><template v-else
                      >Test result: <strong>stopped at a failed check</strong> (code
                      <code>{{ results[s.sourceId]!.code }}</code>)</template
                    >
                    <span v-if="results[s.sourceId]!.serverVersion">
                      (version {{ results[s.sourceId]!.serverVersion }})</span
                    >
                  </p>
                  <ul>
                    <li
                      v-for="c in results[s.sourceId]!.checks"
                      :key="`${c.name}${c.serverId ?? ''}`"
                    >
                      {{ c.ok ? 'Passed' : 'Failed' }}:
                      <SafeName :value="c.name" kind="text" :max="80" />
                      <span v-if="c.serverId" class="muted"> (on {{ c.serverId }})</span>
                    </li>
                  </ul>
                </td>
              </tr>
            </template>
          </tbody>
        </table>
      </TableWrap>
    </QueryBoundary>
  </section>

  <SourceSecretsDialog v-if="changing" :source="changing" @close="changing = null" />

  <AppDialog v-if="adding" title="Add a source" @close="adding = false">
    <SourceForm @cancel="adding = false" @saved="adding = false" />
  </AppDialog>

  <ConfirmDialog
    v-if="removing"
    :title="`Delete the source ${removing.name}?`"
    confirm-label="Delete the source"
    danger
    :busy="remove.isPending.value"
    @cancel="removing = null"
    @confirm="remove.mutate(removing)"
  >
    <p>The stored password is removed with it. A source that a mirror uses cannot be deleted.</p>
    <ProblemNotice v-if="remove.error.value" :error="remove.error.value" />
  </ConfirmDialog>
</template>
