<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// What every server has for mirrors: the optional package, its Java runtime, the drivers the user added, the socket and the runners.
// A server without the package is named with the step that fixes it.
import { useQuery } from '@tanstack/vue-query'
import QueryBoundary from '@/components/QueryBoundary.vue'
import SafeName from '@/components/SafeName.vue'
import TableWrap from '@/components/TableWrap.vue'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'
import { formatBytes } from '@/lib/format'

const servers = useQuery({ queryKey: keys.cdcServers, queryFn: endpoints.listCdcServers })
</script>

<template>
  <section class="card stack" aria-labelledby="cv-h" data-testid="cdc-servers">
    <h2 id="cv-h">Servers</h2>
    <QueryBoundary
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
            </tr>
          </thead>
          <tbody>
            <tr v-for="s in servers.data.value?.items ?? []" :key="s.serverId">
              <th scope="row"><SafeName :value="s.serverId" :max="60" /></th>
              <td>
                <template v-if="s.packageVersion">{{ s.packageVersion }}</template>
                <span v-else class="tone-warn" data-testid="cdc-package-missing">
                  Missing: install the package kingres-cdc on this server
                </span>
              </td>
              <td>{{ s.runtime ? s.runtime.version : '-' }}</td>
              <td>{{ s.drivers.map((d) => `${d.kind} ${d.version}`).join(', ') || 'none' }}</td>
              <td>{{ s.socket ?? '-' }}</td>
              <td class="num">{{ s.runners.length }}</td>
              <td class="num">{{ formatBytes(s.freeMemoryBytes) }}</td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
    </QueryBoundary>
  </section>
</template>
