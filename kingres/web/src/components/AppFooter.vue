<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The line at the bottom of every page of the console (also the sign-in page and the first-run
// wizard): the copyright, the link to the product's site, the licence and the link to the source of
// the version that runs (AGPL-3.0-only, section 13: a user of a network service can get its source).
// The server reports its version and its source commit in GET /setup/state, which needs no session; the PostgreSQL version is not there (an initialized server does not tell
// a caller without a session which PostgreSQL it runs), so the pages after the sign-in read it from GET /this-server.
// What it reports is text from the server: the commit becomes part of an address only when it is a
// hexadecimal id, anything else leaves the link at the repository. Every link opens in a new tab
// without giving the target a handle on this page or its address.
import { computed } from 'vue'
import { useQuery } from '@tanstack/vue-query'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'
import { safeText } from '@/lib/safe-text'
import { API_BASE_PATH } from '@/api/client'

// The pages after the sign-in set this: the description of the API needs a session, so the pages
// without one (sign-in, first-run wizard) do not show the link.
const props = defineProps<{ apiDescription?: boolean }>()

const REPOSITORY = 'https://github.com/KingresDB/Kingres'
const LICENCE = 'https://www.gnu.org/licenses/agpl-3.0.html'
const COMMIT = /^[0-9a-f]{7,64}$/

const node = useQuery({
  queryKey: keys.nodeState,
  queryFn: endpoints.getNodeState,
  staleTime: 30_000,
  retry: false,
})

// Only the pages with a session ask: this-server needs one.
const thisServer = useQuery({
  queryKey: keys.thisServer,
  queryFn: endpoints.getThisServer,
  staleTime: 30_000,
  retry: false,
  enabled: computed(() => props.apiDescription === true),
})

const sourceUrl = computed(() => {
  const commit = node.data.value?.commit
  return typeof commit === 'string' && COMMIT.test(commit)
    ? `${REPOSITORY}/tree/${commit}`
    : REPOSITORY
})
const versionText = computed(() => {
  const d = node.data.value
  if (!d?.version) return ''
  // A server that is not set up yet answers 'unknown' (it has no database to ask): that is not a version.
  // An uninitialized server still reports it in the setup state (the first-run wizard has no session).
  const v = thisServer.data.value?.postgresVersion ?? d.postgresVersion
  const pg = v && v !== 'unknown' ? ` on PostgreSQL ${safeText(v, 30)}` : ''
  return `KingresDB ${safeText(d.version, 30)}${pg}`
})
</script>

<template>
  <footer class="app-footer">
    <span>Copyright &copy; 2026 RooyeKhat Media Co.</span>
    <a href="https://kingresdb.com" target="_blank" rel="noopener noreferrer"
      >kingresdb.com<span class="sr-only"> (opens in a new tab)</span></a
    >
    <span>
      Licensed under
      <a :href="LICENCE" target="_blank" rel="noopener noreferrer" data-testid="licence-link"
        >AGPL-3.0<span class="sr-only"> (licence text, opens in a new tab)</span></a
      >
    </span>
    <a
      v-if="apiDescription"
      :href="`${API_BASE_PATH}/openapi.yaml`"
      target="_blank"
      rel="noopener noreferrer"
      data-testid="openapi-link"
      >API description (OpenAPI)<span class="sr-only"> (opens in a new tab)</span></a
    >
    <span class="source">
      <a :href="sourceUrl" target="_blank" rel="noopener noreferrer" data-testid="source-link"
        >Source code<span class="sr-only"> (opens in a new tab)</span></a
      >
      <span v-if="versionText" data-testid="running-version">{{ versionText }}</span>
    </span>
  </footer>
</template>

<style scoped>
.app-footer {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: center;
  gap: var(--s-1) var(--s-3);
  padding: var(--s-3) var(--s-4);
  font-size: var(--fs-sm);
  color: var(--c-text-muted);
  border-top: 1px solid var(--c-border);
}
.source {
  display: inline-flex;
  flex-wrap: wrap;
  gap: var(--s-1) var(--s-2);
  justify-content: center;
}
</style>
