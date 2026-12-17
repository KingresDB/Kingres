<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The extensions installed in a database as the servers report them (GET /databases/{name}/extensions, kingres_readonly): version, schema, whether the registry manages it,
// and a newer tested version. "Plan removal" asks the read-only dry run of the removal (DELETE with dryRun=true) and shows what depends on the extension; nothing is removed here,
// the removal is the switch of the table above. The dry run needs the role of the removal (kingres_admin).
import { computed, ref } from 'vue'
import { useMutation } from '@tanstack/vue-query'
import TableWrap from '../TableWrap.vue'
import PartialNotice from '../PartialNotice.vue'
import ProblemNotice from '../ProblemNotice.vue'
import GateButton from '../GateButton.vue'
import SafeName from '../SafeName.vue'
import { endpoints } from '@/api/endpoints'
import { useDatabaseExtensions } from '@/api/queries'
import { completenessOf } from '@/lib/partial'
import type { DatabaseExtension, ExtensionRemovalPlan } from '@/api/types'

const props = defineProps<{ name: string }>()
const installed = useDatabaseExtensions(() => props.name)
const items = computed(() => installed.data.value?.items ?? [])
const completeness = computed(() => completenessOf(installed.data.value))

const STATE_TEXT: Record<DatabaseExtension['state'], string> = {
  managed: 'Managed by the registry',
  unmanaged: 'Not in the registry',
  partial: 'The servers differ',
}

const plans = ref<Record<string, ExtensionRemovalPlan>>({})
const plan = useMutation({
  mutationFn: (extension: string) => endpoints.planDatabaseExtensionRemoval(props.name, extension),
  onSuccess: (p, extension) => {
    plans.value = { ...plans.value, [extension]: p }
  },
})
</script>

<template>
  <section class="stack" aria-labelledby="ext-installed-h" data-testid="installed-extensions">
    <h2 id="ext-installed-h">Installed in this database</h2>
    <PartialNotice
      :completeness="completeness"
      consequence="An extension that only the unreachable servers have is not listed."
    />
    <ProblemNotice
      v-if="installed.error.value"
      :error="installed.error.value"
      data-testid="installed-error"
      @retry="installed.refetch()"
    />
    <p
      v-else-if="installed.isPending.value"
      class="muted"
      role="status"
      data-testid="installed-loading"
    >
      Reading the extensions of the servers.
    </p>
    <p v-else-if="items.length === 0" class="muted" data-testid="installed-empty">
      No extension is installed in this database.
    </p>
    <TableWrap v-else>
      <table class="table" data-testid="installed-table">
        <caption class="sr-only">
          Installed extensions
        </caption>
        <thead>
          <tr>
            <th scope="col">Extension</th>
            <th scope="col">Version</th>
            <th scope="col">Schema</th>
            <th scope="col">State</th>
            <th scope="col"><span class="sr-only">Actions</span></th>
          </tr>
        </thead>
        <tbody>
          <template v-for="e in items" :key="e.name">
            <tr :data-testid="`installed-${e.name}`">
              <th scope="row">
                <code><SafeName :value="e.name" :max="80" /></code>
              </th>
              <td>
                <template v-if="e.version">{{ e.version }}</template>
                <span v-else class="muted">differs between servers</span>
                <span
                  v-if="e.updateAvailable"
                  class="badge tone-info"
                  data-testid="installed-newer"
                >
                  Newer tested: {{ e.targetVersion }}
                </span>
              </td>
              <td>
                <SafeName v-if="e.schema" :value="e.schema" :max="80" />
                <span v-else class="muted">-</span>
              </td>
              <td>{{ STATE_TEXT[e.state] ?? e.state }}</td>
              <td>
                <GateButton
                  op="removeDatabaseExtension"
                  small
                  :disabled="plan.isPending.value"
                  :aria-label="`Plan the removal of ${e.name}`"
                  :data-testid="`installed-plan-${e.name}`"
                  @click="plan.mutate(e.name)"
                >
                  Plan removal
                </GateButton>
              </td>
            </tr>
            <tr v-if="plans[e.name]" :data-testid="`installed-plan-result-${e.name}`">
              <td colspan="5">
                <p v-if="plans[e.name]!.canRemove" class="notice tone-ok" role="status">
                  <span aria-hidden="true">&#10003;</span>
                  <span>Nothing depends on {{ e.name }}: it can be removed.</span>
                </p>
                <div v-else class="stack">
                  <p class="notice tone-warn" role="status">
                    <span aria-hidden="true">&#9650;</span>
                    <span
                      >{{ plans[e.name]!.count }}
                      {{ plans[e.name]!.count === 1 ? 'object depends' : 'objects depend' }} on
                      {{ e.name }}; it cannot be removed while they exist.</span
                    >
                  </p>
                  <ul class="plain" data-testid="installed-dependents">
                    <li v-for="(d, i) in plans[e.name]!.dependents" :key="i">
                      {{ d.kind }} <SafeName :value="d.name" kind="text" :max="120" /><template
                        v-if="d.serverId"
                      >
                        on server <SafeName :value="d.serverId" kind="text" :max="60"
                      /></template>
                    </li>
                  </ul>
                  <p v-if="plans[e.name]!.count > plans[e.name]!.dependents.length" class="muted">
                    {{ plans[e.name]!.count - plans[e.name]!.dependents.length }} more are not
                    listed.
                  </p>
                </div>
              </td>
            </tr>
          </template>
        </tbody>
      </table>
    </TableWrap>
    <ProblemNotice
      v-if="plan.error.value"
      :error="plan.error.value"
      data-testid="installed-plan-error"
    />
  </section>
</template>
