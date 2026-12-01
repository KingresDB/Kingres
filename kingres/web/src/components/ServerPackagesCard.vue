<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The packages of every server (contract 0.41.0, getServerPackages): the authentication methods that each build has, the optional
// packages that are installed, and the state of the files that the administrator places on a server as root (the Kerberos keytab and
// the PAM service file) and of the TLS check of the LDAP client library. A cluster must have the same optional packages everywhere.
import { computed } from 'vue'
import { useQuery } from '@tanstack/vue-query'
import QueryBoundary from './QueryBoundary.vue'
import SafeName from './SafeName.vue'
import TableWrap from './TableWrap.vue'
import PartialNotice from './PartialNotice.vue'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'
import { completenessOf } from '@/lib/partial'
import { describeServerFile, describePackages, yesNo } from '@/lib/packages'

const query = useQuery({ queryKey: keys.serverPackages, queryFn: endpoints.getServerPackages })
const data = computed(() => query.data.value)
const completeness = computed(() => completenessOf(data.value))
</script>

<template>
  <section class="stack" aria-labelledby="server-packages-title" data-testid="server-packages">
    <h2 id="server-packages-title">Packages and authentication</h2>
    <QueryBoundary
      :loading="query.isPending.value"
      :error="query.error.value"
      @retry="query.refetch()"
    >
      <template v-if="data">
        <PartialNotice :completeness="completeness" consequence="Their packages are not shown." />
        <p v-if="data.differs" class="notice tone-warn" role="status" data-testid="packages-differ">
          <span aria-hidden="true">&#9650;</span>
          <span
            >The servers do not have the same optional packages. Install the same set on every
            server.</span
          >
        </p>
        <p v-if="data.requiredPackages.length > 0" class="muted" data-testid="packages-required">
          Needed by installed extensions: {{ data.requiredPackages.join(', ') }}.
        </p>
        <TableWrap>
          <table class="table">
            <caption class="sr-only">
              Packages and authentication of every server
            </caption>
            <thead>
              <tr>
                <th scope="col">Server</th>
                <th scope="col">gss</th>
                <th scope="col">ldap</th>
                <th scope="col">pam</th>
                <th scope="col">Optional packages</th>
                <th scope="col">Keytab</th>
                <th scope="col">PAM service file</th>
                <th scope="col">LDAP certificate check</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="s in data.items" :key="s.serverId">
                <th scope="row"><SafeName :value="s.serverId" kind="text" :max="60" /></th>
                <td>{{ yesNo(s.buildOptions.gssapi) }}</td>
                <td>{{ yesNo(s.buildOptions.ldap) }}</td>
                <td>{{ yesNo(s.buildOptions.pam) }}</td>
                <td>{{ describePackages(s.packages) }}</td>
                <td>{{ describeServerFile('keytab', s.keytab) }}</td>
                <td>{{ describeServerFile('pam', s.pamService) }}</td>
                <td>
                  {{
                    s.ldapTls.verified
                      ? 'verifies the directory'
                      : `does not verify (${s.ldapTls.request})`
                  }}
                </td>
              </tr>
            </tbody>
          </table>
        </TableWrap>
        <p class="hint muted">
          JIT is on a server when the package <code>jit</code> is listed; a setting of
          <code>jit</code> on a server without it is accepted and has no effect. The keytab is a
          file that you place on each server as root; the console only shows its state.
        </p>
      </template>
    </QueryBoundary>
  </section>
</template>
