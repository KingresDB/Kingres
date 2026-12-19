<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The settings of one server that differ from the cluster (design section 18, the Settings tab): the budget share, the read limit and the memory ceiling.
// An empty field removes the override. The request replaces the overrides of the server, so every field of the row is sent.
import { computed, ref, watch } from 'vue'
import { useMutation } from '@tanstack/vue-query'
import GateButton from '../GateButton.vue'
import ProblemNotice from '../ProblemNotice.vue'
import SafeName from '../SafeName.vue'
import TableWrap from '../TableWrap.vue'
import { endpoints } from '@/api/endpoints'
import { useServers } from '@/api/queries'
import { useRefreshWarmup } from '@/composables/useWarmup'
import type { components } from '@/api/schema'

type Override = components['schemas']['ServerWarmupSettings']
const props = defineProps<{ overrides: Override[] }>()
type Row = { budget: number | null; read: number | null; ceiling: number | null }

const servers = useServers()
const ids = computed(() => (servers.data.value?.items ?? []).map((s) => s.id))
const draft = ref<Record<string, Row>>({})
const original = ref<Record<string, Row>>({})
// The list of servers is polled and its content changes with every poll (lag, state), which makes a new `ids` array each time: the
// rows are made again only when the servers or the overrides themselves differ, or what was typed would vanish while it is typed.
watch(
  () => JSON.stringify([ids.value, props.overrides]),
  () => {
    const m: Record<string, Row> = {}
    for (const id of ids.value) {
      const o = props.overrides.find((x) => x.serverId === id)
      m[id] = {
        budget: o?.budgetPercent ?? null,
        read: o?.readLimitMegabytesPerSecond ?? null,
        ceiling: o?.memoryCeilingPercent ?? null,
      }
    }
    // A row the user has edited keeps its draft when the settings are read again (another administrator saved, or a poll): only a row they have not touched is replaced.
    const kept = draft.value
    const before = original.value
    const next = JSON.parse(JSON.stringify(m)) as Record<string, Row>
    for (const id of Object.keys(next))
      if (kept[id] && before[id] && JSON.stringify(kept[id]) !== JSON.stringify(before[id]))
        next[id] = kept[id]
    original.value = m
    draft.value = next
  },
  { immediate: true },
)
const refresh = useRefreshWarmup()
const error = ref<unknown>(null)
const save = useMutation({
  mutationFn: (id: string) => {
    const r = draft.value[id]!
    return endpoints.setServerWarmupSettings(id, {
      budgetPercent: r.budget || null,
      readLimitMegabytesPerSecond: r.read || null,
      memoryCeilingPercent: r.ceiling || null,
    })
  },
  onSuccess: () => {
    error.value = null
    void refresh()
  },
  onError: (e) => {
    error.value = e
  },
})
function dirty(id: string): boolean {
  return JSON.stringify(draft.value[id]) !== JSON.stringify(original.value[id])
}
</script>

<template>
  <section class="stack" aria-labelledby="ov-h" data-testid="server-overrides">
    <h3 id="ov-h">Settings of one server</h3>
    <p class="muted">
      A server can use its own budget share, read limit and memory ceiling. An empty field uses the
      value of the cluster.
    </p>
    <ProblemNotice v-if="error" :error="error" />
    <TableWrap>
      <table class="table">
        <caption class="sr-only">
          The overrides of each server
        </caption>
        <thead>
          <tr>
            <th scope="col">Server</th>
            <th scope="col">Budget (% of memory)</th>
            <th scope="col">Read limit (MiB/s)</th>
            <th scope="col">Memory ceiling (%)</th>
            <th scope="col"><span class="sr-only">Save</span></th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="id in ids" :key="id">
            <th scope="row"><SafeName :value="id" kind="text" /></th>
            <td>
              <input
                v-model.number="draft[id]!.budget"
                type="number"
                min="5"
                max="90"
                :aria-label="`budget of ${id}`"
              />
            </td>
            <td>
              <input
                v-model.number="draft[id]!.read"
                type="number"
                min="1"
                max="1024"
                :aria-label="`read limit of ${id}`"
              />
            </td>
            <td>
              <input
                v-model.number="draft[id]!.ceiling"
                type="number"
                min="10"
                max="60"
                :aria-label="`memory ceiling of ${id}`"
              />
            </td>
            <td>
              <GateButton
                op="setServerWarmupSettings"
                small
                :disabled="!dirty(id) || save.isPending.value"
                :data-testid="`override-save-${id}`"
                @click="save.mutate(id)"
              >
                Save
              </GateButton>
            </td>
          </tr>
        </tbody>
      </table>
    </TableWrap>
  </section>
</template>
