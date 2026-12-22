<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// What every server has for mirrors: the optional package, its Java runtime, the drivers the user added, the socket and the runners.
// A server without the package is named with the step that fixes it.
import { computed } from 'vue'
import { useQuery } from '@tanstack/vue-query'
import QueryBoundary from '@/components/QueryBoundary.vue'
import SafeName from '@/components/SafeName.vue'
import TableWrap from '@/components/TableWrap.vue'
import { endpoints } from '@/api/endpoints'
import { ApiError } from '@/api/problem'
import { keys, useCdcAsk } from '@/api/queries'
import { formatBytes } from '@/lib/format'

// One try: a 503 (no -cdc package on the server) does not change by asking again.
const ask = useCdcAsk()
const servers = useQuery({
  queryKey: keys.cdcServers,
  queryFn: endpoints.listCdcServers,
  enabled: ask,
  retry: false,
})
// 503 runner_unavailable is the answer of a server that has no -cdc package at all: not a failure. PostgreSQL mirrors run without it.
const noPackage = computed(
  () =>
    servers.error.value instanceof ApiError && servers.error.value.code === 'runner_unavailable',
)
</script>

<template>
  <section class="card stack" aria-labelledby="cv-h" data-testid="cdc-servers">
    <h2 id="cv-h">Servers</h2>
    <p v-if="noPackage" role="status" data-testid="cdc-no-package">
      The package kingres-cdc is not installed on this server, so the runner for MySQL, MariaDB, SQL
      Server, Oracle and DB2 sources is missing. Mirrors of a PostgreSQL source do not need it.
      Install the package (or use the -cdc image) on every server to mirror the other kinds.
    </p>
    <QueryBoundary
      v-else
      :loading="servers.isPending.value"
      :error="servers.error.value"
      :empty="(servers.data.value?.items.length ?? 0) === 0"
      empty-title="No servers"
      @retry="servers.refetch()"
    >
      <TableWrap>
        <table class="table">
          <caption class="sr-only">
            What each server has for mirrors
          </caption>
          <thead>
            <tr>
              <th scope="col">Server</th>
              <th scope="col">Package</th>
              <th scope="col">Java runtime</th>
              <th scope="col">Drivers</th>
              <th scope="col">Socket</th>
              <th scope="col" class="num">Runners</th>
              <th scope="col" class="num">Free memory</th>
              <th scope="col" class="num">Runner capacity</th>
              <th scope="col">Runner state</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="s in servers.data.value?.items ?? []" :key="s.serverId">
              <th scope="row"><SafeName :value="s.serverId" :max="60" /></th>
              <td>
                <template v-if="s.packageVersion">{{ s.packageVersion }}</template>
                <span v-else class="tone-warn" data-testid="cdc-package-missing">
                  Missing: install the package kingres-cdc on this server (on Kubernetes: the runner sidecar is missing; switch cdc.enabled on in the chart values or the cluster resource and restart the servers)
                </span>
              </td>
              <td>{{ s.runtime ? s.runtime.version : '-' }}</td>
              <td>
                {{ (s.drivers ?? []).map((d) => `${d.kind} ${d.version}`).join(', ') || 'none' }}
              </td>
              <td>{{ s.socket ?? '-' }}</td>
              <td class="num">{{ s.runners.length }}</td>
              <td class="num">{{ formatBytes(s.freeMemoryBytes) }}</td>
              <td class="num" data-testid="cdc-max-runners">{{ s.maxRunners ?? '-' }}</td>
              <td data-testid="cdc-runner-state">
                <span v-if="s.runnerFailing" class="tone-warn">Failing (runner_failing): {{ s.lastRunnerExit ?? 'no reason given' }}</span>
                <template v-else>{{ s.runnerFailures ? `${s.runnerFailures} quick failure(s)` : 'ok' }}</template>
              </td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
    </QueryBoundary>
  </section>
</template>
