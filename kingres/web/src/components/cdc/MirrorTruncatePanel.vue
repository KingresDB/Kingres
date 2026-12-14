<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The management panel of a mirror (decision P25-6): what the mirror does when the source truncates a table, "block it and ask" or "apply it",
// for the whole mirror and, per table, inherit, block or apply. It can be changed on a running mirror, in both directions. The panel shows
// the value in force, who changed it last and when (from the journal, and from the answer of a change), and says beside each value what
// it does. A source whose connector reports no truncates has no use for the setting, and the panel says so.
import { computed, reactive, ref, watch } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import SafeName from '@/components/SafeName.vue'
import TableWrap from '@/components/TableWrap.vue'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'
import { formatDateTime } from '@/lib/format'
import { SETTINGS_STATES, TRUNCATE_EXPLAIN, lastSettingsChange, truncatesReported } from '@/lib/cdc'
import type { CdcEvent, CdcMirror, CdcMirrorTable, CdcSource } from '@/api/types'

type Mode = 'block' | 'apply'
type TableMode = 'inherit' | Mode

const props = defineProps<{
  mirror: CdcMirror
  source: CdcSource | undefined
  tables: CdcMirrorTable[]
  events: CdcEvent[]
}>()

const client = useQueryClient()
const reported = computed(() => truncatesReported(props.mirror, props.source))
const allowed = computed(() => SETTINGS_STATES.includes(props.mirror.state))
const form = reactive<{ mirror: Mode; tables: Record<string, TableMode> }>({
  mirror: props.mirror.onTruncate,
  tables: {},
})
const dirty = ref(false)
const saved = ref<{ by: string | null; at: string | null } | null>(null)
const key = (t: { sourceSchema: string; sourceTable: string }): string =>
  `${t.sourceSchema}.${t.sourceTable}`

watch(
  [() => props.mirror.onTruncate, () => props.tables],
  () => {
    if (dirty.value) return
    form.mirror = props.mirror.onTruncate
    form.tables = Object.fromEntries(props.tables.map((t) => [key(t), t.onTruncate]))
  },
  { immediate: true, deep: true },
)

const change = computed(() => saved.value ?? lastSettingsChange(props.events))
const effective = (mode: TableMode): Mode => (mode === 'inherit' ? props.mirror.onTruncate : mode)

function body(): {
  onTruncate?: Mode
  tables?: { schema: string; table: string; onTruncate: TableMode }[]
} {
  const out: ReturnType<typeof body> = {}
  if (form.mirror !== props.mirror.onTruncate) out.onTruncate = form.mirror
  const rows = props.tables
    .filter((t) => (form.tables[key(t)] ?? t.onTruncate) !== t.onTruncate)
    .map((t) => ({
      schema: t.sourceSchema,
      table: t.sourceTable,
      onTruncate: form.tables[key(t)]!,
    }))
  if (rows.length) out.tables = rows
  return out
}
const pending = computed(() => Object.keys(body()).length > 0)

const save = useMutation({
  mutationFn: () => endpoints.updateCdcMirrorSettings(props.mirror.mirrorId, body()),
  onSuccess: async (r) => {
    saved.value = { by: r.changedBy, at: r.changedAt }
    dirty.value = false
    await client.invalidateQueries({ queryKey: keys.cdcMirror(props.mirror.mirrorId) })
  },
})
function mark(): void {
  dirty.value = true
  saved.value = null
}
function discard(): void {
  dirty.value = false
  form.mirror = props.mirror.onTruncate
  form.tables = Object.fromEntries(props.tables.map((t) => [key(t), t.onTruncate]))
  save.reset()
}
</script>

<template>
  <section class="card stack" aria-labelledby="tp-h" data-testid="truncate-panel">
    <h2 id="tp-h">When the source truncates a table</h2>

    <p
      v-if="!reported"
      class="notice tone-info"
      role="status"
      data-testid="truncate-not-applicable"
    >
      <span aria-hidden="true">&#9432;</span>
      Not applicable. The connector of this source reports no truncates, so there is no event to
      block or to apply, and the setting does nothing. The mirror was started with the
      acknowledgement "truncate_not_seen", or with the comparison of the copy with the source on
      (Settings, Mirroring). A truncate on the source leaves the copy different, and no message says
      so.
    </p>

    <template v-else>
      <p data-testid="truncate-current">
        In force for the whole mirror:
        <strong data-testid="truncate-current-value">{{
          mirror.onTruncate === 'block' ? 'block it and ask' : 'apply it'
        }}</strong>.
        <span v-if="change" data-testid="truncate-changed-by">
          Changed by <strong><SafeName :value="change.by ?? 'unknown'" :max="60" /></strong> on
          {{ formatDateTime(change.at) }}.
        </span>
        <span v-else class="muted" data-testid="truncate-never-changed">
          Not changed since the mirror was made.
        </span>
      </p>
      <p v-if="!allowed" class="notice tone-info" role="status" data-testid="truncate-not-running">
        The setting can be changed while the mirror is copying, streaming, degraded, paused or in a
        cutover. It has no meaning in the state "{{ mirror.state }}".
      </p>

      <form class="stack" novalidate @submit.prevent="save.mutate()" @change="mark()">
        <fieldset class="stack" :disabled="!allowed">
          <legend>When the source truncates a table: block it and ask / apply it</legend>
          <label class="check">
            <input
              v-model="form.mirror"
              type="radio"
              name="tp-mirror"
              value="block"
              data-testid="tp-block"
            />
            <span>
              <strong>Block it and ask.</strong>
              {{ TRUNCATE_EXPLAIN.block }}
            </span>
          </label>
          <label class="check">
            <input
              v-model="form.mirror"
              type="radio"
              name="tp-mirror"
              value="apply"
              data-testid="tp-apply"
            />
            <span>
              <strong>Apply it.</strong>
              {{ TRUNCATE_EXPLAIN.apply }}
            </span>
          </label>
        </fieldset>

        <TableWrap v-if="tables.length">
          <table class="table">
            <caption class="sr-only">
              What each table does when the source truncates it
            </caption>
            <thead>
              <tr>
                <th scope="col">Table</th>
                <th scope="col">This table</th>
                <th scope="col">What happens</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="t in tables" :key="key(t)">
                <th scope="row"><SafeName :value="key(t)" :max="80" /></th>
                <td>
                  <select
                    v-model="form.tables[key(t)]"
                    class="input"
                    :aria-label="`When the source truncates ${key(t)}`"
                    :disabled="!allowed"
                    :data-testid="`tp-table-${key(t)}`"
                  >
                    <option value="inherit">Inherit</option>
                    <option value="block">Block it and ask</option>
                    <option value="apply">Apply it</option>
                  </select>
                </td>
                <td class="muted">
                  {{
                    (form.tables[key(t)] ?? t.onTruncate) === 'inherit'
                      ? `${TRUNCATE_EXPLAIN.inherit} Now: ${effective('inherit')}.`
                      : TRUNCATE_EXPLAIN[effective(form.tables[key(t)] ?? t.onTruncate)]
                  }}
                </td>
              </tr>
            </tbody>
          </table>
        </TableWrap>

        <p class="hint muted">
          A change is read at the next transaction boundary. It does not release a table that is
          already blocked: decide that table in the list of tables. Every change is audited with the
          old and the new value.
        </p>
        <ProblemNotice v-if="save.error.value" :error="save.error.value" />
        <p v-if="saved" class="notice tone-ok" role="status" data-testid="truncate-saved">
          <span aria-hidden="true">&#10003;</span> Saved.
        </p>
        <div class="row">
          <GateButton
            op="updateCdcMirrorSettings"
            type="submit"
            variant="primary"
            :disabled="!allowed || !pending || save.isPending.value"
            data-testid="tp-save"
          >
            Save
          </GateButton>
          <button type="button" class="btn" :disabled="!pending" @click="discard">Discard</button>
        </div>
      </form>
    </template>
  </section>
</template>
