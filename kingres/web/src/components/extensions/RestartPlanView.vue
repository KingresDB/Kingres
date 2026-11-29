<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The restart plan of a preload change: which instance restarts when. The order is the rule of the design (adding a library:
// standbys first, then primaries, the map group last; removing: primaries first), applied by `orderRestartSteps`; an instance
// whose group has no standby is an outage and says so.
import { computed } from 'vue'
import SafeName from '../SafeName.vue'
import TableWrap from '../TableWrap.vue'
import { orderRestartSteps, outageSteps, restartOrderText } from '@/lib/extensions'
import type { PreloadRestartPlan } from '@/api/types'

const props = defineProps<{ plan: PreloadRestartPlan | null }>()
const steps = computed(() => orderRestartSteps(props.plan))
const outages = computed(() => outageSteps(props.plan))
</script>

<template>
  <div class="stack" data-testid="restart-plan">
    <p data-testid="restart-order">{{ restartOrderText(plan) }}</p>
    <TableWrap v-if="steps.length > 0">
      <table class="table">
        <caption class="sr-only">
          Restart order
        </caption>
        <thead>
          <tr>
            <th scope="col">Step</th>
            <th scope="col">Server</th>
            <th scope="col">Group</th>
            <th scope="col">Role</th>
            <th scope="col">Effect</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="(s, i) in steps" :key="s.instanceId" data-testid="restart-step">
            <td class="num">{{ i + 1 }}</td>
            <td><SafeName :value="s.serverId" :max="60" /></td>
            <td>{{ s.shardGroupId === 0 ? 'Map group' : `Group ${s.shardGroupId}` }}</td>
            <td>{{ s.role }}</td>
            <td>
              <span v-if="s.outage" class="badge tone-danger" data-testid="outage-badge">
                <span aria-hidden="true">&#10006;</span> Outage: no standby
              </span>
              <span v-else class="muted">No outage</span>
            </td>
          </tr>
        </tbody>
      </table>
    </TableWrap>
    <p v-if="outages.length > 0" class="notice tone-warn" role="status" data-testid="outage-note">
      <span aria-hidden="true">&#9650;</span>
      <span>
        {{ outages.length }} instance{{ outages.length === 1 ? ' has' : 's have' }} no standby: that
        group is unavailable while its primary restarts.
      </span>
    </p>
  </div>
</template>
