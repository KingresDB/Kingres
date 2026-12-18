<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The automatic prewarm (design sections 14 and 18): the state from the last light probe with its time, per server and instance, and the stop
// of a load that runs (M25). The stop works only while Warm-up and the part are on; it ends a load, it never starts one and never switches the
// automatic prewarm off: the load starts again at the next start of the instance. The library is added or removed on the Extensions page.
import { computed, ref } from 'vue'
import { useMutation } from '@tanstack/vue-query'
import AppDialog from '../AppDialog.vue'
import GateButton from '../GateButton.vue'
import ProblemNotice from '../ProblemNotice.vue'
import WarmupPartOff from './WarmupPartOff.vue'
import QueryBoundary from '../QueryBoundary.vue'
import TableWrap from '../TableWrap.vue'
import FormField from '../FormField.vue'
import { endpoints } from '@/api/endpoints'
import { formatDateTime } from '@/lib/format'
import {
  useRefreshWarmup,
  useWarmupParts,
  useWarmupQuery,
  warmupKeys,
} from '@/composables/useWarmup'
import { POLL } from '@/api/queries'

const { part } = useWarmupParts()
const on = part('autoPrewarm')
const state = useWarmupQuery(warmupKeys.autoPrewarm, endpoints.getAutoPrewarm, on, POLL.fast)
const refresh = useRefreshWarmup()

const loading = computed(() =>
  (state.data.value?.servers ?? []).flatMap((s) =>
    s.instances.filter((i) => i.state === 'loading').map((i) => ({ serverId: s.serverId, ...i })),
  ),
)

const OUTCOME: Record<string, string> = {
  stopped: 'the load was ended',
  noLoadRunning: 'no load was running',
  notLoaded: 'the library is not in the preload list',
  unreachable: 'the server could not be reached',
  failed: 'the stop failed',
}

const stopping = ref(false)
const reason = ref('')
const confirmed = ref(false)
const error = ref<unknown>(null)
const result = ref<Awaited<ReturnType<typeof endpoints.stopAutoPrewarm>> | null>(null)
const stop = useMutation({
  mutationFn: () =>
    endpoints.stopAutoPrewarm({ reason: reason.value.trim(), confirm: true, instances: null }),
  onSuccess: (r) => {
    result.value = r
    error.value = null
    void refresh()
  },
  onError: (e) => {
    error.value = e
  },
})
function close(): void {
  stopping.value = false
  reason.value = ''
  confirmed.value = false
  result.value = null
  error.value = null
}
</script>

<template>
  <div class="stack-lg" data-testid="warmup-autoprewarm">
    <WarmupPartOff
      v-if="!on"
      part="autoPrewarm"
      data-testid="autoprewarm-off"
      text='The part "Automatic prewarm" is off. Switch it on to see the state of the load.'
    />
    <QueryBoundary
      v-else
      :loading="state.isPending.value"
      :error="state.error.value"
      @retry="state.refetch()"
    >
      <section v-if="state.data.value" class="stack" aria-labelledby="ap-h">
        <div class="row-between">
          <h2 id="ap-h">Automatic prewarm</h2>
          <GateButton
            op="stopAutoPrewarm"
            variant="danger"
            :disabled="loading.length === 0"
            :blocked-reason="loading.length === 0 ? 'No load is running now.' : ''"
            data-testid="autoprewarm-stop"
            @click="stopping = true"
          >
            Stop the automatic prewarm...
          </GateButton>
        </div>
        <p class="muted">
          From the last light probe, made {{ formatDateTime(state.data.value.observedAt) }}. After a
          start the automatic prewarm reads the blocks of the saved list without a budget, a rate
          limit or a chunk. It cannot be switched off without a restart: a load that runs can at
          most be ended, and it starts again at the next start of the instance.
        </p>
        <p v-if="!state.data.value.libraryInList" role="status" data-testid="autoprewarm-nolib">
          The library pg_prewarm is not in the preload list of any server. Add it on the Extensions
          page (Preload).
        </p>
        <TableWrap>
          <table class="table" data-testid="autoprewarm-table">
            <caption class="sr-only">
              The automatic prewarm per server
            </caption>
            <thead>
              <tr>
                <th scope="col">Server</th>
                <th scope="col">Library</th>
                <th scope="col">Worker slots (needed / available)</th>
                <th scope="col">pg_prewarm.autoprewarm</th>
                <th scope="col">Dump interval</th>
                <th scope="col">Instances</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="s in state.data.value.servers" :key="s.serverId">
                <th scope="row">{{ s.serverId }}</th>
                <td>{{ s.loaded ? 'loaded' : 'not in the list' }}</td>
                <td>{{ s.workerSlotsNeeded ?? '-' }} / {{ s.workerSlotsAvailable ?? '-' }}</td>
                <td>
                  {{
                    s.autoprewarm === null || s.autoprewarm === undefined
                      ? '-'
                      : s.autoprewarm
                        ? 'on'
                        : 'off'
                  }}
                  <span v-if="s.restartPending" class="badge tone-warn"
                    >changes with a restart</span
                  >
                </td>
                <td>
                  {{
                    s.autoprewarmIntervalSeconds === null ||
                    s.autoprewarmIntervalSeconds === undefined
                      ? '-'
                      : `${s.autoprewarmIntervalSeconds} s`
                  }}
                </td>
                <td>
                  <span
                    v-for="i in s.instances"
                    :key="i.instanceId"
                    class="chip"
                    :data-state="i.state"
                  >
                    {{ i.instanceId }}: {{ i.state
                    }}<template v-if="i.database"> ({{ i.database }})</template>
                  </span>
                </td>
              </tr>
            </tbody>
          </table>
        </TableWrap>
      </section>
    </QueryBoundary>

    <AppDialog
      v-if="stopping"
      title="Stop the automatic prewarm"
      :persistent="stop.isPending.value"
      @close="close"
    >
      <template v-if="!result">
        <p>This ends the load that runs on:</p>
        <ul data-testid="autoprewarm-stop-list">
          <li v-for="i in loading" :key="`${i.serverId}/${i.instanceId}`">
            {{ i.serverId }}, instance {{ i.instanceId }} (database {{ i.database ?? '?' }})
          </li>
        </ul>
        <p class="muted">
          The buffers already loaded stay. No list is written until the next start, and the file of
          the saved list is not touched. The automatic prewarm starts again at the next start of an
          instance unless the library is taken out of the preload list (a restart). A signal is sent
          to the process of the load; nothing else is changed.
        </p>
        <FormField
          v-slot="f"
          label="Reason"
          required
          hint="1 to 500 characters; it goes to the audit log"
        >
          <input
            :id="f.id"
            v-model="reason"
            maxlength="500"
            :aria-describedby="f.ariaDescribedby"
            required
            data-testid="autoprewarm-reason"
          />
        </FormField>
        <label class="check">
          <input v-model="confirmed" type="checkbox" data-testid="autoprewarm-confirm" />
          I understand what the stop does and does not do.
        </label>
        <ProblemNotice v-if="error" :error="error" />
      </template>
      <ul v-else data-testid="autoprewarm-result">
        <li v-for="i in result.items" :key="`${i.serverId}/${i.instanceId}`">
          {{ i.serverId }}, instance {{ i.instanceId }}: {{ OUTCOME[i.outcome] ?? i.outcome
          }}<template v-if="i.reason"> ({{ i.reason }})</template>
        </li>
      </ul>
      <template #footer>
        <button type="button" class="btn" :disabled="stop.isPending.value" @click="close">
          {{ result ? 'Close' : 'Cancel' }}
        </button>
        <button
          v-if="!result"
          type="button"
          class="btn btn-danger"
          :disabled="!confirmed || reason.trim() === '' || stop.isPending.value"
          data-testid="autoprewarm-do-stop"
          @click="stop.mutate()"
        >
          Stop the load
        </button>
      </template>
    </AppDialog>
  </div>
</template>
