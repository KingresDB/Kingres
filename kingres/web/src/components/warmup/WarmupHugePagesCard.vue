<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Huge pages and the host (design sections 16 and 18): the stored report of each server (no server is read by showing it), the figures of the
// host, the pages each instance needs, the recommendation of each setting with its sentence, and the command of the root script to copy. The
// console never changes the host: the script is run by an administrator, as root, on the server. Works while the master switch is on.
import { ref } from 'vue'
import { useMutation } from '@tanstack/vue-query'
import GateButton from '../GateButton.vue'
import ProblemNotice from '../ProblemNotice.vue'
import QueryBoundary from '../QueryBoundary.vue'
import SafeName from '../SafeName.vue'
import { endpoints } from '@/api/endpoints'
import { formatDateTime } from '@/lib/format'
import {
  useRefreshWarmup,
  useWarmupParts,
  useWarmupQuery,
  warmupKeys,
} from '@/composables/useWarmup'
import { reserveCommand } from '@/lib/hugepages'

const { on } = useWarmupParts()
const hosts = useWarmupQuery(warmupKeys.hosts, endpoints.getHostReport, on)
const refresh = useRefreshWarmup()
const error = ref<unknown>(null)
const copied = ref('')

const refreshing = useMutation({
  mutationFn: () => endpoints.refreshHostReport(),
  onSuccess: () => {
    error.value = null
    void refresh()
  },
  onError: (e) => {
    error.value = e
  },
})

const commandOf = reserveCommand

async function copy(id: string, text: string): Promise<void> {
  try {
    await navigator.clipboard.writeText(text)
    copied.value = id
  } catch {
    copied.value = ''
  }
}

const STATUS: Record<string, string> = {
  on: 'huge pages are in use',
  off: 'huge pages are not in use (the host had none and PostgreSQL started without them)',
  unknown: 'not known',
}
</script>

<template>
  <section class="stack" aria-labelledby="hp-h" data-testid="hugepages">
    <div class="row-between">
      <h2 id="hp-h">Huge pages and the host</h2>
      <GateButton
        op="refreshHostReport"
        small
        :disabled="refreshing.isPending.value"
        data-testid="hosts-refresh"
        @click="refreshing.mutate()"
      >
        Read the hosts now
      </GateButton>
    </div>
    <p class="muted">
      The memory settings of each host, as they were read. The console never changes the host: the
      command below is run by an administrator, as root, on that server.
    </p>
    <ProblemNotice v-if="error" :error="error" />
    <QueryBoundary
      :loading="hosts.isPending.value"
      :error="hosts.error.value"
      :empty="(hosts.data.value?.servers.length ?? 0) === 0"
      empty-title="The hosts have not been read yet."
      empty-hint="Read the hosts now."
      @retry="hosts.refetch()"
    >
      <p class="muted">Read {{ formatDateTime(hosts.data.value?.generatedAt) }}.</p>
      <article
        v-for="s in hosts.data.value?.servers ?? []"
        :key="s.serverId"
        class="card stack"
        :data-testid="`hp-${s.serverId}`"
      >
        <h3>Host <SafeName :value="s.serverId" kind="text" /></h3>
        <p v-if="!s.reachable || !s.hugePages" role="status">
          This server could not be read; no figures are shown.
        </p>
        <template v-else>
          <p data-testid="hp-status">
            huge_pages = {{ s.hugePages.hugePagesSetting }}:
            {{ STATUS[s.hugePages.status ?? 'unknown'] }}.
          </p>
          <p
            v-if="s.hugePages.status === 'off' && s.hugePages.hugePagesSetting === 'try'"
            class="notice tone-warn"
            role="status"
          >
            With huge_pages = try an instance that cannot map the pages starts without them. A
            reservation that is lost after a reboot is lost silently.
          </p>
          <dl v-if="s.hugePages.host" class="facts">
            <dt>Page size</dt>
            <dd>{{ s.hugePages.host.pageSizeKiB }} KiB</dd>
            <dt>Reserved on the host</dt>
            <dd>{{ s.hugePages.host.total }} (free {{ s.hugePages.host.free }})</dd>
          </dl>
          <p v-else class="muted">The host does not report huge pages.</p>
          <ul v-if="s.hugePages.instances?.length">
            <li v-for="i in s.hugePages.instances" :key="i.instanceId">
              Instance {{ i.instanceId }} needs
              {{
                i.neededPages === null || i.neededPages === undefined
                  ? 'an unknown number of'
                  : i.neededPages
              }}
              pages.
            </li>
          </ul>
          <table v-if="s.hugePages.recommendations?.length" class="table">
            <caption class="sr-only">
              Recommended settings of
              {{
                s.serverId
              }}
            </caption>
            <thead>
              <tr>
                <th scope="col">Setting</th>
                <th scope="col">Now</th>
                <th scope="col">Recommended</th>
                <th scope="col">Why</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="r in s.hugePages.recommendations" :key="r.key">
                <th scope="row">{{ r.key }}</th>
                <td>{{ r.current ?? 'not read' }}</td>
                <td>{{ r.recommended }}</td>
                <td>{{ r.text }}</td>
              </tr>
            </tbody>
          </table>
          <template v-if="commandOf(s.hugePages)">
            <p v-if="s.hugePages.script?.present">
              To reserve the pages, run this on the server, as root:
            </p>
            <p v-else class="notice tone-info" role="status">
              The root script is not installed by this package. The command is shown for the
              packages that have it.
            </p>
            <div class="row">
              <code :data-testid="`hp-cmd-${s.serverId}`">{{ commandOf(s.hugePages) }}</code>
              <button
                type="button"
                class="btn btn-small"
                :data-testid="`hp-copy-${s.serverId}`"
                @click="copy(s.serverId, commandOf(s.hugePages)!)"
              >
                {{ copied === s.serverId ? 'Copied' : 'Copy' }}
              </button>
            </div>
          </template>
        </template>
      </article>
    </QueryBoundary>
  </section>
</template>
