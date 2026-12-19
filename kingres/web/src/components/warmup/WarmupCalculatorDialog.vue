<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The memory calculator (design section 15, M15): what the memory of a server would be against its ceiling for a quota and a profile, before anything
// is changed. It reads the last report and writes nothing; "fresh" first refreshes the report.
import { computed, ref } from 'vue'
import { useMutation } from '@tanstack/vue-query'
import AppDialog from '../AppDialog.vue'
import ProblemNotice from '../ProblemNotice.vue'
import TableWrap from '../TableWrap.vue'
import { endpoints } from '@/api/endpoints'
import { formatBytes } from '@/lib/format'

defineProps<{ servers: string[] }>()
const emit = defineEmits<{ close: [] }>()

const server = ref('')
const quota = ref<number | null>(null)
const profile = ref<'balanced' | 'cache' | 'analytic' | ''>('')
const fresh = ref(false)
const error = ref<unknown>(null)
const calc = useMutation({
  mutationFn: () =>
    endpoints.calculateMemory({
      servers: server.value ? [server.value] : null,
      changes: {
        ...(quota.value ? { quotaMegabytes: quota.value } : {}),
        ...(profile.value ? { profile: profile.value } : {}),
      },
      fresh: fresh.value,
    }),
  onSuccess: () => {
    error.value = null
  },
  onError: (e) => {
    error.value = e
  },
})
// Enter in a field and the button both come here: a calculation that is on its way is not asked twice.
function run(): void {
  if (calc.isPending.value) return
  calc.mutate()
}
const result = computed(() => calc.data.value?.servers ?? [])
</script>

<template>
  <AppDialog title="Memory calculator" wide @close="emit('close')">
    <form id="calc-form" class="stack" novalidate @submit.prevent="run">
      <p>
        Shows the memory of a server against its ceiling for a quota and a profile. Nothing is
        changed.
      </p>
      <div class="grid-2">
        <div class="field">
          <label for="calc-server">Server</label>
          <select id="calc-server" v-model="server" data-testid="calc-server">
            <option value="">Every server</option>
            <option v-for="s in servers" :key="s" :value="s">{{ s }}</option>
          </select>
        </div>
        <div class="field">
          <label for="calc-quota">Quota (MiB)</label>
          <input
            id="calc-quota"
            v-model.number="quota"
            type="number"
            min="512"
            data-testid="calc-quota"
          />
        </div>
        <div class="field">
          <label for="calc-profile">Profile</label>
          <select id="calc-profile" v-model="profile" data-testid="calc-profile">
            <option value="">Unchanged</option>
            <option value="balanced">balanced</option>
            <option value="cache">cache</option>
            <option value="analytic">analytic</option>
          </select>
        </div>
      </div>
      <label class="check">
        <input v-model="fresh" type="checkbox" />
        Read the servers first (the report is refreshed).
      </label>
      <ProblemNotice v-if="error" :error="error" />
    </form>
    <TableWrap v-if="result.length">
      <table class="table" data-testid="calc-result">
        <caption class="sr-only">
          The memory of each server
        </caption>
        <thead>
          <tr>
            <th scope="col">Server</th>
            <th scope="col">Ceiling</th>
            <th scope="col">Taken now</th>
            <th scope="col">Taken after</th>
            <th scope="col">Left after</th>
            <th scope="col">Result</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="s in result" :key="s.serverId">
            <th scope="row">{{ s.serverId }}</th>
            <td>{{ s.ceilingBytes === null ? '-' : formatBytes(s.ceilingBytes) }}</td>
            <td>{{ formatBytes(s.now.takenBytes) }}</td>
            <td>{{ formatBytes(s.after.takenBytes) }}</td>
            <td>{{ formatBytes(s.after.leftBytes) }}</td>
            <td>
              <span v-if="s.refused.length === 0" class="badge tone-ok">fits</span>
              <ul v-else>
                <li v-for="r in s.refused" :key="r.reason">{{ r.detail }}</li>
              </ul>
            </td>
          </tr>
        </tbody>
      </table>
    </TableWrap>
    <template #footer>
      <button type="button" class="btn" @click="emit('close')">Close</button>
      <button
        type="submit"
        form="calc-form"
        class="btn btn-primary"
        data-testid="calc-run"
        :disabled="calc.isPending.value"
      >
        Calculate
      </button>
    </template>
  </AppDialog>
</template>
